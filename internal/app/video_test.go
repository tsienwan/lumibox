package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// fakeVideo 是只有一个视频文件、带两档转码的测试驱动。转码地址要带 X-Need 头才能取到。
type fakeVideo struct{ cfg fakeVideoConfig }

type fakeVideoConfig struct {
	Upstream string `json:"upstream" label:"上游" required:"true"`
}

func init() {
	driver.Register(driver.Info{Slug: "test-video", Name: "测试视频", Category: driver.CategoryLocal, Config: fakeVideoConfig{},
		New: func() driver.Driver { return &fakeVideo{} }})
}

func (f *fakeVideo) Init(_ context.Context, env driver.Env) error { return env.Config(&f.cfg) }
func (f *fakeVideo) Close() error                                 { return nil }
func (f *fakeVideo) List(context.Context, driver.Ref) ([]driver.Entry, error) {
	return []driver.Entry{{Name: "电影.mp4", Size: 4, ModTime: time.Unix(1700000000, 0)}}, nil
}
func (f *fakeVideo) Open(context.Context, driver.Ref, driver.OpenOptions) (*driver.Link, error) {
	return &driver.Link{URL: f.cfg.Upstream + "/orig.mp4", Size: 4}, nil
}
func (f *fakeVideo) VideoStreams(context.Context, driver.Ref) ([]driver.VideoStream, error) {
	return []driver.VideoStream{{Key: "sd", Label: "480P", Height: 480, HLS: true}, {Key: "hd", Label: "1080P", Height: 1080, HLS: true}}, nil
}
func (f *fakeVideo) VideoSource(_ context.Context, _ driver.Ref, key string) (*driver.VideoSource, error) {
	h := http.Header{"X-Need": {"1"}}
	switch key {
	case "hd":
		return &driver.VideoSource{URL: f.cfg.Upstream + "/hd/master.m3u8", Header: h, HLS: true}, nil
	case "long":
		// 很长的媒体播放列表：分片多、地址长（超过 2 MB）。
		var pl strings.Builder
		pl.WriteString("#EXTM3U\n")
		for i := 0; i < 12000; i++ {
			fmt.Fprintf(&pl, "#EXTINF:2,\nlong/seg%d.ts?auth=%s\n", i, strings.Repeat("x", 160))
		}
		pl.WriteString("#EXT-X-ENDLIST\n")
		return &driver.VideoSource{URL: f.cfg.Upstream + "/", Playlist: []byte(pl.String()), Header: h, HLS: true}, nil
	case "whole":
		// 标成 HLS，其实是整段视频文件。
		return &driver.VideoSource{URL: f.cfg.Upstream + "/whole.mp4", Header: h, HLS: true}, nil
	case "sd":
		// 驱动直接给出播放列表文本时，相对地址按 URL 解析。
		return &driver.VideoSource{URL: f.cfg.Upstream + "/sd/", Playlist: []byte("#EXTM3U\n#EXTINF:4,\nseg0.ts\n#EXT-X-ENDLIST\n"), Header: h, HLS: true}, nil
	}
	return nil, driver.ErrNotFound
}

