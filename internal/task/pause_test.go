package task

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/store"
)

func pauseQueue(t *testing.T) *Manager {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	m := New(ctx, db, slog.Default())
	m.OnPause("offline", func(_ context.Context, _ int64, cp string) (string, error) { return cp, nil })
	return m
}

func checkOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func checkTask(t *testing.T, m *Manager, id int64, state string) *Task {
	t.Helper()
	got, err := m.Get(id)
	checkOK(t, err)
	if got.State != state {
		t.Fatalf("任务 %d 应为 %s，得到 %+v", id, state, got)
	}
	return got
}

func TestPauseReleasesSlotAndResumesFromCheckpoint(t *testing.T) {
	m := pauseQueue(t)
	started, ended := make(chan int64, 5), make(chan int64, 5)
	m.OnDone = func(d Done) { ended <- d.ID }
	finish := make(chan struct{})
	m.Register("offline", 1, func(ctx context.Context, h *Handle) error {
		started <- h.ID
		if h.Checkpoint() != "" {
			if h.Checkpoint() != "断点" || h.DoneBytes() != 25 {
				return errors.New("没有从原断点继续")
			}
			h.AddDone(0, 75)
			return nil
		}
		select {
		case <-h.PauseRequested():
			h.SetTotal(1, 100)
			h.AddDone(0, 25)
			h.SaveCheckpoint("断点")
			h.SetKept(25)
			return ErrPaused
		case <-ctx.Done():
			return ctx.Err()
		case <-finish:
			h.DisablePause()
			return nil
		}
	})
	add := func() int64 {
		t.Helper()
		id, err := m.Submit("offline", 1, "离线下载", struct{}{})
		checkOK(t, err)
		return id
	}
	expect := func(ch <-chan int64, id int64) {
		t.Helper()
		select {
		case got := <-ch:
			if got != id {
				t.Fatalf("应为任务 %d，得到 %d", id, got)
			}
		case <-m.ctx.Done():
			t.Fatalf("任务 %d 超时", id)
		}
	}
	first := add()
	expect(started, first)
	second, third := add(), add()
	if !checkTask(t, m, first, Running).CanPause || !checkTask(t, m, second, Waiting).CanPause {
		t.Fatal("等待或下载中的任务不能暂停")
	}
	checkOK(t, m.Pause(second))
	checkOK(t, m.Pause(second))
	checkOK(t, m.Pause(first))
	expect(started, third)
	tk := checkTask(t, m, first, Paused)
	if tk.CanPause || tk.DoneBytes != 25 || tk.TotalBytes != 100 || tk.Kept != 25 || tk.FinishedAt != 0 || tk.Speed != 0 {
		t.Fatalf("暂停后进度、占用或结束状态不对：%+v", tk)
	}
	if m.Delete(first) == nil || m.Retry(first) == nil {
		t.Fatal("暂停不能直接删除或重试")
	}
	checkOK(t, m.ClearFinished(0))
	checkOK(t, m.Resume(first))
	checkOK(t, m.Resume(first))
	checkTask(t, m, first, Waiting)
	checkOK(t, m.Cancel(second))
	checkTask(t, m, second, Canceled)
	if m.Resume(second) == nil {
		t.Fatal("取消的任务不能继续")
	}
	close(finish)
	expect(ended, third)
	expect(started, first)
	expect(ended, first)
	tk = checkTask(t, m, first, Succeeded)
	if tk.DoneBytes != 100 || tk.Retries != 0 || tk.Kept != 0 || tk.CanPause {
		t.Fatalf("继续后的状态不对：%+v", tk)
	}
}

func TestPauseExclusiveAndLate(t *testing.T) {
	m := pauseQueue(t)
	ended := make(chan struct{})
	m.OnDone = func(Done) { close(ended) }
	active, pause, storing, finish := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	m.Register("offline", 1, func(ctx context.Context, h *Handle) error {
		close(active)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.PauseRequested():
			close(pause)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-storing:
			h.PauseFailed(errors.New("没有停下"))
			h.DisablePause()
			close(finish)
		}
		<-ctx.Done()
		return ctx.Err()
	})
	id, err := m.Submit("offline", 1, "测试", struct{}{})
	checkOK(t, err)
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-m.ctx.Done():
			t.Fatal("超时")
		}
	}
	wait(active)
	got := make(chan error, 1)
	go func() { got <- m.Pause(id) }()
	wait(pause)
	if m.Cancel(id) == nil || m.Resume(id) == nil {
		t.Fatal("等待下载器确认时不能同时响应取消或继续")
	}
	close(storing)
	wait(finish)
	if err := <-got; err == nil || err.Error() != "没有停下" {
		t.Fatalf("暂停失败没有反馈：%v", err)
	}
	if checkTask(t, m, id, Running).CanPause || m.Pause(id) == nil {
		t.Fatal("开始入库仍可暂停")
	}
	checkOK(t, m.Cancel(id))
	wait(ended)
}

