package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// lock 给目录设上访问密码。
func (g *gwEnv) lock(p, pwd string) {
	g.t.Helper()
	if err := g.metas.Save(meta.Meta{Path: p, Password: &meta.Field[string]{Value: pwd}}, auth.HashPassword); err != nil {
		g.t.Fatal(err)
	}
}

// wantLocked 核对打开目录 p 是不是要密码，而且用的就是 pwd；pwd 为空表示应该直接打得开。每次都用一个新的浏览器。
func (g *gwEnv) wantLocked(name, p, pwd string) {
	g.t.Helper()
	c := g.login(name)
	code, out := list(c, p)
	if pwd == "" {
		if code != 200 {
			g.t.Fatalf("%s 应该打得开：%d %v", p, code, out)
		}
		return
	}
	if code != 403 || errCode(out) != "password_required" {
		g.t.Fatalf("%s 应该要密码：%d %v", p, code, out)
	}
	if code, out := c.do("POST", "/api/v1/fs/unlock", map[string]string{"path": p, "password": pwd}); code != 200 {
		g.t.Fatalf("%s 的密码应该是 %s：%d %v", p, pwd, code, out)
	}
	if code, out := list(c, p); code != 200 {
		g.t.Fatalf("输过密码之后应该打得开 %s：%d %v", p, code, out)
	}
}

func (g *gwEnv) rename(c *client, p, name string) {
	g.t.Helper()
	if code, out := c.do("POST", "/api/v1/fs/rename", map[string]string{"path": p, "name": name}); code != 200 {
		g.t.Fatalf("把 %s 改名成 %s 失败：%d %v", p, name, code, out)
	}
}

func (g *gwEnv) move(c *client, dst string, src ...string) {
	g.t.Helper()
	if code, ec := g.runTask(c, "/api/v1/fs/move", map[string]any{"src": src, "dst": dst}); code != 200 {
		g.t.Fatalf("移动 %v 失败：%d %s", src, code, ec)
	}
}

func (g *gwEnv) dirs(ps ...string) {
	g.t.Helper()
	for _, p := range ps {
		if _, err := g.fs.Mkdir(g.ctx, path.Dir(p), path.Base(p)); err != nil {
			g.t.Fatal(err)
		}
	}
}

// 设了密码的目录改名、移动之后还要密码，密码不变；不管是从网页、批量改名还是 WebDAV 改的。
func TestPasswordFollowsFolder(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.dirs("/甲/日记", "/甲/日记/内页", "/甲/日记本", "/甲/收起来")
	g.put("/甲/日记/内页", "a.txt", "secret")
	g.lock("/甲/日记", "opensesame")
	g.lock("/甲/日记本", "another") // 名字只差一个字，不能被带着改
	admin := g.login("admin")
	bob := g.login("bob")
	bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/甲/日记", "password": "opensesame"})

	g.rename(admin, "/甲/日记", "旧日记")
	g.wantLocked("bob", "/甲/旧日记", "opensesame")
	g.wantLocked("bob", "/甲/旧日记/内页", "opensesame")
	g.wantLocked("bob", "/甲/日记本", "another")
	if code, out := list(bob, "/甲/旧日记"); code != 200 {
		t.Fatalf("已经解锁过的，改名之后不用再输一次：%d %v", code, out)
	}
	g.dirs("/甲/日记") // 原来的路径空出来了，新建的同名目录不带旧密码
	g.wantLocked("bob", "/甲/日记", "")

	g.runTask(admin, "/api/v1/fs/batch-rename", map[string]any{"dir": "/甲", "pairs": []map[string]string{{"from": "旧日记", "to": "d1"}}})
	g.wantLocked("bob", "/甲/d1", "opensesame")

	// WebDAV：同一目录里改名，和搬到别的目录里。
	app, _, err := g.auth.CreateAppPassword(g.admin, "dav", []string{"/"}, false)
	if err != nil {
		t.Fatal(err)
	}
	davMove := func(from, to string) {
		t.Helper()
		req, _ := http.NewRequest("MOVE", g.ts.URL+"/dav"+(&url.URL{Path: from}).EscapedPath(), nil)
		req.Header.Set("Destination", g.ts.URL+"/dav"+(&url.URL{Path: to}).EscapedPath())
		req.SetBasicAuth("admin", app)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 201 {
			t.Fatalf("WebDAV 移动 %s 失败：%d", from, res.StatusCode)
		}
	}
	davMove("/甲/d1", "/甲/d2")
	g.wantLocked("bob", "/甲/d2", "opensesame")
	davMove("/甲/d2", "/甲/收起来/d2")
	g.wantLocked("bob", "/甲/收起来/d2", "opensesame")

	// 改上级目录的名字，密码设在下面；再移到别的目录、别的存储。
	g.rename(admin, "/甲/收起来", "柜子")
	g.wantLocked("bob", "/甲/柜子", "")
	g.wantLocked("bob", "/甲/柜子/d2", "opensesame")
	g.move(admin, "/甲/日记", "/甲/柜子")
	g.wantLocked("bob", "/甲/日记/柜子/d2/内页", "opensesame")
	g.move(admin, "/乙", "/甲/日记/柜子")
	g.wantLocked("bob", "/乙/柜子/d2/内页", "opensesame")
	if g.exists("/甲/日记/柜子") || g.read("/乙/柜子/d2/内页/a.txt") != "secret" {
		t.Fatal("跨存储移动没有搬完")
	}
	if n := len(g.metas.List()); n != 2 {
		t.Fatalf("旧位置上的设置应该清掉，还有 %d 条：%v", n, g.metas.List())
	}
}

