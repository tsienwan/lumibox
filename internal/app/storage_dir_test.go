package app

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// 模拟硬盘没有挂上，配置仍在。Windows 不让删除驱动打开的目录，先关掉驱动，
// 移除空目录后再按原配置加载，和硬盘缺席时启动一样。其他系统继续测运行中卸载。
func (g *gwEnv) unplugStorage(dirs ...string) {
	g.t.Helper()
	if runtime.GOOS == "windows" {
		g.fs.Close()
		defer g.fs.Reload(g.ctx)
	}
	for _, dir := range dirs {
		if err := os.Remove(dir); err != nil {
			g.t.Fatalf("模拟硬盘未挂载失败：%v", err)
		}
	}
}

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
	g.unplugStorage(root)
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

// 别的存储用着的目录不在了，也是没挂上：再加一个指到同一处的存储，不能建一个空的顶上去。
// 不然原来那个会跟着“恢复”，看着是空的，文件写到别处。
func TestStorageDirInUseIsNotRecreated(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	disk := filepath.Join(g.dir, "Disk")
	root := filepath.Join(disk, "Movies")
	noErr(t, os.MkdirAll(root, 0o755))
	body := func(mount, root string) map[string]any {
		return map[string]any{"mount_path": mount, "driver": "local", "config": map[string]any{"root": root}, "create_dir": true}
	}
	code, out := admin.do("POST", "/api/v1/admin/storages", body("/丙", root))
	if code != 200 || out["status"] != "ok" {
		t.Fatalf("%d %v", code, out)
	}
	id := "/api/v1/admin/storages/" + strconv.Itoa(int(out["id"].(float64)))
	gone := func(what, dir string) {
		t.Helper()
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("%s：原处应该没有目录，实际检查结果：%v", what, err)
		}
	}
	g.unplugStorage(root, disk) // 硬盘没挂上，挂载点也不在
	admin.do("POST", "/api/v1/admin/storages", body("/戊", disk))
	gone("新存储用它的上一级", disk)
	if runtime.GOOS == "windows" {
		admin.do("POST", "/api/v1/admin/storages", body("/己", filepath.Join(g.dir, "disk")))
		gone("上级目录名只改大小写", disk)
	}
	noErr(t, os.Mkdir(disk, 0o755)) // 挂载点在，里面是空的
	admin.do("POST", "/api/v1/admin/storages", body("/丁", root))
	gone("新存储用同一个目录", root)
	admin.do("PUT", id, body("/丙", root+"/"))
	gone("只在后面多写了一个斜杠", root)
	if runtime.GOOS == "windows" {
		for _, confirm := range []bool{false, true} {
			in := body("/丙", filepath.Join(disk, "movies"))
			in["create_dir"] = confirm
			code, out = admin.do("PUT", id, in)
			if code != 200 || out["status"] != "error" {
				t.Fatalf("目录名只改大小写时仍应报告存储失联：%d %v", code, out["status"])
			}
			gone("目录名只改大小写", root)
		}
	}
}
