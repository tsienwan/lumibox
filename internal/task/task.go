// Package task 是持久化的任务队列：一行一个任务，带检查点、进度、重试和取消。
// 每类任务一个 worker 池，并发数可以随时调整。程序重启时，运行中的任务回到等待状态，从检查点继续。
package task

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/flow"
)

// 任务状态。
const (
	Waiting   = "waiting"
	Running   = "running"
	Paused    = "paused"
	Succeeded = "succeeded"
	Failed    = "failed"
	Canceled  = "canceled"
)

// Task 是一个任务。
type Task struct {
	ID         int64           `json:"id"`
	Kind       string          `json:"kind"`
	State      string          `json:"state"`
	CanPause   bool            `json:"can_pause,omitempty"`
	CreatorID  int64           `json:"creator_id"`
	Title      string          `json:"title"`
	Params     json.RawMessage `json:"params"`
	DoneItems  int64           `json:"done_items"`
	TotalItems int64           `json:"total_items"`
	DoneBytes  int64           `json:"done_bytes"`
	TotalBytes int64           `json:"total_bytes"`
	Error      string          `json:"error,omitempty"`
	Retries    int             `json:"retries"`
	Failures   []Failure       `json:"failures,omitempty"`
	CreatedAt  int64           `json:"created_at"`
	StartedAt  int64           `json:"started_at"`
	FinishedAt int64           `json:"finished_at"`
	Speed      int64           `json:"speed,omitempty"` // 字节/秒，只在运行中有
	Kept       int64           `json:"kept,omitempty"`  // 结束了还占着多少字节的磁盘，重试做成了或者删掉任务才清掉
}

// Failure 是任务里失败的一项。
type Failure struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// Runner 执行某一类任务。返回 nil 表示成功；ctx 被取消时应尽快返回。
type Runner func(ctx context.Context, h *Handle) error

// Handle 是任务执行期间可用的操作。
type Handle struct {
	m          *Manager
	ID         int64
	CreatorID  int64
	params     json.RawMessage
	checkpoint string
	layout     string
	pause      chan context.Context

	mu        sync.Mutex
	doneItems int64
	total     int64
	doneBytes int64
	totBytes  int64
	lastFlush time.Time
	speedAt   time.Time
	speedB    int64
	speed     int64
	failures  int
	result    string
	kept      int64
}

// SetKept 说明任务结束以后还有多少字节留在磁盘上等着重试。
func (h *Handle) SetKept(n int64) {
	h.mu.Lock()
	h.kept = n
	h.mu.Unlock()
}

// SetResult 说明这个任务做出了什么（例如下载到的文件名），通知里用。
func (h *Handle) SetResult(s string) {
	h.mu.Lock()
	h.result = s
	h.mu.Unlock()
}

// Done 是一个结束的任务。
type Done struct {
	ID        int64
	Kind      string
	CreatorID int64
	Title     string
	State     string // 成功、失败或已取消
	Error     string // 失败的原因；有几项失败时带上第一项
	Result    string
	Params    json.RawMessage
}

// Params 解析任务参数。
func (h *Handle) Params(dst any) error { return json.Unmarshal(h.params, dst) }

// Checkpoint 返回上次保存的检查点（新任务为空）。
func (h *Handle) Checkpoint() string { return h.checkpoint }

// Quitting 报告程序是不是正在退出。这时任务也会被打断，但下次启动会从检查点接着做，不能当成有人取消了。
func (h *Handle) Quitting() bool { return h.m.ctx.Err() != nil }

// FinishWork 在任务已经决定结果、只剩统计和落库时调用。和 Cancel 互斥，
// 返回后再查 ctx.Err()，才能保证接到的取消都经过任务自己的清理。
func (h *Handle) FinishWork() {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if r := h.m.running[h.ID]; r != nil && r.h == h {
		r.finishing = true
	}
}

// SaveCheckpoint 保存检查点（连同进度）。
func (h *Handle) SaveCheckpoint(cp string) {
	h.mu.Lock()
	h.checkpoint = cp
	h.mu.Unlock()
	h.flush(true)
}

