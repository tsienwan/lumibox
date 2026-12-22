package app

import (
	"encoding/json"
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