// 目标里已经有同名目录：两边要的密码不一样就不搬；不冲突时那里没有密码的加上，有的文件没搬过去时两边都要密码。
func TestPasswordWhenMerging(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.dirs("/甲/相册", "/甲/相册/家", "/甲/相册/旅行", "/乙/相册", "/乙/相册/家")
	g.put("/甲/相册", "同名.txt", "new")
	g.put("/甲/相册/家", "a.txt", "a")
	g.put("/乙/相册", "同名.txt", "old")
	g.lock("/甲/相册", "source")
	g.lock("/乙/相册/家", "target home")
	g.metas.Save(meta.Meta{Path: "/乙/相册", Readme: &meta.Field[string]{Value: "说明"}, Hide: &meta.Field[[]string]{Value: []string{"^x"}}}, auth.HashPassword)
	admin := g.login("admin")

	// 目标里的“家”要另一个密码；换成目标整个继承着上级的密码、只有源里的“家”另设了密码，也一样分不清。
	refused := func() {
		t.Helper()
		g.move(admin, "/乙", "/甲/相册")
		if !g.exists("/甲/相册/家/a.txt") || g.exists("/乙/相册/家/a.txt") {
			t.Fatal("两边的密码不一样，不该搬")
		}
	}
	refused()
	g.wantLocked("bob", "/乙/相册/家", "target home")
	g.metas.Delete("/乙/相册/家")
	g.metas.Delete("/甲/相册")
	g.lock("/甲/相册/家", "source home")
	g.lock("/乙", "whole target")
	refused()
	g.wantLocked("bob", "/乙/相册/家", "whole target")
	g.metas.Delete("/乙")
	g.lock("/甲/相册", "source")

	g.move(admin, "/乙", "/甲/相册") // 同名的跳过，留在原处
	if !g.exists("/甲/相册/同名.txt") || !g.exists("/乙/相册/家/a.txt") {
		t.Fatal("应该搬了一部分")
	}
	g.wantLocked("bob", "/甲/相册", "source")
	g.wantLocked("bob", "/乙/相册", "source")
	g.wantLocked("bob", "/乙/相册/家", "source home")
	if m, _ := g.metas.Get("/乙/相册"); m.Readme == nil || m.Hide == nil {
		t.Fatalf("目标原来的说明和隐藏规则丢了：%+v", m)
	}

	// 再搬一次，这回覆盖：全部过去，原处的清掉。
	if code, ec := g.runTask(admin, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/相册"}, "dst": "/乙", "conflict": "overwrite"}); code != 200 || g.exists("/甲/相册") {
		t.Fatalf("第二次应该全部搬走：%d %s", code, ec)
	}
	g.wantLocked("bob", "/乙/相册/旅行", "source")
	if _, ok := g.metas.Get("/甲/相册"); ok {
		t.Fatal("全部搬走之后，原处的设置应该清掉")
	}
}