// Layout 返回上次保存的放置计划（没有时为空）。它比检查点大得多，只在变了的时候存。
func (h *Handle) Layout() string { return h.layout }

// SaveLayout 同时保存放置计划和检查点：两样要对得上，所以一次写进去。没写进去时返回错误，这时不能接着往下做。
func (h *Handle) SaveLayout(layout, cp string) error {
	if _, err := h.m.db.Exec(`UPDATE tasks SET layout = ?, checkpoint = ? WHERE id = ?`, layout, cp, h.ID); err != nil {
		return err
	}
	h.mu.Lock()
	h.layout, h.checkpoint = layout, cp
	h.mu.Unlock()
	return nil
}

// Restart 把进度清零：重试时不从检查点继续、要从头再做的任务用。
func (h *Handle) Restart() {
	h.mu.Lock()
	h.doneItems, h.total, h.doneBytes, h.totBytes = 0, 0, 0, 0
	h.mu.Unlock()
	h.flush(true)
}

// SetTotal 设置总数（项数和字节数，未知时传 -1 表示不改）。
func (h *Handle) SetTotal(items, bytes int64) {
	h.mu.Lock()
	if items >= 0 {
		h.total = items
	}
	if bytes >= 0 {
		h.totBytes = bytes
	}
	h.mu.Unlock()
	h.flush(false)
}

// AddDone 累加完成的项数和字节数。
func (h *Handle) AddDone(items, bytes int64) {
	h.mu.Lock()
	h.doneItems += items
	h.doneBytes += bytes
	now := time.Now()
	if now.Sub(h.speedAt) >= time.Second {
		if !h.speedAt.IsZero() {
			h.speed = int64(float64(h.doneBytes-h.speedB) / now.Sub(h.speedAt).Seconds())
		}
		h.speedAt, h.speedB = now, h.doneBytes
	}
	h.mu.Unlock()
	h.flush(false)
}

// Fail 记录失败的一项（任务继续）。最多记 1000 条。
func (h *Handle) Fail(path string, err error) {
	h.mu.Lock()
	h.failures++
	n := h.failures
	h.mu.Unlock()
	if n <= 1000 {
		h.m.db.Exec(`INSERT INTO task_failures(task_id, path, error) VALUES (?, ?, ?)`, h.ID, path, err.Error())
	}
}

// Failures 返回已记录的失败项数。
func (h *Handle) Failures() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.failures
}

// DoneBytes 返回已完成的字节数。
func (h *Handle) DoneBytes() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.doneBytes
}

// Bytes 返回一个计数用的回调，给上传时统计字节数。
func (h *Handle) Bytes() func(n int64) { return func(n int64) { h.AddDone(0, n) } }

// flush 把进度写库：每秒最多一次，除非强制。
func (h *Handle) flush(force bool) {
	h.mu.Lock()
	if !force && time.Since(h.lastFlush) < time.Second {
		h.mu.Unlock()
		return
	}
	h.lastFlush = time.Now()
	di, ti, db, tb, cp := h.doneItems, h.total, h.doneBytes, h.totBytes, h.checkpoint
	h.mu.Unlock()
	h.m.db.Exec(`UPDATE tasks SET done_items = ?, total_items = ?, done_bytes = ?, total_bytes = ?, checkpoint = ? WHERE id = ?`, di, ti, db, tb, cp, h.ID)
}

// Manager 管理全部任务。
type Manager struct {
	db  *sql.DB
	log *slog.Logger

	mu      sync.Mutex
	runners map[string]Runner
	limit   map[string]int
	running map[int64]*running
	wake    map[string]chan struct{}
	drops   map[string]func(context.Context, *Dropped) error
	pauses  map[string]PauseFunc
	pausing map[int64]*pauseRequest
	ctx     context.Context

	dropping sync.Mutex // 排队的任务取消了、正在清它留在别处的东西：这时不能重试，不然会清掉刚开始的那一次

	// OnDone 在运行过的任务结束后调用（在任务自己的协程里）。注册任务之前设置。
	OnDone func(Done)
}

type running struct {
	finishing bool // 正在结算，仍占用并发名额，但不再接受取消
	canPause  bool
	canceled  bool
	kind      string
	cancel    context.CancelFunc
	h         *Handle
}

