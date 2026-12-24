package app

import (
	"testing"
)

// 保存离线下载设置时没带的项保持原样，带了空串才是清空：设置页没改临时目录就不带它，
// 不能把用接口配好的清掉，连着的下载工具会因此写到 Lumibox 看不到的地方。
func TestOfflineSettingsKeepWhatWasNotSent(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	put := func(body map[string]any) map[string]any {
		t.Helper()
		code, out := admin.do("PUT", "/api/v1/admin/offline", body)
		if code != 200 {
			t.Fatalf("保存设置失败：%v", out)
		}
		return out
	}
	want := func(what string, out map[string]any, def, tmp, seen string) {
		t.Helper()
		if out["default"] != def || out["temp_dir"] != tmp || out["tool_temp_dir"] != seen {
			t.Fatalf("%s：default=%v temp_dir=%v tool_temp_dir=%v", what, out["default"], out["temp_dir"], out["tool_temp_dir"])
		}
	}
	want("都带上", put(map[string]any{"default": "http", "temp_dir": "/srv/dl", "tool_temp_dir": "/downloads"}), "http", "/srv/dl", "/downloads")
	want("只带默认工具", put(map[string]any{"default": "http", "tools": []map[string]any{{"slug": "http", "enabled": true}}}), "http", "/srv/dl", "/downloads")
	want("只清空一项", put(map[string]any{"tool_temp_dir": ""}), "http", "/srv/dl", "")
	want("另一项也清空", put(map[string]any{"temp_dir": " "}), "http", "", "")
}
