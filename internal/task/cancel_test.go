package task

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/store"
)

// 有一项取消还在清理中。另一项排队时收到取消请求，轮到它清理前却已被调度。
func TestCancelDuringDispatch(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	m := New(ctx, db, slog.Default())
	cleaning, cleaned := make(chan struct{}), make(chan struct{})
	m.OnDrop("test", func(_ context.Context, d *Dropped) error {
		close(cleaning)
		select {
		case <-cleaned:
		case <-ctx.Done():
		}
		return nil
	})
	started, finished := make(chan int64, 2), make(chan int64, 2)
	m.OnDone = func(d Done) { finished <- d.ID }
	release := make(chan struct{})
	m.Register("test", 1, func(c context.Context, h *Handle) error {
		started <- h.ID
		if h.Checkpoint() == "第二个" {
			<-c.Done()
		} else {
			select {
			case <-release:
			case <-c.Done():
			}
		}
		return c.Err()
	})
	add := func() int64 {
		t.Helper()
		id, err := m.Submit("test", 0, "测试", struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	wait := func(ch <-chan int64, want int64) {
		t.Helper()
		select {
		case got := <-ch:
			if got != want {
				t.Fatalf("任务编号 %d，想要 %d", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("任务 %d 超时", want)
		}
	}
	first := add()
	wait(started, first)
	dropping, next := add(), add()
	if _, err := db.Exec(`UPDATE tasks SET checkpoint = CASE WHEN id = ? THEN '清理' ELSE '第二个' END WHERE id IN (?, ?)`, dropping, dropping, next); err != nil {
		t.Fatal(err)
	}
	one, two := make(chan error, 1), make(chan error, 1)
	go func() { one <- m.Cancel(dropping) }()
	select {
	case <-cleaning:
	case <-ctx.Done():
		t.Fatal("没有开始清理")
	}
	go func() { two <- m.Cancel(next) }()
	select {
	case err := <-two:
		t.Fatalf("前一项还在清理时就返回了：%v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	wait(started, next)
	wait(finished, first)
	close(cleaned)
	for _, result := range []<-chan error{one, two} {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("取消超时")
		}
	}
	wait(finished, next)
	for _, id := range []int64{dropping, next} {
		if tk, err := m.Get(id); err != nil || tk.State != Canceled {
			t.Fatalf("任务 %d 应该已取消：%+v，%v", id, tk, err)
		}
	}
}

// 让执行函数返回并卡住最后一次进度落库。此时再取消不能覆盖成功或原来的失败，
// 否则取消后的重试会拿到一份没有按取消清理过的计划。
func TestCancelDuringFinalFlush(t *testing.T) {
	for _, want := range []string{Succeeded, Failed} {
		t.Run(want, func(t *testing.T) {
			db, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			m := New(ctx, db, slog.Default())
			ready := make(chan *Handle, 1)
			done := make(chan Done, 1)
			m.OnDone = func(d Done) { done <- d }
			m.Register("test", 1, func(_ context.Context, h *Handle) error {
				if err := h.SaveLayout("原计划", "检查点"); err != nil {
					return err
				}
				h.mu.Lock()
				ready <- h // 由测试在取消返回后解锁，确保最后一次 flush 不能提前结束。
				if want == Failed {
					return errors.New("原错误")
				}
				return nil
			})
			id, err := m.Submit("test", 0, "收尾", struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			var h *Handle
			select {
			case h = <-ready:
			case <-ctx.Done():
				t.Fatal("任务没有开始")
			}
			for {
				m.mu.Lock()
				r := m.running[id]
				finishing := r != nil && r.finishing
				m.mu.Unlock()
				if finishing {
					break
				}
				select {
				case <-ctx.Done():
					h.mu.Unlock()
					t.Fatal("任务没有进入收尾")
				case <-time.After(time.Millisecond):
				}
			}
			canceled := make(chan error, 1)
			go func() { canceled <- m.Cancel(id) }()
			select {
			case err = <-canceled:
				h.mu.Unlock()
				if err == nil {
					t.Error("任务已经在收尾，却仍然接受了取消")
				}
			case <-ctx.Done():
				h.mu.Unlock()
				t.Fatal("取消被落库阻塞")
			}
			select {
			case d := <-done:
				if d.State != want || (want == Failed && d.Error != "原错误") {
					t.Fatalf("任务结果被取消覆盖：%+v", d)
				}
			case <-ctx.Done():
				t.Fatal("任务未结束")
			}
			var layout string
			if err := db.QueryRow("SELECT layout FROM tasks WHERE id = ?", id).Scan(&layout); err != nil {
				t.Fatal(err)
			}
			if (want == Succeeded && layout != "") || (want == Failed && layout != "原计划") {
				t.Fatalf("收尾后放置计划不符：%q", layout)
			}
		})
	}
}
