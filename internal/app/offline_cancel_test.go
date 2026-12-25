package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// 第二个文件等到用户点取消，保证第一个已经存入、第三个还没开始。
type holdSecondPut struct {
	*local.Local
	calls atomic.Int32
}

type secondPutKey struct{}

func init() {
	driver.Register(driver.Info{
		Slug: "test-cancel-upload", Name: "测试中途取消", Category: driver.CategoryLocal, Config: local.Config{}, NoCache: true,
		New: func() driver.Driver { return &holdSecondPut{Local: &local.Local{}} },
	})
}

func (d *holdSecondPut) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if d.calls.Add(1) == 2 {
		close(ctx.Value(secondPutKey{}).(chan struct{}))
		<-ctx.Done()
		return driver.Entry{}, ctx.Err()
	}
	return d.Local.Put(ctx, dir, up)
}

func TestOfflineCancelWhileUploading(t *testing.T) {
	for _, c := range []string{"保留", "已删除", "同大小替换", "第一次就重名", "核对时缺临时文件"} {
		t.Run(c, func(t *testing.T) {
			e := newEnv(t)
			secondOfflinePut := make(chan struct{})
			e.ctx = context.WithValue(e.ctx, secondPutKey{}, secondOfflinePut)
			root := filepath.Join(e.dir, "probe")
			noErr(t, os.Mkdir(root, 0o755))
			e.storage("/测试盘", "test-cancel-upload", map[string]any{"root": root})
			original := filepath.Join(root, "a.mkv")
			replacement := bytes.Repeat([]byte("x"), len([]byte("内容：a.mkv")))
			if c == "第一次就重名" {
				noErr(t, os.WriteFile(original, replacement, 0o644))
			}
			tool := &keepTool{files: []string{"a.mkv", "b.mkv", "c.mkv"}, states: []offline.State{offline.Done}}
			tmp, tools := offlineDir(t, e, tool)
			quit := e.reboot(nil, tools)
			defer quit()
			id := e.offline(transfer.OfflineParams{Dst: "/测试盘"})
			select {
			case <-secondOfflinePut:
			case <-time.After(8 * time.Second):
				t.Fatal("第二个文件没有开始上传")
			}
			noErr(t, e.tasks.Cancel(id))
			tk := e.wait(id)
			if tk.State != task.Canceled || tk.DoneItems != 1 || !gone(filepath.Join(tmp, "task-1")) {
				t.Fatalf("应删除临时文件并保留第一个文件的进度：%s %q %d", tk.State, tk.Error, tk.DoneItems)
			}
			switch c {
			case "已删除":
				noErr(t, os.Remove(original))
			case "同大小替换":
				noErr(t, os.WriteFile(original, replacement, 0o644))
			}
			defer e.reboot(quit, tools)()
			wantAdds := 2
			if c == "核对时缺临时文件" {
				tool.mu.Lock()
				tool.miss = "a.mkv"
				tool.mu.Unlock()
				noErr(t, e.tasks.Retry(id))
				tk = e.wait(id)
				if tk.State != task.Failed || !strings.Contains(tk.Error, "找不到下载好的文件") || !gone(filepath.Join(tmp, "task-1")) || e.read("/测试盘/a.mkv") != "内容：a.mkv" {
					t.Fatalf("应保留目标文件，清理缺损的临时目录：%s %q", tk.State, tk.Error)
				}
				tool.mu.Lock()
				tool.miss = ""
				tool.mu.Unlock()
				wantAdds++
			}
			noErr(t, e.tasks.Retry(id))
			tk = e.wait(id)
			added, _, _ := tool.counts()
			if tk.State != task.Succeeded || tk.DoneItems != 3 || tk.TotalItems != 3 || added != wantAdds || e.layout(id) != "" {
				t.Fatalf("重新下载后应存齐三个文件：%s %q %d/%d，添加 %d 次，计划 %q", tk.State, tk.Error, tk.DoneItems, tk.TotalItems, added, e.layout(id))
			}
			names := []string{"a.mkv", "b.mkv", "c.mkv"}
			count := 3
			if c == "同大小替换" || c == "第一次就重名" {
				if got := e.read("/测试盘/a.mkv"); got != string(replacement) {
					t.Fatalf("覆盖了别人的文件：%q", got)
				}
				names[0] = "a (1).mkv"
				count++
			}
			for i, name := range names {
				if got := e.read("/测试盘/" + name); got != "内容："+tool.files[i] {
					t.Fatalf("%s 的内容不对：%q", name, got)
				}
			}
			entries, err := os.ReadDir(root)
			noErr(t, err)
			if len(entries) != count {
				t.Fatalf("重试后留下了多余的副本：%v", entries)
			}
		})
	}
}

type slowFinalRemoval struct {
	*keepTool
	entered, release chan struct{}
	fail             bool
	attempts         atomic.Int32
}

func (k *slowFinalRemoval) Remove(ctx context.Context, h string, files bool) error {
	if k.attempts.Add(1) == 1 {
		close(k.entered)
		select {
		case <-k.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if k.fail {
			return errors.New("工具暂时不可用")
		}
	}
	return k.keepTool.Remove(ctx, h, files)
}

// 已经存好最后一个文件，等待移除外部任务时才点取消。点重试仍要先补删、再核对已经存入的文件。
func TestOfflineCancelDuringFinalRemoval(t *testing.T) {
	for _, name := range []string{"清理成功", "清理失败"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			tool := &slowFinalRemoval{
				keepTool: &keepTool{files: []string{"a.mkv"}, states: []offline.State{offline.Done}},
				entered:  make(chan struct{}), release: make(chan struct{}), fail: name == "清理失败",
			}
			_, tools := offlineDir(t, e, tool)
			defer e.reboot(nil, tools)()
			id := e.offline(transfer.OfflineParams{})
			select {
			case <-tool.entered:
			case <-time.After(8 * time.Second):
				t.Fatal("没有开始移除外部任务")
			}
			err := e.tasks.Cancel(id)
			close(tool.release)
			noErr(t, err)
			tk := e.wait(id)
			if tk.State != task.Canceled || (tk.Error != "") != tool.fail || tk.DoneItems != 1 || e.read("/甲/a.mkv") != "内容：a.mkv" {
				t.Fatalf("应保留进度，只在清理失败时提醒：%s %q %d", tk.State, tk.Error, tk.DoneItems)
			}
			noErr(t, os.Remove(filepath.Join(e.dir, "a", "a.mkv")), e.tasks.Retry(id))
			tk = e.wait(id)
			added, removed, _ := tool.counts()
			if tk.State != task.Succeeded || tk.DoneItems != 1 || added != 2 || removed != 2 || e.read("/甲/a.mkv") != "内容：a.mkv" {
				t.Fatalf("应补删旧任务并重建目标：%s %q，添加 %d 次，移除成功 %d 次", tk.State, tk.Error, added, removed)
			}
		})
	}
}
