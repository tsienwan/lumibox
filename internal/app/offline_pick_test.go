package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
)

// qbitStub 是一个假的 qBittorrent：收到什么都马上“下载好”一个叫 影片.mkv 的文件，并记下收到的来源。
type qbitStub struct {
	mu   sync.Mutex
	got  []string // 网址、磁力链，或者“种子文件”
	last string   // 最近一个任务的标识
	dir  string
}

func (q *qbitStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch r.URL.Path {
	case "/api/v2/auth/login":
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "x", Path: "/"})
		io.WriteString(w, "Ok.")
	case "/api/v2/torrents/add":
		r.ParseMultipartForm(1 << 20)
		src := r.FormValue("urls")
		if src == "" {
			src = "种子文件"
		}
		q.got = append(q.got, src)
		q.dir = r.FormValue("savepath")
		os.WriteFile(filepath.Join(q.dir, "影片.mkv"), []byte("BT:"+src), 0o644)
	case "/api/v2/torrents/info":
		json.NewEncoder(w).Encode([]map[string]any{{"hash": "h", "tags": r.URL.Query().Get("tag"), "name": "影片", "state": "stalledUP", "size": 1, "completed": 1, "save_path": q.dir}})
	case "/api/v2/torrents/files":
		json.NewEncoder(w).Encode([]map[string]any{{"name": "影片.mkv", "size": 1, "priority": 1}})
	}
}

func (q *qbitStub) take() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.got
	q.got = nil
	return out
}

// 没指明工具时按来源选：默认的下得了就用默认的，下不了就换成启用了又下得了的，都没有才拒绝并说清要启用什么。
// HTTP 接口和 MCP 工具一样；指明了工具的照指明的来。
func TestOfflinePicksTool(t *testing.T) {
	const magnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	g := newGW(t)
	g.xfer.RegisterOffline(g.tasks, 1, g.srv.OfflineTool)
	qb := &qbitStub{}
	qs := httptest.NewServer(qb)
	defer qs.Close()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "WEB:"+r.URL.Path) }))
	defer web.Close()
	admin := g.login("admin")
	_, tool := g.token(g.admin, false, "/")

	set := func(def string, on ...string) {
		t.Helper()
		code, out := admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": def, "tools": []map[string]any{
			{"slug": "http", "enabled": slices.Contains(on, "http"), "config": map[string]any{"allow_private": true}},
			{"slug": "qbittorrent", "enabled": slices.Contains(on, "qbittorrent"), "config": map[string]any{"url": qs.URL}},
		}})
		if code != 200 {
			t.Fatalf("保存设置失败：%v", out)
		}
	}
	count := func() (n int) {
		g.db.QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n)
		return
	}
	// 两条路各发一遍，返回任务编号；被拒绝时返回错误信息。
	ways := map[string]func(slug string, urls ...string) ([]int64, string){
		"HTTP": func(slug string, urls ...string) ([]int64, string) {
			code, out := admin.do("POST", "/api/v1/fs/offline", map[string]any{"urls": urls, "dst": "/甲", "tool": slug})
			if code != 200 {
				return nil, out["error"].(map[string]any)["message"].(string)
			}
			var ids []int64
			for _, id := range out["tasks"].([]any) {
				ids = append(ids, int64(id.(float64)))
			}
			return ids, ""
		},
		"MCP": func(slug string, urls ...string) ([]int64, string) {
			isErr, text := tool("offline_download", map[string]any{"urls": urls, "destination": "/甲", "tool": slug})
			if isErr {
				return nil, text
			}
			var out struct{ Tasks []int64 }
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatalf("%v：%s", err, text)
			}
			return out.Tasks, ""
		},
	}
	for way, send := range ways {
		// done 提交并等全部做完，然后核对交给 qBittorrent 的、存下来的内容各是什么，再清空目录。
		done := func(what string, bt []string, files []string, slug string, urls ...string) {
			t.Helper()
			ids, msg := send(slug, urls...)
			if msg != "" {
				t.Fatalf("%s，%s：%s", way, what, msg)
			}
			for _, id := range ids {
				if tk := g.wait(id); tk.State != task.Succeeded {
					t.Fatalf("%s，%s：没做成：%s %v", way, what, tk.Error, tk.Failures)
				}
			}
			if got := qb.take(); !slices.Equal(got, bt) {
				t.Fatalf("%s，%s：交给 qBittorrent 的是 %v，应该是 %v", way, what, got, bt)
			}
			var saved []string
			ents, _ := os.ReadDir(filepath.Join(g.dir, "a"))
			for _, e := range ents {
				b, _ := os.ReadFile(filepath.Join(g.dir, "a", e.Name()))
				saved = append(saved, e.Name()+"="+string(b))
				os.Remove(filepath.Join(g.dir, "a", e.Name()))
			}
			slices.Sort(saved)
			if !slices.Equal(saved, files) {
				t.Fatalf("%s，%s：存下来的是 %v，应该是 %v", way, what, saved, files)
			}
		}
		refused := func(what, want string, slug string, urls ...string) {
			t.Helper()
			before := count()
			if _, msg := send(slug, urls...); !strings.Contains(msg, want) {
				t.Fatalf("%s，%s：应该提示“%s”：%q", way, what, want, msg)
			}
			if n := count(); n != before {
				t.Fatalf("%s，%s：被拒绝时不能提交一部分（多了 %d 个任务）", way, what, n-before)
			}
		}
		page, seed := web.URL+"/a.bin", web.URL+"/x.torrent"

		set("http", "http", "qbittorrent")
		done("默认内置下载，来磁力链", []string{magnet}, []string{"影片.mkv=BT:" + magnet}, "", magnet)
		done("一次两种都有", []string{magnet}, []string{"a.bin=WEB:/a.bin", "影片.mkv=BT:" + magnet}, "", page, magnet)
		done("指明了 qBittorrent，来不以 .torrent 结尾的种子地址", []string{page}, []string{"影片.mkv=BT:" + page}, "qbittorrent", page)

		set("qbittorrent", "http", "qbittorrent")
		done("默认 qBittorrent，来普通网址", nil, []string{"a.bin=WEB:/a.bin"}, "", page)
		done("默认 qBittorrent，来种子的地址", []string{seed}, []string{"影片.mkv=BT:" + seed}, "", seed)

		set("http", "http")
		refused("只有内置下载，来磁力链", "启用 qBittorrent、aria2 或 Transmission", "", magnet)
		refused("只有内置下载，两种都有", "启用 qBittorrent、aria2 或 Transmission", "", page, magnet)
		refused("指明了没启用的", "这个下载工具没有启用", "qbittorrent", magnet)

		set("qbittorrent", "qbittorrent")
		refused("只有 qBittorrent，来普通网址", "启用内置下载或 aria2", "", page)
	}

	// 种子文件只有 HTTP 接口能传。
	put := func() (int, string) {
		code, out := admin.do("PUT", "/api/v1/fs/offline/torrent?dst=/甲&name=x.torrent", "d4:infod4:name1:xee")
		if code != 200 {
			return code, out["error"].(map[string]any)["message"].(string)
		}
		tk := g.wait(int64(out["task"].(float64)))
		return code, tk.State
	}
	set("http", "http", "qbittorrent")
	if code, s := put(); code != 200 || s != task.Succeeded || !slices.Equal(qb.take(), []string{"种子文件"}) {
		t.Fatalf("种子文件应该交给 qBittorrent：%d %s", code, s)
	}
	set("http", "http")
	if code, s := put(); code != 400 || !strings.Contains(s, "启用 qBittorrent、aria2 或 Transmission") {
		t.Fatalf("没有能下载种子的工具时应该说清要启用什么：%d %s", code, s)
	}
}

