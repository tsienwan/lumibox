package app

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 从设置渠道到真的收到：任务失败、连着猜密码；接口不回显凭据，普通用户碰不到。
func TestNotifyEndToEnd(t *testing.T) {
	g := newGW(t)
	got := make(chan map[string]any, 20)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got <- m
	}))
	defer hook.Close()
	admin := g.login("admin")
	in := map[string]any{"enabled": true, "config": map[string]string{"url": hook.URL + "/h/URLSECRET", "auth": "Bearer HEADERSECRET"}}
	if code, out := admin.do("POST", "/api/v1/admin/notify/webhook/test", in); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	recv := func() map[string]any {
		t.Helper()
		select {
		case m := <-got:
			return m
		case <-time.After(5 * time.Second):
			t.Fatal("没有收到通知")
			return nil
		}
	}
	if m := recv(); m["event"] != "test" {
		t.Errorf("%v", m)
	}
	code, out := admin.do("PUT", "/api/v1/admin/notify/webhook", in)
	b, _ := json.Marshal(out)
	if code != 200 || strings.Contains(string(b), "SECRET") || !strings.Contains(string(b), `"host":"127.0.0.1"`) {
		t.Fatalf("%d %s", code, b)
	}
	if code, _ := admin.do("PUT", "/api/v1/admin/notify/sms", in); code != 404 {
		t.Errorf("不认识的渠道：%d", code)
	}
	if code, _ := admin.do("PUT", "/api/v1/admin/notify", map[string]any{"lang": "xx"}); code != 400 {
		t.Errorf("不认识的语言：%d", code)
	}
	for _, r := range g.activity(admin, "?group=setting") {
		if s := strings.Join(r.targets, "") + r.detail; strings.Contains(s, "SECRET") || s != "notifywebhook" {
			t.Errorf("操作记录：%+v", r)
		}
	}

	// 目标被删掉的复制任务会失败。
	g.auth.CreateUser("bob", "password1", "user", "/")
	bob := g.login("bob")
	if code, _ := bob.do("GET", "/api/v1/admin/notify", nil); code != 403 {
		t.Errorf("普通用户能看通知设置：%d", code)
	}
	id, err := g.tasks.Submit("copy", 0, "复制 不存在", map[string]any{"v": 1, "src": []string{"/甲/没有"}, "dst": "/乙"})
	if err != nil {
		t.Fatal(err)
	}
	g.wait(id)
	if m := recv(); m["event"] != "task" || m["title"] != "复制失败" || !strings.Contains(m["text"].(string), "复制 不存在") {
		t.Errorf("%v", m)
	}

	// 同一个地址连着 5 次不对，只发一条。
	anon := newClient(t, g.ts.URL)
	for i := 0; i < 7; i++ {
		anon.do("POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "guess-123"})
	}
	if m := recv(); m["event"] != "login" || !strings.Contains(m["text"].(string), "127.0.0.1") || strings.Contains(m["text"].(string), "guess") {
		t.Errorf("%v", m)
	}
	select {
	case m := <-got:
		t.Errorf("多发了一条：%v", m)
	case <-time.After(200 * time.Millisecond):
	}
	if code, out := admin.do("DELETE", "/api/v1/admin/notify/webhook", nil); code != 200 {
		t.Errorf("%d %v", code, out)
	}
	if g.sec.Has("notify/webhook/url") || g.sec.Has("notify/webhook/auth") {
		t.Error("移除后凭据还在")
	}
}

// 设备推送：只有管理员能打开和看到；地址不回显、不进操作记录，也不能填别处的地址。
func TestNotifyDevice(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", "user", "/")
	admin, bob := g.login("admin"), g.login("bob")
	if code, _ := bob.do("GET", "/api/v1/admin/notify/push-key", nil); code != 403 {
		t.Errorf("普通用户：%d", code)
	}
	code, out := admin.do("GET", "/api/v1/admin/notify/push-key", nil)
	if k, _ := out["key"].(string); code != 200 || len(k) != 87 {
		t.Fatalf("%d %v", code, out)
	}
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	b64 := base64.RawURLEncoding.EncodeToString
	in := func(endpoint string) (string, map[string]any) {
		sum := sha256.Sum256([]byte(endpoint))
		return "/api/v1/admin/notify/push-" + hex.EncodeToString(sum[:8]), map[string]any{"enabled": true,
			"config": map[string]string{"device": "iPhone", "endpoint": endpoint, "p256dh": b64(key.PublicKey().Bytes()), "auth": b64(make([]byte, 16))}}
	}
	for _, u := range []string{"https://192.0.2.1/push/abcdefgh", "http://127.0.0.1/push/abcdefgh", "https://push.example.com/abcdefgh"} {
		p, v := in(u)
		if code, _ := admin.do("PUT", p, v); code != 400 {
			t.Errorf("%s：%d", u, code)
		}
	}
	p, v := in("https://web.push.apple.com/ENDPOINTSECRET")
	if code, _ := bob.do("PUT", p, v); code != 403 {
		t.Errorf("普通用户：%d", code)
	}
	code, out = admin.do("PUT", p, v)
	if b, _ := json.Marshal(out); code != 200 || strings.Contains(string(b), "SECRET") || !strings.Contains(string(b), `"host":"web.push.apple.com"`) {
		t.Fatalf("%d %s", code, b)
	}
	// 只关掉：不用再交一次地址。
	if code, out := admin.do("PUT", p, map[string]any{"enabled": false, "config": map[string]string{"device": "iPhone"}}); code != 200 {
		t.Errorf("%d %v", code, out)
	}
	for _, r := range g.activity(admin, "?group=setting") {
		if s := strings.Join(r.targets, "") + r.detail; s != "notifypush" {
			t.Errorf("操作记录：%+v", r)
		}
	}
	if code, _ := admin.do("DELETE", p, nil); code != 200 {
		t.Errorf("%d", code)
	}
	resp, err := http.Get(g.ts.URL + "/manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || strings.Contains(string(b), "Lumibox") || !strings.Contains(string(b), `"name":"127.0.0.1"`) {
		t.Errorf("没登录时不能看到程序名：%d %s", resp.StatusCode, b)
	}
}
