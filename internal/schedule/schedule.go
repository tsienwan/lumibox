// Package schedule 按时间表提交后台任务：重建搜索索引、备份、存储之间单向同步。
//
// 到点只是提交一个任务，做事的还是任务队列里的执行器。程序没在运行时错过的不补跑；
// 上一次还没结束时跳过这一次。
package schedule

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/task"
)

// Schedule 是一个定时任务。
type Schedule struct {
	ID        int64           `json:"id"`
	Kind      string          `json:"kind"`
	When      When            `json:"when"`
	Params    json.RawMessage `json:"params"`
	Enabled   bool            `json:"enabled"`
	CreatedBy int64           `json:"created_by"` // 最后保存它的管理员：到点时按这个人的权限做
	Next      int64           `json:"next"`       // 下一次的时间，停用时是 0

	LastAt     int64  `json:"last_at"`    // 最近一次开始的时间，0 表示还没跑过
	LastTask   int64  `json:"last_task"`  // 最近一次的任务编号
	LastState  string `json:"last_state"` // 最近一次的结果，和任务的状态一样
	LastEnd    int64  `json:"last_end"`
	LastError  string `json:"last_error"`
	LastResult string `json:"last_result"`
	SkippedAt  int64  `json:"skipped_at"` // 上一次没结束而跳过的那一次；之后又跑过了就是 0
}

var (
	// ErrNotFound 表示没有这个定时任务。
	ErrNotFound = errors.New("定时任务不存在")
	// ErrBusy 表示上一次还没结束。
	ErrBusy = errors.New("上一次还没结束")
)

const (
	tick = 15 * time.Second
	// 到点后过了这么久才轮到（电脑睡眠、时钟跳了）就算错过，不补跑。
	missedAfter = 5 * time.Minute
)

// Store 保存定时任务并按点触发。
type Store struct {
	db  *sql.DB
	log *slog.Logger
	mu  sync.Mutex // 提交任务和记下编号要一起完成，任务结束时才对得上

	// Start 提交任务，返回任务编号。
	Start func(Schedule) (int64, error)
	// OnError 在到点了却没能提交任务时调用（例如保存它的管理员被停用了）。
	OnError func(Schedule, error)
}

// New 创建。
func New(db *sql.DB, log *slog.Logger) *Store { return &Store{db: db, log: log} }

const cols = `id, kind, spec, params, enabled, created_by, last_at, last_task, last_state, last_end, last_error, last_result, skipped_at,
	COALESCE((SELECT state FROM tasks WHERE id = last_task), '')`

func scan(f func(...any) error) (Schedule, error) {
	var s Schedule
	var when, params, live string
	err := f(&s.ID, &s.Kind, &when, &params, &s.Enabled, &s.CreatedBy, &s.LastAt, &s.LastTask, &s.LastState, &s.LastEnd, &s.LastError, &s.LastResult, &s.SkippedAt, &live)
	if err != nil {
		return s, err
	}
	json.Unmarshal([]byte(when), &s.When)
	s.Params = json.RawMessage(params)
	// 任务还在时以它为准（可能在任务页取消或重试过）；没跑完就被取消又清掉的，记的还是“等待中”。
	switch {
	case live == task.Waiting || live == task.Running || live == task.Canceled:
		s.LastState, s.LastError, s.LastResult = live, "", ""
	case live == "" && (s.LastState == task.Waiting || s.LastState == task.Running):
		s.LastState = task.Canceled
	}
	if s.Enabled {
		s.Next = s.When.Next(time.Now()).Unix()
	}
	return s, nil
}

// List 返回全部定时任务。
func (s *Store) List() ([]Schedule, error) {
	rs, err := s.db.Query(`SELECT ` + cols + ` FROM schedules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Schedule{}
	for rs.Next() {
		sc, err := scan(rs.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rs.Err()
}

// Get 返回一个定时任务。
func (s *Store) Get(id int64) (Schedule, error) {
	sc, err := scan(s.db.QueryRow(`SELECT `+cols+` FROM schedules WHERE id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return sc, ErrNotFound
	}
	return sc, err
}

// Save 新建（ID 为 0）或修改一个定时任务，返回编号。
func (s *Store) Save(sc Schedule) (int64, error) {
	if err := sc.When.Check(); err != nil {
		return 0, err
	}
	when, _ := json.Marshal(sc.When)
	now := time.Now().Unix()
	if sc.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO schedules(kind, spec, params, enabled, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			sc.Kind, string(when), string(sc.Params), sc.Enabled, sc.CreatedBy, now, now)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	res, err := s.db.Exec(`UPDATE schedules SET spec = ?, params = ?, enabled = ?, created_by = ?, updated_at = ? WHERE id = ? AND kind = ?`,
		string(when), string(sc.Params), sc.Enabled, sc.CreatedBy, now, sc.ID, sc.Kind)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNotFound
	}
	return sc.ID, nil
}