func TestPausedSurvivesRestartAndHistoryLimit(t *testing.T) {
	m := pauseQueue(t)
	_, err := m.db.Exec(`INSERT INTO tasks(kind,state,creator_id,title,params,created_at,checkpoint)
		VALUES ('offline','waiting',1,'','','0','正在下载'), ('copy','waiting',1,'','','0','')`)
	checkOK(t, err)
	var calls atomic.Int32
	m.OnPause("offline", func(_ context.Context, id int64, cp string) (string, error) {
		if id != 1 || cp != "正在下载" {
			t.Fatal("排队中的检查点丢失")
		}
		calls.Add(1)
		return "暂停后继续", nil
	})
	if m.Pause(2) == nil || m.Resume(2) == nil {
		t.Fatal("普通任务不支持暂停、继续")
	}
	checkOK(t, m.Pause(1))
	checkOK(t, m.Pause(1))
	if calls.Load() != 1 {
		t.Fatal("重复暂停不应重复操作下载工具")
	}
	_, err = m.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<501)
		INSERT INTO tasks(kind,state,creator_id,title,params,created_at) SELECT 'offline','succeeded',1,'','',0 FROM n`)
	checkOK(t, err)
	m = New(m.ctx, m.db, slog.Default())
	for _, creator := range []int64{0, 1} {
		rows, err := m.List(creator)
		checkOK(t, err)
		if len(rows) != 500 || rows[0].ID != 2 || rows[1].State != Paused || rows[1].ID != 1 {
			t.Fatal("重启后长期暂停的任务没有保留在列表里")
		}
	}
	checkOK(t, m.Cancel(1))
	checkTask(t, m, 1, Canceled)
}

func TestWaitingPauseDoesNotBlockQueue(t *testing.T) {
	m := pauseQueue(t)
	_, err := m.db.Exec(`INSERT INTO tasks(kind,state,creator_id,title,params,created_at,checkpoint)
		VALUES ('offline','waiting',1,'','','0','正在下载'), ('offline','waiting',1,'','','0','')`)
	checkOK(t, err)
	// 手动调度一轮，模拟队首正在等外部下载器确认暂停时有空位。
	ended := make(chan int64, 1)
	m.OnDone = func(d Done) { ended <- d.ID }
	m.limit["offline"] = 1
	m.runners["offline"] = func(context.Context, *Handle) error { return nil }
	m.OnPause("offline", func(_ context.Context, _ int64, cp string) (string, error) {
		m.schedule("offline")
		return cp, nil
	})
	checkOK(t, m.Pause(1))
	checkTask(t, m, 1, Paused)
	second, err := m.Get(2)
	checkOK(t, err)
	if second.State == Waiting {
		t.Fatal("等待暂停确认时不能阻塞后面的下载")
	}
	select {
	case id := <-ended:
		if id != 2 {
			t.Fatalf("启动了正在暂停的任务 %d", id)
		}
	case <-m.ctx.Done():
		t.Fatal("第二个任务没有完成")
	}
}

// 下载器还没有回话时撤销暂停请求。晚到的执行器不能被一条过期的命令暂停。
func TestExpiredPauseCanBeRetried(t *testing.T) {
	m := pauseQueue(t)
	active := make(chan struct{})
	ready := make(chan struct{})
	m.Register("offline", 1, func(ctx context.Context, h *Handle) error {
		close(active)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ready:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case pending := <-h.PauseRequested():
			if pending.Err() != nil {
				return pending.Err()
			}
			return ErrPaused
		}
	})
	id, err := m.Submit("offline", 1, "下载", struct{}{})
	checkOK(t, err)
	select {
	case <-active:
	case <-m.ctx.Done():
		t.Fatal("任务没有启动")
	}
	result := make(chan error, 1)
	go func() { result <- m.Pause(id) }()
	for {
		m.mu.Lock()
		p := m.pausing[id]
		m.mu.Unlock()
		if p != nil {
			p.cancel()
			break
		}
		select {
		case <-m.ctx.Done():
			t.Fatal("未收到暂停请求")
		case <-time.After(time.Millisecond):
		}
	}
	if err := <-result; !errors.Is(err, errPauseTimeout) {
		t.Fatalf("没有报告暂停超时：%v", err)
	}
	if !checkTask(t, m, id, Running).CanPause {
		t.Fatal("超时后不能再次暂停")
	}
	close(ready)
	checkOK(t, m.Pause(id))
	checkTask(t, m, id, Paused)
}