// 代取分片时并行预取后面几个分片；播放器再来要时直接给，不再去上游取。
func TestVideoSegAhead(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Need") != "1" {
			http.Error(w, "no header", http.StatusForbidden)
			return
		}
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		if r.URL.Path == "/whole.mp4" {
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "whole.mp4", time.Time{}, strings.NewReader("\x00\x00\x00\x18ftypmp42"+strings.Repeat("v", 4<<20)))
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		io.WriteString(w, "TS:"+r.URL.Path)
	}))
	defer up.Close()
	e := newEnv(t)
	e.storage("/影", "test-video", map[string]any{"upstream": up.URL})
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), VideoClient: up.Client()})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	admin := newClient(t, ts.URL)
	admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})
	get := func(p string) (int, string) {
		t.Helper()
		resp, err := admin.c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, pl := get("/api/v1/fs/video/play?" + url.Values{"path": {"/影/电影.mp4"}, "key": {"long"}}.Encode())
	if code != 200 {
		t.Fatalf("超过 2 MB 的播放列表也要能播：%d %.200s", code, pl)
	}
	links := regexp.MustCompile(`/api/v1/fs/video/seg\?[^\s"]+`).FindAllString(pl, 8)
	if len(links) != 8 {
		t.Fatalf("播放列表里的分片不对：%d", len(links))
	}
	if code, body := get(links[0]); code != 200 || body != "TS:/long/seg0.ts" {
		t.Fatalf("第一个分片：%d %q", code, body)
	}
	// 后面 3 个分片应该已经在后台取了。
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := hits["/long/seg3.ts"]
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("没有预取后面的分片")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 1; i <= 3; i++ {
		if code, body := get(links[i]); code != 200 || body != fmt.Sprintf("TS:/long/seg%d.ts", i) {
			t.Fatalf("预取的分片 %d：%d %q", i, code, body)
		}
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for i := 0; i <= 3; i++ {
		if n := hits[fmt.Sprintf("/long/seg%d.ts", i)]; n != 1 {
			t.Fatalf("分片 %d 应该只从上游取一次，实际 %d 次", i, n)
		}
	}
	if hits["/long/seg6.ts"] != 1 || hits["/long/seg7.ts"] != 0 {
		t.Fatalf("应该一直往后预取 3 个：%v", hits)
	}
	mu.Unlock()

	// 标成 HLS 的来源其实是视频文件：不当播放列表读，转到视频代取地址，支持 Range。
	noRedirect := *admin.c
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noRedirect.Get(ts.URL + "/api/v1/fs/video/play?" + url.Values{"path": {"/影/电影.mp4"}, "key": {"whole"}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/api/v1/fs/video/seg?") {
		t.Fatalf("视频文件应该转到代取地址：%d %q", resp.StatusCode, loc)
	}
	req, _ := http.NewRequest("GET", ts.URL+loc, nil)
	req.Header.Set("Range", "bytes=4-11")
	resp, err = admin.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(b) != "ftypmp42" || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("视频文件代取不对：%d %q %q", resp.StatusCode, b, resp.Header.Get("Content-Type"))
	}
	mu.Lock()
}

func TestVideoQualityProxy(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Need") != "1" {
			http.Error(w, "no header", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/hd/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nv/index.m3u8\n")
		case "/hd/v/index.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"../key.bin\"\n#EXTINF:4,\nseg0.ts\n#EXTINF:4,\nfile:///etc/passwd\n#EXT-X-ENDLIST\n")
		case "/hd/key.bin":
			io.WriteString(w, "KEY")
		case "/hd/v/seg0.ts", "/sd/seg0.ts":
			// 上游把分片标成网页：代理必须改成二进制，不能在本站被当成网页渲染。
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<script>SEG</script>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	e := newEnv(t)
	e.storage("/影", "test-video", map[string]any{"upstream": up.URL})
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), VideoClient: up.Client()})
	ts := httptest.NewServer(srv)
	defer ts.Close()

	admin := newClient(t, ts.URL)
	admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})
	get := func(c *client, p string) (int, string, http.Header) {
		t.Helper()
		resp, err := c.c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}

	// 清晰度列表：按高度从高到低。
	code, out := admin.do("GET", "/api/v1/fs/video?path="+url.QueryEscape("/影/电影.mp4"), nil)
	streams, _ := out["streams"].([]any)
	if code != 200 || len(streams) != 2 || streams[0].(map[string]any)["key"] != "hd" {
		t.Fatalf("清晰度列表不对：%d %v", code, out)
	}
	playURL := streams[0].(map[string]any)["url"].(string)

	segRe := regexp.MustCompile(`/api/v1/fs/video/seg\?[^\s"]+`)
	code, master, h := get(admin, playURL)
	if code != 200 || !strings.Contains(h.Get("Content-Type"), "mpegurl") || strings.Contains(master, up.URL) {
		t.Fatalf("主播放列表应该改写成代理地址：%d %q", code, master)
	}
	variant := segRe.FindString(master)
	code, sub, _ := get(admin, variant)
	if code != 200 || strings.Contains(sub, "file://") || strings.Contains(sub, up.URL) {
		t.Fatalf("子播放列表也要改写，非 http 地址要去掉：%d %q", code, sub)
	}
	links := segRe.FindAllString(sub, -1)
	if len(links) != 2 {
		t.Fatalf("子播放列表里应该有密钥和一个分片：%q", sub)
	}
	if code, body, _ := get(admin, links[0]); code != 200 || body != "KEY" {
		t.Fatalf("密钥代取失败：%d %q", code, body)
	}
	code, body, h := get(admin, links[1])
	if code != 200 || body != "<script>SEG</script>" || h.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("分片代取不对：%d %q %q", code, body, h.Get("Content-Type"))
	}

	// 驱动直接给出的播放列表。
	sdURL := streams[1].(map[string]any)["url"].(string)
	if code, pl, _ := get(admin, sdURL); code != 200 || !segRe.MatchString(pl) {
		t.Fatalf("驱动给的播放列表没有改写：%d %q", code, pl)
	}

	// 改过的签名、换了上游地址都不行。
	tampered := strings.Replace(links[1], "seg0.ts", "seg1.ts", 1)
	if code, _, _ := get(admin, tampered); code != 403 {
		t.Fatalf("改了上游地址的代取应该被拒绝：%d", code)
	}
	u, _ := url.Parse(links[1])
	q := u.Query()
	q.Set("u", "http://127.0.0.1:1/secret")
	u.RawQuery = q.Encode()
	if code, _, _ := get(admin, u.String()); code != 403 {
		t.Fatalf("没有签名的地址不能代取：%d", code)
	}

	// 别的用户拿着管理员的地址也不行；没有读权限时连清晰度都看不到。
	e.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	bob := newClient(t, ts.URL)
	bob.do("POST", "/api/v1/auth/login", map[string]string{"name": "bob", "password": "password1"})
	if code, _ := bob.do("GET", "/api/v1/fs/video?path="+url.QueryEscape("/影/电影.mp4"), nil); code != 403 {
		t.Fatalf("没有权限时不应该列出清晰度：%d", code)
	}
	e.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/影", Actions: []access.Action{access.List, access.Read}, Effect: "allow"})
	if code, _, _ := get(bob, links[1]); code != 403 {
		t.Fatalf("签名绑定请求者，换个用户应该被拒绝：%d", code)
	}

	// 普通存储没有转码，返回空列表。
	e.put("/甲", "本地.mp4", "xxxx")
	code, out = admin.do("GET", "/api/v1/fs/video?path="+url.QueryEscape("/甲/本地.mp4"), nil)
	if s, _ := out["streams"].([]any); code != 200 || len(s) != 0 {
		t.Fatalf("不支持转码的存储应该返回空列表：%d %v", code, out)
	}
}

