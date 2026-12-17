package app

import (
	"net/url"
	"testing"
)

// 加密层的密文目录默认不在上一级的列表里出现（管理员也一样），直接打开它照常能看；设了显示就照常列出。
func TestCryptBackingHidden(t *testing.T) {
	g := newGW(t)
	cfg := func(remote string, show bool) map[string]any {
		return map[string]any{"remote": remote, "password": "correct horse", "salt": "battery",
			"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "show_remote": show}
	}
	g.put("/甲", "普通.txt", "plain")
	for _, n := range []string{"v1", "v2"} {
		if _, err := g.fs.Mkdir(g.ctx, "/甲", n); err != nil {
			t.Fatal(err)
		}
	}
	g.storage("/库一", "crypt", cfg("/甲/v1", false))
	g.storage("/库二", "crypt", cfg("/甲/v2", true))
	g.put("/库一", "日记.txt", "secret")
	g.put("/库二", "账本.txt", "secret")
	admin := g.login("admin")

	names := func(p string) map[string]bool {
		t.Helper()
		n, out := admin.do("GET", "/api/v1/fs/list?path="+url.QueryEscape(p), nil)
		if n != 200 {
			t.Fatalf("列 %s 失败：%d %v", p, n, out)
		}
		m := map[string]bool{}
		for _, it := range out["items"].([]any) {
			m[it.(map[string]any)["name"].(string)] = true
		}
		return m
	}
	got := names("/甲")
	if got["v1"] {
		t.Fatal("默认不应该列出密文目录")
	}
	if !got["v2"] || !got["普通.txt"] {
		t.Fatalf("设了显示的密文目录和普通文件应该照常列出：%v", got)
	}
	if len(names("/甲/v1")) != 1 {
		t.Fatal("直接打开密文目录应该照常能看到里面的内容")
	}
	if !names("/库一")["日记.txt"] {
		t.Fatal("加密层本身应该照常能看")
	}
}