// Delete 删除一个定时任务和它的同步记录。已经提交的任务照常做完。
func (s *Store) Delete(id int64) error {
	res, err := s.db.Exec(`DELETE FROM schedules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// State 读出任务自己记的东西（例如已经存了哪些备份）。
func (s *Store) State(id int64, v any) {
	var raw string
	if s.db.QueryRow(`SELECT state FROM schedules WHERE id = ?`, id).Scan(&raw) == nil {
		json.Unmarshal([]byte(raw), v)
	}
}

// SetState 保存任务自己记的东西。
func (s *Store) SetState(id int64, v any) error {
	raw, err := json.Marshal(v)
	if err == nil {
		_, err = s.db.Exec(`UPDATE schedules SET state = ? WHERE id = ?`, string(raw), id)
	}
	return err
}

// RunNow 立即跑一次。edit 可以只为这一次改参数，不会存下来，可以为空。
func (s *Store) RunNow(id int64, edit func(*Schedule)) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, err := s.Get(id)
	if err != nil {
		return 0, err
	}
	if edit != nil {
		edit(&sc)
	}
	return s.fire(sc)
}

// fire 提交任务并记下来。调用时要拿着 mu。
func (s *Store) fire(sc Schedule) (int64, error) {
	if sc.LastState == task.Waiting || sc.LastState == task.Running {
		return 0, ErrBusy
	}
	id, err := s.Start(sc)
	if err != nil {
		return 0, err
	}
	_, err = s.db.Exec(`UPDATE schedules SET last_at = ?, last_task = ?, last_state = ?, last_end = 0, last_error = '', last_result = '', skipped_at = 0 WHERE id = ?`,
		time.Now().Unix(), id, task.Waiting, sc.ID)
	return id, err
}

// Finish 在任务结束后记下结果。不是定时任务提交的不管。
func (s *Store) Finish(d task.Done) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`UPDATE schedules SET last_state = ?, last_end = ?, last_error = ?, last_result = ? WHERE last_task = ?`,
		d.State, time.Now().Unix(), d.Error, d.Result, d.ID); err != nil {
		s.log.Warn("没有记下定时任务的结果", "task", d.ID, "err", err)
	}
}

type plan struct {
	when When
	at   time.Time
}

// Run 按点触发，一直运行到 ctx 结束。
func (s *Store) Run(ctx context.Context) {
	plans := map[int64]plan{}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.once(plans, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Store) once(plans map[int64]plan, now time.Time) {
	list, err := s.List()
	if err != nil {
		s.log.Warn("读取定时任务失败", "err", err)
		return
	}
	on := map[int64]bool{}
	for _, sc := range list {
		if !sc.Enabled {
			continue
		}
		on[sc.ID] = true
		p, ok := plans[sc.ID]
		if !ok || p.when != sc.When { // 新的、刚启用的、改过时间的：从现在起算
			plans[sc.ID] = plan{sc.When, sc.When.Next(now)}
			continue
		}
		if now.Before(p.at) {
			continue
		}
		due := p.at
		plans[sc.ID] = plan{sc.When, sc.When.Next(now)}
		if now.Sub(due) > missedAfter {
			s.log.Warn("错过了一次定时任务，不补跑", "schedule", sc.ID, "due", due)
			continue
		}
		s.mu.Lock()
		if cur, err := s.Get(sc.ID); err == nil {
			s.trigger(cur, due)
		}
		s.mu.Unlock()
	}
	for id := range plans {
		if !on[id] {
			delete(plans, id)
		}
	}
}

func (s *Store) trigger(sc Schedule, due time.Time) {
	_, err := s.fire(sc)
	switch {
	case err == nil:
	case errors.Is(err, ErrBusy):
		s.db.Exec(`UPDATE schedules SET skipped_at = ? WHERE id = ?`, due.Unix(), sc.ID)
	default:
		s.db.Exec(`UPDATE schedules SET last_at = ?, last_task = 0, last_state = ?, last_end = ?, last_error = ?, last_result = '', skipped_at = 0 WHERE id = ?`,
			due.Unix(), task.Failed, time.Now().Unix(), err.Error(), sc.ID)
		if s.OnError != nil {
			s.OnError(sc, err)
		}
	}
}
