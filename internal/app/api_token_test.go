package app

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
)

// TestAPIToken 检查 HTTP 接口上的 API 令牌：能调用开放的接口、出不了限定目录、只读令牌不能写、
// 账号和管理类接口一律拒绝，并且带令牌的请求不受来源校验、也不会顺带用上 cookie。
func TestAPIToken(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	e.put("/甲", "说明.txt", "你好 API")
	e.put("/乙", "账本.txt", "别人的")

	// call 发一个带令牌的请求（不带 Origin、不带 cookie），返回状态码和响应体。
	call := func(tok, method, p, body string) (int, string) {
		t.Helper()
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, ts.URL+p, r)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	expect := func(want int, tok, method, p, body string) string {
		t.Helper()
		code, out := call(tok, method, p, body)
		if code != want {
			t.Fatalf("%s %s：状态码 %d，期望 %d（%s）", method, p, code, want, out)
		}
		return out
	}

	full, _, _ := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "全部", Paths: []string{"/"}, AllowSettings: true})
	scoped, _, _ := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "只管甲", Paths: []string{"/甲"}})
	ro, _, _ := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "只读", Paths: []string{"/甲"}, ReadOnly: true})

	// 认证
	expect(401, "lbx_00000000000000000000000000000000", "GET", "/api/v1/fs/list?path=/", "")
	expect(401, "password1", "GET", "/api/v1/fs/list?path=/", "")
	if out := expect(200, ro, "GET", "/api/v1/token", ""); !strings.Contains(out, `"paths":["/甲"]`) || !strings.Contains(out, `"read_only":true`) {
		t.Fatalf("令牌自查不对：%s", out)
	}
	expect(401, "", "GET", "/api/v1/token", "")

	// 全权令牌：不带 Origin 也能写。
	expect(200, full, "POST", "/api/v1/fs/mkdir", `{"path":"/甲","name":"笔记"}`)
	expect(200, full, "PUT", "/api/v1/fs/upload?dir=/甲/笔记&name=a.md", "# 标题")
	if out := expect(200, full, "GET", "/d/甲/笔记/a.md", ""); out != "# 标题" {
		t.Fatalf("下载内容不对：%q", out)
	}

	// 限定目录：范围外看不见也碰不到，上级目录只露出通往范围的那一条路。
	if out := expect(200, scoped, "GET", "/api/v1/fs/list?path=/", ""); !strings.Contains(out, `"甲"`) || strings.Contains(out, `"乙"`) {
		t.Fatalf("根目录应该只看得到甲：%s", out)
	}
	expect(403, scoped, "GET", "/api/v1/fs/list?path=/乙", "")
	expect(403, scoped, "GET", "/d/乙/账本.txt", "")
	expect(403, scoped, "POST", "/api/v1/fs/mkdir", `{"path":"/乙","name":"x"}`)
	expect(403, scoped, "POST", "/api/v1/fs/copy", `{"src":["/乙/账本.txt"],"dst":"/甲","conflict":"skip"}`)
	expect(403, scoped, "POST", "/api/v1/fs/remove", `{"paths":["/乙/账本.txt"]}`)
	expect(200, scoped, "PUT", "/api/v1/fs/upload?dir=/甲&name=b.txt", "b")

	// 多个目录：每个都能用；上级目录只露出通往它们的路；限定目录旁边的文件、上级本身照样碰不到。
	expect(200, full, "POST", "/api/v1/fs/mkdir", `{"path":"/乙","name":"子"}`)
	e.put("/乙/子", "c.txt", "乙子")
	multi, mi, err := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "甲和乙子", Paths: []string{"/乙/子", "/甲", "/甲/笔记"}})
	if err != nil || strings.Join(mi.Paths, ",") != "/乙/子,/甲" {
		t.Fatalf("被包含的目录应该去掉：%v %v", mi.Paths, err)
	}
	if out := expect(200, multi, "GET", "/api/v1/fs/list?path=/", ""); !strings.Contains(out, `"甲"`) || !strings.Contains(out, `"乙"`) {
		t.Fatalf("根目录应该看得到甲和乙：%s", out)
	}
	if out := expect(200, multi, "GET", "/api/v1/fs/list?path=/乙", ""); !strings.Contains(out, `"子"`) || strings.Contains(out, "账本") {
		t.Fatalf("乙下面应该只看得到子：%s", out)
	}
	if out := expect(200, multi, "GET", "/d/乙/子/c.txt", ""); out != "乙子" {
		t.Fatalf("第二个目录里的文件应该能下载：%q", out)
	}
	expect(200, multi, "GET", "/d/甲/说明.txt", "")
	expect(403, multi, "GET", "/d/乙/账本.txt", "")
	expect(403, multi, "POST", "/api/v1/fs/mkdir", `{"path":"/乙","name":"x"}`)
	expect(403, multi, "POST", "/api/v1/fs/move", `{"src":["/乙/账本.txt"],"dst":"/甲","conflict":"skip"}`)
	if out := expect(200, multi, "GET", "/api/v1/token", ""); !strings.Contains(out, `"paths":["/乙/子","/甲"]`) {
		t.Fatalf("令牌自查应该列出两个目录：%s", out)
	}

	// 分享：范围外的分享看不到、删不掉。
	out := expect(200, full, "POST", "/api/v1/shares", `{"paths":["/乙/账本.txt"]}`)
	var sh struct {
		ID string `json:"id"`
	}
	json.Unmarshal([]byte(out), &sh)
	if out := expect(200, scoped, "GET", "/api/v1/shares", ""); strings.Contains(out, sh.ID) {
		t.Fatalf("范围外的分享不该列出来：%s", out)
	}
	expect(404, scoped, "DELETE", "/api/v1/shares/"+sh.ID, "")
	expect(403, scoped, "POST", "/api/v1/shares", `{"paths":["/乙/账本.txt"]}`)

	// 只读令牌：能看能下载，不能写。
	expect(200, ro, "GET", "/api/v1/fs/list?path=/甲", "")
	expect(200, ro, "GET", "/d/甲/说明.txt", "")
	expect(200, ro, "POST", "/api/v1/fs/unlock", `{"path":"/甲","password":"x"}`)
	expect(403, ro, "POST", "/api/v1/fs/mkdir", `{"path":"/甲","name":"y"}`)
	expect(403, ro, "PUT", "/api/v1/fs/upload?dir=/甲&name=c.txt", "c")
	expect(403, ro, "POST", "/api/v1/fs/remove", `{"paths":["/甲/说明.txt"]}`)

	// 账号、安全、用户和存储管理只能在网页上操作，哪种令牌都不行。
	for _, c := range [][2]string{
		{"GET", "/api/v1/me"}, {"POST", "/api/v1/me/password"}, {"POST", "/api/v1/me/mcp-tokens"}, {"POST", "/api/v1/me/app-passwords"},
		{"GET", "/api/v1/admin/users"}, {"GET", "/api/v1/admin/storages"}, {"GET", "/api/v1/admin/oidc"}, {"POST", "/api/v1/admin/backup"},
	} {
		if code, out := call(full, c[0], c[1], "{}"); code != 403 || !strings.Contains(out, "token_not_allowed") {
			t.Fatalf("%s %s 不应该接受 API 令牌：%d %s", c[0], c[1], code, out)
		}
	}
	// 设置：只有勾了“允许管理设置”的管理员令牌可以。
	expect(200, full, "GET", "/api/v1/admin/settings/site", "")
	expect(403, scoped, "GET", "/api/v1/admin/settings/site", "")

	// 带令牌时不看 cookie：网页登录了也不能借令牌请求用上会话。
	web := newClient(t, ts.URL)
	web.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+full)
	resp, err := web.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("带令牌的请求不该用上 cookie 里的会话：%d", resp.StatusCode)
	}
	// 不带令牌时照旧要求同源。
	if code, _ := call("", "POST", "/api/v1/fs/mkdir", `{"path":"/甲","name":"z"}`); code != 403 {
		t.Fatalf("没有令牌、没有来源的写请求应该被拒绝：%d", code)
	}

	// 吊销后立即失效。
	toks, _ := e.auth.ListMCPTokens(e.admin.ID)
	for _, tk := range toks {
		e.auth.DeleteMCPToken(e.admin.ID, tk.ID)
	}
	expect(401, full, "GET", "/api/v1/fs/list?path=/", "")
}

