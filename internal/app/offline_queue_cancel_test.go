package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// 上一次下载留下了句柄。重试排队时取消，再次重试不能查询已经删除的任务，也不能重存前一次成功的文件。
func TestOfflineQueuedCancelRetry(t *testing.T) {
	for _, tc := range []struct {
		name          string
		partial, down bool
	}{
		{"下载途中失败", false, false},
		{"已存了一部分", true, false},
		{"已存了一部分且需要补删", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			tool := &keepTool{files: []string{"一.txt", "集/二.txt"}, states: []offline.State{offline.Done}}
			block := filepath.Join(e.dir, "a", "集")
			down := errors.New("下载工具的内部错误")
			if tc.partial {
				noErr(t, os.WriteFile(block, nil, 0o600))
				tool.stuck = down // 存入失败时下载工具也没能删除旧任务
			} else {
				tool.fail = offline.ErrAuth
			}
			tmp, tools := offlineDir(t, e, tool)
			busy := &keepTool{states: []offline.State{offline.Downloading}}
			const url = "https://example.com/busy"
			e.xfer.RegisterOffline(e.tasks, 1, func(slug string, src offline.Source) (offline.Tool, string, string, error) {
				if src.URL == url {
					return busy, tmp, "", nil
				}
				return tools(slug, src)
			})
			id := e.offline(transfer.OfflineParams{})
			if tk := e.wait(id); tk.State != task.Failed {
				t.Fatalf("应先失败：%+v", tk)
			}
			// 用另一项下载占满并发名额，确保重试时任务停在队列里。
			other, err := e.tasks.Submit(transfer.KindOffline, e.admin.ID, "占位", transfer.OfflineParams{V: 1, URL: url, Dst: "/甲"})
			noErr(t, err)
			eventually(t, "开始占位", func() bool { _, _, asked := busy.counts(); return asked > 0 })
			if !tc.down {
				tool.mu.Lock()
				tool.stuck = nil
				tool.mu.Unlock()
			}
			noErr(t, e.tasks.Retry(id))
			err = e.tasks.Cancel(id)
			var left *task.Leftover
			if tc.down && !errors.As(err, &left) || !tc.down && err != nil {
				t.Fatalf("排队取消结果不符：%v", err)
			}
			tk := e.wait(id)
			if tk.State != task.Canceled || (tk.Error != "") != tc.down || strings.Contains(tk.Error, down.Error()) {
				t.Fatalf("应只在未清理完成时提示，不回显外部错误：%+v", tk)
			}
			var handle, dir, stray, layoutDir string
			var sent int
			noErr(t, e.db.QueryRow(`SELECT COALESCE(json_extract(checkpoint,'$.handle'),''),
				COALESCE(json_extract(checkpoint,'$.dir'),''), COALESCE(json_extract(checkpoint,'$.stray[0].handle'),''),
				COALESCE(json_extract(NULLIF(layout,''),'$.dir'),''), COALESCE(json_extract(checkpoint,'$.sent'),0)
				FROM tasks WHERE id = ?`, id).Scan(&handle, &dir, &stray, &layoutDir, &sent))
			if handle != "" || dir != "" || layoutDir != "" || !gone(filepath.Join(tmp, "task-"+strconv.FormatInt(id, 10))) {
				t.Fatalf("取消后旧句柄和临时目录应清掉：%q %q %q", handle, dir, layoutDir)
			}
			if tc.down && stray != "1" || !tc.down && stray != "" || (sent > 0) != tc.partial {
				t.Fatalf("取消后待补删的句柄或已存进度不符：%q，%d", stray, sent)
			}
			if tc.partial {
				noErr(t, os.Remove(block))
			}
			tool.mu.Lock()
			tool.stuck = nil
			tool.mu.Unlock()
			noErr(t, e.tasks.Retry(id), e.tasks.Cancel(other))
			tk = e.wait(id)
			added, removed, asked := tool.counts()
			if tk.State != task.Succeeded || added != 2 || removed != 2 || asked != 2 || !slices.Equal(tree(t, e), tool.files) {
				t.Fatalf("应补删后重新下载，只补未存的文件：%+v，添加 %d 删除 %d 查询 %d，文件 %v", tk, added, removed, asked, tree(t, e))
			}
		})
	}
}
