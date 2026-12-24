package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 本地目录还不存在：先问，确认了才建；没确认、只改了别的设置、重新加载时都不建。
func TestStorageDirCreatedOnlyWhenConfirmed(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	root := filepath.Join(g.dir, "新的")
	body := func(root, remark string, create bool) map[string]any {
		b := map[string]any{"mount_path": "/丙", "driver": "local", "remark": remark, "config": map[string]any{"root": root}}
		if create {
			b["create_dir"] = true
		}
		return b
	}
	fail := func(out map[string]any) (string, string) {
		e, _ := out["error"].(map[string]any)
		c, _ := e["code"].(string)
		m, _ := e["message"].(string)
		return c, m
	}
	there := func() bool { _, err := os.Stat(root); return err == nil }
	count := func() int { l, _ := g.fs.ListStorages(); return len(l) }
	n := count()

	code, out := admin.do("POST", "/api/v1/admin/storages", body(root, "", false))
	ec, msg := fail(out)
	if strings.Contains(msg, "容器自己的文件系统") || strings.Contains(msg, "内存") {
		t.Skip("临时目录在容器自己的文件系统或内存盘里，照规矩不建目录")
	}
	if code != 409 || ec != "dir_missing" || there() || count() != n {
		t.Fatalf("目录不存在时应该先问，不能存也不能建：%d %v", code, out)
	}
	if code, out = admin.do("POST", "/api/v1/admin/storages", body(filepath.Join(root, "再下一级"), "", true)); code != 400 || there() || count() != n {
		t.Fatalf("上一级也不存在时应该拒绝：%d %v", code, out)
	}
	if code, out = admin.do("POST", "/api/v1/admin/storages", body(root, "", true)); code != 200 || out["status"] != "ok" || !there() {
		t.Fatalf("确认之后应该建好并挂上：%d %v", code, out)
	}
	id := "/api/v1/admin/storages/" + strconv.Itoa(int(out["id"].(float64)))

	// 硬盘没挂上：改备注、重新加载都不能在原处建一个空的。
	os.Remove(root)
	if code, out = admin.do("PUT", id, body(root, "备注", true)); code != 200 || out["status"] != "error" || there() {
		t.Fatalf("没改目录时照常保存，不建目录：%d %v", code, out)
	}
	g.fs.Reload(g.ctx)
	if there() {
		t.Fatal("重新加载时不能建目录")
	}
	// 改成另一个还不存在的目录，同样先问。
	root = filepath.Join(g.dir, "另一个")
	if code, out = admin.do("PUT", id, body(root, "", false)); code != 409 || there() {
		t.Fatalf("改目录时也要先问：%d %v", code, out)
	}
	if code, out = admin.do("PUT", id, body(root, "", true)); code != 200 || out["status"] != "ok" || !there() {
		t.Fatalf("确认之后应该建好：%d %v", code, out)
	}
	// 停用着的不挂载，不用管目录在不在。
	off := body(filepath.Join(g.dir, "以后再说"), "", false)
	off["mount_path"], off["disabled"] = "/丁", true
	if code, out = admin.do("POST", "/api/v1/admin/storages", off); code != 200 {
		t.Fatalf("停用着的存储应该能先存下来：%d %v", code, out)
	}
	// 普通用户碰不到这个接口。
	g.auth.CreateUser("bob", "password1", "user", "/")
	root = filepath.Join(g.dir, "不该有")
	if code, _ = g.login("bob").do("POST", "/api/v1/admin/storages", body(root, "", true)); code != 403 || there() {
		t.Fatalf("只有管理员能加存储：%d", code)
	}
}
