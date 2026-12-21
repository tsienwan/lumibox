package app

import (
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/tsienwan/lumibox/internal/auth"
)

// 设了空闲自动锁定的加密库：网页会话要先用登录密码解锁才能看，锁上后列目录、下载、搜索都拿不到内容；
// 管理员也一样。API 令牌（AI 和 MCP 用的）不受影响。
func TestVaultLock(t *testing.T) {
	g := newGW(t)
	g.storage("/保险箱", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery",
		"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "lock_minutes": 5.0})
	g.put("/保险箱", "日记.txt", "secret")
	g.put("/私密", "普通.txt", "plain")
	admin := g.login("admin")

	code := func(c *client, method, p string, body any) (int, string) {
		t.Helper()
		n, out := c.do(method, p, body)
		ec, _ := out["error"].(map[string]any)
		s, _ := ec["code"].(string)
		return n, s
	}
	get := func(c *client, p string) int {
		t.Helper()
		resp, err := c.c.Get(c.base + p)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	dl := "/d" + (&url.URL{Path: "/保险箱/日记.txt"}).EscapedPath()

	if n, c := code(admin, "GET", "/api/v1/fs/list?path="+url.QueryEscape("/保险箱"), nil); n != 403 || c != "vault_locked" {
		t.Fatalf("没解锁时应该锁着：%d %s", n, c)
	}
	if n := get(admin, dl); n == 200 {
		t.Fatal("没解锁时不能下载")
	}
	// 没设锁定的加密层照常访问。
	if n, _ := code(admin, "GET", "/api/v1/fs/list?path="+url.QueryEscape("/私密"), nil); n != 200 {
		t.Fatalf("没设锁定的加密层应该能看：%d", n)
	}
	if n, c := code(admin, "POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "wrong"}); n != 403 || c != "bad_password" {
		t.Fatalf("密码不对应该拒绝：%d %s", n, c)
	}
	if n, _ := code(admin, "POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "password1"}); n != 200 {
		t.Fatalf("解锁失败：%d", n)
	}
	n, out := admin.do("GET", "/api/v1/fs/list?path="+url.QueryEscape("/保险箱"), nil)
	if n != 200 {
		t.Fatalf("解锁后应该能看：%d", n)
	}
	if v, _ := out["vault"].(map[string]any); v == nil || v["lock_after"] != float64(300) {
		t.Fatalf("列目录应该带上锁定信息：%v", out["vault"])
	}
	if n := get(admin, dl); n != 200 {
		t.Fatalf("解锁后应该能下载：%d", n)
	}
	// 解锁只对这个会话有效：另一个浏览器登录同一个账号还是锁着的。
	other := g.login("admin")
	if n, c := code(other, "GET", "/api/v1/fs/list?path="+url.QueryEscape("/保险箱"), nil); n != 403 || c != "vault_locked" {
		t.Fatalf("别的会话应该还锁着：%d %s", n, c)
	}
	if n, _ := code(admin, "POST", "/api/v1/fs/vault/touch", map[string]string{"path": "/保险箱"}); n != 200 {
		t.Fatalf("解锁后续期应该成功：%d", n)
	}
	// 手动锁上。
	if n, _ := code(admin, "POST", "/api/v1/fs/vault/lock", map[string]string{"path": "/保险箱"}); n != 200 {
		t.Fatalf("锁定失败：%d", n)
	}
	if n, c := code(admin, "GET", "/api/v1/fs/list?path="+url.QueryEscape("/保险箱"), nil); n != 403 || c != "vault_locked" {
		t.Fatalf("锁上后应该看不到：%d %s", n, c)
	}
	if n, c := code(admin, "POST", "/api/v1/fs/vault/touch", map[string]string{"path": "/保险箱"}); n != 403 || c != "vault_locked" {
		t.Fatalf("锁上后续期应该失败：%d %s", n, c)
	}
	// API 令牌不受锁定影响。
	tok, _, err := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "ai", Paths: []string{"/"}})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", g.ts.URL+"/api/v1/fs/list?path="+url.QueryEscape("/保险箱"), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("API 令牌不应该受锁定影响：%d", resp.StatusCode)
	}
}
