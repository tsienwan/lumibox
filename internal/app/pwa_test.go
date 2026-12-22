package app

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// 应用说明里有站点名和图标：没登录拿不到，登录页的外壳里也不带它的地址。
func TestManifest(t *testing.T) {
	g := newGW(t)
	anon, admin := newClient(t, g.ts.URL), g.login("admin")
	if code, _ := anon.do("GET", "/api/v1/manifest", nil); code != 401 {
		t.Fatalf("没登录不应该拿到应用说明：%d", code)
	}
	code, out := admin.do("GET", "/api/v1/manifest", nil)
	if code != 200 || out["name"] != "Lumibox" || out["display"] != "standalone" || len(out["icons"].([]any)) != 4 {
		t.Fatalf("应用说明：%d %v", code, out)
	}
	st := out["share_target"].(map[string]any)
	if st["action"] != "/@share-in" || st["method"] != "POST" || st["enctype"] != "multipart/form-data" {
		t.Fatalf("系统分享：%v", st)
	}
	if code, out := admin.do("PUT", "/api/v1/admin/settings/site", map[string]string{"title": "我家的相册", "welcome": "", "custom_css": ""}); code != 200 {
		t.Fatalf("改站点名：%d %v", code, out)
	}
	if _, out = admin.do("GET", "/api/v1/manifest", nil); out["name"] != "我家的相册" {
		t.Fatalf("设了站点名就用站点名：%v", out["name"])
	}

	// service worker 不在时文件会直接发到服务器：不收，让页面说明一下。
	anon.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := anon.c.Post(g.ts.URL+"/@share-in", "multipart/form-data; boundary=x", strings.NewReader("--x--"))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.StatusCode != 303 || res.Header.Get("Location") != "/@share-in" {
		t.Fatalf("应该转到页面：%d %s", res.StatusCode, res.Header.Get("Location"))
	}
}
