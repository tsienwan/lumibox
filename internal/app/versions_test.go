package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/versions"
)

// jammed 是移动到某个目录会失败的本地存储：用来看覆盖到一半失败时旧文件还在不在。
type jammed struct{ *local.Local }

func (j jammed) Move(ctx context.Context, obj, dst driver.Ref) (driver.Entry, error) {
	if strings.Contains(obj.Path, "/up-") {
		return driver.Entry{}, errors.New("磁盘出错")
	}
	return j.Local.Move(ctx, obj, dst)
}

func init() {
	driver.Register(driver.Info{Slug: "test-jammed", Name: "test-jammed", Category: driver.CategoryLocal, Config: local.Config{}, NoCache: true, Trash: driver.TrashMove,
		New: func() driver.Driver { return jammed{&local.Local{}} }})
}

type version struct {
	id   int64
	size int64
}

func (g *gwEnv) versions(c *client, p string) []version {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/fs/versions?path="+url.QueryEscape(p), nil)
	if code != 200 {
		g.t.Fatalf("读取 %s 的历史版本失败：%d %v", p, code, out)
	}
	vs := []version{}
	for _, x := range out["items"].([]any) {
		m := x.(map[string]any)
		vs = append(vs, version{int64(m["id"].(float64)), int64(m["size"].(float64))})
	}
	return vs
}

func (g *gwEnv) save(c *client, dir, name, content string) {
	g.t.Helper()
	code, out := c.do("PUT", "/api/v1/fs/upload?overwrite=1&dir="+url.QueryEscape(dir)+"&name="+url.QueryEscape(name), content)
	if code != 200 {
		g.t.Fatalf("保存 %s/%s 失败：%d %v", dir, name, code, out)
	}
}

func (g *gwEnv) old(c *client, p string, id int64) (int, string) {
	g.t.Helper()
	code, out := c.do("GET", "/vd"+escapePath(p)+"?v="+strconv.FormatInt(id, 10), nil)
	raw, _ := out["_raw"].(string)
	return code, raw
}

func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

