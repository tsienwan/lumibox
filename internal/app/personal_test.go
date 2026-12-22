package app

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/vfs"
)

type favRow struct {
	id    int64
	path  string
	state string
}

func favRows(out map[string]any) []favRow {
	rows := []favRow{}
	for _, x := range out["items"].([]any) {
		m := x.(map[string]any)
		rows = append(rows, favRow{int64(m["id"].(float64)), m["path"].(string), m["state"].(string)})
	}
	return rows
}

func (g *gwEnv) favs(c *client) []favRow {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/me/favorites", nil)
	if code != 200 {
		g.t.Fatalf("读取收藏失败：%d %v", code, out)
	}
	return favRows(out)
}

func (g *gwEnv) fav(c *client, paths ...string) {
	g.t.Helper()
	if code, out := c.do("POST", "/api/v1/me/favorites", map[string]any{"paths": paths}); code != 200 {
		g.t.Fatalf("收藏 %v 失败：%d %v", paths, code, out)
	}
}

// want 把收藏写成“路径 状态”逐行比较；状态是 ok 时省略。
func (g *gwEnv) wantFavs(c *client, want ...string) {
	g.t.Helper()
	var got []string
	for _, r := range g.favs(c) {
		if r.state == "ok" {
			got = append(got, r.path)
		} else {
			got = append(got, r.path+" "+r.state)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		g.t.Fatalf("收藏不对：\n得到 %q\n应为 %q", got, want)
	}
}

func (g *gwEnv) user(name, root string) *auth.User {
	g.t.Helper()
	u, err := g.auth.CreateUser(name, "password1", auth.RoleUser, root)
	if err != nil {
		g.t.Fatal(err)
	}
	return u
}

func list(c *client, p string) (int, map[string]any) {
	c.t.Helper()
	return c.do("GET", "/api/v1/fs/list?path="+url.QueryEscape(p), nil)
}

func TestFavorites(t *testing.T) {
	g := newGW(t)
	g.fs.Mkdir(g.ctx, "/甲", "项目")
	g.fs.Mkdir(g.ctx, "/甲/项目", "图")
	g.put("/甲/项目/图", "a_1.png", "x")
	g.put("/甲", "项目0.txt", "x") // 和“项目”只差最后一个字，不能被当成它下面的内容
	c := g.login("admin")

	g.fav(c, "/甲/项目/图", "/甲/项目/图/a_1.png")
	g.fav(c, "/甲/项目0.txt", "/甲/项目/图") // 重复收藏不算错，位置不变
	g.wantFavs(c, "/甲/项目/图", "/甲/项目/图/a_1.png", "/甲/项目0.txt")
	for p, want := range map[string]int{"/": 400, "/甲/没有": 404, "/甲/../乙": 403} {
		if code, out := c.do("POST", "/api/v1/me/favorites", map[string]any{"paths": []string{p}}); code != want {
			t.Errorf("收藏 %s 应该是 %d：%d %v", p, want, code, out)
		}
	}

	// 排序：没提到的排在后面。
	rows := g.favs(c)
	if code, out := c.do("PUT", "/api/v1/me/favorites/order", map[string]any{"ids": []int64{rows[2].id, rows[1].id}}); code != 200 {
		t.Fatalf("排序失败：%d %v", code, out)
	}
	g.wantFavs(c, "/甲/项目0.txt", "/甲/项目/图/a_1.png", "/甲/项目/图")

	// 改名上级目录，收藏和播放进度都跟着走，名字相近的不受影响。
	c.do("PUT", "/api/v1/me/progress", map[string]any{"path": "/甲/项目/图/a_1.png", "seconds": 42})
	if code, out := c.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/项目", "name": "新项目"}); code != 200 {
		t.Fatalf("改名失败：%d %v", code, out)
	}
	g.wantFavs(c, "/甲/项目0.txt", "/甲/新项目/图/a_1.png", "/甲/新项目/图")
	if _, out := c.do("GET", "/api/v1/me/progress?path="+url.QueryEscape("/甲/新项目/图/a_1.png"), nil); out["seconds"] != 42.0 {
		t.Fatalf("播放进度没有跟着改名走：%v", out)
	}

	// 跨存储移动（逐个复制再删）、同一存储里移动、批量改名。
	g.runTask(c, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/新项目"}, "dst": "/乙"})
	g.wantFavs(c, "/甲/项目0.txt", "/乙/新项目/图/a_1.png", "/乙/新项目/图")
	g.runTask(c, "/api/v1/fs/move", map[string]any{"src": []string{"/乙/新项目/图"}, "dst": "/乙"})
	g.wantFavs(c, "/甲/项目0.txt", "/乙/图/a_1.png", "/乙/图")
	g.runTask(c, "/api/v1/fs/batch-rename", map[string]any{"dir": "/乙/图", "pairs": []map[string]string{{"from": "a_1.png", "to": "b.png"}}})
	g.wantFavs(c, "/甲/项目0.txt", "/乙/图/b.png", "/乙/图")
	// 目标里有同名文件、改了名字才放进去的，收藏跟着新名字。
	g.put("/乙", "项目0.txt", "y")
	g.runTask(c, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/项目0.txt"}, "dst": "/乙", "conflict": "rename"})
	g.wantFavs(c, "/乙/项目0 (1).txt", "/乙/图/b.png", "/乙/图")

	// 换挂载路径：里面的跟着走，挂在它下面的别的存储不动。
	g.storage("/乙/里层", "local", map[string]any{"root": g.dir + "/a"})
	g.put("/乙/里层", "in.txt", "x")
	g.fav(c, "/乙/里层/in.txt")
	var id int64
	vs, _ := g.fs.ListStorages()
	for _, v := range vs {
		if v.MountPath == "/乙" {
			id = v.ID
		}
	}
	if _, err := g.fs.UpdateStorage(g.ctx, id, vfs.StorageInput{MountPath: "/丙", Config: map[string]any{"root": g.dir + "/b"}}); err != nil {
		t.Fatal(err)
	}
	g.wantFavs(c, "/丙/项目0 (1).txt", "/丙/图/b.png", "/丙/图", "/乙/里层/in.txt")

	// 删掉之后标出来，从回收站恢复之后又能用；在外面删的，列目录时发现。
	g.remove(c, false, "/丙/图")
	g.wantFavs(c, "/丙/项目0 (1).txt", "/丙/图/b.png missing", "/丙/图 missing", "/乙/里层/in.txt")
	if ok, failed := g.restore(c, g.trash(c)[0].id); len(ok) != 1 {
		t.Fatalf("恢复失败：%v", failed)
	}
	g.wantFavs(c, "/丙/项目0 (1).txt", "/丙/图/b.png", "/丙/图", "/乙/里层/in.txt")
	if err := g.fs.Remove(g.ctx, "/丙/图/b.png"); err != nil {
		t.Fatal(err)
	}
	list(c, "/丙/图")
	g.wantFavs(c, "/丙/项目0 (1).txt", "/丙/图/b.png missing", "/丙/图", "/乙/里层/in.txt")
	g.put("/丙/图", "b.png", "x")
	list(c, "/丙/图")
	g.wantFavs(c, "/丙/项目0 (1).txt", "/丙/图/b.png", "/丙/图", "/乙/里层/in.txt")

	// 移除。
	rows = g.favs(c)
	if code, out := c.do("POST", "/api/v1/me/favorites/remove", map[string]any{"ids": []int64{rows[0].id, rows[3].id}}); code != 200 || len(favRows(out)) != 2 {
		t.Fatalf("移除失败：%d %v", code, out)
	}
	g.wantFavs(c, "/丙/图/b.png", "/丙/图")
}

// 收藏只有本人看得到，并且每次都按现在的权限判定：没权限、被隐藏的只剩当时的名字，锁着的只给出要去解锁的目录。
func TestFavoritesRespectAccess(t *testing.T) {
	g := newGW(t)
	g.storage("/保险箱", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery",
		"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "lock_minutes": 5.0})
	g.put("/保险箱", "日记.txt", "secret")
	g.fs.Mkdir(g.ctx, "/甲", "家")
	g.fs.Mkdir(g.ctx, "/甲/家", "账本")
	g.put("/甲/家/账本", "一月.txt", "x")
	g.put("/甲", "外面.txt", "x")
	g.rule("/甲", "allow", access.List, access.Read, access.Rename, access.Write)
	g.user("bob", "/甲/家")
	bob, admin := g.login("bob"), g.login("admin")

	// 别人看不到、动不了；没登录的不能用。
	g.fav(bob, "/账本", "/账本/一月.txt")
	g.wantFavs(admin)
	ids := []int64{g.favs(bob)[0].id}
	admin.do("POST", "/api/v1/me/favorites/remove", map[string]any{"ids": ids})
	admin.do("PUT", "/api/v1/me/favorites/order", map[string]any{"ids": []int64{g.favs(bob)[1].id}})
	g.wantFavs(bob, "/账本", "/账本/一月.txt")
	if code, _ := newClient(t, g.ts.URL).do("GET", "/api/v1/me/favorites", nil); code != http.StatusUnauthorized {
		t.Fatalf("没登录应该拒绝：%d", code)
	}
	// 根目录以外、没权限的不能收藏。
	g.rule("/甲/家/禁区", "deny", access.List)
	g.fs.Mkdir(g.ctx, "/甲/家", "禁区")
	if code, _ := bob.do("POST", "/api/v1/me/favorites", map[string]any{"paths": []string{"/禁区"}}); code != 403 {
		t.Fatalf("没有权限的不能收藏：%d", code)
	}

	// 设了密码、没解锁：只说要去哪里解锁，不露出里面的名字。
	if err := g.metas.Save(meta.Meta{Path: "/甲/家/账本", Password: &meta.Field[string]{Value: "door-pass"}}, auth.HashPassword); err != nil {
		t.Fatal(err)
	}
	g.wantFavs(bob, "/账本", "/账本 locked")
	if code, _ := bob.do("POST", "/api/v1/me/favorites", map[string]any{"paths": []string{"/账本/一月.txt"}}); code != 403 {
		t.Fatalf("没解锁的目录里不能收藏：%d", code)
	}
	if code, out := bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/账本", "password": "door-pass"}); code != 200 {
		t.Fatalf("解锁失败：%d %v", code, out)
	}
	g.wantFavs(bob, "/账本", "/账本/一月.txt")

	// 收回权限之后，管理员再改名也不会让新名字露出来；还回来就又能用。
	r, err := g.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/甲/家", Actions: []access.Action{access.List, access.Read}, Effect: "deny"})
	if err != nil {
		t.Fatal(err)
	}
	admin.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/家/账本", "name": "裁员名单"})
	g.wantFavs(bob, "/账本 denied", "/账本/一月.txt denied")
	g.acc.DeleteRule(r.ID)
	g.wantFavs(bob, "/裁员名单", "/裁员名单/一月.txt")
	// 被隐藏的也一样。
	if err := g.metas.Save(meta.Meta{Path: "/甲/家", Hide: &meta.Field[[]string]{Value: []string{"裁员"}}}, auth.HashPassword); err != nil {
		t.Fatal(err)
	}
	if rows := g.favs(bob); rows[0].state != "denied" {
		t.Fatalf("被隐藏的收藏应该当作没权限：%v", rows)
	}

	// 锁着的加密库对管理员也一样。
	if code, _ := admin.do("POST", "/api/v1/me/favorites", map[string]any{"paths": []string{"/保险箱/日记.txt"}}); code != 403 {
		t.Fatalf("锁着时不能收藏：%d", code)
	}
	unlock := func() {
		t.Helper()
		if code, out := admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "password1"}); code != 200 {
			t.Fatalf("解锁失败：%d %v", code, out)
		}
	}
	unlock()
	g.fav(admin, "/保险箱/日记.txt")
	admin.do("POST", "/api/v1/fs/vault/lock", map[string]string{"path": "/保险箱"})
	g.wantFavs(admin, "/保险箱 locked")
	unlock()
	g.wantFavs(admin, "/保险箱/日记.txt")
}

func TestFavoritesLimit(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	if code, _ := c.do("POST", "/api/v1/me/favorites", map[string]any{"paths": []string{}}); code != 400 {
		t.Fatalf("空的应该拒绝：%d", code)
	}
	if _, err := g.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200)
		INSERT INTO favorites(user_id, path, parent, is_dir, shown, pos) SELECT ?, '/甲/' || i, '/甲', 0, '/甲/' || i, i FROM n`, g.admin.ID); err != nil {
		t.Fatal(err)
	}
	g.put("/甲", "多一个.txt", "x")
	if code, out := c.do("POST", "/api/v1/me/favorites", map[string]any{"paths": []string{"/甲/多一个.txt"}}); code != 400 {
		t.Fatalf("满了应该拒绝：%d %v", code, out)
	}
	if n := len(g.favs(c)); n != 200 {
		t.Fatalf("满了之后不应该多出来：%d", n)
	}
}
