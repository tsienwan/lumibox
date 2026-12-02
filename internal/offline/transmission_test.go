package offline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

// fakeTransmission 是一个假的 Transmission RPC：先要求会话号（409），再校验 Basic 认证。
type fakeTransmission struct {
	t        *testing.T
	user     string
	password string

	mu        sync.Mutex
	session   string
	conflicts int
	torrents  map[string]map[string]any
	lastAdd   map[string]any
	removed   map[string]bool // hash → delete-local-data
}

func (f *fakeTransmission) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/transmission/rpc" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if u, p, ok := r.BasicAuth(); !ok || u != f.user || p != f.password {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get(transmissionSessionHeader) != f.session {
		f.conflicts++
		w.Header().Set(transmissionSessionHeader, f.session)
		w.WriteHeader(http.StatusConflict)
		return
	}
	var req struct {
		Method    string         `json:"method"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.t.Errorf("请求不是 JSON：%v", err)
		return
	}
	reply := func(args any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": args})
	}
	ids := func() []string {
		var out []string
		for _, v := range req.Arguments["ids"].([]any) {
			out = append(out, v.(string))
		}
		return out
	}
	switch req.Method {
	case "session-get":
		reply(map[string]any{"version": "4.0.0"})
	case "torrent-add":
		f.lastAdd = req.Arguments
		if _, ok := req.Arguments["metainfo"]; ok {
			reply(map[string]any{"torrent-duplicate": map[string]any{"id": 2, "hashString": "dup0000000000000000000000000000000000000"}})
			return
		}
		reply(map[string]any{"torrent-added": map[string]any{"id": 1, "name": "demo", "hashString": "0123456789abcdef0123456789abcdef01234567"}})
	case "torrent-get":
		var list []map[string]any
		for _, id := range ids() {
			if t, ok := f.torrents[id]; ok {
				list = append(list, t)
			}
		}
		reply(map[string]any{"torrents": list})
	case "torrent-remove":
		for _, id := range ids() {
			f.removed[id] = req.Arguments["delete-local-data"].(bool)
			delete(f.torrents, id)
		}
		reply(map[string]any{})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "method name not recognized"})
	}
}

func TestTransmission(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	fake := &fakeTransmission{t: t, user: "admin", password: "pw-" + randomID(4), session: "session-1",
		torrents: map[string]map[string]any{}, removed: map[string]bool{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	tr, err := NewTransmission(TransmissionConfig{URL: srv.URL, Username: "admin", Password: fake.password}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.conflicts != 1 {
		t.Fatalf("第一次请求应该拿到一次 409，得到 %d", fake.conflicts)
	}

	h, err := tr.Add(ctx, Source{URL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if h != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("handle = %s", h)
	}
	if fake.lastAdd["download-dir"] != dir || fake.lastAdd["filename"] == nil {
		t.Fatalf("添加参数：%v", fake.lastAdd)
	}

	// 会话号换了：客户端拿 409 里的新会话号重试。
	fake.mu.Lock()
	fake.session = "session-2"
	fake.torrents[h] = map[string]any{"hashString": h, "name": "demo", "status": 4, "error": 0, "sizeWhenDone": 10,
		"leftUntilDone": 6, "rateDownload": 512, "downloadDir": dir, "percentDone": 0.4,
		"files":  []map[string]any{{"name": "demo/a.bin", "length": 6}, {"name": "demo/b.bin", "length": 4}, {"name": "demo/skip.bin", "length": 9}},
		"wanted": []any{true, 1, false},
	}
	fake.mu.Unlock()
	st, err := tr.Status(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if fake.conflicts != 2 {
		t.Fatalf("会话号换了之后应该再拿到一次 409，得到 %d", fake.conflicts)
	}
	if st.State != Downloading || st.Total != 10 || st.Done != 4 || st.Speed != 512 || st.Name != "demo" || st.Files != nil {
		t.Fatalf("下载中的状态：%+v", st)
	}

	// 做种。
	fake.mu.Lock()
	fake.torrents[h]["status"] = 6
	fake.torrents[h]["leftUntilDone"] = 0
	fake.torrents[h]["percentDone"] = 1
	fake.mu.Unlock()
	st, _ = tr.Status(ctx, h)
	if st.State != Seeding || st.Done != 10 || len(st.Files) != 2 || st.Files[1].Path != "demo/b.bin" || st.Dir != dir {
		t.Fatalf("做种时的状态：%+v", st)
	}

	// 停止且下完了：完成。
	fake.mu.Lock()
	fake.torrents[h]["status"] = 0
	fake.mu.Unlock()
	if st, _ = tr.Status(ctx, h); st.State != Done || len(st.Files) != 2 {
		t.Fatalf("完成后的状态：%+v", st)
	}

	// 本地错误。
	fake.mu.Lock()
	fake.torrents[h]["error"] = 3
	fake.torrents[h]["errorString"] = "No space left on device"
	fake.mu.Unlock()
	if st, _ = tr.Status(ctx, h); st.State != Failed || st.Error != "No space left on device" {
		t.Fatalf("出错的状态：%+v", st)
	}

	if err := tr.Remove(ctx, h, true); err != nil {
		t.Fatal(err)
	}
	if !fake.removed[h] {
		t.Fatalf("delete-local-data 参数：%v", fake.removed)
	}
	if _, err := tr.Status(ctx, h); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应该找不到，得到 %v", err)
	}

	// 种子文件用 metainfo；重复的任务也返回 hash。
	h2, err := tr.Add(ctx, Source{Torrent: testTorrent()}, dir)
	if err != nil || h2 == "" {
		t.Fatalf("metainfo：%s %v", h2, err)
	}
	if b, _ := base64.StdEncoding.DecodeString(fake.lastAdd["metainfo"].(string)); string(b) != string(testTorrent()) {
		t.Fatal("种子内容不对")
	}

	// 会话号一直对不上：不能无限重试。
	fake.mu.Lock()
	fake.conflicts = 0
	fake.mu.Unlock()
	flappy := &flappyTransmission{inner: fake}
	srv2 := httptest.NewServer(flappy)
	defer srv2.Close()
	tr2, _ := NewTransmission(TransmissionConfig{URL: srv2.URL, Username: "admin", Password: fake.password}, srv2.Client())
	if err := tr2.Ready(ctx); !errors.Is(err, errTransmissionSession) {
		t.Fatalf("会话号一直变应该放弃，得到 %v", err)
	}

	// 认证失败。
	bad, _ := NewTransmission(TransmissionConfig{URL: srv.URL, Username: "admin", Password: "wrong"}, srv.Client())
	if err := bad.Ready(ctx); !errors.Is(err, ErrAuth) {
		t.Fatalf("密码不对应该是 ErrAuth，得到 %v", err)
	}
}

// flappyTransmission 每次都换一个会话号。
type flappyTransmission struct {
	inner *fakeTransmission
	n     int
}

func (f *flappyTransmission) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.n++
	f.inner.mu.Lock()
	f.inner.session = "flap-" + strconv.Itoa(f.n)
	f.inner.mu.Unlock()
	f.inner.ServeHTTP(w, r)
}