func (g *gwEnv) keeper(p settings.Versions) *versions.Store {
	s := versions.New(g.db, g.fs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Policy = func() settings.Versions { return p }
	return s
}

func TestOverwriteKeepsVersions(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	for _, dir := range []string{"/甲", "/私密"} { // 加密层里也一样
		g.save(c, dir, "笔记.txt", "第一版")
		if vs := g.versions(c, dir+"/笔记.txt"); len(vs) != 0 {
			t.Fatalf("第一次写不该有历史版本：%v", vs)
		}
		g.save(c, dir, "笔记.txt", "第二版，长一点")
		g.save(c, dir, "笔记.txt", "第三版")
		vs := g.versions(c, dir+"/笔记.txt")
		if len(vs) != 2 || vs[0].size != int64(len("第二版，长一点")) || g.read(dir+"/笔记.txt") != "第三版" {
			t.Fatalf("%s 的历史版本不对：%v", dir, vs)
		}
		if code, got := g.old(c, dir+"/笔记.txt", vs[1].id); code != 200 || got != "第一版" {
			t.Fatalf("旧版本的内容不对：%d %q", code, got)
		}
		// 换回第一版：现在的第三版留成历史版本。
		if code, out := c.do("POST", "/api/v1/fs/versions/restore", map[string]any{"path": dir + "/笔记.txt", "id": vs[1].id}); code != 200 {
			t.Fatalf("换回失败：%d %v", code, out)
		}
		if got := g.read(dir + "/笔记.txt"); got != "第一版" {
			t.Fatalf("换回之后的内容不对：%q", got)
		}
		now := g.versions(c, dir+"/笔记.txt")
		if len(now) != 2 {
			t.Fatalf("换回之后应该还有两个版本：%v", now)
		}
		if _, got := g.old(c, dir+"/笔记.txt", now[0].id); got != "第三版" {
			t.Fatalf("换回时没有留下当前的内容：%q", got)
		}
		if code, _ := c.do("POST", "/api/v1/fs/versions/restore", map[string]any{"path": dir + "/笔记.txt", "id": vs[1].id}); code != 404 {
			t.Fatalf("已经换回的版本不该还能换：%d", code)
		}
		if code, _ := c.do("POST", "/api/v1/fs/versions/remove", map[string]any{"path": dir + "/笔记.txt", "id": now[0].id}); code != 200 || len(g.versions(c, dir+"/笔记.txt")) != 1 {
			t.Fatalf("没有删掉一个版本：%d", code)
		}
	}
	// 临时子目录都收拾干净了，回收站里看不到历史版本。
	for _, e := range g.trashDirs("a") {
		if strings.HasPrefix(e, "up-") {
			t.Fatalf("留下了临时子目录：%v", e)
		}
	}
	if rows := g.trash(c); len(rows) != 0 {
		t.Fatalf("历史版本跑进了回收站：%v", rows)
	}
	code, out := c.do("GET", "/api/v1/admin/versions", nil)
	if code != 200 || out["count"] != 10.0 || len(out["storages"].([]any)) != 2 {
		t.Fatalf("占用统计不对：%d %v", code, out)
	}
}

func (g *gwEnv) trashDirs(dir string) (names []string) {
	ents, _ := os.ReadDir(filepath.Join(g.dir, dir, ".lumibox-trash"))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// 中途断掉、放不上去、和没有旧内容可留的情况。
func TestOverwriteFailureKeepsOriginal(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.put("/甲", "a.txt", "原来的")
	_, err := g.fs.Put(g.ctx, "/甲", driver.Upload{Name: "a.txt", Size: -1, Overwrite: true, Reader: io.MultiReader(strings.NewReader("一半"), broken{})})
	if err == nil || g.read("/甲/a.txt") != "原来的" || len(g.versions(c, "/甲/a.txt")) != 0 || len(g.trashDirs("a")) != 0 {
		t.Fatalf("上传断掉之后应该和没传过一样：%v %v", err, g.trashDirs("a"))
	}

	dir := filepath.Join(g.dir, "jam")
	os.MkdirAll(dir, 0o755)
	g.storage("/卡", "test-jammed", map[string]any{"root": dir})
	g.put("/卡", "a.txt", "原来的")
	_, err = g.fs.Put(g.ctx, "/卡", driver.Upload{Name: "a.txt", Size: 3, Overwrite: true, Reader: strings.NewReader("new")})
	if err == nil || g.read("/卡/a.txt") != "原来的" || len(g.versions(c, "/卡/a.txt")) != 0 {
		t.Fatalf("换不上去时旧文件要放回原处：%v", err)
	}

	// 先写空文件占位再写内容（WebDAV 客户端的习惯）：空的不用留。
	g.save(c, "/甲", "b.txt", "")
	g.save(c, "/甲", "b.txt", "内容")
	if vs := g.versions(c, "/甲/b.txt"); len(vs) != 0 {
		t.Fatalf("空文件不该留成历史版本：%v", vs)
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("断了") }

func TestVersionsFollowTheFile(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "文档")
	g.save(c, "/甲/文档", "a.txt", "一")
	g.save(c, "/甲/文档", "a.txt", "二")

	// 改名、挪到别的目录、上级目录改名，都跟着走。
	c.do("POST", "/api/v1/fs/rename", map[string]any{"path": "/甲/文档/a.txt", "name": "乙方 合同.txt"})
	c.do("POST", "/api/v1/fs/rename", map[string]any{"path": "/甲/文档", "name": "归档"})
	g.fs.Mkdir(g.ctx, "/甲", "目标")
	g.runTask(c, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/归档"}, "dst": "/甲/目标", "conflict": "skip"})
	p := "/甲/目标/归档/乙方 合同.txt"
	vs := g.versions(c, p)
	if len(vs) != 1 {
		t.Fatalf("历史版本没有跟着文件走：%v", vs)
	}
	if code, _ := c.do("POST", "/api/v1/fs/versions/restore", map[string]any{"path": p, "id": vs[0].id}); code != 200 || g.read(p) != "一" {
		t.Fatalf("改过名的文件换不回旧版本：%d", code)
	}

	// 放进回收站再恢复，历史版本还在；彻底删除就一起没了。
	g.remove(c, false, p)
	if code, _ := c.do("GET", "/api/v1/fs/versions?path="+url.QueryEscape(p), nil); code != 404 {
		t.Fatalf("文件删了就不该还能看到历史版本：%d", code)
	}
	g.restore(c, g.trash(c)[0].id)
	if len(g.versions(c, p)) != 1 {
		t.Fatal("恢复之后历史版本不见了")
	}
	g.remove(c, false, p)
	c.do("POST", "/api/v1/fs/trash/purge", map[string]any{"ids": []int64{g.trash(c)[0].id}})
	g.keeper(settings.DefaultVersions()).Clean(g.ctx)
	if n := g.trashDirs("a"); len(n) != 0 {
		t.Fatalf("彻底删除之后旧版本还占着空间：%v", n)
	}
	g.save(c, "/甲", "z.txt", "一")
	g.save(c, "/甲", "z.txt", "二")
	g.remove(c, true, "/甲/z.txt")
	g.keeper(settings.DefaultVersions()).Clean(g.ctx)
	if n := g.trashDirs("a"); len(n) != 0 {
		t.Fatalf("永久删除之后旧版本还占着空间：%v", n)
	}
}

func TestVersionsThroughAlias(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "资料")
	g.storage("/别名", "alias", map[string]any{"paths": "资料:/甲/资料"})
	g.save(c, "/别名/资料", "a.txt", "一")
	g.save(c, "/别名/资料", "a.txt", "二")
	if vs := g.versions(c, "/甲/资料/a.txt"); len(vs) != 1 {
		t.Fatalf("经别名覆盖的，在原来的位置也该看得到：%v", vs)
	}
	vs := g.versions(c, "/别名/资料/a.txt")
	if code, _ := c.do("POST", "/api/v1/fs/versions/restore", map[string]any{"path": "/别名/资料/a.txt", "id": vs[0].id}); code != 200 || g.read("/甲/资料/a.txt") != "一" {
		t.Fatalf("经别名换回失败：%d", code)
	}
}

func TestVersionsPermissions(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	g.auth.CreateUser("writer", "password1", auth.RoleUser, "/")
	reader, _ := g.auth.CreateUser("reader", "password1", auth.RoleUser, "/")
	g.fs.Mkdir(g.ctx, "/甲", "锁")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Delete)
	g.acc.SaveRule(access.Rule{SubjectKind: access.SubjectUser, SubjectID: reader.ID, Path: "/甲", Actions: []access.Action{access.Write, access.Delete}, Effect: "deny"})
	for _, dir := range []string{"/甲", "/甲/锁", "/乙"} {
		g.save(admin, dir, "a.txt", "旧内容")
		g.save(admin, dir, "a.txt", "新")
	}
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	id := g.versions(admin, "/甲/a.txt")[0].id
	locked, other := g.versions(admin, "/甲/锁/a.txt")[0].id, g.versions(admin, "/乙/a.txt")[0].id

	w, r := g.login("writer"), g.login("reader")
	if code, got := g.old(w, "/甲/a.txt", id); code != 200 || got != "旧内容" {
		t.Fatalf("能改文件的人应该看得到旧版本：%d", code)
	}
	// 只能读的人：列不出来、下载不了、换不回去。
	q := "/api/v1/fs/versions?path=" + url.QueryEscape("/甲/a.txt")
	if code, _ := r.do("GET", q, nil); code != 403 {
		t.Fatalf("只读的人不该看到历史版本：%d", code)
	}
	if code, _ := g.old(r, "/甲/a.txt", id); code != 403 {
		t.Fatalf("只读的人不该下载到旧内容：%d", code)
	}
	if code, _ := r.do("POST", "/api/v1/fs/versions/restore", map[string]any{"path": "/甲/a.txt", "id": id}); code != 403 {
		t.Fatalf("只读的人不该能换回：%d", code)
	}
	// 拿别处的版本编号来套自己能看的路径、没解锁的目录、没权限的存储。
	if code, _ := g.old(w, "/甲/a.txt", locked); code != 404 {
		t.Fatalf("别的文件的版本不该能取到：%d", code)
	}
	if code, _ := g.old(w, "/甲/锁/a.txt", locked); code != 403 {
		t.Fatalf("没输目录密码不该能看：%d", code)
	}
	if code, _ := g.old(w, "/乙/a.txt", other); code != 403 {
		t.Fatalf("没有权限的存储不该能看：%d", code)
	}
	anon := newClient(t, g.ts.URL)
	if code, _ := anon.do("GET", q, nil); code != 401 {
		t.Fatalf("没登录不该能看：%d", code)
	}
	if code, _ := w.do("GET", "/api/v1/admin/versions", nil); code != 403 {
		t.Fatalf("普通用户不该看到占用统计：%d", code)
	}
	// 沙箱策略和别的文件一样。
	resp, err := w.c.Get(w.base + "/vd" + escapePath("/甲/a.txt") + "?v=" + strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("旧版本的内容没有放进沙箱：%q", resp.Header.Get("Content-Security-Policy"))
	}
}

func TestVersionRetention(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	if code, _ := c.do("PUT", "/api/v1/admin/settings/versions", map[string]any{"count": 101, "days": 30}); code != 400 {
		t.Fatalf("份数超出范围应该拒绝：%d", code)
	}
	if code, out := c.do("PUT", "/api/v1/admin/settings/versions", map[string]any{"count": 2, "days": 30}); code != 200 {
		t.Fatalf("保存设置失败：%d %v", code, out)
	}
	for i := range 5 {
		g.save(c, "/甲", "a.txt", "第 "+strconv.Itoa(i)+" 版")
	}
	vs := g.versions(c, "/甲/a.txt")
	if len(vs) != 2 {
		t.Fatalf("应该只留最近两份：%v", vs)
	}
	if _, got := g.old(c, "/甲/a.txt", vs[1].id); got != "第 2 版" {
		t.Fatalf("留下的不是最近的：%q", got)
	}
	k := g.keeper(settings.Versions{Count: 2, Days: 30})
	k.Clean(g.ctx)
	if n := g.trashDirs("a"); len(n) != 2 {
		t.Fatalf("挤掉的版本没有从盘上删掉：%v", n)
	}
	// 过期的清掉。
	g.db.Exec(`UPDATE versions SET at = ? WHERE id = ?`, time.Now().AddDate(0, 0, -31).Unix(), vs[1].id)
	k.Clean(g.ctx)
	if n := g.trashDirs("a"); len(n) != 1 || len(g.versions(c, "/甲/a.txt")) != 1 {
		t.Fatalf("过期的版本没有清掉：%v", n)
	}
	// 不留了：以前留下的也清掉，之后覆盖就是直接覆盖。
	c.do("PUT", "/api/v1/admin/settings/versions", map[string]any{"count": 0, "days": 30})
	g.save(c, "/甲", "a.txt", "最后一版")
	g.keeper(settings.Versions{}).Clean(g.ctx)
	if n := g.trashDirs("a"); len(n) != 0 || len(g.versions(c, "/甲/a.txt")) != 0 {
		t.Fatalf("关掉之后还留着：%v", n)
	}
}

// 进程在“旧的已经移走、新的还没换上”的那一下被杀掉：下次启动把旧文件放回去。
func TestInterruptedOverwriteIsSettled(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.put("/甲", "a.txt", "原来的")
	k := g.keeper(settings.DefaultVersions())
	id, inner, _ := g.fs.Home("/甲/a.txt")
	it, _ := g.fs.Stat(g.ctx, "/甲/a.txt")
	tok, err := k.Keep(id, inner, it)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.fs.MoveToTrash(g.ctx, "/甲/a.txt", tok); err != nil {
		t.Fatal(err)
	}
	g.db.Exec(`UPDATE versions SET at = at - 100`)
	g.keeper(settings.DefaultVersions()).Clean(g.ctx)
	if g.read("/甲/a.txt") != "原来的" || len(g.versions(c, "/甲/a.txt")) != 0 {
		t.Fatal("中断的覆盖没有收拾好")
	}
}

// 记录丢了的旧版本（把数据库还原成更早的备份）补成回收站里的一项，不会一直占着空间没人知道；有记录的不动。
func TestOrphanVersionsGoToTrash(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.save(c, "/甲", "a.txt", "一")
	g.save(c, "/甲", "a.txt", "二")
	g.save(c, "/甲", "a.txt", "三")
	root := filepath.Join(g.dir, "a", ".lumibox-trash")
	names := g.trashDirs("a")
	parts := strings.Split(names[0], "-")
	parts[2] = time.Now().Add(-time.Hour).UTC().Format("20060102T150405Z")
	os.Rename(filepath.Join(root, names[0]), filepath.Join(root, strings.Join(parts, "-")))
	os.Mkdir(filepath.Join(root, "up-"+time.Now().AddDate(0, 0, -8).UTC().Format("20060102T150405Z")+"-x"), 0o755)
	g.days = 30
	g.bin().Clean(g.ctx)
	rows := g.trash(c)
	if len(rows) != 1 || !rows[0].lost || rows[0].name != "a.txt" {
		t.Fatalf("没有记录的旧版本应该补进回收站：%+v", rows)
	}
	if n := g.trashDirs("a"); len(n) != 2 {
		t.Fatalf("没传完的临时子目录没有清掉：%v", n)
	}
}
