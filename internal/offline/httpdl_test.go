package offline

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"report.pdf":            "report.pdf",
		"../../etc/passwd":      "passwd",
		`..\..\windows\win.ini`: "win.ini",
		"a/b/c.txt":             "c.txt",
		"..":                    "",
		".":                     "",
		" . ":                   "",
		"bad\x00na\x1fme?.txt":  "badname.txt",
		`a<b>c:d"e|f*g.txt`:     "abcdefg.txt",
		"CON":                   "_CON",
		"nul.txt":               "_nul.txt",
		"trailing. . ":          "trailing",
		"中文 文件.zip":             "中文 文件.zip",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
	long := sanitizeName(strings.Repeat("长", 200) + ".mkv")
	if len(long) > maxNameBytes || !strings.HasSuffix(long, ".mkv") {
		t.Errorf("长文件名没有截断好：%d 字节 %q", len(long), long[len(long)-8:])
	}
}

func newTestHTTP(cfg HTTPConfig) *HTTP {
	cfg.AllowPrivate = true // httptest 在 127.0.0.1 上
	return NewHTTP(cfg)
}

func TestHTTPDownload(t *testing.T) {
	ctx := context.Background()
	body := strings.Repeat("lumibox", 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl":
			w.Header().Set("Content-Disposition", `attachment; filename="../../evil.txt"`)
		case "/utf8":
			w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''%E6%8A%A5%E5%91%8A.txt`)
		case "/redirect":
			http.Redirect(w, r, "/files/plain.bin", http.StatusFound)
			return
		case "/loop":
			n, _ := strconv.Atoi(r.URL.Query().Get("n"))
			http.Redirect(w, r, "/loop?n="+strconv.Itoa(n+1), http.StatusFound)
			return
		case "/missing":
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()

	dir := t.TempDir()
	h := newTestHTTP(HTTPConfig{})
	if h.Slug() != "http" || h.Ready(ctx) != nil {
		t.Fatal("内置工具应该总是可用")
	}

	// Content-Disposition 里的路径穿越被清洗掉，文件落在下载目录里。
	id, err := h.Add(ctx, Source{URL: srv.URL + "/dl"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, h, id, func(s Status) bool { return s.State == Done || s.State == Failed })
	if st.State != Done || st.Total != int64(len(body)) || st.Done != st.Total || st.Dir != dir {
		t.Fatalf("完成后的状态：%+v", st)
	}
	if len(st.Files) != 1 || st.Files[0].Path != "evil.txt" || st.Files[0].Size != int64(len(body)) {
		t.Fatalf("文件：%+v", st.Files)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "evil.txt")); string(b) != body {
		t.Fatal("文件内容不对")
	}

	// 重名不覆盖。
	id2, _ := h.Add(ctx, Source{URL: srv.URL + "/dl", Name: "第二份"}, dir)
	st = waitStatus(t, h, id2, func(s Status) bool { return s.State == Done || s.State == Failed })
	if st.State != Done || st.Files[0].Path != "evil (1).txt" || st.Name != "第二份" {
		t.Fatalf("重名时的状态：%+v", st)
	}

	// filename* 和重定向后的地址。
	id3, _ := h.Add(ctx, Source{URL: srv.URL + "/utf8"}, dir)
	if st = waitStatus(t, h, id3, func(s Status) bool { return s.State != Waiting && s.State != Downloading }); st.Files[0].Path != "报告.txt" {
		t.Fatalf("filename*：%+v", st)
	}
	id4, _ := h.Add(ctx, Source{URL: srv.URL + "/redirect"}, dir)
	if st = waitStatus(t, h, id4, func(s Status) bool { return s.State != Waiting && s.State != Downloading }); st.State != Done || st.Files[0].Path != "plain.bin" {
		t.Fatalf("重定向：%+v", st)
	}

	// 重定向太多次。
	id5, _ := h.Add(ctx, Source{URL: srv.URL + "/loop"}, dir)
	if st = waitStatus(t, h, id5, func(s Status) bool { return s.State == Done || s.State == Failed }); st.State != Failed || !strings.Contains(st.Error, errTooManyRedirects.Error()) {
		t.Fatalf("重定向太多：%+v", st)
	}

	// 服务器返回 404。
	id6, _ := h.Add(ctx, Source{URL: srv.URL + "/missing"}, dir)
	if st = waitStatus(t, h, id6, func(s Status) bool { return s.State == Done || s.State == Failed }); st.State != Failed || !strings.Contains(st.Error, "404") {
		t.Fatalf("404：%+v", st)
	}

	// 大小上限：超过的文件失败，半截文件被删掉。
	small := newTestHTTP(HTTPConfig{MaxSize: 100})
	sdir := t.TempDir()
	id7, _ := small.Add(ctx, Source{URL: srv.URL + "/big.bin"}, sdir)
	if st = waitStatus(t, small, id7, func(s Status) bool { return s.State == Done || s.State == Failed }); st.State != Failed || st.Error != errTooLarge.Error() {
		t.Fatalf("超过上限：%+v", st)
	}
	if ents, _ := os.ReadDir(sdir); len(ents) != 0 {
		t.Fatalf("失败后不该留下文件：%v", ents)
	}

	// 删除任务并删除文件。
	if err := h.Remove(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("文件应该被删掉")
	}
	if _, err := h.Status(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后应该找不到，得到 %v", err)
	}
	// 只删任务不删文件。
	if err := h.Remove(ctx, id2, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil (1).txt")); err != nil {
		t.Fatal("不删文件时文件应该还在")
	}

	// 不支持的来源。
	for _, src := range []Source{{URL: "magnet:?xt=urn:btih:x"}, {Torrent: testTorrent()}, {URL: "file:///etc/passwd"}} {
		if _, err := h.Add(ctx, src, dir); err == nil {
			t.Errorf("%+v 应该被拒绝", src)
		}
	}
}

func TestHTTPCancel(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	dir := t.TempDir()
	h := newTestHTTP(HTTPConfig{})
	id, err := h.Add(ctx, Source{URL: srv.URL + "/slow.bin"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, h, id, func(s Status) bool { return s.Done > 0 })
	if st.State != Downloading || st.Total != 1000000 || st.Name != "slow.bin" {
		t.Fatalf("下载中的状态：%+v", st)
	}
	if err := h.Remove(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("取消后不该留下半截文件：%v", ents)
	}
}

func TestHTTPBlocksPrivate(t *testing.T) {
	ctx := context.Background()
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
	}))
	defer srv.Close()

	// 默认不允许连本机：拨号到 127.0.0.1 被拒。
	h := NewHTTP(HTTPConfig{})
	dir := t.TempDir()
	id, err := h.Add(ctx, Source{URL: srv.URL + "/a.bin"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, h, id, func(s Status) bool { return s.State == Done || s.State == Failed })
	if st.State != Failed || st.Error != errBlockedAddr.Error() {
		t.Fatalf("应该被拦截：%+v", st)
	}
	// 用主机名也一样（解析后检查的是最终 IP）。
	id, _ = h.Add(ctx, Source{URL: strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/a.bin"}, dir)
	if st = waitStatus(t, h, id, func(s Status) bool { return s.State == Done || s.State == Failed }); st.State != Failed || st.Error != errBlockedAddr.Error() {
		t.Fatalf("主机名也应该被拦截：%+v", st)
	}
	if hit {
		t.Fatal("请求不应该到达服务端")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("不该留下文件：%v", ents)
	}

	// 底层客户端直接返回 errBlockedAddr，任务系统可以据此给出明确的提示。
	pub := NewHTTP(HTTPConfig{})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if _, err := pub.client.Do(req); !errors.Is(err, errBlockedAddr) {
		t.Fatalf("应该是 errBlockedAddr，得到 %v", err)
	}
}

// 对方发完响应头、发了一点数据就不动了：超过 stallTimeout 没有新数据时任务失败，不会一直挂在“下载中”。
func TestHTTPStall(t *testing.T) {
	old := stallTimeout
	stallTimeout = 300 * time.Millisecond
	defer func() { stallTimeout = old }()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	dir := t.TempDir()
	h := newTestHTTP(HTTPConfig{})
	id, err := h.Add(context.Background(), Source{URL: srv.URL + "/stall.bin"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	st := waitStatus(t, h, id, func(s Status) bool { return s.State == Failed })
	if st.Error != errStalled.Error() {
		t.Fatalf("卡住的下载应该报“长时间没有数据”：%+v", st)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("失败后不该留下半截文件：%v", ents)
	}
}

// 下载途中任务目录可能被换成链接（目录所在的地方外部工具也能写，对方的服务器又能拖着不回）：
// 新建、删除文件都只能在原来那个目录里，不能跟着链接走到外面。
func TestHTTPStaysInDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上开着的目录不能改名，换不掉")
	}
	asked, reply := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-reply
		_, _ = io.WriteString(w, "内容")
	}))
	defer srv.Close()
	base := t.TempDir()
	dir, other := filepath.Join(base, "task-1"), filepath.Join(base, "别处")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h := NewHTTP(HTTPConfig{AllowPrivate: true})
	id, err := h.Add(context.Background(), Source{URL: srv.URL + "/x.db"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	<-asked
	if err := errors.Join(os.Rename(dir, dir+"-旧"), os.Symlink(other, dir)); err != nil {
		t.Fatal(err)
	}
	close(reply)
	if st := waitStatus(t, h, id, func(s Status) bool { return s.State == Done || s.State == Failed }); st.State != Done {
		t.Fatalf("应该照常下完：%+v", st)
	}
	if ents, _ := os.ReadDir(other); len(ents) != 0 {
		t.Fatalf("跟着链接写到外面去了：%v", ents)
	}
	if err := os.WriteFile(filepath.Join(other, "x.db"), []byte("别人的"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.Remove(context.Background(), id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, "x.db")); err != nil {
		t.Fatalf("跟着链接删到外面去了：%v", err)
	}

	// 一开始就是链接的不用。
	if _, err := h.Add(context.Background(), Source{URL: srv.URL + "/x.db"}, dir); err == nil {
		t.Fatal("任务目录是链接时不能往里下")
	}
}
