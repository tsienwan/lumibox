package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/trash"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 两个只在测试里用的驱动：一个移动总是失败（跨卷的样子），一个声明移动要整份复制（对象存储的样子）。
type stuck struct{ *local.Local }

func (stuck) Move(context.Context, driver.Ref, driver.Ref) (driver.Entry, error) {
	return driver.Entry{}, errors.New("invalid cross-device link")
}

func init() {
	reg := func(slug string, k driver.TrashKind, n func() driver.Driver) {
		driver.Register(driver.Info{Slug: slug, Name: slug, Category: driver.CategoryLocal, Config: local.Config{}, NoCache: true, Trash: k, New: n})
	}
	reg("test-stuck", driver.TrashMove, func() driver.Driver { return stuck{&local.Local{}} })
	reg("test-copy", driver.TrashCopy, func() driver.Driver { return &local.Local{} })
}

type trashRow struct {
	id         int64
	path, name string
	by         string
	lost       bool
}

func (g *gwEnv) trash(c *client) []trashRow {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/fs/trash", nil)
	if code != 200 {
		g.t.Fatalf("读取回收站失败：%d %v", code, out)
	}
	rows := []trashRow{}
	for _, x := range out["items"].([]any) {
		m := x.(map[string]any)
		by, _ := m["by"].(string)
		lost, _ := m["lost"].(bool)
		rows = append(rows, trashRow{int64(m["id"].(float64)), m["path"].(string), m["name"].(string), by, lost})
	}
	return rows
}

func (g *gwEnv) remove(c *client, permanent bool, paths ...string) map[string]any {
	g.t.Helper()
	code, out := c.do("POST", "/api/v1/fs/remove", map[string]any{"paths": paths, "permanent": permanent})
	if code != 200 {
		g.t.Fatalf("删除失败：%d %v", code, out)
	}
	return out
}

func (g *gwEnv) restore(c *client, ids ...int64) (restored []string, failed []any) {
	g.t.Helper()
	code, out := c.do("POST", "/api/v1/fs/trash/restore", map[string]any{"ids": ids})
	if code != 200 {
		g.t.Fatalf("恢复失败：%d %v", code, out)
	}
	for _, p := range out["restored"].([]any) {
		restored = append(restored, p.(string))
	}
	return restored, out["failed"].([]any)
}

func (g *gwEnv) onDisk(dir string) int {
	ents, _ := os.ReadDir(filepath.Join(g.dir, dir, ".lumibox-trash"))
	return len(ents)
}

func TestTrashDeleteAndRestore(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "相册")
	g.put("/甲/相册", "海边.txt", "浪花")
	g.put("/甲", "说明.txt", "第一版")

	if _, out := c.do("GET", "/api/v1/fs/list?path=/甲", nil); out["delete"] != "trash" || out["trash_days"] != 30.0 {
		t.Fatalf("列表应该说明删除会进回收站：%v %v", out["delete"], out["trash_days"])
	}
	g.remove(c, false, "/甲/相册", "/甲/说明.txt")
	if g.exists("/甲/相册") || g.exists("/甲/说明.txt") {
		t.Fatal("删除之后原处还在")
	}
	rows := g.trash(c)
	if len(rows) != 2 || rows[0].path != "/甲/说明.txt" || rows[1].path != "/甲/相册" || rows[0].by != "admin" || g.onDisk("a") != 2 {
		t.Fatalf("回收站内容不对：%+v，盘上 %d 项", rows, g.onDisk("a"))
	}

	// 原处又有了同名文件：恢复成“名字 (1)”，不覆盖。
	g.put("/甲", "说明.txt", "第二版")
	if got, failed := g.restore(c, rows[0].id); len(failed) != 0 || got[0] != "/甲/说明 (1).txt" {
		t.Fatalf("恢复结果不对：%v %v", got, failed)
	}
	if g.read("/甲/说明.txt") != "第二版" || g.read("/甲/说明 (1).txt") != "第一版" {
		t.Fatal("恢复时动了原来的文件")
	}
	if got, failed := g.restore(c, rows[1].id); len(failed) != 0 || got[0] != "/甲/相册" || g.read("/甲/相册/海边.txt") != "浪花" {
		t.Fatalf("目录没有恢复：%v %v", got, failed)
	}
	if len(g.trash(c)) != 0 || g.onDisk("a") != 0 {
		t.Fatalf("恢复之后回收站应该空了，盘上还有 %d 项", g.onDisk("a"))
	}
	// 已经恢复的不能再恢复一次。
	if _, failed := g.restore(c, rows[1].id); len(failed) != 1 {
		t.Fatal("重复恢复应该失败")
	}

	// 上级目录也删掉了：恢复时重新建好。
	g.remove(c, false, "/甲/相册/海边.txt")
	g.remove(c, true, "/甲/相册")
	if g.exists("/甲/相册") || len(g.trash(c)) != 1 {
		t.Fatal("彻底删除的不该进回收站")
	}
	if got, failed := g.restore(c, g.trash(c)[0].id); len(failed) != 0 || got[0] != "/甲/相册/海边.txt" || g.read("/甲/相册/海边.txt") != "浪花" {
		t.Fatalf("上级目录没有重建：%v %v", got, failed)
	}
}