// 存储设了出口代理：下载和转码视频都经代理去取；地址要合法，只换图标时不会把代理清掉。
func TestStorageProxy(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orig.mp4":
			io.WriteString(w, "DATA")
		case "/hd/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nseg0.ts\n#EXT-X-ENDLIST\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	var mu sync.Mutex
	var seen []string
	px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() {
			http.Error(w, "not a proxy request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		out := r.Clone(r.Context())
		out.RequestURI = ""
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	defer px.Close()
	saw := func(p string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range seen {
			if s == p {
				return true
			}
		}
		return false
	}

	e := newEnv(t)
	cfg := map[string]any{"upstream": up.URL}
	for _, bad := range []string{"ftp://192.0.2.10:21", "socks5://u:p@192.0.2.10:1080", "http://192.0.2.10", "http://192.0.2.10:8080/path"} {
		b := bad
		if _, err := e.fs.CreateStorage(e.ctx, vfs.StorageInput{MountPath: "/坏", Driver: "test-video", Config: cfg, Proxy: &b}); err == nil {
			t.Fatalf("不合法的出口代理应该被拒绝：%s", bad)
		}
	}
	p := px.URL + "/"
	v, err := e.fs.CreateStorage(e.ctx, vfs.StorageInput{MountPath: "/影", Driver: "test-video", Config: cfg, Proxy: &p})
	if err != nil || v.Status != vfs.StatusOK || v.Proxy != px.URL {
		t.Fatalf("设出口代理：%v %+v", err, v)
	}
	if got := e.read("/影/电影.mp4"); got != "DATA" || !saw("/orig.mp4") {
		t.Fatalf("服务器代取下载应该经过代理：%q %v", got, seen)
	}

	// 转码视频的播放列表也经代理去取（开发模式不拦本机地址）。
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data", Dev: true}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	admin := newClient(t, ts.URL)
	admin.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})
	resp, err := admin.c.Get(ts.URL + "/api/v1/fs/video/play?" + url.Values{"path": {"/影/电影.mp4"}, "key": {"hd"}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !saw("/hd/master.m3u8") {
		t.Fatalf("转码播放列表应该经过代理：%d %v", resp.StatusCode, seen)
	}

	// 只换图标（不带 proxy）不清掉代理；传空串才清掉。
	v, err = e.fs.UpdateStorage(e.ctx, v.ID, vfs.StorageInput{MountPath: "/影", Config: cfg, Icon: ""})
	if err != nil || v.Proxy != px.URL {
		t.Fatalf("不带 proxy 的修改不应该清掉代理：%v %q", err, v.Proxy)
	}
	empty := ""
	if v, err = e.fs.UpdateStorage(e.ctx, v.ID, vfs.StorageInput{MountPath: "/影", Config: cfg, Proxy: &empty}); err != nil || v.Proxy != "" {
		t.Fatalf("传空串应该清掉代理：%v %q", err, v.Proxy)
	}
}