// 没改成名时什么都不变；限制带不过去时不让改。
func TestPasswordWhenRenameFails(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.rule("/甲/锁", "deny", access.Write)
	g.dirs("/甲/锁", "/甲/占着")
	g.lock("/甲/锁", "opensesame")
	admin := g.login("admin")

	if code, _ := admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/锁", "name": "占着"}); code != 409 {
		t.Fatalf("已经有同名目录，不该改得成：%d", code)
	}
	g.wantLocked("bob", "/甲/锁", "opensesame")
	g.wantLocked("bob", "/甲/占着", "")
	if n := len(g.acc.Rules()); n != 2 {
		t.Fatalf("复制过去的规则应该撤回：%+v", g.acc.Rules())
	}

	for _, table := range []string{"metas", "rules"} {
		if _, err := g.db.Exec(`CREATE TRIGGER full BEFORE INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT, '磁盘满了'); END`); err != nil {
			t.Fatal(err)
		}
		code, out := admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/锁", "name": "新名字"})
		if code == 200 || !g.exists("/甲/锁") || g.exists("/甲/新名字") {
			t.Fatalf("%s 写不进去时不该改名：%d %v", table, code, out)
		}
		g.wantLocked("bob", "/甲/锁", "opensesame")
		if _, ok := g.metas.Get("/甲/新名字"); ok {
			t.Fatal("没有改名，带过去的设置应该撤回")
		}
		g.db.Exec(`DROP TRIGGER full`)
	}
	g.rename(admin, "/甲/锁", "新名字")
	g.wantLocked("bob", "/甲/新名字", "opensesame")
}

