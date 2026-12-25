package app

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// 第一次取消时工具连不上。临时目录虽然已经删过，工具还可能重建它、写入残片。
func TestOfflineStrayRecreatedDirectory(t *testing.T) {
	for _, name := range []string{"运行时取消再重试", "排队取消再重试", "取消后换目录再删除", "提交未确认后删除"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			queued := name == "排队取消再重试"
			pending := name == "提交未确认后删除"
			tool := &keepTool{files: []string{"a.mkv"}, states: []offline.State{offline.Downloading}, stuck: errors.New("工具暂时不可达")}
			if queued {
				tool.fail = offline.ErrAuth
			}
			if pending {
				tool.refuse, tool.pending = io.ErrUnexpectedEOF, "tag:未确认"
			}
			tmp, tools := offlineDir(t, e, tool)
			busy := &keepTool{states: []offline.State{offline.Downloading}}
			const other = "https://example.com/wait"
			e.xfer.RegisterOffline(e.tasks, 1, func(slug string, src offline.Source) (offline.Tool, string, string, error) {
				if src.URL == other {
					return busy, tmp, "", nil
				}
				return tools(slug, src)
			})
			id := e.offline(transfer.OfflineParams{})
			dir := filepath.Join(tmp, "task-1")
			var blocker int64
			if queued || pending {
				if tk := e.wait(id); tk.State != task.Failed {
					t.Fatalf("应先失败：%s", tk.State)
				}
			}
			if queued {
				var err error
				blocker, err = e.tasks.Submit(transfer.KindOffline, e.admin.ID, "占位", transfer.OfflineParams{V: 1, URL: other, Dst: "/甲"})
				noErr(t, err)
				eventually(t, "占用工作线程", func() bool { _, _, asked := busy.counts(); return asked > 0 })
				noErr(t, e.tasks.Retry(id))
				var left *task.Leftover
				if err := e.tasks.Cancel(id); !errors.As(err, &left) {
					t.Fatalf("应提示需要补删：%v", err)
				}
			} else if !pending {
				eventually(t, "开始下载", func() bool { _, _, q := tool.counts(); return q > 0 })
				noErr(t, e.tasks.Cancel(id))
			}
			if !pending {
				if tk := e.wait(id); tk.State != task.Canceled || tk.Error == "" {
					t.Fatalf("取消时应提示删单失败：%s %q", tk.State, tk.Error)
				}
			}
			if !gone(dir) {
				t.Fatal("第一次应当已清理任务目录")
			}
			noErr(t, os.MkdirAll(dir, 0o755))
			late := filepath.Join(dir, "late.part")
			noErr(t, os.WriteFile(late, []byte("残片"), 0o600))
			tool.mu.Lock()
			tool.stuck = offline.ErrNotFound
			if queued {
				tool.stuck = nil
			}
			tool.mu.Unlock()
			if name == "取消后换目录再删除" || pending {
				otherRoot := t.TempDir()
				otherDir := filepath.Join(otherRoot, "task-1")
				noErr(t, os.Mkdir(otherDir, 0o755))
				sentinel := filepath.Join(otherDir, "不属于旧任务")
				noErr(t, os.WriteFile(sentinel, nil, 0o600))
				defer e.reboot(nil, func(string, offline.Source) (offline.Tool, string, string, error) { return tool, otherRoot, "", nil })()
				noErr(t, e.tasks.Delete(id))
				if !gone(dir) || gone(sentinel) {
					t.Fatal("删除任务只能清旧任务自己的目录")
				}
				return
			}
			noErr(t, e.tasks.Retry(id))
			if queued {
				noErr(t, e.tasks.Cancel(blocker))
			}
			eventually(t, "再次提交下载", func() bool { n, _, _ := tool.counts(); return n == 2 })
			if !gone(late) || gone(filepath.Join(dir, "a.mkv")) {
				t.Fatal("应在重试提交前清掉旧残片，保留重试产生的新文件")
			}
			noErr(t, e.tasks.Cancel(id))
			e.wait(id)
		})
	}
}
