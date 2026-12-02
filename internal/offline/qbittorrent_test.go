package offline

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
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

	// 磁力链：handle 是磁力链里的 infohash。
	const hash = "0123456789abcdef0123456789abcdef01234567"
	h, err := q.Add(ctx, Source{URL: "magnet:?xt=urn:btih:AERUKZ4JVPG66AJDIVTYTK6N54ASGRLH"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if h != hash {
		t.Fatalf("handle = %s", h)
	}
	if fake.lastAdd["savepath"] != dir || fake.lastAdd["tags"] != qbitTag || fake.lastAdd["urls"] == "" {
		t.Fatalf("添加参数：%v", fake.lastAdd)
	}

	// 下载中。
	fake.mu.Lock()
	fake.torrents[hash] = map[string]any{"hash": hash, "name": "demo", "state": "downloading", "size": 10,
		"completed": 4, "dlspeed": 2048, "save_path": dir, "tags": qbitTag}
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
	if fake.deleted[hash] != "true" {
		t.Fatalf("deleteFiles 参数：%v", fake.deleted)
	}
	if _, err := q.Status(ctx, h); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应该找不到，得到 %v", err)
	}

	// 种子文件：handle 是自己算出来的 infohash，文件原样上传。
	h2, err := q.Add(ctx, Source{Torrent: testTorrent()}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := torrentInfoHash(testTorrent()); h2 != want {
		t.Fatalf("handle = %s, want %s", h2, want)
	}
	if string(fake.addFile) != string(testTorrent()) {
		t.Fatal("上传的种子内容不对")
	}
	if _, err := q.Add(ctx, Source{Torrent: []byte("not a torrent")}, dir); !errors.Is(err, errBadTorrent) {
		t.Fatalf("坏种子应该报错，得到 %v", err)
	}

	// 指向种子文件的地址：算不出 infohash，用唯一标签定位。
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
