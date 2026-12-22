package gateway

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/store"
)

func TestStatic(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := settings.New(db)
	if err != nil {
		t.Fatal(err)
	}
	web := fstest.MapFS{
		"index.html":         {Data: []byte("<!doctype html><title>Lumibox</title></head>" + strings.Repeat("<div></div>", 100))},
		"assets/app-1.js":    {Data: []byte("plain js")},
		"assets/app-1.js.br": {Data: []byte("BR-JS")},
		"assets/app-1.js.gz": {Data: []byte("GZ-JS")},
		"assets/font.ttf":    {Data: []byte("plain ttf")},
		"assets/font.ttf.br": {Data: []byte("BR-TTF")},
		"assets/logo.png":    {Data: []byte("png")},
		"assets/tiny-2.js":   {Data: []byte("x")},
		"favicon.svg":        {Data: []byte("<svg></svg>")},
		"sw.js":              {Data: []byte("sw")},
		"favicon.svg.gz":     {Data: []byte("GZ-SVG")},
	}
	s := &Server{Deps: Deps{Static: web, Settings: st}}
	s.index, _ = web.ReadFile("index.html")
	s.gz.fsys = web
	get := func(path, enc string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if enc != "" {
			r.Header.Set("Accept-Encoding", enc)
		}
		w := httptest.NewRecorder()
		s.handleStatic(w, r)
		return w
	}
	unzip := func(b []byte) string {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		out, _ := io.ReadAll(zr)
		return string(out)
	}

	for _, c := range []struct{ path, accept, body, enc, ctype, cache string }{
		{"/assets/app-1.js", "gzip, deflate, br", "BR-JS", "br", "text/javascript", "immutable"},
		{"/assets/app-1.js", "gzip, deflate", "GZ-JS", "gzip", "text/javascript", "immutable"},
		{"/assets/app-1.js", "br;q=0, gzip", "GZ-JS", "gzip", "text/javascript", "immutable"},
		{"/assets/font.ttf", "gzip, br", "BR-TTF", "br", "font/ttf", "immutable"},
		// 不带哈希的图标缓存一天。
		{"/favicon.svg", "gzip, br", "GZ-SVG", "gzip", "image/svg+xml", "public, max-age=86400"},
		// 收推送的后台脚本换了版本要马上更新。
		{"/sw.js", "", "sw", "", "text/javascript", "no-cache"},
		// 不支持、明确拒绝、没有压缩版的：原样发送。
		{"/assets/app-1.js", "", "plain js", "", "", "immutable"},
		{"/assets/app-1.js", "br;q=0.0, gzip;q=0", "plain js", "", "", "immutable"},
		{"/assets/logo.png", "gzip, br", "png", "", "image/png", "immutable"},
		{"/assets/tiny-2.js", "gzip, br", "x", "", "", "immutable"},
	} {
		w := get(c.path, c.accept)
		h := w.Header()
		if w.Code != http.StatusOK || w.Body.String() != c.body || h.Get("Content-Encoding") != c.enc ||
			!strings.HasPrefix(h.Get("Content-Type"), c.ctype) || !strings.Contains(h.Get("Cache-Control"), c.cache) {
			t.Errorf("%s（%q）：%d %q %v", c.path, c.accept, w.Code, w.Body, h)
		}
		if (h.Get("Vary") == "Accept-Encoding") != !strings.HasSuffix(c.path, ".png") {
			t.Errorf("%s（%q）的 Vary 不对：%q", c.path, c.accept, h.Get("Vary"))
		}
	}
	// 要一段的请求不能发压缩版。
	r := httptest.NewRequest(http.MethodGet, "/assets/app-1.js", nil)
	r.Header.Set("Accept-Encoding", "br")
	r.Header.Set("Range", "bytes=0-4")
	rec := httptest.NewRecorder()
	s.handleStatic(rec, r)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "plain" || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("范围请求：%d %q %v", rec.Code, rec.Body, rec.Header())
	}

	// 单页应用的路由回退到页面外壳：压缩、不缓存，内容里注入了主题样式链接。
	w := get("/本地/照片", "gzip")
	if w.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("页面应该压缩并且不缓存：%v", w.Header())
	}
	if !strings.Contains(unzip(w.Body.Bytes()), "/theme.css?v=") {
		t.Fatal("页面外壳里应该有主题样式链接")
	}
	if w := get("/本地/照片", ""); w.Header().Get("Content-Encoding") != "" || !strings.Contains(w.Body.String(), "/theme.css?v=") {
		t.Fatal("不支持 gzip 时页面原样发送")
	}
}
