package task

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	// ErrPaused 由执行器在已暂停、检查点也已准备好后返回。与取消不同，不清理、不发结束通知。
	ErrPaused       = errors.New("任务已暂停")
	errPausing      = errors.New("正在暂停，请稍后再试")
	errPauseTimeout = errors.New("暂停超时，请稍后重试")
	errCannotPause  = errors.New("当前任务不能暂停")
	errCannotResume = errors.New("只有暂停的任务可以继续")
)

type pauseRequest struct {
	done   chan struct{}
	err    error
	ctx    context.Context
	cancel context.CancelFunc
}

// PauseFunc 暂停等待中的任务。重启或重试后虽然还在排队，外部工具可能仍在下载。
// 传入已有检查点，返回继续执行时要用的检查点。
type PauseFunc func(ctx context.Context, id int64, checkpoint string) (string, error)

// OnPause 注册支持暂停的任务类型。运行中的任务应在安全的位置响应 PauseRequested。
func (m *Manager) OnPause(kind string, fn PauseFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pauses == nil {
		m.pauses = make(map[string]PauseFunc)
		m.pausing = make(map[int64]*pauseRequest)
	}
	m.pauses[kind] = fn
}

// PauseRequested 只通知执行器，不取消任务上下文。暂停成功返回 ErrPaused，失败则调用 PauseFailed 继续原任务。
func (h *Handle) PauseRequested() <-chan context.Context { return h.pause }

// PauseFailed 让等待中的调用者知道这次没停下来。
func (h *Handle) PauseFailed(err error) {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	h.m.finishPause(h.ID, err)
}

// DisablePause 已经走到不再允许暂停的阶段，例如正在把文件存进网盘。
func (h *Handle) DisablePause() {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if r := h.m.running[h.ID]; r != nil && r.h == h {
		r.canPause = false
		h.m.finishPause(h.ID, errCannotPause)
	}
}

// finishPause 在持有 m.mu 时调用。重复点击共享同一次请求，直到下载器应答、状态落库。
func (m *Manager) finishPause(id int64, err error) {
	if p := m.pausing[id]; p != nil {
		delete(m.pausing, id)
		p.err = err
		close(p.done)
		p.cancel()
	}
}

func (m *Manager) commitPause(id int64, h *Handle) error {
	h.mu.Lock()
	kept, cp := h.kept, h.checkpoint
	h.mu.Unlock()
	_, err := m.db.Exec(`UPDATE tasks SET state = ?, kept = ?, checkpoint = ? WHERE id = ? AND state = ?`, Paused, kept, cp, id, Running)
	m.finishPause(id, err)
	return err
}

func (m *Manager) beginPause(id int64) *pauseRequest {
	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	p := &pauseRequest{done: make(chan struct{}), ctx: ctx, cancel: cancel}
	m.pausing[id] = p
	return p
}

// 工具提交或查进度卡住时，撤掉执行器还没收到的请求。已交给工具的操作由同一个超时上下文约束。
func (m *Manager) waitPause(id int64, p *pauseRequest) error {
	select {
	case <-p.done:
		return p.err
	case <-p.ctx.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pausing[id] != p {
		return p.err
	}
	if r := m.running[id]; r != nil {
		select {
		case <-r.h.pause:
			m.finishPause(id, errPauseTimeout)
		default:
		}
	}
	return errPauseTimeout
}

// Pause 暂停排队或运行中的任务。运行中的交由执行器处理，避免和工具提交、收尾或入库交叉。
// 等待外部下载器时不能占着管理器锁，其他任务仍可更新进度、取消和完成。
func (m *Manager) Pause(id int64) error {
	m.mu.Lock()
	if p := m.pausing[id]; p != nil {
		m.mu.Unlock()
		return m.waitPause(id, p)
	}
	if r := m.running[id]; r != nil {
		if !r.canPause || r.finishing || r.canceled {
			m.mu.Unlock()
			return errCannotPause
		}
		p := m.beginPause(id)
		r.h.pause <- p.ctx
		m.mu.Unlock()
		return m.waitPause(id, p)
	}
	defer m.mu.Unlock()
	var kind, state, cp string
	err := m.db.QueryRow(`SELECT kind, state, checkpoint FROM tasks WHERE id = ?`, id).Scan(&kind, &state, &cp)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	fn := m.pauses[kind]
	if fn == nil {
		return errCannotPause
	}
	if state == Paused {
		return nil
	}
	if state != Waiting {
		return errCannotPause
	}
	if cp != "" {
		p := m.beginPause(id)
		defer func() { m.finishPause(id, err) }()
		cp, err = m.pauseWaiting(p.ctx, fn, id, cp)
		if err != nil {
			return err
		}
	}
	_, err = m.db.Exec(`UPDATE tasks SET state = ?, checkpoint = ? WHERE id = ? AND state = ?`, Paused, cp, id, Waiting)
	return err
}

func (m *Manager) pauseWaiting(ctx context.Context, fn PauseFunc, id int64, cp string) (string, error) {
	m.mu.Unlock()
	defer m.mu.Lock()
	return fn(ctx, id, cp)
}

// Resume 回到队列，重新取得并发名额后才继续下载。保留检查点、进度、失败记录和重试次数。
func (m *Manager) Resume(id int64) error {
	m.mu.Lock()
	var kind, state string
	err := m.db.QueryRow(`SELECT kind, state FROM tasks WHERE id = ?`, id).Scan(&kind, &state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = ErrNotFound
	case err != nil:
	case m.pauses[kind] == nil:
		err = errCannotResume
	case m.pausing[id] != nil:
		err = errPausing
	case state == Paused:
		var res sql.Result
		res, err = m.db.Exec(`UPDATE tasks SET state = ? WHERE id = ? AND state = ?`, Waiting, id, Paused)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				err = errCannotResume
			}
		}
	case state != Waiting && state != Running:
		err = errCannotResume
	}
	m.mu.Unlock()
	if err == nil {
		m.poke(kind)
	}
	return err
}