// New 创建任务管理器。运行中被打断的任务回到等待状态。
func New(ctx context.Context, db *sql.DB, log *slog.Logger) *Manager {
	db.Exec(`UPDATE tasks SET state = ? WHERE state = ?`, Waiting, Running)
	return &Manager{db: db, log: log, runners: map[string]Runner{}, limit: map[string]int{}, running: map[int64]*running{}, wake: map[string]chan struct{}{}, ctx: ctx}
}

// Register 注册一类任务和它的并发数，并启动调度。
func (m *Manager) Register(kind string, workers int, r Runner) {
	m.mu.Lock()
	m.runners[kind] = r
	m.limit[kind] = max(1, workers)
	ch := make(chan struct{}, 1)
	m.wake[kind] = ch
	m.mu.Unlock()
	go m.loop(kind, ch)
	m.poke(kind)
}

// Dropped 是一个被删掉、或者还在排队就被取消的任务。
type Dropped struct {
	ID                 int64
	Kind               string
	Params             json.RawMessage
	Checkpoint, Layout string
	Canceled           bool // 排队时被取消，仍可重试
}

// Leftover 表示任务本身已经删掉（取消）了，但有 N 个留在别处的东西没清掉。
type Leftover struct {
	N   int
	Err error // 第一个的原因
}

func (l *Leftover) Error() string { return l.Err.Error() }
func (l *Leftover) Unwrap() error { return l.Err }

// OnDrop 设定某类任务留在别处的东西怎么清掉：任务被删掉、还在排队就被取消时调用。没清掉时返回原因。
// 排队取消时，回调改过的检查点和放置计划会写回任务。清理不完整时也要留下重试所需的信息。
// 可能同时调用几个；ctx 到时间了就要返回，请求还在等着。
func (m *Manager) OnDrop(kind string, f func(context.Context, *Dropped) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drops == nil {
		m.drops = map[string]func(context.Context, *Dropped) error{}
	}
	m.drops[kind] = f
}

// dropTime 是删一次任务最多花多久去清它们留在别处的东西。
const dropTime = 15 * time.Second

// drop 删除任务，清掉这些任务留在别处的东西。返回删了几个任务；有没清掉的，错误是 *Leftover。
func (m *Manager) drop(q string, args ...any) (int, error) {
	rs, err := m.db.Query(q+` RETURNING id, kind, params, checkpoint, layout`, args...)
	if err != nil {
		return 0, err
	}
	defer rs.Close()
	var list []Dropped
	for rs.Next() {
		var d Dropped
		var params string
		if err := rs.Scan(&d.ID, &d.Kind, &params, &d.Checkpoint, &d.Layout); err != nil {
			return 0, err
		}
		d.Params = json.RawMessage(params)
		list = append(list, d)
	}
	if err := rs.Err(); err != nil {
		return 0, err
	}
	rs.Close()
	return len(list), m.cleanup(list)
}

func (m *Manager) cleanup(list []Dropped) error {
	ctx, cancel := context.WithTimeout(context.Background(), dropTime) // 不跟着请求取消：任务已经没了，这是最后一次机会
	defer cancel()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	errs := make([]error, len(list))
	for i, d := range list {
		m.mu.Lock()
		f := m.drops[d.Kind]
		m.mu.Unlock()
		if f == nil || d.Checkpoint == "" && d.Layout == "" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			errs[i] = f(ctx, &list[i])
		})
	}
	wg.Wait()
	var left *Leftover
	for i, err := range errs {
		if err == nil {
			continue
		}
		m.log.Warn("任务取消或删除后，留在别处的东西没清掉", "task", list[i].ID, "err", err)
		if left == nil {
			left = &Leftover{Err: err}
		}
		left.N++
	}
	if left != nil {
		return left
	}
	return nil
}

// SetWorkers 调整某类任务的并发数，立即生效。
func (m *Manager) SetWorkers(kind string, n int) {
	m.mu.Lock()
	m.limit[kind] = max(1, n)
	m.mu.Unlock()
	m.poke(kind)
}

