package app

import (
	"fmt"
	"testing"
)

// 网页会话：敏感操作要最近验证过身份，登录设备可以单独退出。
func TestSessionSudoAndDevices(t *testing.T) {
	g := newGW(t)
	a := g.login("admin")
	b := g.login("admin")

	// 刚登录就算验证过身份，可以改设置。
	if code, out := a.do("PUT", "/api/v1/admin/settings/login", map[string]int{"idle_minutes": 60, "max_minutes": 0}); code != 200 {
		t.Fatalf("刚登录应该能改设置：%d %v", code, out)
	}

	// 过了一段时间没再验证：管理员改东西、加 Passkey、开应用密码都要先验证。
	db, err := OpenDB(g.dir + "/data")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE sessions SET verified_at = verified_at - 3600`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ m, p string }{
		{"PUT", "/api/v1/admin/settings/login"},
		{"POST", "/api/v1/me/passkeys/begin"},
		{"POST", "/api/v1/me/app-passwords"},
		{"POST", "/api/v1/auth/sudo"},
	} {
		code, out := a.do(c.m, c.p, map[string]any{"idle_minutes": 60, "name": "x"})
		if ec, _ := out["error"].(map[string]any)["code"].(string); code != 403 || ec != "reauth_required" {
			t.Fatalf("%s %s 应该要求再验证：%d %v", c.m, c.p, code, out)
		}
	}
	// 只看不改不受影响。
	if code, _ := a.do("GET", "/api/v1/admin/settings/login", nil); code != 200 {
		t.Fatal("读设置不应该要求再验证")
	}
	if code, _ := a.do("POST", "/api/v1/auth/reauth", map[string]string{"password": "wrong-password"}); code != 403 {
		t.Fatal("密码不对不能通过再验证")
	}
	if code, out := a.do("POST", "/api/v1/auth/reauth", map[string]string{"password": "password1"}); code != 200 {
		t.Fatalf("再验证失败：%d %v", code, out)
	}
	if code, out := a.do("PUT", "/api/v1/admin/settings/login", map[string]int{"idle_minutes": 60, "max_minutes": 0}); code != 200 {
		t.Fatalf("再验证之后应该能改设置：%d %v", code, out)
	}

	// 应用密码可以限定多个目录：重复的、被别的目录包含的去掉，按字典序返回。
	if code, out := a.do("POST", "/api/v1/me/app-passwords", map[string]any{"name": "手机", "paths": []string{"/甲/子", "/乙", "/甲", "/甲"}}); code != 200 || fmt.Sprint(out["item"].(map[string]any)["paths"]) != "[/乙 /甲]" {
		t.Fatalf("多个目录应该整理成 /乙、/甲：%d %v", code, out)
	}
	if code, _ := a.do("POST", "/api/v1/me/app-passwords", map[string]any{"name": "x", "paths": []string{"甲"}}); code != 400 {
		t.Fatal("不以 / 开头的目录应该被拒绝")
	}
	if code, out := a.do("POST", "/api/v1/me/app-passwords", map[string]any{"name": "全部", "paths": []string{"/甲", "/"}}); code != 200 || fmt.Sprint(out["item"].(map[string]any)["paths"]) != "[/]" {
		t.Fatalf("选了根目录就只剩根目录：%d %v", code, out)
	}

	// 登录设备：a 能看到两个，退出其他设备后 b 失效。
	code, out := a.do("POST", "/api/v1/me/sessions/revoke-others", nil)
	if code != 200 || out["revoked"].(float64) != 1 {
		t.Fatalf("应该退出 1 个其他设备：%d %v", code, out)
	}
	if code, _ := b.do("GET", "/api/v1/me", nil); code != 401 {
		t.Fatalf("被退出的设备应该要重新登录：%d", code)
	}
	if code, _ := a.do("GET", "/api/v1/me", nil); code != 200 {
		t.Fatal("当前设备应该保留")
	}
}
