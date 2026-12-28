package transfer

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	_ "github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/store"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

func pauseCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func pauseService(t *testing.T) (*Service, *sql.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "pause.db"))
	pauseCheck(t, err)
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`INSERT INTO users(id,name,pwd_hash,role,created_at,updated_at) VALUES (1,'owner','','admin',0,0)`)
	pauseCheck(t, err)
	a, err := access.New(db)
	pauseCheck(t, err)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	pauseCheck(t, err)
	sec, err := secrets.New(db, key, "", false)
	pauseCheck(t, err)
	fs := vfs.New(db, sec, slog.Default())
	t.Cleanup(fs.Close)
	dir := t.TempDir()
	view, err := fs.CreateStorage(t.Context(), vfs.StorageInput{MountPath: "/盘", Driver: "local", Config: map[string]any{"root": dir}})
	pauseCheck(t, err)
	if view.Status != vfs.StatusOK {
		t.Fatal(view.Error)
	}
	return &Service{FS: fs, Access: a, Users: auth.New(db)}, db, dir
}

func waitDownload(t *testing.T, m *task.Manager, id int64, state string) *task.Task {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for {
		got, err := m.Get(id)
		pauseCheck(t, err)
		if got.State == state {
			return got
		}
		if got.State == task.Failed || time.Now().After(deadline) {
			t.Fatalf("等待 %s，得到 %+v", state, got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 按应用的实际调用方式，每次取工具都返回一个新客户端；续传必须靠磁盘和数据库，不能依赖内存。
func TestPauseHTTPAcrossRestart(t *testing.T) {
	for _, action := range []string{"继续", "取消", "停用用户"} {
		t.Run(action, func(t *testing.T) {
			s, db, dst := pauseService(t)
			tmp := t.TempDir()
			tools := func(string, offline.Source) (offline.Tool, string, string, error) {
				return offline.NewHTTP(offline.HTTPConfig{AllowPrivate: true}), tmp, "", nil
			}
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"first"`)
				if calls.Add(1) == 1 {
					w.Header().Set("Content-Length", "10")
					_, _ = io.WriteString(w, "01234")
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-time.After(10 * time.Second):
					}
					return
				}
				if r.Header.Get("Range") != "bytes=5-" || r.Header.Get("If-Range") != `"first"` {
					t.Error("没有从第 6 个字节续传或未核对资源版本")
				}
				w.Header().Set("Content-Range", "bytes 5-9/10")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, "56789")
			}))
			defer srv.Close()
			ctx, quit := context.WithCancel(t.Context())
			defer quit()
			m := task.New(ctx, db, slog.Default())
			s.RegisterOffline(m, 1, tools)
			id, err := m.Submit(KindOffline, 1, "下载", OfflineParams{V: 1, URL: srv.URL + "/a.txt", Dst: "/盘"})
			pauseCheck(t, err)
			dir := filepath.Join(tmp, taskDir(id))
			deadline := time.Now().Add(7 * time.Second)
			for {
				if fi, err := os.Stat(filepath.Join(dir, "a.txt")); err == nil && fi.Size() == 5 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("没有下载前五个字节")
				}
				time.Sleep(10 * time.Millisecond)
			}
			pauseCheck(t, m.Pause(id))
			got := waitDownload(t, m, id, task.Paused)
			if got.DoneBytes != 5 || got.TotalBytes != 10 || got.Kept != 5 || got.CanPause {
				t.Fatalf("暂停后的进度错误：%+v", got)
			}
			quit()
			next, stop := context.WithCancel(t.Context())
			defer stop()
			m = task.New(next, db, slog.Default())
			s.RegisterOffline(m, 1, tools)
			waitDownload(t, m, id, task.Paused)
			switch action {
			case "继续":
				pauseCheck(t, m.Resume(id))
				got = waitDownload(t, m, id, task.Succeeded)
				if got.DoneBytes != 10 || got.TotalBytes != 10 || got.DoneItems != 1 || calls.Load() != 2 {
					t.Fatalf("保存后的进度不对：%+v，下载 %d 次", got, calls.Load())
				}
				pauseCheck(t, m.Delete(id))
				data, err := os.ReadFile(filepath.Join(dst, "a.txt"))
				pauseCheck(t, err)
				if string(data) != "0123456789" {
					t.Fatalf("文件内容不完整：%q", data)
				}
			case "取消":
				pauseCheck(t, m.Cancel(id))
				waitDownload(t, m, id, task.Canceled)
				pauseCheck(t, m.Delete(id))
			case "停用用户":
				_, err := db.Exec("UPDATE users SET disabled=1 WHERE id=1")
				pauseCheck(t, err)
				pauseCheck(t, m.Resume(id))
				waitDownload(t, m, id, task.Failed)
				pauseCheck(t, m.Delete(id))
			}
			if action != "继续" && calls.Load() != 1 {
				t.Fatal("取消或停用后仍然继续了下载")
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("残留临时目录：%v", err)
			}
		})
	}
}

type pauseRemote struct {
	endpoint                            string
	status                              offline.Status
	pauses, resumes, submitted, removed int
}

func (*pauseRemote) Slug() string                { return "remote" }
func (d *pauseRemote) EndpointID() string        { return d.endpoint }
func (*pauseRemote) Ready(context.Context) error { return nil }
func (d *pauseRemote) Add(_ context.Context, _ offline.Source, dir string) (string, error) {
	d.submitted++
	d.status.Dir = dir
	return "原任务", nil
}
func (d *pauseRemote) Status(_ context.Context, handle string) (offline.Status, error) {
	if handle != "原任务" {
		return offline.Status{}, offline.ErrNotFound
	}
	return d.status, nil
}
func (d *pauseRemote) Remove(context.Context, string, bool) error {
	d.removed++
	return nil
}
func (d *pauseRemote) Pause(context.Context, string) error {
	d.pauses++
	d.status.State = offline.Paused
	return nil
}
func (d *pauseRemote) Resume(context.Context, string) error {
	d.resumes++
	if d.resumes == 1 {
		return offline.ErrNotFound
	}
	d.status.State = offline.Done
	d.status.Done = 10
	d.status.Files = []offline.File{{Path: "a.txt", Size: 10}}
	return nil
}

func TestPauseExternalInstanceAndRecovery(t *testing.T) {
	s, db, dst := pauseService(t)
	tmp := t.TempDir()
	remote := &pauseRemote{endpoint: "原实例", status: offline.Status{State: offline.Downloading, Total: 10, Done: 5}}
	tools := func(string, offline.Source) (offline.Tool, string, string, error) { return remote, tmp, "/shared", nil }
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	m := task.New(ctx, db, slog.Default())
	s.RegisterOffline(m, 1, tools)
	id, err := m.Submit(KindOffline, 1, "下载", OfflineParams{V: 1, URL: "https://example.com/a.txt", Dst: "/盘"})
	pauseCheck(t, err)
	waitDownload(t, m, id, task.Running)
	pauseCheck(t, m.Pause(id))
	waitDownload(t, m, id, task.Paused)
	dir := filepath.Join(tmp, taskDir(id))
	pauseCheck(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("0123456789"), 0600))

	remote.endpoint = "另一实例"
	pauseCheck(t, m.Resume(id))
	if tk := waitDownload(t, m, id, task.Failed); tk.Error != offline.ErrTaskMismatch.Error() {
		t.Fatalf("换实例未阻止操作：%+v", tk)
	}
	remote.endpoint = "原实例"
	remote.status.Dir = "/other/" + taskDir(id)
	pauseCheck(t, m.Retry(id))
	if tk := waitDownload(t, m, id, task.Failed); tk.Error != errToolTask.Error() {
		t.Fatalf("换目录未阻止操作：%+v", tk)
	}

	remote.status.Dir = "/shared/" + taskDir(id) + "/"
	pauseCheck(t, m.Retry(id))
	if tk := waitDownload(t, m, id, task.Failed); tk.Error != errToolResume.Error() {
		t.Fatalf("继续时一次找不到任务应保留断点：%+v", tk)
	}
	if remote.removed != 0 || remote.submitted != 1 || remote.resumes != 1 || remote.pauses != 1 {
		t.Fatalf("错误地操作了下载器：%+v", remote)
	}
	pauseCheck(t, m.Retry(id))
	waitDownload(t, m, id, task.Succeeded)
	data, err := os.ReadFile(filepath.Join(dst, "a.txt"))
	pauseCheck(t, err)
	if string(data) != "0123456789" || remote.submitted != 1 || remote.resumes != 2 || remote.removed != 1 {
		t.Fatalf("恢复未采用原任务：%+v", remote)
	}
}