// 拒绝规则总是跟着走；允许规则、分享、收文件链接只在改名时跟着，搬到别的目录里不跟过去。
func TestRulesAndLinksFollow(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.user("eve", "/")
	g.rule("/甲/公开", "allow", access.List, access.Read)
	g.rule("/甲/公开/账本", "deny", access.List, access.Read)
	g.rule("/甲/公开/单子.txt", "deny", access.List, access.Read)
	g.rule("/甲/公开吗", "deny", access.List)
	g.dirs("/甲/公开", "/甲/公开/账本", "/甲/公开吗", "/甲/柜子")
	g.put("/甲/公开", "单子.txt", "list")
	g.put("/甲/公开", "照片.txt", "photo")
	admin := g.login("admin")
	bob := g.login("bob")
	_, out := admin.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/公开/照片.txt"}, "allow_download": true, "allow_preview": true})
	sid := out["id"].(string)
	lid := g.link(admin, "/甲/公开")
	open := func() bool { // 拿着分享链接的人打不打得开这个文件
		res, err := http.Get(g.ts.URL + "/sd/" + sid + "/" + url.PathEscape("照片.txt"))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode == 200 && string(b) == "photo"
	}
	if !open() {
		t.Fatal("分享应该打得开")
	}
	can := func(p string, want bool) {
		t.Helper()
		u, _ := g.auth.UserByID(2)
		if got := g.acc.Decide(u, p, access.Read) == nil; got != want {
			t.Fatalf("bob 读 %s：%v，应为 %v；规则 %+v", p, got, want, g.acc.Rules())
		}
	}
	before := g.acc.Rules()

	g.rename(admin, "/甲/公开", "分享区")
	can("/甲/分享区/照片.txt", true)
	can("/甲/分享区/账本/x", false)
	can("/甲/分享区/单子.txt", false)
	can("/甲/公开/照片.txt", false)
	if code, _ := list(bob, "/甲/分享区"); code != 200 {
		t.Fatal("改名之后原来能看的人应该还能看")
	}
	after := g.acc.Rules()
	if len(before) != len(after) || before[0].ID != after[0].ID || before[3].Path != after[3].Path {
		t.Fatalf("规则应该原样留着、只换路径：%+v", after)
	}
	if !open() {
		t.Fatal("改名之后分享应该还能用")
	}
	if _, out := admin.do("GET", recvLinks, nil); out["items"].([]any)[0].(map[string]any)["path"] != "/甲/分享区" || lid == "" {
		t.Fatalf("收文件链接没有跟着改名：%v", out)
	}

	// 搬到别的目录：拒绝的跟过去，给别人开的口子不跟。
	g.move(admin, "/甲/柜子", "/甲/分享区")
	can("/甲/柜子/分享区/照片.txt", false)
	g.rule("/甲/柜子", "allow", access.List, access.Read)
	can("/甲/柜子/分享区/照片.txt", true)
	can("/甲/柜子/分享区/账本/x", false)
	can("/甲/柜子/分享区/单子.txt", false)
	if open() {
		t.Fatal("搬到别的目录之后，分享不该跟过去")
	}

	// 跨存储也一样，逐个文件搬、同名时换了名字的也算。
	g.rule("/乙", "allow", access.List, access.Read)
	g.dirs("/乙/分享区")
	g.put("/乙/分享区", "单子.txt", "别人的")
	g.runTask(admin, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/柜子/分享区"}, "dst": "/乙", "conflict": "rename"})
	if g.read("/乙/分享区/单子 (1).txt") != "list" {
		t.Fatal("同名的应该换个名字")
	}
	can("/乙/分享区/照片.txt", true)
	can("/乙/分享区/账本/x", false)
	can("/乙/分享区/单子 (1).txt", false)
	can("/乙/分享区/单子.txt", true)
	g.move(admin, "/甲", "/乙/分享区/单子 (1).txt")
	can("/甲/单子 (1).txt", false)
	can("/乙/分享区/单子 (1).txt", true)
	if n := len(g.acc.Rules()); n != 6 {
		t.Fatalf("应该还是 6 条规则：%+v", g.acc.Rules())
	}
}

// 删掉的东西：文件夹改了名，从里面删掉的跟着走，照样要密码；恢复时换了名字的，密码也算数。
func TestPasswordAndTrash(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read, access.Write, access.Delete)
	g.dirs("/甲/日记", "/甲/日记/旧稿")
	g.put("/甲/日记", "a.txt", "secret")
	g.put("/甲/日记", "b.txt", "b")
	g.lock("/甲/日记", "opensesame")
	admin := g.login("admin")
	bob := func() *client { return g.login("bob") }

	g.remove(admin, false, "/甲/日记/a.txt", "/甲/日记/旧稿")
	g.rename(admin, "/甲/日记", "本子")
	if rows := g.trash(bob()); len(rows) != 0 {
		t.Fatalf("没输密码不该看到从里面删掉的：%+v", rows)
	}
	rows := g.trash(admin)
	if len(rows) != 2 || rows[1].path != "/甲/本子/a.txt" {
		t.Fatalf("回收站里的位置应该跟着改名：%+v", rows)
	}
	if got, _ := g.restore(admin, rows[1].id); len(got) != 1 || got[0] != "/甲/本子/a.txt" || g.exists("/甲/日记") {
		t.Fatalf("应该恢复到改名后的文件夹里：%v", got)
	}

	// 整个删掉，原处又有了同名的，恢复成“本子 (1)”。
	g.remove(admin, false, "/甲/本子")
	g.dirs("/甲/本子")
	rows = g.trash(admin)
	got, failed := g.restore(admin, rows[0].id)
	if len(got) != 1 || got[0] != "/甲/本子 (1)" {
		t.Fatalf("应该恢复成“本子 (1)”：%v %v", got, failed)
	}
	g.wantLocked("bob", "/甲/本子 (1)", "opensesame")
	g.wantLocked("bob", "/甲/本子", "opensesame")

	// 搬到别的存储：从里面删掉的还在原来那边的回收站里，原处的密码要留着看它。
	g.remove(admin, false, "/甲/本子 (1)/b.txt")
	g.move(admin, "/乙", "/甲/本子 (1)")
	g.wantLocked("bob", "/乙/本子 (1)", "opensesame")
	for _, r := range g.trash(bob()) {
		t.Fatalf("没输密码不该看到：%+v", r)
	}
}

