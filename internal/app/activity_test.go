package app

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/auth"
)

type actRow struct {
	user, via, client, ip, action, detail string
	targets                               []string
	n                                     int
}

func (g *gwEnv) activity(c *client, query string) []actRow {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/admin/activity"+query, nil)
	if code != 200 {
		g.t.Fatalf("读取操作记录失败：%d %v", code, out)
	}
	rows := []actRow{}
	for _, x := range out["items"].([]any) {
		m := x.(map[string]any)
		s := func(k string) string { v, _ := m[k].(string); return v }
		r := actRow{user: s("user"), via: s("via"), client: s("client"), ip: s("ip"), action: s("action"), detail: s("detail"), n: int(m["n"].(float64))}
		for _, t := range m["targets"].([]any) {
			r.targets = append(r.targets, t.(string))
		}
		rows = append(rows, r)
	}
	return rows
}

// 网页、API 令牌、AI 工具、WebDAV 上做的事都要记下来，并且记录里不出现任何密码、令牌和分享链接。
func TestActivityCoversEveryEntrance(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	anon := newClient(t, g.ts.URL)
	anon.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "wrong-pass-1"})
	anon.do("POST", "/api/v1/auth/login", map[string]string{"name": "typed-password-here", "password": "x"}) // 把密码填进了用户名
	admin := g.login("admin")

	do := func(method, p string, body any) map[string]any {
		t.Helper()
		code, out := admin.do(method, p, body)
		if code != 200 {
			t.Fatalf("%s %s：%d %v", method, p, code, out)
		}
		return out
	}
	do("POST", "/api/v1/fs/mkdir", map[string]any{"path": "/甲", "name": "新"})
	for _, n := range []string{"1.txt", "2.txt"} {
		g.put("/甲/新", n, n)
	}
	do("POST", "/api/v1/fs/rename", map[string]any{"path": "/甲/新/1.txt", "name": "一.txt"})
	do("POST", "/api/v1/fs/remove", map[string]any{"paths": []string{"/甲/新/2.txt"}})
	g.runTask(admin, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/新"}, "dst": "/乙"})
	sh := do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/新"}, "password": "share-pass-1", "allow_download": true})
	do("PUT", "/api/v1/admin/settings/activity", map[string]any{"days": 90})
	tok := do("POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "脚本", "paths": []string{"/甲"}})["token"].(string)
	app := do("POST", "/api/v1/me/app-passwords", map[string]any{"name": "手机", "paths": []string{"/甲"}})["password"].(string)
	do("POST", "/api/v1/admin/users", map[string]any{"name": "carol", "password": "carol-pass-1", "role": "user", "root": "/"})

	send := func(method, p, body string, auth func(*http.Request)) int {
		t.Helper()
		req, _ := http.NewRequest(method, g.ts.URL+p, strings.NewReader(body))
		auth(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	bearer := func(v string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+v) }
	}
	basic := func(v string) func(*http.Request) { return func(r *http.Request) { r.SetBasicAuth("admin", v) } }
	dir := "/api/v1/fs/upload?dir=" + url.QueryEscape("/甲/新")
	for _, n := range []string{"a.txt", "b.txt", "c.txt"} {
		if code := send("PUT", dir+"&name="+n, "x", bearer(tok)); code != 200 {
			t.Fatalf("令牌上传失败：%d", code)
		}
	}
	if code := send("POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete","arguments":{"paths":["/甲/新/a.txt"]}}}`, bearer(tok)); code != 200 {
		t.Fatalf("AI 工具调用失败：%d", code)
	}
	if code := send("PUT", "/dav/"+url.PathEscape("甲")+"/dav.txt", "x", basic(app)); code/100 != 2 {
		t.Fatalf("WebDAV 上传失败：%d", code)
	}
	send("DELETE", "/dav/"+url.PathEscape("甲")+"/dav.txt", "", basic(app))
	send("GET", "/dav/", "", basic("00000000000000000000000000000000"))
	send("GET", "/api/v1/fs/list?path=/", "", bearer("lbx_00000000000000000000000000000000"))

	// 从旧到新比对。
	want := []actRow{
		{user: "admin", via: "web", action: "auth.fail", detail: "password"},
		{via: "web", action: "auth.fail", detail: "name"},
		{user: "admin", via: "web", action: "auth.login"},
		{user: "admin", via: "web", action: "file.mkdir", targets: []string{"/甲/新"}},
		{user: "admin", via: "web", action: "file.rename", targets: []string{"/甲/新/1.txt"}, detail: "一.txt"},
		{user: "admin", via: "web", action: "file.trash", targets: []string{"/甲/新/2.txt"}},
		{user: "admin", via: "web", action: "file.copy", targets: []string{"/甲/新"}, detail: "/乙"},
		{user: "admin", via: "web", action: "share.create", targets: []string{"/甲/新"}},
		{user: "admin", via: "web", action: "setting.save", targets: []string{"activity"}},
		{user: "admin", via: "web", action: "auth.token_add", targets: []string{"脚本"}},
		{user: "admin", via: "web", action: "auth.app_add", targets: []string{"手机"}},
		{user: "admin", via: "web", action: "user.create", targets: []string{"carol"}},
		{user: "admin", via: "token", client: "脚本", action: "file.upload", targets: []string{"/甲/新/a.txt", "/甲/新/b.txt", "/甲/新/c.txt"}, n: 3},
		{user: "admin", via: "mcp", client: "脚本", action: "file.trash", targets: []string{"/甲/新/a.txt"}},
		{user: "admin", via: "webdav", client: "手机", action: "file.upload", targets: []string{"/甲/dav.txt"}},
		{user: "admin", via: "webdav", client: "手机", action: "file.trash", targets: []string{"/甲/dav.txt"}},
		{user: "admin", via: "webdav", action: "auth.fail", detail: "app"},
		{via: "token", action: "auth.fail", detail: "token"},
	}
	got := g.activity(admin, "")
	if len(got) != len(want) {
		t.Fatalf("要 %d 条，得到 %d 条：%+v", len(want), len(got), got)
	}
	for i, w := range want {
		r := got[len(got)-1-i]
		w.n, w.ip = max(w.n, 1), "127.0.0.1"
		if r.user != w.user || r.via != w.via || r.client != w.client || r.ip != w.ip || r.action != w.action || r.detail != w.detail || r.n != w.n ||
			strings.Join(r.targets, "|") != strings.Join(w.targets, "|") {
			t.Errorf("第 %d 条不对：\n得到 %+v\n要   %+v", i+1, r, w)
		}
	}

	// 整张表里不能有密码、令牌和分享链接。
	var dump string
	if err := g.db.QueryRow(`SELECT group_concat(user_name || ' ' || client || ' ' || target || ' ' || detail, char(10)) FROM events`).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"password1", "wrong-pass-1", "typed-password-here", "share-pass-1", "carol-pass-1", tok, app, sh["id"].(string)} {
		if strings.Contains(dump, secret) {
			t.Errorf("操作记录里出现了不该记的内容：%s", secret)
		}
	}

	// 筛选；只有管理员能看，令牌不能看。
	if r := g.activity(admin, "?group=file&q=dav"); len(r) != 2 {
		t.Errorf("筛选不对：%+v", r)
	}
	if r := g.activity(admin, "?user=0"); len(r) != 2 {
		t.Errorf("没有账号的该有 2 条：%+v", r)
	}
	if code, _ := admin.do("GET", "/api/v1/admin/activity?group=x", nil); code != 400 {
		t.Errorf("没有的分类该报错：%d", code)
	}
	if code, _ := g.login("bob").do("GET", "/api/v1/admin/activity", nil); code != 403 {
		t.Errorf("普通用户不能看操作记录：%d", code)
	}
	if code := send("GET", "/api/v1/admin/activity", "", bearer(tok)); code != 403 {
		t.Errorf("API 令牌不能看操作记录：%d", code)
	}
}

// 没做成的不记；开了两步验证的，输完动态码才算登录。
func TestActivitySkipsFailures(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	admin.do("POST", "/api/v1/fs/rename", map[string]any{"path": "/甲/没有.txt", "name": "x.txt"})
	admin.do("POST", "/api/v1/fs/remove", map[string]any{"paths": []string{"/甲/没有.txt"}})
	admin.do("PUT", "/api/v1/admin/settings/activity", map[string]any{"days": -1})
	admin.do("POST", "/api/v1/fs/trash/purge", map[string]any{"ids": []int{999}})
	if r := g.activity(admin, ""); len(r) != 1 || r[0].action != "auth.login" {
		t.Fatalf("只该有登录这一条：%+v", r)
	}
	if _, err := g.db.Exec(`INSERT INTO totp(user_id, enabled_at) VALUES (1, 1)`); err != nil {
		t.Fatal(err)
	}
	if code, out := newClient(t, g.ts.URL).do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"}); code != 200 || out["ticket"] == nil {
		t.Fatalf("该要求两步验证：%d %v", code, out)
	}
	if r := g.activity(admin, ""); len(r) != 1 {
		t.Fatalf("还没输动态码，不该记成登录：%+v", r)
	}
}
