package webdav

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	xwebdav "golang.org/x/net/webdav"

	"github.com/tsienwan/lumibox/internal/driver"
)

type testEnv struct {
	cfg    Config
	client *http.Client
}

func (e testEnv) Config(dst any) error {
	b, _ := json.Marshal(e.cfg)
	return json.Unmarshal(b, dst)
}
func (testEnv) SaveSecret(string, string) error { return nil }
func (e testEnv) HTTP() *http.Client            { return e.client }
func (testEnv) Logger() *slog.Logger            { return slog.Default() }
func (testEnv) Limits() driver.Limits           { return driver.Limits{UploadConcurrency: 1} }

const sample = `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:" xmlns:x="http://example.com/ns">
  <d:response>
    <d:href>/dav/%E6%96%87%E6%A1%A3/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype><d:getlastmodified>Mon, 02 Jan 2006 15:04:05 GMT</d:getlastmodified></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
    <d:propstat>
      <d:prop><d:getcontentlength/></d:prop>
      <d:status>HTTP/1.1 404 Not Found</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>https://dav.example.com/dav/%E6%96%87%E6%A1%A3/a%20b.txt</d:href>
    <d:propstat>
      <d:prop><d:resourcetype/><d:getcontentlength>12</d:getcontentlength><d:getlastmodified>Tue, 03 Jan 2006 15:04:05 GMT</d:getlastmodified><x:other>1</x:other></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
  <d:response>
    <d:href>/dav/%e6%96%87%e6%a1%a3/sub/</d:href>
    <d:propstat>
      <d:prop><d:resourcetype><d:collection/></d:resourcetype><d:getcontentlength>4096</d:getcontentlength></d:prop>
      <d:status>HTTP/1.1 200 OK</d:status>
    </d:propstat>
  </d:response>
</d:multistatus>`