func (m *Manager) poke(kind string) {
	m.mu.Lock()
	ch := m.wake[kind]
	m.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) loop(kind string, wake chan struct{}) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		m.schedule(kind)
		select {
		case <-m.ctx.Done():
			return
		case <-wake:
		case <-t.C:
		}
	}
}

func (m *Manager) schedule(kind string) {
	var after int64
	for {
		m.mu.Lock()
		n := 0
		for _, r := range m.running {
			if r.kind == kind {
				n++
			}
		}
		free := m.limit[kind] - n
		m.mu.Unlock()
		if free <= 0 {
			return
		}
		var id int64
		if err := m.db.QueryRow(`SELECT id FROM tasks WHERE kind = ? AND state = ? AND id > ? ORDER BY id LIMIT 1`, kind, Waiting, after).Scan(&id); err != nil {
			return
		}
		if err := m.start(kind, id); errors.Is(err, errPausing) {
			// 外部工具还没确认暂停，本轮跳过它，空位留给后面的任务。
			after = id
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return
		}
	}
}

func (m *Manager) start(kind string, id int64) error {
	// 选中以后可能已取消又重试。认领时才取检查点，且到登记好取消函数为止不让 Cancel 看到中间状态。
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pausing[id] != nil {
		return errPausing
	}
	h := &Handle{m: m, ID: id}
	var raw string
	err := m.db.QueryRow(`UPDATE tasks SET state = ?, started_at = ?, error = '', kept = 0 WHERE id = ? AND state = ?
		RETURNING creator_id, params, checkpoint, layout, done_items, total_items, done_bytes, total_bytes,
		(SELECT COUNT(*) FROM task_failures WHERE task_id = ?)`, Running, time.Now().Unix(), id, Waiting, id).
		Scan(&h.CreatorID, &raw, &h.checkpoint, &h.layout, &h.doneItems, &h.total, &h.doneBytes, &h.totBytes, &h.failures)
	if err != nil {
		return err
	}
	h.params = json.RawMessage(raw)
	creator, params := h.CreatorID, h.params
	ctx, cancel := context.WithCancel(flow.With(m.ctx, flow.Tag{User: creator, Source: flow.Task}))
	if m.pauses[kind] != nil {
		h.pause = make(chan context.Context, 1)
	}
	m.running[id] = &running{kind: kind, cancel: cancel, h: h, canPause: h.pause != nil}
	r := m.runners[kind]
	go func() {
		defer cancel()
		err := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					m.log.Error("任务崩溃", "task", id, "panic", p, "stack", string(debug.Stack()))
					err = fmt.Errorf("任务崩溃：%v", p)
				}
			}()
			return r(ctx, h)
		}()
		h.FinishWork()
		h.flush(true)
		// 和取消信号互斥。结束状态一写进数据库就可以重试，不能让旧的取消函数留到下一次运行。
		m.mu.Lock()
		if errors.Is(err, ErrPaused) {
			if err = m.commitPause(id, h); err == nil {
				delete(m.running, id)
				m.mu.Unlock()
				m.poke(kind)
				return
			}
		}
		m.finishPause(id, errCannotPause)
		state, msg := Succeeded, ""
		switch {
		case ctx.Err() != nil && m.ctx.Err() != nil:
			// 程序在退出：保持运行状态，下次启动时回到等待、从检查点继续。
			delete(m.running, id)
			m.mu.Unlock()
			return
		case ctx.Err() != nil:
			state = Canceled
			var left *Leftover
			if errors.As(err, &left) {
				msg = left.Error()
			}
		case err != nil:
			state, msg = Failed, err.Error()
		case h.Failures() > 0:
			state, msg = Failed, fmt.Sprintf("%d 项失败", h.Failures())
		}
		// 做成了就用不着放置计划了。和状态一起改：先清掉它再断电，下次启动会以为还没做过。
		h.mu.Lock()
		kept := h.kept
		h.mu.Unlock()
		m.db.Exec(`UPDATE tasks SET state = ?1, error = ?2, finished_at = ?3, layout = CASE WHEN ?1 = ?4 THEN '' ELSE layout END, kept = ?5 WHERE id = ?6`,
			state, msg, time.Now().Unix(), Succeeded, kept, id)
		delete(m.running, id)
		m.mu.Unlock()
		m.poke(kind)
		if m.OnDone != nil {
			m.OnDone(m.done(id, kind, creator, params, state, msg, h))
		}
	}()
	return nil
}