func TestTrashIndexFollows(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "资料")
	g.put("/甲/资料", "合同扫描件.pdf", "x")
	g.index(search.IndexParams{})
	found := func(want int) {
		t.Helper()
		for range 100 {
			if g.found("合同扫描件") == want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("搜索结果应该有 %d 条，得到 %d", want, g.found("合同扫描件"))
	}
	found(1)
	g.remove(c, false, "/甲/资料")
	found(0)
	g.restore(c, g.trash(c)[0].id)
	found(1)
	// 回收站里的东西不进索引。
	g.remove(c, false, "/甲/资料")
	found(0)
	g.index(search.IndexParams{})
	found(0)
}

// 加密层和别名：回收站放在合适的地方，恢复后内容不变。
func TestTrashThroughLayers(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	// 不加密目录名、直接放在存储根目录的加密层：它的回收站目录和底层存储的是同一个。
	g.storage("/明名", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery", "filename_mode": "off", "dir_name_encrypt": false, "encoding": "base32", "suffix": ".bin"})
	g.storage("/别名", "alias", map[string]any{"paths": "照片:/甲"})
	for _, dir := range []string{"/私密", "/明名", "/别名/照片"} {
		g.put(dir, "日记.txt", "内容 "+dir)
		if m := g.fs.ChildDeleteMode(dir); m != vfs.DeleteTrash {
			t.Fatalf("%s 的删除方式是 %s", dir, m)
		}
		g.remove(c, false, dir+"/日记.txt")
		rows := g.trash(c)
		if g.exists(dir+"/日记.txt") || len(rows) != 1 || rows[0].path != dir+"/日记.txt" {
			t.Fatalf("%s：回收站内容不对 %+v", dir, rows)
		}
		// 清理时不会把还在用的当成没人认领的。
		g.bin().Clean(g.ctx)
		if n := len(g.trash(c)); n != 1 {
			t.Fatalf("%s：清理之后回收站有 %d 项", dir, n)
		}
		if got, failed := g.restore(c, rows[0].id); len(failed) != 0 || g.read(got[0]) != "内容 "+dir {
			t.Fatalf("%s：恢复不对 %v %v", dir, got, failed)
		}
	}
	// 引用本身不能删。
	if out := g.remove(c, false, "/别名/照片"); len(out["failed"].([]any)) != 1 || !g.exists("/甲/日记.txt") {
		t.Fatalf("不该能删掉别名里的引用：%v", out)
	}
}

func (g *gwEnv) bin() *trash.Store {
	b := trash.New(g.db, g.fs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Days = func() int { return g.days }
	return b
}

// 回收站目录从哪里都进不去。
func TestTrashIsHidden(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.storage("/全部", "local", map[string]any{"root": g.dir, "show_hidden": true})
	g.storage("/别名", "alias", map[string]any{"paths": "照片:/全部/a"})
	g.put("/甲", "秘密.txt", "不能看")
	g.remove(c, false, "/甲/秘密.txt")
	tok, _ := os.ReadDir(filepath.Join(g.dir, "a", ".lumibox-trash"))
	if len(tok) != 1 {
		t.Fatal("回收站里应该有一项")
	}
	names := func(p string) string {
		_, out := c.do("GET", "/api/v1/fs/list?path="+url.QueryEscape(p), nil)
		return fmt.Sprint(out["items"])
	}
	for _, dir := range []string{"/全部/a", "/别名/照片"} {
		if s := names(dir); strings.Contains(s, "lumibox-trash") {
			t.Fatalf("%s 里列出了回收站目录：%s", dir, s)
		}
	}
	plain, _, _ := g.auth.CreateAppPassword(g.admin, "挂载", []string{"/"}, false)
	for _, base := range []string{"/甲/.lumibox-trash", "/甲/.LUMIBOX-TRASH", "/全部/a/.lumibox-trash", "/别名/照片/.lumibox-trash"} {
		in := base + "/" + tok[0].Name()
		file := in + "/秘密.txt"
		enc := func(p string) string { return (&url.URL{Path: p}).EscapedPath() }
		for _, req := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/api/v1/fs/list?path=" + url.QueryEscape(base), nil},
			{"GET", "/api/v1/fs/list?path=" + url.QueryEscape(in), nil},
			{"GET", "/api/v1/fs/stat?path=" + url.QueryEscape(file), nil},
			{"GET", "/d" + enc(file), nil},
			{"GET", "/p" + enc(file), nil},
			{"POST", "/api/v1/fs/mkdir", map[string]string{"path": in, "name": "新"}},
			{"POST", "/api/v1/fs/rename", map[string]string{"path": file, "name": "露出来.txt"}},
			{"POST", "/api/v1/fs/zip", map[string]any{"paths": []string{file}}},
		} {
			if code, out := c.do(req.method, req.path, req.body); code < 400 {
				t.Errorf("%s %s 不该成功：%d %v", req.method, req.path, code, out)
			}
		}
		if out := g.remove(c, false, in); len(out["failed"].([]any)) != 1 {
			t.Errorf("不该能直接删回收站目录：%v", out)
		}
		for _, m := range []string{"PROPFIND", "GET", "DELETE"} {
			hr, _ := http.NewRequest(m, g.ts.URL+"/dav"+enc(file), nil)
			hr.Header.Set("X-Forwarded-Proto", "https")
			hr.SetBasicAuth("admin", plain)
			resp, err := http.DefaultClient.Do(hr)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode < 400 {
				t.Errorf("WebDAV %s %s 不该成功：%d", m, base, resp.StatusCode)
			}
		}
		for _, body := range []map[string]any{{"src": []string{file}, "dst": "/乙", "conflict": "skip"}, {"src": []string{base}, "dst": "/乙", "conflict": "skip"}} {
			g.runTask(c, "/api/v1/fs/copy", body)
			g.runTask(c, "/api/v1/fs/move", body)
		}
	}
	if g.exists("/乙/秘密.txt") || g.onDisk("a") != 1 {
		t.Fatal("回收站里的内容被弄出来了")
	}
	// 也不能自己建一个同名的。
	if code, _ := c.do("POST", "/api/v1/fs/mkdir", map[string]string{"path": "/乙", "name": ".Lumibox-Trash"}); code != 400 {
		t.Fatalf("不该能建和回收站同名的目录：%d", code)
	}
	if _, err := g.fs.CreateStorage(g.ctx, vfs.StorageInput{MountPath: "/甲/.lumibox-trash", Driver: "local", Config: map[string]any{"root": g.dir}}); err == nil {
		t.Fatal("不该能挂载到回收站目录上")
	}
}

// 只能看到、恢复、清掉自己本来有权限的路径。
func TestTrashPermissions(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/甲/小组")
	g.auth.CreateUser("eve", "password1", auth.RoleUser, "/甲/小组")
	g.fs.Mkdir(g.ctx, "/甲", "小组")
	g.fs.Mkdir(g.ctx, "/甲/小组", "机密")
	all := []access.Action{access.List, access.Read, access.Write, access.Delete}
	g.rule("/甲/小组", "allow", all...)
	g.rule("/甲/小组/机密", "deny", all...)
	admin, bob := g.login("admin"), g.login("bob")
	g.put("/甲", "外面.txt", "x")
	g.put("/甲/小组", "共用.txt", "共用")
	g.put("/甲/小组/机密", "工资.txt", "x")
	g.remove(admin, false, "/甲/外面.txt", "/甲/小组/共用.txt", "/甲/小组/机密/工资.txt")
	all3 := g.trash(admin)
	mine := g.trash(bob)
	if len(all3) != 3 || len(mine) != 1 || mine[0].path != "/共用.txt" || mine[0].by != "" {
		t.Fatalf("普通用户看到的不对：%+v", mine)
	}
	for _, r := range all3 {
		if r.name == "共用.txt" {
			continue
		}
		if got, failed := g.restore(bob, r.id); len(got) != 0 || len(failed) != 1 || strings.Contains(fmt.Sprint(failed), r.name) {
			t.Fatalf("没有权限的不该能恢复，也不该看到名字：%v %v", got, failed)
		}
		if _, out := bob.do("POST", "/api/v1/fs/trash/purge", map[string]any{"ids": []int64{r.id}}); len(out["failed"].([]any)) != 1 {
			t.Fatalf("没有权限的不该能清掉：%v", out)
		}
	}
	// 清空只清自己看得到的。
	if code, _ := g.runTask(bob, "/api/v1/fs/trash/empty", nil); code != 200 {
		t.Fatalf("清空失败：%d", code)
	}
	if rows := g.trash(admin); len(rows) != 2 {
		t.Fatalf("清空动了别人的：%+v", rows)
	}
	// 收回写入权限后，看得到也恢复不了。
	g.put("/甲/小组", "只能看.txt", "x")
	g.remove(bob, false, "/只能看.txt")
	g.rule("/甲/小组", "deny", access.Write)
	if got, failed := g.restore(bob, g.trash(bob)[0].id); len(got) != 0 || len(failed) != 1 {
		t.Fatalf("没有写入权限不该能恢复：%v %v", got, failed)
	}
	// 设了密码的目录：没解锁时不列出来，也动不了。
	if err := g.metas.Save(meta.Meta{Path: "/甲/小组", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword); err != nil {
		t.Fatal(err)
	}
	eve := g.login("eve")
	if _, out := eve.do("GET", "/api/v1/fs/trash", nil); len(out["items"].([]any)) != 0 || out["locked"] != true {
		t.Fatalf("没解锁时不该列出内容：%v", out)
	}
}

// 移不进回收站时不能变成永久删除。
func TestTrashNeverFallsBack(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	os.MkdirAll(filepath.Join(g.dir, "s"), 0o755)
	g.storage("/跨卷", "test-stuck", map[string]any{"root": filepath.Join(g.dir, "s")})
	g.put("/跨卷", "重要.txt", "还在")
	out := g.remove(c, false, "/跨卷/重要.txt")
	f := out["failed"].([]any)
	if len(f) != 1 || f[0].(map[string]any)["trash"] != true || g.read("/跨卷/重要.txt") != "还在" {
		t.Fatalf("应该报告失败、文件还在：%v", out)
	}
	if rows := g.trash(c); len(rows) != 0 || g.onDisk("s") != 0 {
		t.Fatalf("什么都没移过去，不该留下记录：%+v，盘上 %d 项", rows, g.onDisk("s"))
	}
	g.remove(c, true, "/跨卷/重要.txt")
	if g.exists("/跨卷/重要.txt") {
		t.Fatal("明确选了彻底删除，应该删掉")
	}

	// 移动要整份复制的存储默认不放回收站，打开之后才放；本地目录可以关掉。
	os.MkdirAll(filepath.Join(g.dir, "o"), 0o755)
	g.storage("/对象", "test-copy", map[string]any{"root": filepath.Join(g.dir, "o")})
	set := func(mount, v string) vfs.StorageView {
		t.Helper()
		list, _ := g.fs.ListStorages()
		for _, s := range list {
			if s.MountPath == mount {
				nv, err := g.fs.UpdateStorage(g.ctx, s.ID, vfs.StorageInput{MountPath: mount, Config: s.Config, Trash: &v})
				if err != nil {
					t.Fatal(err)
				}
				return nv
			}
		}
		t.Fatal("没有这个存储")
		return vfs.StorageView{}
	}
	if m := g.fs.ChildDeleteMode("/对象"); m != vfs.DeleteForever {
		t.Fatalf("默认应该直接删除：%s", m)
	}
	if v := set("/对象", "on"); v.Trash != "on" || v.TrashKind != "copy" || g.fs.ChildDeleteMode("/对象") != vfs.DeleteTrash {
		t.Fatalf("打开之后应该放回收站：%+v", v)
	}
	if set("/甲", "off"); g.fs.ChildDeleteMode("/甲") != vfs.DeleteForever {
		t.Fatal("关掉之后应该直接删除")
	}
	g.put("/甲", "关了.txt", "x")
	g.remove(c, false, "/甲/关了.txt")
	if len(g.trash(c)) != 0 || g.exists("/甲/关了.txt") {
		t.Fatal("关掉回收站后应该直接删除")
	}
}

func TestTrashCleaning(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.put("/甲", "旧的.txt", "x")
	g.put("/甲", "新的.txt", "x")
	g.remove(c, false, "/甲/旧的.txt", "/甲/新的.txt")
	g.db.Exec(`UPDATE trash SET deleted_at = ? WHERE name = '旧的.txt'`, time.Now().AddDate(0, 0, -31).Unix())
	g.bin().Clean(g.ctx) // 保留天数是 0：不清
	if len(g.trash(c)) != 2 {
		t.Fatal("保留天数是 0 时不该清理")
	}
	g.days = 30
	g.bin().Clean(g.ctx)
	if rows := g.trash(c); len(rows) != 1 || rows[0].name != "新的.txt" || g.onDisk("a") != 1 {
		t.Fatalf("应该只清掉过期的：%+v", rows)
	}
	// 数据库里没有记录的（比如还原了旧备份）：补记进来，只给管理员看，能恢复到存储的根目录。
	g.db.Exec(`DELETE FROM trash`)
	dir := filepath.Join(g.dir, "a", ".lumibox-trash")
	ents, _ := os.ReadDir(dir)
	old := strings.Split(ents[0].Name(), "-")
	old[1] = time.Now().Add(-time.Hour).UTC().Format("20060102T150405Z")
	os.Rename(filepath.Join(dir, ents[0].Name()), filepath.Join(dir, strings.Join(old, "-")))
	os.Mkdir(filepath.Join(dir, "别的程序建的"), 0o755)
	g.bin().Clean(g.ctx)
	rows := g.trash(c)
	if len(rows) != 1 || !rows[0].lost || rows[0].name != "新的.txt" {
		t.Fatalf("应该补回一条：%+v", rows)
	}
	g.rule("/", "allow", access.List, access.Read, access.Write, access.Delete)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	if rows := g.trash(g.login("bob")); len(rows) != 0 {
		t.Fatalf("来历不明的只该给管理员看：%+v", rows)
	}
	if got, _ := g.restore(c, rows[0].id); len(got) != 1 || !g.exists("/甲/新的.txt") {
		t.Fatalf("补回来的应该能恢复：%v", got)
	}
	// 彻底删除。
	g.remove(c, false, "/甲/新的.txt")
	if _, out := c.do("POST", "/api/v1/fs/trash/purge", map[string]any{"ids": []int64{g.trash(c)[0].id}}); len(out["failed"].([]any)) != 0 {
		t.Fatalf("彻底删除失败：%v", out)
	}
	if len(g.trash(c)) != 0 || g.onDisk("a") != 1 {
		t.Fatalf("彻底删除之后盘上应该只剩别的程序建的目录：%d", g.onDisk("a"))
	}
}