// 通过别名看到的目录：从原处改名，设在别名那边的密码也跟着；反过来从别名改名，原处的也跟着。
func TestPasswordThroughAlias(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.dirs("/甲/照片", "/甲/照片/婚礼", "/甲/照片/收", "/乙/视频")
	g.storage("/客厅", "alias", map[string]any{"paths": "照片:/甲/照片\n视频:/乙/视频"})
	g.storage("/客厅二", "alias", map[string]any{"paths": "都在这:/客厅/照片"})
	g.lock("/客厅/照片/婚礼", "alias pass")
	g.lock("/客厅二/都在这/婚礼", "alias two")
	admin := g.login("admin")

	g.rename(admin, "/甲/照片/婚礼", "w1")
	g.wantLocked("bob", "/客厅/照片/w1", "alias pass")
	g.wantLocked("bob", "/客厅二/都在这/w1", "alias two")
	g.move(admin, "/甲/照片/收", "/甲/照片/w1")
	g.wantLocked("bob", "/客厅/照片/收/w1", "alias pass")

	g.lock("/甲/照片/收/w1", "real pass")
	g.rename(admin, "/客厅/照片/收/w1", "w2")
	g.wantLocked("bob", "/甲/照片/收/w2", "real pass")
	g.wantLocked("bob", "/客厅/照片/收/w2", "alias pass")
	g.wantLocked("bob", "/客厅二/都在这/收/w2", "alias two")
	if n := len(g.metas.List()); n != 3 {
		t.Fatalf("应该还是 3 条设置：%+v", g.metas.List())
	}
}

// 换挂载路径，里面的密码跟着；挂在它下面的别的存储没有动，密码也不动。换到自己下面去也不会乱。
func TestPasswordFollowsMount(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.dirs("/甲/锁", "/甲/锁/甲", "/甲/甲")
	os.MkdirAll(filepath.Join(g.dir, "c", "锁"), 0o755)
	g.storage("/甲/里层", "local", map[string]any{"root": filepath.Join(g.dir, "c")})
	g.lock("/甲/锁", "one")
	g.lock("/甲/锁/甲", "two")
	g.lock("/甲/里层/锁", "inner")
	var id int64
	vs, _ := g.fs.ListStorages()
	for _, v := range vs {
		if v.MountPath == "/甲" {
			id = v.ID
		}
	}
	mount := func(p string) error {
		_, err := g.fs.UpdateStorage(g.ctx, id, vfs.StorageInput{MountPath: p, Config: map[string]any{"root": filepath.Join(g.dir, "a")}})
		return err
	}
	if mount("/乙") == nil {
		t.Fatal("这个挂载路径已经有存储了")
	}
	g.wantLocked("bob", "/甲/锁", "one")
	for _, p := range []string{"/新家", "/新家/锁", "/新家"} {
		if err := mount(p); err != nil {
			t.Fatal(err)
		}
		g.wantLocked("bob", p, "")
		g.wantLocked("bob", p+"/锁", "one")
		g.wantLocked("bob", p+"/锁/甲", "two")
		g.wantLocked("bob", p+"/甲", "")
		g.wantLocked("bob", "/甲/里层/锁", "inner")
		if ms := g.metas.List(); len(ms) != 3 {
			t.Fatalf("应该还是 3 条设置：%+v", ms)
		}
	}
}

