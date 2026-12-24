package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tsienwan/lumibox/internal/task"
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

// 默认工具可以不指定：来了下载就用启用了又下得了的。指定了的仍然要是启用了的。
func TestOfflineDefaultToolOptional(t *testing.T) {
	g := newGW(t)
	g.xfer.RegisterOffline(g.tasks, 1, g.srv.OfflineTool)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "网页") }))
	defer web.Close()
	admin := g.login("admin")
	set := func(def string, on bool) (int, map[string]any) {
		return admin.do("PUT", "/api/v1/admin/offline", map[string]any{"default": def,
			"tools": []map[string]any{{"slug": "http", "enabled": on, "config": map[string]any{"allow_private": true}}}})
	}
	if code, out := set("", true); code != 200 || out["default"] != "" {
		t.Fatalf("不指定默认工具应该能保存：%d %v", code, out)
	}
	code, out := admin.do("POST", "/api/v1/fs/offline", map[string]any{"urls": []string{web.URL + "/a.bin"}, "dst": "/甲"})
	if code != 200 {
		t.Fatalf("提交失败：%v", out)
	}
	if tk := g.wait(int64(out["tasks"].([]any)[0].(float64))); tk.State != task.Succeeded || g.read("/甲/a.bin") != "网页" {
		t.Fatalf("没指定默认工具也应该照常下载：%s %v", tk.Error, tk.Failures)
	}
	if code, out := set("aria2", true); code != 400 {
		t.Fatalf("没启用的工具不能当默认：%d %v", code, out)
	}
	if code, out := set("", false); code != 200 {
		t.Fatalf("一个都不启用时也能保存：%d %v", code, out)
	}
}