func (m *Manager) done(id int64, kind string, creator int64, params json.RawMessage, state, msg string, h *Handle) Done {
	d := Done{ID: id, Kind: kind, CreatorID: creator, Params: params, State: state, Error: msg}
	m.db.QueryRow(`SELECT title FROM tasks WHERE id = ?`, id).Scan(&d.Title)
	if state == Failed && h.Failures() > 0 {
		var p, e string
		if m.db.QueryRow(`SELECT path, error FROM task_failures WHERE task_id = ? ORDER BY rowid LIMIT 1`, id).Scan(&p, &e) == nil {
			d.Error += "；" + p + "：" + e
		}
	}
	h.mu.Lock()
	d.Result = h.result
	h.mu.Unlock()
	return d
}

func (m *Manager) prepare(kind string, params any) ([]byte, error) {
	m.mu.Lock()
	_, ok := m.runners[kind]
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("不认识的任务类型")
	}
	return json.Marshal(params)
}

const insertTask = `INSERT INTO tasks(kind, state, creator_id, title, params, created_at) VALUES (?, ?, ?, ?, ?, ?)`

// Submit 提交任务。
func (m *Manager) Submit(kind string, creator int64, title string, params any) (int64, error) {
	raw, err := m.prepare(kind, params)
	if err != nil {
		return 0, err
	}
	res, err := m.db.Exec(insertTask, kind, Waiting, creator, title, string(raw), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	m.poke(kind)
	return id, nil
}

// ErrNotFound 表示任务不存在。
var ErrNotFound = errors.New("任务不存在")

func (m *Manager) cancelRunning(id int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.running[id]
	if r == nil {
		return false, nil
	}
	if r.finishing {
		return true, errors.New("任务已经结束")
	}
	if m.pausing[id] != nil {
		return true, errPausing
	}
	r.canceled = true
	r.cancel()
	return true, nil
}

// Cancel 取消任务（等待中的直接取消，运行中的发出取消信号）。取消了、但留在别处的东西没清掉时，错误是 *Leftover。
func (m *Manager) Cancel(id int64) error {
	if found, err := m.cancelRunning(id); found {
		return err
	}
	m.dropping.Lock()
	defer m.dropping.Unlock()
	d := Dropped{ID: id, Canceled: true}
	var params string
	m.mu.Lock()
	if m.pausing[id] != nil {
		m.mu.Unlock()
		return errPausing
	}
	err := m.db.QueryRow(`UPDATE tasks SET state = ?, finished_at = ?, kept = 0 WHERE id = ? AND state IN (?, ?)
		RETURNING kind, params, checkpoint, layout`, Canceled, time.Now().Unix(), id, Waiting, Paused).
		Scan(&d.Kind, &params, &d.Checkpoint, &d.Layout)
	m.mu.Unlock()
	if errors.Is(err, sql.ErrNoRows) {
		// 第一次查到它还没运行以后，调度器可能已经把它领走了。
		if found, err := m.cancelRunning(id); found {
			return err
		}
		return errors.New("任务已经结束")
	}
	if err != nil {
		return err
	}
	d.Params = json.RawMessage(params)
	list := []Dropped{d}
	err = m.cleanup(list)
	// 清理可能只做成了一部分。重试前记下实际剩下的东西，避免再去找已经删掉的任务。
	after := list[0]
	if err != nil || after.Checkpoint != d.Checkpoint || after.Layout != d.Layout {
		var msg string
		if err != nil {
			msg = err.Error()
		}
		if _, saveErr := m.db.Exec(`UPDATE tasks SET checkpoint = ?, layout = ?, error = ? WHERE id = ? AND state = ?`,
			after.Checkpoint, after.Layout, msg, id, Canceled); saveErr != nil {
			return saveErr
		}
	}
	return err
}

// Retry 重试失败或取消的任务：清掉失败记录，从检查点继续。
func (m *Manager) Retry(id int64) error {
	m.dropping.Lock()
	defer m.dropping.Unlock()
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var kind string
	if err := tx.QueryRow(`SELECT kind FROM tasks WHERE id = ?`, id).Scan(&kind); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE tasks SET state = ?, error = '', retries = retries + 1, finished_at = 0 WHERE id = ? AND state IN (?, ?)`, Waiting, id, Failed, Canceled)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("只有失败或取消的任务可以重试")
	}
	// 失败记录决定离线下载要补哪些文件。禁止重试的任务不能清掉记录，排队和清理必须同时生效。
	if _, err := tx.Exec(`DELETE FROM task_failures WHERE task_id = ?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.poke(kind)
	return nil
}

// Delete 删除已结束的任务。删掉了、但留在别处的东西没清掉时，错误是 *Leftover。
func (m *Manager) Delete(ids ...int64) error {
	list, _ := json.Marshal(ids)
	n, err := m.drop(`DELETE FROM tasks WHERE id IN (SELECT value FROM json_each(?)) AND state IN (?, ?, ?)`, string(list), Succeeded, Failed, Canceled)
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("只能删除已经结束的任务")
	}
	return nil
}