// 跨存储搬要一段时间：第一个文件放到目标之前，那里就已经要密码了。
func TestPasswordWhileMoving(t *testing.T) {
	g := newGW(t)
	g.rule("/", "allow", access.List, access.Read)
	g.rule("/甲/日记/禁", "deny", access.Read)
	g.dirs("/甲/日记", "/甲/日记/禁")
	g.put("/甲/日记", "a.txt", "secret")
	g.put("/甲/日记/禁", "b.txt", "secret")
	g.lock("/甲/日记", "opensesame")
	bob := g.user("bob", "/")
	admin := g.login("admin")
	files, next := 0, g.fs.OnMove
	g.fs.OnMove = func(mv follow.Move) (func(follow.Result), error) {
		if strings.HasSuffix(mv.From, ".txt") {
			files++
			if g.metas.Resolve(path.Dir(mv.To)).PasswordHash == "" || g.metas.Resolve(path.Dir(mv.From)).PasswordHash == "" {
				t.Errorf("搬 %s 的时候，有一边没有密码", mv.From)
			}
			if g.acc.Decide(bob, "/乙/日记/禁/b.txt", access.Read) == nil {
				t.Error("搬的时候，拒绝规则还没有带过去")
			}
		}
		return next(mv)
	}
	g.move(admin, "/乙", "/甲/日记")
	if files != 2 || g.exists("/甲/日记") {
		t.Fatalf("应该逐个搬了 2 个文件：%d", files)
	}
	g.wantLocked("bob", "/乙/日记", "opensesame")
}

// flaky 是改名、移动做成了却回报失败的存储（网络在回话时断了）。
type flaky struct{ *local.Local }

func (f flaky) Rename(ctx context.Context, obj driver.Ref, name string) (driver.Entry, error) {
	f.Local.Rename(ctx, obj, name)
	return driver.Entry{}, errors.New("连接断开")
}

func (f flaky) Move(ctx context.Context, obj, dst driver.Ref) (driver.Entry, error) {
	f.Local.Move(ctx, obj, dst)
	return driver.Entry{}, errors.New("连接断开")
}

func init() {
	driver.Register(driver.Info{Slug: "test-flaky", Name: "会断线的存储", Category: driver.CategoryLocal, Config: local.Config{}, Trash: driver.TrashMove,
		New: func() driver.Driver { return flaky{&local.Local{}} }})
}

func TestPasswordWhenOutcomeUnclear(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.storage("/云", "test-flaky", map[string]any{"root": filepath.Join(g.dir, "b")})
	g.dirs("/云/日记", "/云/收")
	g.lock("/云/日记", "opensesame")
	admin := g.login("admin")
	if code, _ := admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/云/日记", "name": "本子"}); code == 200 {
		t.Fatal("应该回报失败")
	}
	g.wantLocked("bob", "/云/本子", "opensesame")
	g.runTask(admin, "/api/v1/fs/move", map[string]any{"src": []string{"/云/本子"}, "dst": "/云/收"})
	g.wantLocked("bob", "/云/收/本子", "opensesame")
}

