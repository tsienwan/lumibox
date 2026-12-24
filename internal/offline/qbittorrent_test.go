package offline

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeQbit 是一个假的 qBittorrent Web API v2。
type fakeQbit struct {
	t        *testing.T
	user     string
	password string

	mu       sync.Mutex
	sid      string
	logins   int
	torrents map[string]map[string]any // hash → 信息
	files    map[string][]map[string]any
	lastAdd  map[string]string
	addFile  []byte
	deleted  map[string]string // hash → deleteFiles
	tagsGone []string          // 删掉的标签
}

func (f *fakeQbit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/api/v2/auth/login" {
		_ = r.ParseForm()
		if r.PostForm.Get("username") != f.user || r.PostForm.Get("password") != f.password {
			_, _ = io.WriteString(w, "Fails.")
			return
		}
		f.logins++
		f.sid = "sid" + strconv.Itoa(f.logins)
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: f.sid, Path: "/"})
		_, _ = io.WriteString(w, "Ok.")
		return
	}
	if c, err := r.Cookie("SID"); err != nil || c.Value != f.sid || f.sid == "" {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "Forbidden")
		return
	}
	switch r.URL.Path {
	case "/api/v2/app/version":
		_, _ = io.WriteString(w, "v5.0.0")
	case "/api/v2/torrents/add":
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			f.t.Errorf("torrents/add 不是 multipart：%v", err)
			return
		}
		f.lastAdd = map[string]string{}
		for k, v := range r.MultipartForm.Value {
			f.lastAdd[k] = v[0]
		}
		f.addFile = nil
		if fh := r.MultipartForm.File["torrents"]; len(fh) > 0 {
			rd, _ := fh[0].Open()
			f.addFile, _ = io.ReadAll(rd)
			rd.Close()
		}
		_, _ = io.WriteString(w, "Ok.")
	case "/api/v2/torrents/info":
		q := r.URL.Query()
		out := []map[string]any{}
		for h, info := range f.torrents {
			if (q.Get("hashes") != "" && q.Get("hashes") == h) || (q.Get("tag") != "" && info["tags"] == q.Get("tag")) {
				out = append(out, info)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case "/api/v2/torrents/files":
		fs, ok := f.files[r.URL.Query().Get("hash")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(fs)
	case "/api/v2/torrents/delete":
		_ = r.ParseForm()
		f.deleted[r.PostForm.Get("hashes")] = r.PostForm.Get("deleteFiles")
		delete(f.torrents, r.PostForm.Get("hashes"))
	case "/api/v2/torrents/deleteTags":
		_ = r.ParseForm()
		f.tagsGone = append(f.tagsGone, r.PostForm.Get("tags"))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestQbit(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	fake := &fakeQbit{t: t, user: "admin", password: "pw-" + randomID(4), torrents: map[string]map[string]any{},
		files: map[string][]map[string]any{}, deleted: map[string]string{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	q, err := NewQbit(QbitConfig{URL: srv.URL, Username: "admin", Password: fake.password}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Ready(ctx); err != nil {
		t.Fatal(err)
	}

	// 磁力链：只按自己的标签认任务。qBittorrent 里的标识和磁力链里的 v1 不一样也找得到（同时带 v1 和 v2 的种子就是这样）。
	const hash = "8f2cbcaa6802c5ab3945f5c3a3ab6d2f24620290"
	h, err := q.Add(ctx, Source{URL: "magnet:?xt=urn:btih:AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	tag1, ok := cutTag(h)
	if !ok || fake.lastAdd["savepath"] != dir || fake.lastAdd["tags"] != qbitTag+","+tag1 || fake.lastAdd["urls"] == "" {
		t.Fatalf("handle = %s，添加参数：%v", h, fake.lastAdd)
	}

	// 下载中。
	fake.mu.Lock()
	fake.torrents[hash] = map[string]any{"hash": hash, "name": "demo", "state": "downloading", "size": 10,
		"completed": 4, "dlspeed": 2048, "save_path": dir, "tags": tag1}
	fake.files[hash] = []map[string]any{
		{"name": "demo/a.bin", "size": 6, "priority": 1},
		{"name": "demo/b.bin", "size": 4, "priority": 1},
		{"name": "demo/skip.bin", "size": 100, "priority": 0},
	}
	fake.mu.Unlock()
	st, err := q.Status(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != Downloading || st.Total != 10 || st.Done != 4 || st.Speed != 2048 || st.Name != "demo" || st.Files != nil {
		t.Fatalf("下载中的状态：%+v", st)
	}

	// 会话过期：服务端换了 SID，客户端要自动重新登录。
	fake.mu.Lock()
	fake.sid = "expired-elsewhere"
	fake.torrents[hash]["state"] = "stalledUP"
	fake.torrents[hash]["completed"] = 10
	fake.mu.Unlock()
	st, err = q.Status(ctx, h)
	if err != nil {
		t.Fatalf("会话过期后应该自动重新登录：%v", err)
	}
	if fake.logins != 2 {
		t.Fatalf("登录了 %d 次，应该是 2 次", fake.logins)
	}
	if st.State != Seeding || len(st.Files) != 2 || st.Files[0].Path != "demo/a.bin" || st.Files[0].Size != 6 || st.Dir != dir {
		t.Fatalf("做种时的状态：%+v", st)
	}

	fake.mu.Lock()
	fake.torrents[hash]["state"] = "stoppedUP"
	fake.mu.Unlock()
	if st, _ = q.Status(ctx, h); st.State != Done || len(st.Files) != 2 {
		t.Fatalf("完成后的状态：%+v", st)
	}

	// 删除。
	if err := q.Remove(ctx, h, true); err != nil {
		t.Fatal(err)
	}
	if fake.deleted[hash] != "true" || !slices.Equal(fake.tagsGone, []string{tag1}) {
		t.Fatalf("deleteFiles 参数：%v，删掉的标签：%v", fake.deleted, fake.tagsGone)
	}
	if _, err := q.Status(ctx, h); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应该找不到，得到 %v", err)
	}

	// 种子文件：原样上传，也按标签认。
	h2, err := q.Add(ctx, Source{Torrent: testTorrent()}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if tag, ok := cutTag(h2); !ok || tag == tag1 || fake.lastAdd["tags"] != qbitTag+","+tag {
		t.Fatalf("handle = %s，tags = %s", h2, fake.lastAdd["tags"])
	}
	if string(fake.addFile) != string(testTorrent()) {
		t.Fatal("上传的种子内容不对")
	}
	if _, err := q.Add(ctx, Source{Torrent: []byte("not a torrent")}, dir); !errors.Is(err, errBadTorrent) {
		t.Fatalf("坏种子应该报错，得到 %v", err)
	}

	// 指向种子文件的地址。
	h3, err := q.Add(ctx, Source{URL: "https://example.com/demo.torrent"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	tag, ok := cutTag(h3)
	if !ok || fake.lastAdd["tags"] != qbitTag+","+tag {
		t.Fatalf("handle = %s，tags = %s", h3, fake.lastAdd["tags"])
	}
	const hash3 = "89abcdef0123456789abcdef0123456789abcdef"
	fake.mu.Lock()
	fake.torrents[hash3] = map[string]any{"hash": hash3, "name": "x", "state": "error", "save_path": dir, "tags": tag}
	fake.mu.Unlock()
	if st, err = q.Status(ctx, h3); err != nil || st.State != Failed || st.Error == "" {
		t.Fatalf("出错的状态：%+v %v", st, err)
	}
	if err := q.Remove(ctx, h3, false); err != nil {
		t.Fatal(err)
	}
	if fake.deleted[hash3] != "false" {
		t.Fatalf("按标签删除：%v", fake.deleted)
	}

	// 密码不对。
	bad, _ := NewQbit(QbitConfig{URL: srv.URL, Username: "admin", Password: "wrong"}, srv.Client())
	if err := bad.Ready(ctx); !errors.Is(err, ErrAuth) {
		t.Fatalf("密码不对应该是 ErrAuth，得到 %v", err)
	}
	if _, err := bad.Status(ctx, hash); !errors.Is(err, ErrAuth) {
		t.Fatalf("密码不对应该是 ErrAuth，得到 %v", err)
	}
}

func cutTag(h string) (string, bool) {
	if len(h) > 4 && h[:4] == "tag:" {
		return h[4:], true
	}
	return "", false
}

// qBittorrent 5.3 的 Web API 换了状态码：登录成功是 204、没有内容，密码不对是 401；加任务失败是 409；
// 加地址是 202，种子还没取来时列表里先没有它。返回值照 5.3.1 实测的写。
func TestQbit53(t *testing.T) {
	ctx := context.Background()
	password := "pw-" + randomID(4)
	var added string // 已经加进来的标签
	refuse := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			if r.FormValue("password") != password {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID_8080", Value: "s", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if c, err := r.Cookie("QBT_SID_8080"); err != nil || c.Value != "s" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/v2/app/version":
			_, _ = io.WriteString(w, "v5.3.1")
		case "/api/v2/torrents/add":
			switch {
			case refuse:
				http.Error(w, "Conflict", http.StatusConflict)
			case strings.HasPrefix(r.FormValue("urls"), "http"):
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, `{"added_torrent_ids":[],"failure_count":0,"pending_count":1,"success_count":0}`)
			default:
				_, _ = io.WriteString(w, `{"added_torrent_ids":["x"],"failure_count":0,"pending_count":0,"success_count":1}`)
			}
		case "/api/v2/torrents/info":
			if tag := r.URL.Query().Get("tag"); tag != "" && tag == added {
				_, _ = io.WriteString(w, `[{"hash":"h","name":"demo","state":"downloading","size":10,"completed":4}]`)
				return
			}
			_, _ = io.WriteString(w, "[]")
		}
	}))
	defer srv.Close()

	bad, _ := NewQbit(QbitConfig{URL: srv.URL, Username: "admin", Password: "wrong"}, srv.Client())
	if err := bad.Ready(ctx); !errors.Is(err, ErrAuth) {
		t.Fatalf("密码不对应该是 ErrAuth，得到 %v", err)
	}
	q, _ := NewQbit(QbitConfig{URL: srv.URL, Username: "admin", Password: password}, srv.Client())
	if err := q.Ready(ctx); err != nil {
		t.Fatalf("登录：%v", err)
	}
	if _, err := q.Add(ctx, Source{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}, t.TempDir()); err != nil {
		t.Fatalf("加磁力链：%v", err)
	}

	// 种子的地址：qBittorrent 先答应下来，再自己去取种子。取来之前是“等待中”，不是“找不到”。
	h, err := q.Add(ctx, Source{URL: "https://example.com/demo.torrent"}, t.TempDir())
	if err != nil {
		t.Fatalf("加种子的地址：%v", err)
	}
	if st, err := q.Status(ctx, h); err != nil || st.State != Waiting {
		t.Fatalf("种子还没取来时应该是等待中：%+v %v", st, err)
	}
	added, _ = cutTag(h)
	if st, err := q.Status(ctx, h); err != nil || st.State != Downloading || st.Done != 4 {
		t.Fatalf("取来以后：%+v %v", st, err)
	}
	// 出现过又没了，是在 qBittorrent 里被删掉了。
	added = ""
	if _, err := q.Status(ctx, h); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删掉后应该找不到，得到 %v", err)
	}

	// 一直取不来（地址不是种子）时不能永远等下去。
	defer func(d time.Duration) { qbitFetchTimeout = d }(qbitFetchTimeout)
	qbitFetchTimeout = 30 * time.Millisecond
	if h, err = q.Add(ctx, Source{URL: "https://example.com/page"}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if st, err := q.Status(ctx, h); err != nil || st.State != Waiting {
		t.Fatalf("刚加上应该是等待中：%+v %v", st, err)
	}
	time.Sleep(40 * time.Millisecond)
	if st, err := q.Status(ctx, h); err != nil || st.State != Failed || st.Error == "" {
		t.Fatalf("等太久应该算失败：%+v %v", st, err)
	}

	// 前面的反向代理说 404，不等于任务没了：没有这个任务时 qBittorrent 给的是空列表。
	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/auth/login" {
			http.NotFound(w, r)
		}
	}))
	defer gone.Close()
	away, _ := NewQbit(QbitConfig{URL: gone.URL}, gone.Client())
	if _, err := away.Status(ctx, h); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("404 不能当成任务没了：%v", err)
	}

	refuse = true
	if _, err := q.Add(ctx, Source{Torrent: testTorrent()}, t.TempDir()); !errors.Is(err, errQbitRefused) {
		t.Fatalf("没接受时应该说明原因，得到 %v", err)
	}
}

// 刚加的任务过一会儿才出现在 qBittorrent 的列表里：马上取消时要等到它出现再删，不能扑个空就算了。
func TestQbitRemoveJustAdded(t *testing.T) {
	ctx := context.Background()
	f := &fakeQbit{t: t, user: "admin", password: "pw-" + randomID(4), torrents: map[string]map[string]any{}, deleted: map[string]string{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	q, _ := NewQbit(QbitConfig{URL: srv.URL, Username: f.user, Password: f.password}, srv.Client())
	h, err := q.Add(ctx, Source{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tag, _ := cutTag(h)
	time.AfterFunc(150*time.Millisecond, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.torrents["h"] = map[string]any{"hash": "h", "tags": tag}
	})
	if err := q.Remove(ctx, h, true); err != nil {
		t.Fatalf("删除刚加的任务：%v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleted["h"] != "true" || !slices.Contains(f.tagsGone, tag) {
		t.Fatalf("任务、文件和标签都要删掉：%v %v", f.deleted, f.tagsGone)
	}
}