// ClearFinished 清掉已结束的任务；creator 为 0 表示全部。错误是 *Leftover 时同上。
func (m *Manager) ClearFinished(creator int64) error {
	q := `DELETE FROM tasks WHERE state IN (?, ?, ?)`
	args := []any{Succeeded, Failed, Canceled}
	if creator != 0 {
		q += ` AND creator_id = ?`
		args = append(args, creator)
	}
	_, err := m.drop(q, args...)
	return err
}

// Get 取一个任务（含失败项）。
func (m *Manager) Get(id int64) (*Task, error) {
	ts, err := m.query(`WHERE id = ?`, id)
	if err != nil || len(ts) == 0 {
		return nil, ErrNotFound
	}
	t := ts[0]
	rs, err := m.db.Query(`SELECT path, error FROM task_failures WHERE task_id = ? LIMIT 200`, id)
	if err == nil {
		for rs.Next() {
			var f Failure
			rs.Scan(&f.Path, &f.Error)
			t.Failures = append(t.Failures, f)
		}
		rs.Close()
	}
	return t, nil
}

// List 列出任务；creator 为 0 表示全部。先选未结束的任务，不能让长期暂停的下载被历史记录挤掉。
func (m *Manager) List(creator int64) ([]*Task, error) {
	const order = `ORDER BY state IN (?, ?, ?) DESC, id DESC LIMIT 500`
	if creator == 0 {
		return m.query(order, Waiting, Running, Paused)
	}
	return m.query(`WHERE creator_id = ? `+order, creator, Waiting, Running, Paused)
}

func (m *Manager) query(where string, args ...any) ([]*Task, error) {
	rs, err := m.db.Query(`SELECT id, kind, state, creator_id, title, params, done_items, total_items, done_bytes, total_bytes, error, retries, created_at, started_at, finished_at, kept FROM tasks `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []*Task{}
	for rs.Next() {
		var t Task
		var params string
		rs.Scan(&t.ID, &t.Kind, &t.State, &t.CreatorID, &t.Title, &params, &t.DoneItems, &t.TotalItems, &t.DoneBytes, &t.TotalBytes, &t.Error, &t.Retries, &t.CreatedAt, &t.StartedAt, &t.FinishedAt, &t.Kept)
		t.Params = json.RawMessage(params)
		out = append(out, &t)
	}
	m.mu.Lock()
	for _, t := range out {
		t.CanPause = t.State == Waiting && m.pauses[t.Kind] != nil && m.pausing[t.ID] == nil
		if r := m.running[t.ID]; r != nil {
			t.CanPause = r.canPause && !r.finishing && !r.canceled && m.pausing[t.ID] == nil
			r.h.mu.Lock()
			t.DoneItems, t.TotalItems, t.DoneBytes, t.TotalBytes, t.Speed = r.h.doneItems, r.h.total, r.h.doneBytes, r.h.totBytes, r.h.speed
			r.h.mu.Unlock()
		}
	}
	m.mu.Unlock()
	return out, nil
}