// 改名、移动到已经有东西的地方不会成功，但也不能在失败之前把那里的密码换成别的：
// 不然只知道自己那个目录密码的人，趁这一会儿就能打开别人的。
func TestPasswordUntouchedAtTarget(t *testing.T) {
	g := newGW(t)
	g.dirs("/甲/我的", "/甲/我的/子", "/甲/别人的", "/甲/别人的/子", "/甲/收", "/甲/收/我的")
	g.lock("/甲/我的", "mine")
	g.lock("/甲/我的/子", "mine too")
	g.lock("/甲/别人的", "theirs")
	g.lock("/甲/收", "theirs too")
	admin := g.login("admin")
	watch := map[string]string{}
	for _, p := range []string{"/甲/别人的", "/甲/别人的/子", "/甲/收/我的", "/甲/收/我的/子"} {
		watch[p] = g.metas.Resolve(p).PasswordHash
	}
	next := g.fs.OnMove
	g.fs.OnMove = func(mv follow.Move) (func(follow.Result), error) {
		settle, err := next(mv)
		for p, want := range watch {
			if g.metas.Resolve(p).PasswordHash != want {
				t.Errorf("%s → %s 的过程中，%s 的密码被换掉了", mv.From, mv.To, p)
			}
		}
		return settle, err
	}
	if code, out := admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/我的", "name": "别人的"}); code != 409 {
		t.Fatalf("已经有同名目录：%d %v", code, out)
	}
	g.move(admin, "/甲/收", "/甲/我的")
	if !g.exists("/甲/我的/子") {
		t.Fatal("已经有同名目录，不该搬过去")
	}
	if n := len(g.metas.List()); n != 4 {
		t.Fatalf("应该还是 4 条设置：%+v", g.metas.List())
	}

	// 名字只差大小写：真有另一个时不行，只是给自己换个写法时可以。
	g.dirs("/甲/abc")
	g.lock("/甲/abc", "lower")
	if os.Mkdir(filepath.Join(g.dir, "a", "ABC"), 0o755) == nil { // 不分大小写的系统上建不出来
		g.lock("/甲/ABC", "upper")
		watch["/甲/ABC"] = g.metas.Resolve("/甲/ABC").PasswordHash
		if code, out := admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/abc", "name": "ABC"}); code != 409 {
			t.Fatalf("已经有另一个只差大小写的目录：%d %v", code, out)
		}
	}
	want := g.metas.Resolve("/甲/abc").PasswordHash
	g.rename(admin, "/甲/abc", "Abc")
	if g.metas.Resolve("/甲/Abc").PasswordHash != want {
		t.Fatal("只改大小写，密码也要跟着")
	}
}

// 存储挂到一个有东西的目录上，把它盖住；挪走之后露出来，那里的密码还在。
func TestPasswordUnderMount(t *testing.T) {
	g := newGW(t)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.dirs("/甲/锁", "/乙/内")
	g.put("/甲/锁", "a.txt", "secret")
	g.lock("/甲/锁", "opensesame")
	var id int64
	vs, _ := g.fs.ListStorages()
	for _, v := range vs {
		if v.MountPath == "/乙" {
			id = v.ID
		}
	}
	mount := func(p string) error {
		_, err := g.fs.UpdateStorage(g.ctx, id, vfs.StorageInput{MountPath: p, Config: map[string]any{"root": filepath.Join(g.dir, "b")}})
		return err
	}
	g.lock("/乙", "other")
	if err := mount("/甲/锁"); err == nil {
		t.Fatalf("两边的密码不一样，不该挂上去：%v", err)
	}
	g.wantLocked("bob", "/乙", "other")
	g.metas.Delete("/乙")
	for _, p := range []string{"/甲/锁", "/乙"} {
		if err := mount(p); err != nil {
			t.Fatal(err)
		}
		g.wantLocked("bob", p, "opensesame")
	}
	g.wantLocked("bob", "/甲/锁", "opensesame")
	if g.read("/甲/锁/a.txt") != "secret" {
		t.Fatal("盖住的目录应该又露出来了")
	}
}

