package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/task"
)

// 模拟下载源先给一半，等暂停后再响应 Range。确认接口、队列、临时文件和最终入库都操作原任务。
func TestDownloadControls(t *testing.T) {
	g := newGW(t)
	g.xfer.RegisterOffline(g.tasks, 1, g.srv.OfflineTool)
	var hits atomic.Int32
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"release-1"`)
		switch hits.Add(1) {
		case 1:
			w.Header().Set("Content-Length", "6")
			io.WriteString(w, "abc")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
				t.Error("暂停没有中断请求")
			}
		case 2:
			if r.Header.Get("Range") != "bytes=3-" || r.Header.Get("If-Range") != `"release-1"` {
				t.Error("没有从原文件断点继续")
			}
			w.Header().Set("Content-Range", "bytes 3-5/6")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "def")
		default:
			http.Error(w, "重复请求", 400)
		}
	}))
	defer web.Close()
	defer web.CloseClientConnections()
	admin := g.login("admin")
	if code, out := admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": "http",
		"tools": []map[string]any{{"slug": "http", "enabled": true, "config": map[string]any{"allow_private": true}}}}); code != 200 {
		t.Fatalf("配置下载工具：%d %v", code, out)
	}
	code, out := admin.do("POST", "/api/v1/fs/offline", map[string]any{"urls": []string{web.URL + "/test.bin"}, "dst": "/甲"})
	if code != 200 {
		t.Fatal(out)
	}
	id := int64(out["tasks"].([]any)[0].(float64))
	path := "/tasks/" + strconv.FormatInt(id, 10)
	api, _ := g.token(g.admin, false, "/甲")
	other, _ := g.token(g.admin, false, "/乙")
	reader, _ := g.token(g.admin, true, "/甲")
	deadline := time.Now().Add(10 * time.Second)
	for {
		tk, err := g.tasks.Get(id)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("未看到可暂停的下载进度：%v %+v", err, tk)
		}
		if tk.CanPause && tk.DoneBytes == 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if code, s := api("GET", path); code != 200 || !strings.Contains(s, `"can_pause":true`) || strings.Contains(s, `"params":{`) {
		t.Fatalf("任务状态：%d %s", code, s)
	}
	for _, op := range []string{"/pause", "/resume"} {
		if code, _ := other("POST", path+op); code != 404 {
			t.Fatalf("超出目录范围：%d", code)
		}
		if code, _ := reader("POST", path+op); code != 403 {
			t.Fatalf("只读令牌：%d", code)
		}
		if code, s := api("POST", path+op); code != 200 {
			t.Fatalf("%s：%d %s", op, code, s)
		}
		if op == "/pause" {
			if code, _ := api("DELETE", path); code == 200 {
				t.Fatal("删除了暂停中的任务")
			}
			if code, _ := api("POST", "/tasks/clear"); code != 200 {
				t.Fatal(code)
			}
			if tk, err := g.tasks.Get(id); err != nil || tk.State != task.Paused || tk.DoneBytes != 3 || tk.Speed != 0 {
				t.Fatalf("清空记录后进度丢失：%v %+v", err, tk)
			}
		}
	}
	if tk := g.wait(id); tk.State != task.Succeeded || hits.Load() != 2 {
		t.Fatalf("未能续传：%+v 请求次数 %d", tk, hits.Load())
	}
	if code, s := api("DELETE", path); code != 200 || g.read("/甲/test.bin") != "abcdef" {
		t.Fatalf("删除记录不应影响已经保存的文件：%d %s", code, s)
	}
	if code, _ := api("GET", path); code != 404 {
		t.Fatalf("已删除记录仍可见：%d", code)
	}
}
