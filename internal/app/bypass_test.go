package app

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 换一条路去拿本来不给的东西：每个用例都从 HTTP 接口走一遍。

// get 直接取一个地址，返回状态码、响应头和内容。
func (c *client) get(p string) (int, http.Header, string) {
	c.t.Helper()
	res, err := c.c.Get(c.base + p)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

func escaped(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// davAs 用一个能读写全部目录的应用密码发 WebDAV 请求；to 是移动、复制的目标，不需要时留空。
func (g *gwEnv) davAs(u *auth.User) func(method, p, to string) (int, http.Header, string) {
	g.t.Helper()
	pwd, _, err := g.auth.CreateAppPassword(u, "dav", []string{"/"}, false)
	if err != nil {
		g.t.Fatal(err)
	}
	return func(method, p, to string) (int, http.Header, string) {
		g.t.Helper()
		req, _ := http.NewRequest(method, g.ts.URL+"/dav"+escaped(p), nil)
		if to != "" {
			req.Header.Set("Destination", g.ts.URL+"/dav"+escaped(to))
		}
		req.SetBasicAuth(u.Name, pwd)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			g.t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header, string(b)
	}
}

// 用浏览器直接打开 WebDAV 地址里的网页文件：放进沙箱并且只下载，脚本不能以本站的身份运行。
func TestWebDAVInBrowser(t *testing.T) {
	g := newGW(t)
	bob := g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.WebDAV)
	dav := g.davAs(bob)
	page := "<script>alert(1)</script>"
	for _, name := range []string{"x.html", "x.svg", "x.xhtml", "x.xml", "无后缀"} {
		g.put("/甲", name, page)
		for _, m := range []string{"GET", "HEAD"} {
			code, h, body := dav(m, "/甲/"+name, "")
			if code != 200 || m == "GET" && body != page {
				t.Fatalf("%s %s 应该照常读得到：%d %q", m, name, code, body)
			}
			if csp := h.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox;") || strings.Contains(csp, "allow-scripts") ||
				h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
				t.Errorf("%s %s 没有放进沙箱：%v", m, name, h)
			}
		}
	}
	if code, h, body := dav("PROPFIND", "/甲/", ""); code != 207 || h.Get("Content-Disposition") != "" || !strings.Contains(body, "text/html") {
		t.Errorf("列目录的回复不该变：%d %v", code, h)
	}
	if code, h, _ := dav("GET", "/甲/没有.html", ""); code != 404 || h.Get("Content-Disposition") != "" {
		t.Errorf("报错的文字应该直接显示，不是下载：%d %v", code, h)
	}

	// 网页自己的预览照旧：能直接看的还是直接看，网页文件还是下载，策略不变。
	g.put("/甲", "a.pdf", "%PDF-")
	g.put("/甲", "v.mp4", "video")
	c := g.login("bob")
	const csp = "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'"
	for _, x := range [][3]string{{"a.pdf", "application/pdf", "inline"}, {"v.mp4", "video/mp4", "inline"}, {"x.html", "application/octet-stream", "attachment"}} {
		for _, pre := range []string{"/d", "/p"} {
			code, h, _ := c.get(pre + escaped("/甲/"+x[0]))
			if code != 200 || h.Get("Content-Type") != x[1] || !strings.HasPrefix(h.Get("Content-Disposition"), x[2]+";") ||
				h.Get("Content-Security-Policy") != csp || h.Get("X-Frame-Options") != "SAMEORIGIN" {
				t.Errorf("%s/%s 的响应头变了：%d %v", pre, x[0], code, h)
			}
		}
	}
	// 没有自己设策略的回复（例如找不到文件）也在沙箱里。
	if _, h, _ := c.get("/d" + escaped("/甲/没有.html")); !strings.HasPrefix(h.Get("Content-Security-Policy"), "sandbox;") {
		t.Errorf("用户文件的地址没有默认的沙箱策略：%v", h)
	}
}
