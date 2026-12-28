package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// 用持久化的标签恢复。连续三次找不到旧任务才能清掉本机残片、提交新任务。
func TestOfflineRestoreLostQbitTag(t *testing.T) {
	for _, name := range []string{"重启后任务不在", "第一次查询失败", "找回后手动删除"} {
		t.Run(name, func(t *testing.T) { restoreQbitTag(t, name) })
	}
}

func restoreQbitTag(t *testing.T, scenario string) {
	e := newEnv(t)
	dir := filepath.Join(offline.DefaultDir(filepath.Join(e.dir, "data")), "task-1")
	part := filepath.Join(dir, "旧的残片")
	noErr(t, os.MkdirAll(dir, 0o755), os.WriteFile(part, nil, 0o644))
	old := "lumibox-old-" + strconv.FormatInt(time.Now().Add(-3*time.Minute).UnixMilli(), 10)
	var queried, added, absent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.WriteHeader(http.StatusNoContent)
		case "/api/v2/torrents/info":
			if r.URL.Query().Get("tag") == old {
				if queried.Add(1) == 1 {
					switch scenario {
					case "第一次查询失败":
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					case "找回后手动删除":
						_ = json.NewEncoder(w).Encode([]map[string]any{{"hash": "old", "tags": old, "state": "downloading"}})
						return
					}
				}
				if absent.Add(1) <= 3 && gone(part) {
					t.Error("查满三次之前就清掉了临时文件")
				}
				_, _ = io.WriteString(w, "[]")
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"hash": "new", "tags": r.URL.Query().Get("tag"), "state": "uploading", "save_path": dir, "size": 1, "completed": 1}})
		case "/api/v2/torrents/add":
			if added.Add(1) != 1 || absent.Load() < 3 || !gone(part) || r.FormValue("savepath") != dir {
				t.Errorf("旧任务核对或目录清理不对：查询 %d 次，提交 %d 次", queried.Load(), added.Load())
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := os.WriteFile(filepath.Join(dir, "a.mkv"), []byte("a"), 0o644); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusAccepted)
		case "/api/v2/torrents/files":
			_, _ = io.WriteString(w, `[{"name":"a.mkv","size":1,"priority":1}]`)
		case "/api/v2/torrents/delete", "/api/v2/torrents/deleteTags":
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("意外请求：%s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	q, err := offline.NewQbit(offline.QbitConfig{URL: srv.URL}, srv.Client())
	noErr(t, err)
	_, tools := offlineDir(t, e, q)
	res, err := e.db.Exec(`INSERT INTO tasks(kind,state,creator_id,title,params,checkpoint,created_at)
 VALUES (?,?,?,'','{"v":1,"url":"magnet:?xt=urn:btih:x","dst":"/甲"}',json_object('tool','qbittorrent','handle',?,'dir',?),1)`,
		transfer.KindOffline, task.Waiting, e.admin.ID, "tag:"+old, dir)
	noErr(t, err)
	id, _ := res.LastInsertId()
	e.xfer.RegisterOffline(e.tasks, 1, tools)
	tk := e.wait(id)
	if scenario == "找回后手动删除" {
		if tk.State != task.Failed || absent.Load() < 3 || added.Load() != 0 || !gone(dir) {
			t.Fatalf("手动删除后不能重新提交：%s %q，提交 %d 次", tk.State, tk.Error, added.Load())
		}
		return
	}
	if tk.State != task.Succeeded || tk.DoneItems != 1 || added.Load() != 1 || !gone(dir) || e.read("/甲/a.mkv") != "a" {
		t.Fatalf("旧标签失效应自动重新下载：%s %q，查询 %d 次，提交 %d 次", tk.State, tk.Error, queried.Load(), added.Load())
	}
}
