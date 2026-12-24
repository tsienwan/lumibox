package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// bearer 用一个 API 令牌发请求，返回状态码和内容。
func (g *gwEnv) bearer(tok, method, p, body string) (int, string) {
	g.t.Helper()
	req, _ := http.NewRequest(method, g.ts.URL+p, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// tools 列出一个 API 令牌在 MCP 里能用的工具；令牌无效时为空。
func (g *gwEnv) tools(tok string) []string {
	g.t.Helper()
	_, raw := g.bearer(tok, "POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var out struct {
		Result struct{ Tools []struct{ Name string } }
	}
	json.Unmarshal([]byte(raw), &out)
	names := []string{}
	for _, t := range out.Result.Tools {
		names = append(names, t.Name)
	}
	return names
}

// must 发一个应该成功的请求，返回回复里的 item。
func must(c *client, method, p string, body any) (item, out map[string]any) {
	c.t.Helper()
	code, out := c.do(method, p, body)
	if code != 200 {
		c.t.Fatalf("%s %s 应该成功：%d %v", method, p, code, out)
	}
	item, _ = out["item"].(map[string]any)
	return item, out
}

func credURL(kind string, item map[string]any) string {
	return "/api/v1/me/" + kind + "/" + fmt.Sprint(int64(item["id"].(float64)))
}

// 令牌建好以后能改：下一个请求就按新的权限，令牌本身不变；放宽要刚验证过身份。
func TestEditAPIToken(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	list := func(p string) string { return "/api/v1/fs/list?path=" + url.QueryEscape(p) }
	mkdir := func(tok, name string) int {
		code, _ := g.bearer(tok, "POST", "/api/v1/fs/mkdir", `{"path":"/甲","name":"`+name+`"}`)
		return code
	}
	get := func(tok, p string) int { code, _ := g.bearer(tok, "GET", p, ""); return code }
	const site = "/api/v1/admin/settings/site"

	item, out := must(admin, "POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "脚本", "paths": []string{"/"}, "allow_settings": true})
	tok, at := out["token"].(string), credURL("mcp-tokens", item)
	if mkdir(tok, "一") != 200 || get(tok, list("/乙")) != 200 || get(tok, site) != 200 || !slices.Contains(g.tools(tok), "update_settings") {
		t.Fatal("改之前应该什么都能做")
	}

	// 收紧：限定目录、只读。只读和“允许修改设置”不能同时有。
	tight := map[string]any{"name": " 只看甲 ", "paths": []string{"/甲/一", "/甲", "/甲"}, "read_only": true, "allow_settings": true}
	now, out := must(admin, "PUT", at, tight)
	if fmt.Sprint(now["paths"]) != "[/甲]" || now["read_only"] != true || now["allow_settings"] != false || now["name"] != "只看甲" ||
		now["prefix"] != item["prefix"] || now["expires_at"] != item["expires_at"] {
		t.Fatalf("改完的样子不对：%v", now)
	}
	if out["token"] != nil || strings.Contains(fmt.Sprint(out), tok) {
		t.Fatal("修改的回复里不能有令牌")
	}
	if a, b, c, d := get(tok, list("/甲")), get(tok, list("/乙")), mkdir(tok, "二"), get(tok, site); a != 200 || b != 403 || c != 403 || d != 403 {
		t.Fatalf("收紧之后旧权限应该立即失效：%d %d %d %d", a, b, c, d)
	}
	if l := g.tools(tok); !slices.Contains(l, "list_directory") || slices.Contains(l, "write_file") || slices.Contains(l, "update_settings") {
		t.Fatalf("MCP 也要马上按新权限：%v", l)
	}
	if item, _ := must(admin, "POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "新建也一样", "paths": []string{"/"}, "read_only": true, "allow_settings": true}); item["allow_settings"] != false {
		t.Fatal("新建只读令牌时也不能带设置权限")
	}

	// 过了一段时间没验证身份：不能改，令牌还是原来的权限；验证之后可以放宽，令牌不用换。
	loose := map[string]any{"name": "只看甲", "paths": []string{"/甲", "/乙"}, "read_only": false, "allow_settings": true}
	if _, err := g.db.Exec(`UPDATE sessions SET verified_at = verified_at - 3600`); err != nil {
		t.Fatal(err)
	}
	if code, out := admin.do("PUT", at, loose); code != 403 || errCode(out) != "reauth_required" {
		t.Fatalf("放宽权限应该先验证身份：%d %v", code, out)
	}
	if get(tok, list("/乙")) != 403 || mkdir(tok, "三") != 403 {
		t.Fatal("没验证身份时不能放宽")
	}
	must(admin, "POST", "/api/v1/auth/reauth", map[string]string{"password": "password1"})
	must(admin, "PUT", at, loose)
	if get(tok, list("/乙")) != 200 || mkdir(tok, "四") != 200 || get(tok, site) != 200 {
		t.Fatal("放宽之后应该马上能用")
	}

	// 令牌自己不能改令牌；别人的、不存在的都是 404，而且没被动过。
	if code, out := g.bearer(tok, "PUT", at, `{"name":"x","paths":["/"],"read_only":false}`); code != 403 || !strings.Contains(out, "token_not_allowed") {
		t.Fatalf("API 令牌不能改令牌：%d %s", code, out)
	}
	g.user("bob", "/甲")
	bob := g.login("bob")
	for _, p := range []string{at, "/api/v1/me/mcp-tokens/9999"} {
		if code, out := bob.do("PUT", p, map[string]any{"name": "x", "paths": []string{"/"}, "read_only": false}); code != 404 || errCode(out) != "not_found" {
			t.Fatalf("%s 不是自己的，该回 404：%d %v", p, code, out)
		}
	}
	if l, _ := g.auth.ListMCPTokens(g.admin.ID); l[0].Name != "只看甲" || len(l[0].Paths) != 2 {
		t.Fatalf("别人的令牌不该被改动：%+v", l[0])
	}
	// 普通用户改不出设置权限；目录按他看到的路径算，出不了自己的根目录。
	mine, _ := must(bob, "POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "鲍勃", "paths": []string{"/"}})
	if now, _ := must(bob, "PUT", credURL("mcp-tokens", mine), map[string]any{"name": "鲍勃", "paths": []string{"/一"}, "read_only": false, "allow_settings": true}); now["allow_settings"] != false || fmt.Sprint(now["paths"]) != "[/一]" {
		t.Fatalf("普通用户的令牌不能有设置权限：%v", now)
	}
	bobs, _ := g.auth.UserByName("bob")
	if l, _ := g.auth.ListMCPTokens(bobs.ID); fmt.Sprint(l[0].Paths) != "[/甲/一]" {
		t.Fatalf("目录应该存成全局路径：%v", l[0].Paths)
	}

	// 填得不对的和新建时一样拒绝；目录漏填不能当成全部目录。
	many := []string{}
	for i := range 21 {
		many = append(many, fmt.Sprint("/", i))
	}
	for name, b := range map[string]map[string]any{
		"没有名字": {"name": " ", "paths": []string{"/"}}, "名字太长": {"name": strings.Repeat("长", 41), "paths": []string{"/"}},
		"没给目录": {"name": "x"}, "目录不以斜杠开头": {"name": "x", "paths": []string{"甲"}}, "目录太多": {"name": "x", "paths": many},
		"有效期已经过了": {"name": "x", "paths": []string{"/"}, "expires_at": time.Now().Unix() - 60}, "多出来的字段": {"name": "x", "paths": []string{"/"}, "token": "x"},
	} {
		b["read_only"] = false // 这里只看各自说的那一项；漏填只读见 TestEditNeedsReadOnly
		if code, out := admin.do("PUT", at, b); code != 400 {
			t.Errorf("%s应该被拒绝：%d %v", name, code, out)
		}
	}
	if l, _ := g.auth.ListMCPTokens(g.admin.ID); l[0].Name != "只看甲" || len(l[0].Paths) != 2 {
		t.Fatalf("被拒绝的修改不该留下痕迹：%+v", l[0])
	}
}

// 库里两个都记着的令牌（以前的接口会照样存下）按只读算：HTTP 接口和 MCP 一样，设置读都不能读。
func TestReadOnlyTokenHasNoSettings(t *testing.T) {
	g := newGW(t)
	_, out := must(g.login("admin"), "POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "脚本", "paths": []string{"/"}, "allow_settings": true})
	tok := out["token"].(string)
	can := func() (http, mcp bool) {
		code, _ := g.bearer(tok, "GET", "/api/v1/admin/settings/site", "")
		return code == 200, slices.Contains(g.tools(tok), "get_settings")
	}
	if a, b := can(); !a || !b {
		t.Fatalf("允许修改设置的令牌应该能读设置：%v %v", a, b)
	}
	if _, err := g.db.Exec(`UPDATE mcp_tokens SET read_only = 1, allow_settings = 1`); err != nil {
		t.Fatal(err)
	}
	if a, b := can(); a || b {
		t.Fatalf("只读令牌不该能读设置：%v %v", a, b)
	}
}

// 有效期默认保持不变；过期的令牌续上以后，原来的令牌接着能用。
func TestRenewAPIToken(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	exp := time.Now().Unix() + 3600
	item, out := must(admin, "POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "脚本", "paths": []string{"/"}, "expires_at": exp})
	tok, at := out["token"].(string), credURL("mcp-tokens", item)
	works := func() bool { code, _ := g.bearer(tok, "GET", "/api/v1/token", ""); return code == 200 }
	put := func(name string, exp any) float64 {
		t.Helper()
		b := map[string]any{"name": name, "paths": []string{"/"}, "read_only": false}
		if exp != nil {
			b["expires_at"] = exp
		}
		now, _ := must(admin, "PUT", at, b)
		return now["expires_at"].(float64)
	}
	if got := put("改个名字", nil); int64(got) != exp || !works() {
		t.Fatalf("没给有效期应该保持不变：%v", got)
	}
	past := time.Now().Unix() - 60
	g.db.Exec(`UPDATE mcp_tokens SET expires_at = ?`, past)
	if works() {
		t.Fatal("过期的令牌不该能用")
	}
	if got := put("过期了也能改名", nil); int64(got) != past || works() {
		t.Fatalf("只改名字不能让过期的令牌活过来：%v", got)
	}
	if got := put("续上", exp+60); int64(got) != exp+60 || !works() {
		t.Fatalf("重新给一段时间之后应该能接着用：%v", got)
	}
	if got := put("续上", 0); got != 0 || !works() {
		t.Fatalf("应该能改成不过期：%v", got)
	}
	must(admin, "DELETE", at, nil)
	if code, _ := admin.do("PUT", at, map[string]any{"name": "x", "paths": []string{"/"}, "read_only": false}); code != 404 || works() {
		t.Fatalf("吊销了的不能靠修改救回来：%d", code)
	}
}

// 应用密码也能改，WebDAV 的下一个请求就按新的权限。
func TestEditAppPassword(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	item, out := must(admin, "POST", "/api/v1/me/app-passwords", map[string]any{"name": "手机", "paths": []string{"/"}})
	pwd, at := out["password"].(string), credURL("app-passwords", item)
	dav := func(method, p string) int {
		t.Helper()
		body := "" // 列目录不带内容
		if method == "PUT" {
			body = "x"
		}
		req, _ := http.NewRequest(method, g.ts.URL+"/dav"+escaped(p), strings.NewReader(body))
		req.SetBasicAuth("admin", pwd)
		req.Header.Set("Depth", "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if a, b := dav("PUT", "/乙/x.txt"), dav("PROPFIND", "/乙"); a/100 != 2 || b != 207 {
		t.Fatalf("改之前应该都能用：%d %d", a, b)
	}
	now, out := must(admin, "PUT", at, map[string]any{"name": "平板", "paths": []string{"/甲"}, "read_only": true})
	if now["name"] != "平板" || now["read_only"] != true || fmt.Sprint(now["paths"]) != "[/甲]" || now["prefix"] != item["prefix"] || strings.Contains(fmt.Sprint(out), pwd) {
		t.Fatalf("改完的样子不对：%v", out)
	}
	if a, b, c := dav("PROPFIND", "/甲"), dav("PROPFIND", "/乙"), dav("PUT", "/甲/y.txt"); a != 207 || b/100 != 4 || c/100 != 4 {
		t.Fatalf("旧权限应该立即失效：%d %d %d", a, b, c)
	}

	g.user("bob", "/")
	if code, _ := g.login("bob").do("PUT", at, map[string]any{"name": "x", "paths": []string{"/"}, "read_only": false}); code != 404 {
		t.Fatalf("别人的应用密码不能改：%d", code)
	}
	if code, _ := admin.do("PUT", at, map[string]any{"name": "x", "read_only": true}); code != 400 {
		t.Fatalf("目录漏填不能当成全部目录：%d", code)
	}
	g.db.Exec(`UPDATE sessions SET verified_at = verified_at - 3600`)
	if code, out := admin.do("PUT", at, map[string]any{"name": "平板", "paths": []string{"/"}, "read_only": false}); code != 403 || errCode(out) != "reauth_required" {
		t.Fatalf("放宽权限应该先验证身份：%d %v", code, out)
	}
	if dav("PROPFIND", "/乙")/100 != 4 {
		t.Fatal("没验证身份时不能放宽")
	}
}

// 修改时漏了 read_only 要报错：当成“不是只读”的话，只想改个名字的脚本就把只读的放开了。
func TestEditNeedsReadOnly(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	for _, kind := range []string{"mcp-tokens", "app-passwords"} {
		item, _ := must(admin, "POST", "/api/v1/me/"+kind, map[string]any{"name": "只看看", "paths": []string{"/甲"}, "read_only": true})
		at := credURL(kind, item)
		for _, body := range []string{`{"name":"新名字","paths":["/甲"]}`, `{"name":"新名字","paths":["/甲"],"read_only":null}`} {
			code, out := admin.do("PUT", at, body)
			if msg := fmt.Sprint(out["error"]); code != 400 || !strings.Contains(msg, "read_only") {
				t.Errorf("%s %s 应该被拒绝，并说明漏了什么：%d %v", kind, body, code, out)
			}
		}
		if now, _ := must(admin, "PUT", at, map[string]any{"name": "新名字", "paths": []string{"/甲"}, "read_only": true}); now["name"] != "新名字" || now["read_only"] != true {
			t.Errorf("%s 写明了应该能改：%v", kind, now)
		}
	}
}

// 管理员改过用户的根目录以后，凭据里存的目录和根目录对不上了：显示的是真正进得去的部分，
// 照着显示的交回来、只改名字，存着的目录和能打开的地方都不变。应用密码和 API 令牌一样。
func TestEditCredentialAfterRootChange(t *testing.T) {
	g := newGW(t)
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.WebDAV)
	for _, d := range [][2]string{{"/甲", "小王"}, {"/甲", "小王二"}, {"/甲/小王", "照片"}, {"/甲/小王", "文档"}, {"/甲/小王二", "照片"}} {
		g.fs.Mkdir(g.ctx, d[0], d[1])
	}
	for n, c := range []struct {
		name       string
		root       string // 建凭据时的根目录
		paths      []string
		now        string // 之后改成的根目录
		stored     string // 存着的（全局路径），只改名字时不变
		shown      string // 改过根目录以后列表和窗口里显示的
		open, shut []string
	}{
		{"根目录改小，原来是全部目录", "/甲", []string{"/"}, "/甲/小王", "[/甲]", "[/]", []string{"/", "/照片", "/文档"}, nil},
		{"根目录改小，还在里面", "/甲", []string{"/小王/照片"}, "/甲/小王", "[/甲/小王/照片]", "[/照片]", []string{"/照片"}, []string{"/文档"}},
		{"根目录改小，一部分在外面", "/甲", []string{"/小王/照片", "/小王二"}, "/甲/小王", "[/甲/小王/照片 /甲/小王二]", "[/照片]", []string{"/照片"}, []string{"/文档"}},
		{"根目录改大", "/甲/小王", []string{"/"}, "/甲", "[/甲/小王]", "[/小王]", []string{"/小王", "/小王/照片"}, []string{"/小王二", "/小王二/照片"}},
		{"换成名字更短的兄弟目录", "/甲/小王二", []string{"/", "/照片"}, "/甲/小王", "[/甲/小王二]", "[]", nil, []string{"/", "/照片", "/文档"}},
	} {
		for _, kind := range []string{"mcp-tokens", "app-passwords"} {
			t.Run(c.name+"/"+kind, func(t *testing.T) {
				who := fmt.Sprint("u", n, kind[:3])
				u := g.user(who, c.root)
				item, out := must(g.login(who), "POST", "/api/v1/me/"+kind, map[string]any{"name": "旧名字", "paths": c.paths})
				u, err := g.auth.SaveUser(g.admin, u.ID, auth.UserInput{Name: who, Role: auth.RoleUser, Root: c.now})
				if err != nil {
					t.Fatal(err)
				}
				bob, at := g.login(who), credURL(kind, item)
				opens := func(p string) bool {
					t.Helper()
					if tok, ok := out["token"].(string); ok {
						code, _ := g.bearer(tok, "GET", "/api/v1/fs/list?path="+url.QueryEscape(p), "")
						return code == 200
					}
					req, _ := http.NewRequest("PROPFIND", g.ts.URL+"/dav"+escaped(p), nil)
					req.SetBasicAuth(who, out["password"].(string))
					req.Header.Set("Depth", "1")
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					resp.Body.Close()
					return resp.StatusCode == 207
				}
				check := func(when, name, stored, shown string, open, shut []string) {
					t.Helper()
					gotName, got := "", []string{}
					if kind == "mcp-tokens" {
						l, _ := g.auth.ListMCPTokens(u.ID)
						gotName, got = l[0].Name, l[0].Paths
					} else {
						l, _ := g.auth.ListAppPasswords(u.ID)
						gotName, got = l[0].Name, l[0].Paths
					}
					if gotName != name || fmt.Sprint(got) != stored {
						t.Errorf("%s：存着的是 %s %v，应为 %s %s", when, gotName, got, name, stored)
					}
					if p := fmt.Sprint(credPaths(bob, kind)); p != shown {
						t.Errorf("%s：显示的是 %s，应为 %s", when, p, shown)
					}
					for _, p := range open {
						if !opens(p) {
							t.Errorf("%s：应该能打开 %s", when, p)
						}
					}
					for _, p := range shut {
						if opens(p) {
							t.Errorf("%s：不该能打开 %s", when, p)
						}
					}
				}
				check("改了根目录", "旧名字", c.stored, c.shown, c.open, c.shut)
				rename := map[string]any{"name": "新名字", "paths": credPaths(bob, kind), "read_only": false}
				if c.shown == "[]" { // 一个都进不去：要重新选目录，不能当成全部目录
					if code, out := bob.do("PUT", at, rename); code != 400 {
						t.Fatalf("没有目录应该被拒绝：%d %v", code, out)
					}
					check("没改成", "旧名字", c.stored, c.shown, c.open, c.shut)
				} else {
					now, _ := must(bob, "PUT", at, rename)
					if fmt.Sprint(now["paths"]) != c.shown {
						t.Errorf("改完返回的是 %v，应为 %s", now["paths"], c.shown)
					}
					check("只改了名字", "新名字", c.stored, c.shown, c.open, c.shut)
				}
				// 真的换了目录：只按新选的存，原来进不去的不留着。
				pick := "/文档"
				if c.now == "/甲" {
					pick = "/小王二"
				}
				must(bob, "PUT", at, map[string]any{"name": "换目录", "paths": []string{pick}, "read_only": false})
				check("换了目录", "换目录", "["+c.now+pick+"]", "["+pick+"]", []string{pick}, []string{"/照片", "/小王/照片"})
			})
		}
	}
}

// credPaths 是列表里第一个应用密码、API 令牌显示的目录。
func credPaths(c *client, kind string) []string {
	c.t.Helper()
	p := "/api/v1/me"
	if kind == "mcp-tokens" {
		p += "/mcp-tokens"
	}
	_, out := c.do("GET", p, nil)
	var l []struct{ Paths []string }
	raw, _ := out["_raw"].(string)
	if kind != "mcp-tokens" {
		b, _ := json.Marshal(out["app_passwords"])
		raw = string(b)
	}
	if err := json.Unmarshal([]byte(raw), &l); err != nil || len(l) == 0 || l[0].Paths == nil {
		c.t.Fatalf("列不出来：%v %s", err, raw)
	}
	return l[0].Paths
}

// 窗口开着的时候，这个令牌在别处吊销了、又新建了一个：编号不重用，保存和吊销都回“不存在”，动不到新的那个。
func TestStaleCredentialID(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	for _, kind := range []string{"mcp-tokens", "app-passwords"} {
		old, _ := must(admin, "POST", "/api/v1/me/"+kind, map[string]any{"name": "旧脚本", "paths": []string{"/"}})
		at := credURL(kind, old)
		must(admin, "DELETE", at, nil)
		must(admin, "POST", "/api/v1/me/"+kind, map[string]any{"name": "给外人的", "paths": []string{"/甲"}, "read_only": true})
		if code, out := admin.do("PUT", at, map[string]any{"name": "旧脚本", "paths": []string{"/"}, "read_only": false}); code != 404 {
			t.Errorf("%s 已经吊销的不能再改：%d %v", kind, code, out)
		}
		if code, out := admin.do("DELETE", at, nil); code == 200 {
			t.Errorf("%s 已经吊销的不能再吊销一次：%v", kind, out)
		}
		if got := credPaths(admin, kind); fmt.Sprint(got) != "[/甲]" {
			t.Errorf("%s 新建的那个不该被动到：%v", kind, got)
		}
	}
}

// 目录太长、太多的回 400，不管新建还是修改：存着的不变，操作记录里也不多一条，不然反复改就能把数据库撑大。
func TestCredentialPathLimits(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/甲")
	bob := g.login("bob")
	long := strings.Repeat("a", 4096-len("/甲/"))
	many := make([]string, 21)
	for i := range many {
		many[i] = fmt.Sprintf("/目录 %d", i)
	}
	for _, kind := range []string{"mcp-tokens", "app-passwords"} {
		item, _ := must(bob, "POST", "/api/v1/me/"+kind, map[string]any{"name": "一", "paths": []string{"/照片"}})
		at := credURL(kind, item)
		var before int
		g.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&before)
		for what, paths := range map[string][]string{"太长": {"/" + long + "a"}, "太多": many} {
			body := map[string]any{"name": "二", "paths": paths, "read_only": false}
			if code, out := bob.do("POST", "/api/v1/me/"+kind, body); code != 400 {
				t.Errorf("%s 新建时目录%s：%d %v", kind, what, code, out)
			}
			if code, out := bob.do("PUT", at, body); code != 400 {
				t.Errorf("%s 修改时目录%s：%d %v", kind, what, code, out)
			}
		}
		if got := credPaths(bob, kind); fmt.Sprint(got) != "[/照片]" {
			t.Errorf("%s 没改成时存着的不该变：%v", kind, got)
		}
		var after int
		if g.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&after); after != before {
			t.Errorf("%s 没改成的不该记：%d → %d", kind, before, after)
		}
		must(bob, "PUT", at, map[string]any{"name": "一", "paths": []string{"/" + long}, "read_only": false}) // 正好到上限
	}
}

// 操作记录里看得出改了什么，没有改动的不记，令牌和密码不出现。
func TestEditCredentialIsLogged(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	tk, o1 := must(admin, "POST", "/api/v1/me/mcp-tokens", map[string]any{"name": "脚本", "paths": []string{"/甲"}, "read_only": true})
	ap, o2 := must(admin, "POST", "/api/v1/me/app-passwords", map[string]any{"name": "手机", "paths": []string{"/"}})
	exp := time.Now().Unix() + 3600
	must(admin, "PUT", credURL("mcp-tokens", tk), map[string]any{"name": "新脚本", "paths": []string{"/"}, "read_only": false, "allow_settings": true, "expires_at": exp})
	must(admin, "PUT", credURL("mcp-tokens", tk), map[string]any{"name": "新脚本", "paths": []string{"/"}, "read_only": false, "allow_settings": true})
	must(admin, "PUT", credURL("app-passwords", ap), map[string]any{"name": "手机", "paths": []string{"/甲", "/乙"}, "read_only": false})
	rows := g.activity(admin, "?group=auth")
	if len(rows) != 5 { // 登录、两次新建、两次修改
		t.Fatalf("没有改动的那次不该记：%+v", rows)
	}
	want := fmt.Sprintf(`{"name":"新脚本","paths":[["/甲"],["/"]],"read_only":false,"allow_settings":true,"expires_at":[0,%d]}`, exp)
	if r := rows[1]; r.action != "auth.token_update" || r.via != "web" || r.user != "admin" || strings.Join(r.targets, "|") != "脚本" || r.detail != want {
		t.Errorf("改令牌的记录不对：%+v", r)
	}
	if r := rows[0]; r.action != "auth.app_update" || strings.Join(r.targets, "|") != "手机" || r.detail != `{"paths":[["/"],["/乙","/甲"]]}` {
		t.Errorf("改应用密码的记录不对：%+v", r)
	}
	for _, r := range rows {
		if s := fmt.Sprint(r); strings.Contains(s, o1["token"].(string)) || strings.Contains(s, o2["password"].(string)) {
			t.Errorf("操作记录里出现了令牌或密码：%s", r.action)
		}
	}
}