// TestAPITokenTransport 检查令牌只在加密连接上被接受：经过代理却是明文时，HTTP 接口和 MCP 都直接拒绝。
func TestAPITokenTransport(t *testing.T) {
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	defer db.Close()
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	srv := gateway.New(gateway.Config{Version: "test", DataDir: e.dir + "/data"}, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: share.New(db), Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	defer ts.Close()
	tok, _, _ := e.auth.CreateMCPToken(e.admin, auth.MCPTokenInput{Name: "x", Paths: []string{"/"}})

	send := func(method, p, body string, hdr map[string]string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+p, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("Cache-Control")
	}
	rpc := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, c := range []struct{ method, p, body string }{{"GET", "/api/v1/token", ""}, {"POST", "/mcp", rpc}} {
		for _, h := range []map[string]string{
			{"X-Forwarded-For": "203.0.113.5", "X-Forwarded-Proto": "http"},
			{"X-Forwarded-For": "203.0.113.5"},
			{"Forwarded": "for=203.0.113.5;proto=http"},
		} {
			if code, out, _ := send(c.method, c.p, c.body, h); code != 403 || !strings.Contains(out, "insecure_transport") {
				t.Fatalf("%s 经明文代理（%v）应该被拒绝：%d %s", c.p, h, code, out)
			}
		}
		if code, out, _ := send(c.method, c.p, c.body, map[string]string{"X-Forwarded-For": "203.0.113.5", "X-Forwarded-Proto": "https"}); code != 200 {
			t.Fatalf("%s 经 https 代理应该能用：%d %s", c.p, code, out)
		}
		if code, out, _ := send(c.method, c.p, c.body, nil); code != 200 {
			t.Fatalf("%s 本机直连应该能用：%d %s", c.p, code, out)
		}
	}
	if _, _, cc := send("GET", "/api/v1/token", "", nil); cc != "no-store" {
		t.Fatalf("带令牌的响应应该禁止缓存：%q", cc)
	}
}