// “工具看到的目录”是给外部工具用的：内置下载就在 Lumibox 里，照这个路径去写，存进网盘时就找不到文件。
func TestOfflineToolTempDirNotForBuiltin(t *testing.T) {
	g := newGW(t)
	g.xfer.RegisterOffline(g.tasks, 1, g.srv.OfflineTool)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "网页") }))
	defer web.Close()
	admin := g.login("admin")
	code, out := admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": "http", "tool_temp_dir": filepath.ToSlash(filepath.Join(g.dir, "容器里的路径")),
		"tools": []map[string]any{{"slug": "http", "enabled": true, "config": map[string]any{"allow_private": true}}}})
	if code != 200 {
		t.Fatalf("保存设置失败：%v", out)
	}
	code, out = admin.do("POST", "/api/v1/fs/offline", map[string]any{"urls": []string{web.URL + "/a.bin"}, "dst": "/甲"})
	if code != 200 {
		t.Fatalf("提交失败：%v", out)
	}
	if tk := g.wait(int64(out["tasks"].([]any)[0].(float64))); tk.State != task.Succeeded || g.read("/甲/a.bin") != "网页" {
		t.Fatalf("内置下载应该照常：%s %v", tk.Error, tk.Failures)
	}
}

// 交给某个工具以后，程序重启、设置改过，也要回到那个工具里去找，不能重新选一个。
func TestOfflineResumesSameTool(t *testing.T) {
	e := newEnv(t)
	tmp := offline.DefaultDir(filepath.Join(e.dir, "data"))
	var asked []string
	res, err := e.db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, checkpoint, created_at) VALUES (?, ?, ?, '', '{"v":1,"url":"magnet:?xt=urn:btih:x","dst":"/甲"}', '{"tool":"aria2","handle":"gid"}', 1)`,
		transfer.KindOffline, task.Waiting, e.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	e.xfer.RegisterOffline(e.tasks, 1, func(slug string, _ offline.Source) (offline.Tool, string, string, error) {
		asked = append(asked, slug)
		return doneTool{}, tmp, "", nil
	})
	e.wait(id)
	if !slices.Equal(asked, []string{"aria2"}) {
		t.Fatalf("应该回到原来的工具：%v", asked)
	}
}

// doneTool 是一个什么都没下载、一问就说做完了的工具。
type doneTool struct{}

func (doneTool) Slug() string                { return "aria2" }
func (doneTool) Ready(context.Context) error { return nil }
func (doneTool) Add(context.Context, offline.Source, string) (string, error) {
	return "", errors.New("不该重新添加")
}
func (doneTool) Status(context.Context, string) (offline.Status, error) {
	return offline.Status{State: offline.Done}, nil
}
func (doneTool) Remove(context.Context, string, bool) error { return nil }