// 规则、密码写的大小写和目录实际的不一样时，来回改名不能越改越多；改名途中照样管着，改回来之后换的新密码要算数。
func TestRoundTripKeepsLimits(t *testing.T) {
	g := newGW(t)
	os.MkdirAll(filepath.Join(g.dir, "c"), 0o755)
	g.storage("/云", "test-nocase", map[string]any{"root": filepath.Join(g.dir, "c")})
	g.dirs("/云/照片", "/云/照片/private", "/云/照片/private/x", "/甲/secret")
	// 能共存时给旁边的目录设规则；不分大小写时用另一种写法给自己设规则。
	if _, err := os.Stat(filepath.Join(g.dir, "a", "Secret")); os.IsNotExist(err) {
		g.dirs("/甲/Secret")
	} else if err != nil {
		t.Fatal(err)
	}
	g.put("/云/照片/private", "a.txt", "X")
	bob := g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.rule("/云/照片/Private", "deny", access.Read)
	g.rule("/云/照片/Private/X", "deny", access.Read)
	g.rule("/甲/Secret", "deny", access.Read)
	g.lock("/云/照片/Private", "old-pass-1")
	state := func() string {
		var out []string
		for _, r := range g.acc.Rules() {
			out = append(out, r.Effect+" "+r.Path)
		}
		for _, m := range g.metas.List() {
			out = append(out, "密码 "+m.Path)
		}
		slices.Sort(out)
		return strings.Join(out, "，")
	}
	admin, before := g.login("admin"), ""
	for i := range 5 {
		g.rename(admin, "/云/照片/private", "Open")
		g.wantLocked("bob", "/云/照片/Open", "old-pass-1")
		if g.acc.Decide(bob, "/云/照片/Open/a.txt", access.Read) == nil || g.acc.Decide(bob, "/云/照片/Open/x/a.txt", access.Read) == nil {
			t.Fatal("改名之后规则也要管着")
		}
		g.rename(admin, "/云/照片/Open", "private")
		g.rename(admin, "/甲/secret", "临时")
		g.rename(admin, "/甲/临时", "secret")
		if g.acc.Decide(bob, "/甲/Secret/a.txt", access.Read) == nil {
			t.Fatal("来回改名后禁止规则丢了")
		}
		if i == 0 {
			before = state() // 目录自己多了一份，之后不再增加
		} else if got := state(); got != before {
			t.Fatalf("第 %d 个来回之后变成了：%s\n原来是：%s", i+1, got, before)
		}
	}

	g.lock("/云/照片/Private", "new-pass-2")
	c := g.login("bob")
	for _, x := range []struct {
		pwd  string
		code int
	}{{"old-pass-1", 403}, {"new-pass-2", 200}} {
		if code, out := c.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/云/照片/private", "password": x.pwd}); code != x.code {
			t.Errorf("输 %s 应该是 %d：%d %v", x.pwd, x.code, code, out)
		}
	}
}

// 借一个只差写法的目录来回改名，不能把旁边目录自己的规则、密码弄丢。
func TestSwapNamesKeepsLimits(t *testing.T) {
	for _, c := range []struct{ name, own, near string }{{"大小写", "secret", "Secret"}, {"结尾的点", "私密", "私密."}} {
		for _, lock := range []bool{false, true} {
			t.Run(c.name+map[bool]string{false: "，规则", true: "，密码"}[lock], func(t *testing.T) {
				g := newGW(t)
				g.dirs("/甲/" + c.own)
				g.put("/甲/"+c.own, "a.txt", "X")
				bob, who := g.user("bob", "/"), "bob"
				g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Rename)
				if lock {
					g.lock("/甲/"+c.own, "pass-word-1")
					who = "admin" // 不知道密码的人改不了它的名字
				} else {
					g.rule("/甲/"+c.own, "deny", access.Read, access.List)
				}
				h := g.login(who)
				_, err := os.Stat(filepath.Join(g.dir, "a", c.near))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				code, out := h.do("POST", "/api/v1/fs/mkdir", map[string]string{"path": "/甲", "name": c.near})
				if err == nil {
					// 文件系统把两种写法当作同一个目录。应拒绝重建，原目录来回改名后仍受保护。
					if code != 409 || errCode(out) != "exists" {
						t.Fatalf("不应重建已有目录：%d %v", code, out)
					}
					g.rename(h, "/甲/"+c.own, "u")
					g.rename(h, "/甲/u", c.own)
				} else {
					if code != 200 {
						t.Fatalf("新建目录：%d %v", code, out)
					}
					for _, x := range [][2]string{{c.near, "t"}, {c.own, "u"}, {"t", c.near}, {"u", c.own}, {c.near, "x"}} {
						g.rename(h, "/甲/"+x[0], x[1])
					}
				}
				if g.read("/甲/"+c.own+"/a.txt") != "X" {
					t.Fatal("原目录内容丢了")
				}
				if lock {
					g.wantLocked("bob", "/甲/"+c.own, "pass-word-1")
				} else if g.acc.Decide(bob, "/甲/"+c.own+"/a.txt", access.Read) == nil {
					t.Error("自己的禁止规则丢了")
				}
			})
		}
	}
}
