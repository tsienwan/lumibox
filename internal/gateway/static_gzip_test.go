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

func TestStaticGzip(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := settings.New(db)
	if err != nil {
		t.Fatal(err)
	}
	js := strings.Repeat("console.log('文件');\n", 200)
	web := fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>Lumibox</title></head>" + strings.Repeat("<div></div>", 100))},
		"assets/app-1.js":  {Data: []byte(js)},
		"assets/logo.png":  {Data: []byte(strings.Repeat("\x89PNG", 200))},
		"assets/tiny-2.js": {Data: []byte("x")},
		"favicon.svg":      {Data: []byte("<svg>" + strings.Repeat("<g/>", 100) + "</svg>")},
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

	w := get("/assets/app-1.js", "gzip, deflate, br")
	if w.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("脚本应该压缩发送：%v", w.Header())
	}
	if unzip(w.Body.Bytes()) != js {
		t.Fatal("解压后的内容和原文件不一致")
	}
	if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("缓存头不对：%v", w.Header())
	}

	// 不支持 gzip、明确拒绝 gzip、图片、压缩后不变小的文件：原样发送。
	for _, c := range []struct{ path, enc string }{
		{"/assets/app-1.js", ""},
		{"/assets/app-1.js", "gzip;q=0"},
		{"/assets/logo.png", "gzip"},
		{"/assets/tiny-2.js", "gzip"},
	} {
		w := get(c.path, c.enc)
		if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s（%q）不该压缩：%d %v", c.path, c.enc, w.Code, w.Header())
		}
	}

	// 不带哈希的图标：压缩，缓存一天。
	w = get("/favicon.svg", "gzip")
	if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Cache-Control") != "public, max-age=86400" {
		t.Fatalf("图标的压缩或缓存头不对：%v", w.Header())
	}

	// 单页应用的路由回退到页面外壳：压缩、不缓存，内容里注入了主题样式链接。
	w = get("/本地/照片", "gzip")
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