func TestParseMultistatus(t *testing.T) {
	ents, err := parseMultistatus(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 3 {
		t.Fatalf("应该有 3 项：%+v", ents)
	}
	self, kids := splitSelf(ents, "/dav/文档")
	if self == nil || !self.IsDir || self.Name != "文档" {
		t.Fatalf("目录自己不对：%+v", self)
	}
	if len(kids) != 2 {
		t.Fatalf("子项不对：%+v", kids)
	}
	f := kids[0]
	if f.Name != "a b.txt" || f.IsDir || f.Size != 12 || f.ModTime.Day() != 3 {
		t.Fatalf("文件解析不对：%+v", f)
	}
	d := kids[1]
	if d.Name != "sub" || !d.IsDir || d.Size != 0 {
		t.Fatalf("目录解析不对：%+v", d)
	}
	if _, err := parseMultistatus(strings.NewReader("<html>")); err == nil {
		t.Fatal("坏的 XML 应该报错")
	}
}

func TestSplitSelfFallback(t *testing.T) {
	ents := []davEntry{{Path: "/x/"}, {Path: "/other/a"}}
	self, kids := splitSelf(ents, "/nomatch")
	if self.Path != "/x/" || len(kids) != 1 {
		t.Fatalf("对不上时应该把第一项当自己：%+v %+v", self, kids)
	}
}

func TestPaths(t *testing.T) {
	base, err := parseBase("https://dav.example.com/remote.php/dav/files/u%20x/?q=1")
	if err != nil {
		t.Fatal(err)
	}
	w := &WebDAV{base: base, root: cleanPath("/data/../照片")}
	if w.root != "/照片" {
		t.Fatalf("根路径不对：%q", w.root)
	}
	for in, want := range map[string]string{
		"/":              "/照片",
		"":               "/照片",
		"/a/b":           "/照片/a/b",
		"/../../etc":     "/照片/etc",
		"..\\..\\secret": "/照片/secret",
	} {
		if got := w.full(in); got != want {
			t.Errorf("full(%q) = %q，应该是 %q", in, got, want)
		}
	}
	if got := w.href("/照片/a b#?.txt", false); got != "https://dav.example.com/remote.php/dav/files/u%20x/%E7%85%A7%E7%89%87/a%20b%23%3F.txt" {
		t.Errorf("地址转义不对：%s", got)
	}
	if got := w.href("/", false); got != "https://dav.example.com/remote.php/dav/files/u%20x/" {
		t.Errorf("根地址不对：%s", got)
	}
	for _, bad := range []string{"ftp://example.com", "example.com/dav", "https://user:pw@example.com/"} {
		if _, err := parseBase(bad); err == nil {
			t.Errorf("%q 应该被拒绝", bad)
		}
	}
}

func TestStatusErr(t *testing.T) {
	if !errors.Is(statusErr(404, "404 Not Found"), driver.ErrNotFound) {
		t.Error("404 应该是不存在")
	}
	if !errors.Is(statusErr(410, "410 Gone"), driver.ErrNotFound) {
		t.Error("410 应该是不存在")
	}
	if !errors.Is(statusErr(412, "412 Precondition Failed"), driver.ErrExists) {
		t.Error("412 应该是已存在")
	}
	if err := statusErr(500, "500 Internal Server Error"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("其他状态应该带上状态码：%v", err)
	}
	if rangeHeader(0, -1) != "" || rangeHeader(5, -1) != "bytes=5-" || rangeHeader(5, 3) != "bytes=5-7" {
		t.Error("Range 头不对")
	}
}

// RFC 2617 第 3.5 节的例子。
func TestDigest(t *testing.T) {
	ch := parseDigestChallenge(`realm="testrealm@host.com", qop="auth,auth-int", nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093", opaque="5ccc069c403ebaf9f0171e9517f40e41"`)
	if ch.realm != "testrealm@host.com" || ch.qop != "auth,auth-int" || ch.opaque != "5ccc069c403ebaf9f0171e9517f40e41" {
		t.Fatalf("质询解析不对：%+v", ch)
	}
	h := digestHeader(ch, "Mufasa", "Circle Of Life", "GET", "/dir/index.html", 1, "0a4f113b")
	if !strings.Contains(h, `response="6629fae49393a05397450978507c4ef1"`) || !strings.Contains(h, "nc=00000001") {
		t.Fatalf("Digest 计算不对：%s", h)
	}
	var a authState
	if !a.learn([]string{`Basic realm="x"`, `Digest realm="r", nonce="n1", qop="auth"`}) || a.scheme != "digest" {
		t.Fatal("同时提供时应该选 Digest")
	}
	if a.learn([]string{`Digest realm="r", nonce="n1", qop="auth"`}) {
		t.Fatal("nonce 没变时不应该重试")
	}
	var b authState
	if !b.learn([]string{`Digest realm="r", nonce="n", algorithm=SHA-256`, `Basic realm="x"`}) || b.scheme != "basic" {
		t.Fatal("不支持的 Digest 算法应该退回 Basic")
	}
}

// newServer 用 x/net/webdav 起一个内存 WebDAV 服务，要求 Basic 认证，挂在 /dav/ 下面。
func newServer(t *testing.T) *httptest.Server {
	h := &xwebdav.Handler{Prefix: "/dav", FileSystem: xwebdav.NewMemFS(), LockSystem: xwebdav.NewMemLS()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "alice" || p != "pw-for-test" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	// 准备根路径。
	req, _ := http.NewRequest("MKCOL", srv.URL+"/dav/root/", nil)
	req.SetBasicAuth("alice", "pw-for-test")
	resp, err := srv.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("准备根路径失败：%v %v", err, resp)
	}
	resp.Body.Close()
	return srv
}

func TestWebDAVRoundTrip(t *testing.T) {
	ctx := context.Background()
	srv := newServer(t)
	w := &WebDAV{}
	env := testEnv{Config{Address: srv.URL + "/dav/", Username: "alice", Password: "pw-for-test", Root: "/root"}, srv.Client()}
	if err := w.Init(ctx, env); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	bad := &WebDAV{}
	if err := bad.Init(ctx, testEnv{Config{Address: srv.URL + "/dav/", Username: "alice", Password: "wrong"}, srv.Client()}); err == nil {
		t.Fatal("密码错误时 Init 应该失败")
	}
	if err := (&WebDAV{}).Init(ctx, testEnv{Config{Address: srv.URL + "/dav/", Username: "alice", Password: "pw-for-test", Root: "/nope"}, srv.Client()}); err == nil {
		t.Fatal("根路径不存在时 Init 应该失败")
	}

	if _, err := w.Mkdir(ctx, driver.Ref{Path: "/"}, "文档"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Mkdir(ctx, driver.Ref{Path: "/"}, "文档"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("重复建目录应该报已存在：%v", err)
	}
	if _, err := w.Mkdir(ctx, driver.Ref{Path: "/"}, "../x"); err == nil {
		t.Fatal("不合法的名字应该被拒绝")
	}
	content := "hello, webdav"
	e, err := w.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "a b.txt", Size: int64(len(content)), Reader: strings.NewReader(content)})
	if err != nil || e.Name != "a b.txt" || e.Size != int64(len(content)) {
		t.Fatalf("上传失败：%+v %v", e, err)
	}
	if _, err := w.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "a b.txt", Size: 1, Reader: strings.NewReader("x")}); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("不覆盖时应该报已存在：%v", err)
	}
	// 大小未知的上传（分块传输）和覆盖。
	if _, err := w.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "a b.txt", Size: -1, Overwrite: true, Reader: io.MultiReader(strings.NewReader(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Put(ctx, driver.Ref{Path: "/文档"}, driver.Upload{Name: "empty", Size: 0, Reader: strings.NewReader("")}); err != nil {
		t.Fatal(err)
	}

	ents, err := w.List(ctx, driver.Ref{Path: "/文档"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 2 {
		t.Fatalf("列目录不对（临时文件不该留下）：%+v", ents)
	}
	root, err := w.List(ctx, driver.Ref{Path: "/"})
	if err != nil || len(root) != 1 || root[0].Name != "文档" || !root[0].IsDir {
		t.Fatalf("根目录列表不对：%+v %v", root, err)
	}
	if _, err := w.List(ctx, driver.Ref{Path: "/nope"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("不存在的目录应该报不存在：%v", err)
	}

	link, err := w.Open(ctx, driver.Ref{Path: "/文档/a b.txt"}, driver.OpenOptions{Redirect: true})
	if err != nil || link.Reader == nil || link.URL != "" || link.Size != int64(len(content)) {
		t.Fatalf("打开文件不对：%+v %v", link, err)
	}
	read := func(off, n int64) string {
		rc, err := link.Reader.ReadRange(ctx, off, n)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b)
	}
	if got := read(7, 6); got != "webdav" {
		t.Fatalf("按范围读取不对：%q", got)
	}
	if got := read(7, -1); got != "webdav" {
		t.Fatalf("读到末尾不对：%q", got)
	}
	if got := read(0, -1); got != content {
		t.Fatalf("整个读取不对：%q", got)
	}

	if _, err := w.Rename(ctx, driver.Ref{Path: "/文档/a b.txt"}, "empty"); !errors.Is(err, driver.ErrExists) {
		t.Fatalf("改名到已存在的名字应该报已存在：%v", err)
	}
	if e, err := w.Rename(ctx, driver.Ref{Path: "/文档/a b.txt"}, "c#1.txt"); err != nil || e.Name != "c#1.txt" {
		t.Fatalf("改名失败：%+v %v", e, err)
	}
	if _, err := w.Mkdir(ctx, driver.Ref{Path: "/"}, "备份"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Copy(ctx, driver.Ref{Path: "/文档"}, driver.Ref{Path: "/备份"}); err != nil {
		t.Fatal(err)
	}
	if e, err := w.Stat(ctx, driver.Ref{Path: "/备份/文档/c#1.txt"}); err != nil || e.Size != int64(len(content)) {
		t.Fatalf("复制后的文件不对：%+v %v", e, err)
	}
	if _, err := w.Move(ctx, driver.Ref{Path: "/文档/empty"}, driver.Ref{Path: "/备份"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Move(ctx, driver.Ref{Path: "/备份"}, driver.Ref{Path: "/备份/文档"}); err == nil {
		t.Fatal("不应该能移动到自己里面")
	}

	if err := w.Remove(ctx, driver.Ref{Path: "/"}); err == nil {
		t.Fatal("不应该能删除根目录")
	}
	if err := w.Remove(ctx, driver.Ref{Path: "/../.."}); err == nil {
		t.Fatal("不应该能用 .. 删除根目录")
	}
	if err := w.Remove(ctx, driver.Ref{Path: "/文档"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Stat(ctx, driver.Ref{Path: "/文档"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除后应该不存在：%v", err)
	}
	if err := w.Remove(ctx, driver.Ref{Path: "/文档"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("删除不存在的应该报不存在：%v", err)
	}
	// 根路径之外的内容不受影响：服务端根目录下只有 root。
	outer := &WebDAV{}
	if err := outer.Init(ctx, testEnv{Config{Address: srv.URL + "/dav", Username: "alice", Password: "pw-for-test"}, srv.Client()}); err != nil {
		t.Fatal(err)
	}
	top, err := outer.List(ctx, driver.Ref{Path: "/"})
	if err != nil || len(top) != 1 || top[0].Name != "root" {
		t.Fatalf("根路径外不应该多出东西：%+v %v", top, err)
	}
}

// midway 给出 n 字节之后取消，像传到一半被取消的任务。
type midway struct {
	n      int
	cancel context.CancelFunc
}

func (m *midway) Read(p []byte) (int, error) {
	if m.n == 0 {
		m.cancel()
		return 0, context.Canceled
	}
	n := min(m.n, len(p))
	m.n -= n
	return n, nil
}

// brokenAfter 在读到 r 的错误之后先等 wait，再报告出来。
type brokenAfter struct {
	r    io.Reader
	wait func()
}

func (b brokenAfter) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil {
		b.wait()
		return n, errors.New("读不下去了")
	}
	return n, nil
}

// 没传完的都不留下临时文件：来删的时候服务器还占着它、还没建出它，或者服务器自己写到一半失败了。
func TestPutLeavesNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		put  func(r *http.Request, deleted func())
	}{
		{"还占着", func(r *http.Request, deleted func()) { r.Body = io.NopCloser(brokenAfter{r.Body, deleted}) }},
		{"还没建出来", func(_ *http.Request, deleted func()) { deleted() }},
		{"服务器失败", func(r *http.Request, _ func()) {
			r.Body = io.NopCloser(brokenAfter{io.LimitReader(r.Body, 10), func() {}})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mem, once, first := xwebdav.NewMemFS(), sync.Once{}, make(chan struct{})
			h := &xwebdav.Handler{FileSystem: mem, LockSystem: xwebdav.NewMemLS()}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					c.put(r, func() { // 等到已经来删过一次
						select {
						case <-first:
						case <-time.After(10 * time.Second):
						}
					})
				}
				h.ServeHTTP(w, r)
				if r.Method == http.MethodDelete {
					once.Do(func() { close(first) })
				}
			}))
			defer srv.Close()
			w := &WebDAV{}
			if err := w.Init(context.Background(), testEnv{Config{Address: srv.URL}, srv.Client()}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var body io.Reader = &midway{50000, cancel}
			if c.name == "服务器失败" {
				body = strings.NewReader(strings.Repeat("x", 100))
			}
			if _, err := w.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "a", Size: -1, Reader: body}); err == nil {
				t.Fatal("应该失败")
			}
			srv.Close() // 等服务器把手上的请求都做完
			dir, err := mem.OpenFile(context.Background(), "/", os.O_RDONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if fis, _ := dir.Readdir(-1); len(fis) != 0 {
				t.Errorf("留下了 %s（%d 字节）", fis[0].Name(), fis[0].Size())
			}
		})
	}
}

// atEOF 读完 r 之后调用 then，再报告读完：像取消和读到结尾赶在了一起。
type atEOF struct {
	r    io.Reader
	then func()
}

func (a atEOF) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if err == io.EOF {
		a.then()
	}
	return n, err
}

// 读到结尾时已经取消了的，不能拿来换下旧文件，也不留下临时文件。
func TestPutCancelAtEOF(t *testing.T) {
	mem := xwebdav.NewMemFS()
	srv := httptest.NewServer(&xwebdav.Handler{FileSystem: mem, LockSystem: xwebdav.NewMemLS()})
	defer srv.Close()
	w := &WebDAV{}
	if err := w.Init(context.Background(), testEnv{Config{Address: srv.URL}, srv.Client()}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Put(context.Background(), driver.Ref{Path: "/"}, driver.Upload{Name: "a", Size: 5, Reader: strings.NewReader("old..")}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := w.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "a", Size: -1, Reader: atEOF{strings.NewReader("half"), cancel}, Overwrite: true}); err == nil {
		t.Error("应该失败")
	}
	srv.Close()
	dir, err := mem.OpenFile(context.Background(), "/", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if fis, _ := dir.Readdir(-1); len(fis) != 1 || fis[0].Name() != "a" || fis[0].Size() != 5 {
		t.Errorf("旧文件应该原样保留、没有别的文件：%v", fis)
	}
}

// noRename 不让改名。
type noRename struct{ xwebdav.FileSystem }

func (noRename) Rename(context.Context, string, string) error { return os.ErrPermission }

// 覆盖时服务器先删旧文件再改名：在这中间取消、改名失败，都要留下一份完整的内容。
func TestPutReplace(t *testing.T) {
	const tmp = ".lumibox-upload-"
	for _, c := range []struct {
		name string
		move func(w http.ResponseWriter, r *http.Request, h *xwebdav.Handler, cancel func()) // 怎么处理 MOVE
		want string                                                                          // 最后目录里有什么，临时文件只看前缀
		ok   bool
	}{
		{name: "改名时取消", want: "a=3", ok: true, move: func(w http.ResponseWriter, r *http.Request, h *xwebdav.Handler, cancel func()) {
			cancel()
			// 取消时要是会断开连接，服务器做到一半就停了：等一小会儿，让断开先发生。
			select {
			case <-r.Context().Done():
				h.FileSystem = noRename{h.FileSystem}
			case <-time.After(200 * time.Millisecond):
			}
			h.ServeHTTP(w, r)
		}},
		{name: "删了旧文件，改名失败", want: tmp + "=3", move: func(w http.ResponseWriter, r *http.Request, h *xwebdav.Handler, _ func()) {
			h.FileSystem = noRename{h.FileSystem}
			h.ServeHTTP(w, r)
		}},
		{name: "不让覆盖", want: "a=5", move: func(w http.ResponseWriter, _ *http.Request, _ *xwebdav.Handler, _ func()) {
			w.WriteHeader(http.StatusForbidden)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mem, locks := xwebdav.NewMemFS(), xwebdav.NewMemLS()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h := &xwebdav.Handler{FileSystem: mem, LockSystem: locks}
				if r.Method == "MOVE" && r.Header.Get("Overwrite") == "T" {
					c.move(w, r, h, cancel)
					return
				}
				h.ServeHTTP(w, r)
			}))
			defer srv.Close()
			w := &WebDAV{}
			if err := w.Init(context.Background(), testEnv{Config{Address: srv.URL}, srv.Client()}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Put(context.Background(), driver.Ref{Path: "/"}, driver.Upload{Name: "a", Size: 5, Reader: strings.NewReader("old..")}); err != nil {
				t.Fatal(err)
			}
			_, err := w.Put(ctx, driver.Ref{Path: "/"}, driver.Upload{Name: "a", Size: 3, Reader: strings.NewReader("new"), Overwrite: true})
			srv.Close() // 等服务器把手上的请求都做完
			dir, derr := mem.OpenFile(context.Background(), "/", os.O_RDONLY, 0)
			if derr != nil {
				t.Fatal(derr)
			}
			fis, _ := dir.Readdir(-1)
			var got []string
			left := ""
			for _, fi := range fis {
				show := fi.Name()
				if strings.HasPrefix(show, tmp) {
					left, show = show, tmp
				}
				got = append(got, fmt.Sprintf("%s=%d", show, fi.Size()))
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("目录里应该是 %q，得到 %q", c.want, got)
			}
			if (err == nil) != c.ok || left != "" && !strings.Contains(err.Error(), left) {
				t.Errorf("留下的是 %q，错误是 %v", left, err)
			}
		})
	}
}
