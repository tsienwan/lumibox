package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/gateway"
)

// 从备用地址打开：登录、写操作、Passkey、接口给出的地址都按这个地址来；没登记的地址照旧拦下。
func TestAltOriginEndToEnd(t *testing.T) {
	const pub, alt = "https://files.example.com", "https://cn.files.example.com"
	g := newGW(t, func(c *gateway.Config) {
		c.PublicURL = pub
		c.AltOrigins, _ = gateway.AltOrigins(pub, alt)
	})
	var cookies []*http.Cookie
	do := func(origin, method, path, body string) (*http.Response, map[string]any) {
		req, _ := http.NewRequest(method, g.ts.URL+path, strings.NewReader(body))
		req.Host = strings.TrimPrefix(alt, "https://")
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	if _, out := do("", "GET", "/api/v1/boot", ""); out["origins"] != nil {
		t.Fatalf("没登录的人不该看到地址列表：%v", out)
	}
	resp, out := do(alt, "POST", "/api/v1/auth/login", `{"name":"admin","password":"password1"}`)
	if resp.StatusCode != 200 || len(resp.Cookies()) == 0 {
		t.Fatalf("从备用地址登录失败：%d %v", resp.StatusCode, out)
	}
	cookies = resp.Cookies()
	for _, c := range cookies {
		if c.Domain != "" || !c.Secure || !c.HttpOnly {
			t.Fatalf("登录凭据只该给当前这个地址用：%+v", c)
		}
	}
	if _, out := do("", "GET", "/api/v1/boot", ""); len(out["origins"].([]any)) != 2 {
		t.Fatalf("管理员应该看到两个地址：%v", out["origins"])
	}
	if resp, out := do(alt, "POST", "/api/v1/fs/mkdir", `{"path":"/甲","name":"从备用地址建的"}`); resp.StatusCode != 200 {
		t.Fatalf("从备用地址写入失败：%d %v", resp.StatusCode, out)
	}
	for _, bad := range []string{"https://evil.example.net", "https://us.files.example.com", "http://cn.files.example.com:8080"} {
		if resp, _ := do(bad, "POST", "/api/v1/fs/mkdir", `{"path":"/甲","name":"不该有"}`); resp.StatusCode != 403 {
			t.Fatalf("%s 应该被来源校验拦下：%d", bad, resp.StatusCode)
		}
	}
	if g.exists("/甲/不该有") {
		t.Fatal("被拦下的请求还是建了目录")
	}

	// Passkey 绑在对外地址的域名上，每个地址通用。
	_, out = do(alt, "POST", "/api/v1/me/passkeys/begin", "")
	b, _ := json.Marshal(out["options"])
	if !strings.Contains(string(b), `"id":"files.example.com"`) {
		t.Fatalf("Passkey 应该绑定对外地址的域名：%s", b)
	}
	// 接口里给出来的地址用当前这个，别人拿到后走的是同一条线路。
	resp, out = do(alt, "POST", "/api/v1/me/mcp-tokens", `{"name":"测试","paths":["/"],"read_only":true}`)
	if resp.StatusCode != 200 || out["endpoint"] != alt+"/mcp" {
		t.Fatalf("接口地址应该是备用地址：%d %v", resp.StatusCode, out["endpoint"])
	}
}
