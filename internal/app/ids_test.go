package app

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
	"github.com/tsienwan/lumibox/internal/secrets"
)

// ok 发一个应该成功的请求，返回结果里的编号（没有就是 0）。
func (c *client) ok(method, p string, body any) int64 {
	c.t.Helper()
	code, out := c.do(method, p, body)
	if code != 200 {
		c.t.Fatalf("%s %s：%d %v", method, p, code, out)
	}
	id, _ := out["id"].(float64)
	return int64(id)
}

// refused 发一个应该被拒绝的请求，并核对原因。
func (c *client) refused(method, p string, body any, msg string) {
	c.t.Helper()
	code, out := c.do(method, p, body)
	e, _ := out["error"].(map[string]any)
	if code != 400 || e["message"] != msg {
		c.t.Errorf("%s %s 应该被拒绝，说“%s”：%d %v", method, p, msg, code, out)
	}
}

func userBody(name string, groups ...int64) map[string]any {
	return map[string]any{"name": name, "password": "password1", "role": "user", "root": "/", "groups": groups}
}

// 删掉用户以后，他的没到期的签名地址不能用；再新建一个用户也不会重新能用，操作记录也不会算到新用户名下。
func TestDeletedUserLinksStayDead(t *testing.T) {
	g := newGW(t)
	g.put("/甲", "a.txt", "正文")
	g.put("/甲", "0.ts", "一段")
	g.put("/甲", "片.m3u8", "#EXTM3U\n0.ts\n")
	g.rule("/甲", "allow", access.List, access.Read)
	admin := g.login("admin")
	bobID := admin.ok("POST", "/api/v1/admin/users", userBody("bob"))
	_, out := g.login("bob").do("POST", "/api/v1/fs/links", map[string]any{"paths": []string{"/甲/a.txt", "/甲/片.m3u8"}})
	files, _ := out["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("取下载地址：%v", out)
	}
	anon := newClient(t, g.ts.URL)
	links := map[string]string{} // 地址 → 内容
	open := func(u string) {
		t.Helper()
		code, _, body := anon.get(u)
		if code != 200 {
			t.Fatalf("删掉用户之前应该能下载 %s：%d %s", u, code, body)
		}
		links[u] = body
	}
	var list string
	for _, f := range files {
		u, _ := url.Parse(f.(map[string]any)["url"].(string))
		if filepath.Ext(u.Path) == ".m3u8" {
			q := u.Query()
			q.Del("download") // 播放时才改写里面的地址
			u.RawQuery = q.Encode()
			list = u.String()
		}
		open(u.String())
	}
	seg := regexp.MustCompile(`(?m)^/[dp]/.*$`).FindString(links[list])
	if seg == "" {
		t.Fatalf("播放列表里应该有签名地址：%q", links[list])
	}
	open(seg)

	dead := func(when string) {
		t.Helper()
		for u := range links {
			if code, _, body := anon.get(u); code == 200 {
				t.Errorf("%s，%s 不该还能下载：%s", when, u, body)
			}
		}
	}
	admin.ok("DELETE", fmt.Sprint("/api/v1/admin/users/", bobID), nil)
	dead("删掉用户以后")
	eveID := admin.ok("POST", "/api/v1/admin/users", userBody("eve"))
	if eveID <= bobID {
		t.Errorf("新用户拿到了用过的编号 %d", eveID)
	}
	eve := g.login("eve")
	if code, _, _ := eve.get("/d" + escaped("/甲/a.txt")); code != http.StatusOK {
		t.Fatalf("新用户自己应该能下载：%d", code) // 不然下面的“不能用”说明不了什么
	}
	dead("新建用户以后")
	var n int
	g.db.QueryRow(`SELECT COUNT(*) FROM events WHERE user_id = ? AND user_name <> 'eve'`, eveID).Scan(&n)
	if n != 0 {
		t.Errorf("有 %d 条操作记录算到了新用户名下", n)
	}
}

// 开着没刷新的旧窗口：要改的那个已经在别处删掉、又新建了一个时，要说它没了，不能改到、删到新的那个。
func TestStalePagesMissNewRows(t *testing.T) {
	g := newGW(t)
	g.put("/甲", "a.txt", "正文")
	admin := g.login("admin")
	at := func(kind string, id int64) string { return fmt.Sprintf("/api/v1/admin/%s/%d", kind, id) }

	groupRule := func(id int64) map[string]any {
		return map[string]any{"subject_kind": "group", "subject_id": id, "path": "/甲", "actions": []string{"list", "read"}, "effect": "allow"}
	}
	oldGroup := admin.ok("POST", "/api/v1/admin/groups", map[string]any{"name": "旧组"})
	oldRule := admin.ok("POST", "/api/v1/admin/rules", groupRule(oldGroup))
	oldUser := admin.ok("POST", "/api/v1/admin/users", userBody("bob", oldGroup))
	storage := func(mount string) map[string]any {
		return map[string]any{"mount_path": mount, "driver": "local", "config": map[string]any{"root": filepath.Join(g.dir, "a")}}
	}
	oldStorage := admin.ok("POST", "/api/v1/admin/storages", storage("/旧"))
	if code, _ := list(g.login("bob"), "/甲"); code != 200 {
		t.Fatalf("组里的人应该看得到：%d", code)
	}

	admin.ok("DELETE", at("users", oldUser), nil)
	admin.ok("DELETE", at("rules", oldRule), nil)
	admin.ok("DELETE", at("groups", oldGroup), nil)
	admin.ok("DELETE", at("storages", oldStorage), nil)
	group := admin.ok("POST", "/api/v1/admin/groups", map[string]any{"name": "新组"})
	user := admin.ok("POST", "/api/v1/admin/users", userBody("eve", group))
	rule := admin.ok("POST", "/api/v1/admin/rules", map[string]any{"subject_kind": "user", "subject_id": user, "path": "/乙", "actions": []string{"list"}, "effect": "allow"})
	st := admin.ok("POST", "/api/v1/admin/storages", storage("/新"))

	admin.refused("PUT", at("users", oldUser), userBody("bob"), "没有这个用户")
	admin.refused("DELETE", at("users", oldUser), nil, "没有这个用户")
	admin.refused("PUT", at("groups", oldGroup), map[string]any{"name": "改名"}, "组不存在")
	admin.refused("PUT", at("rules", oldRule), groupRule(group), "规则不存在")
	admin.refused("POST", "/api/v1/admin/rules", groupRule(oldGroup), "组不存在")
	stale := groupRule(oldUser)
	stale["subject_kind"] = "user"
	admin.refused("POST", "/api/v1/admin/rules", stale, "没有这个用户")
	if code, out := admin.do("PUT", at("storages", oldStorage), storage("/改过")); code == 200 {
		t.Errorf("改已经删掉的存储应该报错：%v", out)
	}
	for _, k := range []struct {
		kind string
		id   int64
	}{{"groups", oldGroup}, {"rules", oldRule}, {"storages", oldStorage}} {
		admin.do("DELETE", at(k.kind, k.id), nil) // 已经没了，说不说都行，别删到新的
	}

	for q, id := range map[string]int64{
		`SELECT COUNT(*) FROM users WHERE id = ? AND name = 'eve' AND root = '/'`:           user,
		`SELECT COUNT(*) FROM groups WHERE id = ? AND name = '新组'`:                          group,
		`SELECT COUNT(*) FROM rules WHERE id = ? AND subject_kind = 'user' AND path = '/乙'`: rule,
		`SELECT COUNT(*) FROM storages WHERE id = ? AND mount_path = '/新'`:                  st,
	} {
		var n int
		if g.db.QueryRow(q, id).Scan(&n); n != 1 {
			t.Errorf("新的那个被改了：%s", q)
		}
	}
	eve := g.login("eve")
	if code, _ := list(eve, "/甲"); code == 200 {
		t.Error("给旧组的规则落到了新组头上")
	}
	if code, _ := list(eve, "/乙"); code != 200 {
		t.Errorf("给新用户的规则应该还在：%d", code)
	}
}

// 旧的“修改用户”窗口里还选着已经删掉的组：整个不保存，不能改了一半，把别的组也弄丢（组上可能有禁止的规则）。
func TestSaveUserWithGoneGroup(t *testing.T) {
	g := newGW(t)
	g.put("/甲", "a.txt", "正文")
	g.rule("/甲", "allow", access.List, access.Read)
	admin := g.login("admin")
	gone := admin.ok("POST", "/api/v1/admin/groups", map[string]any{"name": "旧组"})
	kept := admin.ok("POST", "/api/v1/admin/groups", map[string]any{"name": "看不到甲"})
	admin.ok("POST", "/api/v1/admin/rules", map[string]any{"subject_kind": "group", "subject_id": kept, "path": "/甲", "actions": []string{"list", "read"}, "effect": "deny"})
	bob := admin.ok("POST", "/api/v1/admin/users", userBody("bob", gone, kept))
	admin.ok("DELETE", fmt.Sprint("/api/v1/admin/groups/", gone), nil)

	stale := userBody("bob", gone, kept)
	admin.refused("PUT", fmt.Sprint("/api/v1/admin/users/", bob), stale, "组不存在")
	g.acc.Reload() // 和重启、别处又改了权限之后一样
	if code, _ := list(g.login("bob"), "/甲"); code == 200 {
		t.Error("没存成功，却把他移出了禁止访问的组")
	}
	stale["name"] = "carol"
	admin.refused("POST", "/api/v1/admin/users", stale, "组不存在")
	stale["groups"] = []int64{kept}
	admin.ok("POST", "/api/v1/admin/users", stale) // 没建成的不能占着名字
}

// 还原旧备份之后：备份以后才建的用户没了，他的签名地址不能用（签名密钥也一起还原了），再新建用户也不会重新能用。
func TestRestoreSkipsUsedIDs(t *testing.T) {
	const pass = "backup-passphrase-for-test"
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	var buf bytes.Buffer
	stage := func(dataDir string) {
		t.Helper()
		if _, err := backup.Stage(bytes.NewReader(buf.Bytes()), int64(buf.Len()), pass, dataDir); err != nil {
			t.Fatal(err)
		}
	}
	// start 像启动服务那样打开数据目录，做完 f 再关上。
	start := func(dataDir string, f func(db *sql.DB, sec *secrets.Store, au *auth.Service)) {
		t.Helper()
		db, raw, err := openRestored(dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		key, p, auto, err := secrets.LoadOrCreateKey("", dataDir)
		if err != nil {
			t.Fatal(err)
		}
		sec, _ := secrets.New(db, key, p, auto)
		if raw != nil {
			if err := backup.ApplySecrets(dataDir, raw, sec); err != nil {
				t.Fatal(err)
			}
		}
		f(db, sec, auth.New(db))
	}
	add := func(dataDir, name string) (id int64) {
		t.Helper()
		start(dataDir, func(_ *sql.DB, _ *secrets.Store, au *auth.Service) {
			u, err := au.CreateUser(name, "password1", auth.RoleUser, "/")
			if err != nil {
				t.Fatal(err)
			}
			id = u.ID
		})
		return id
	}
	add(data, "ann")
	start(data, func(db *sql.DB, sec *secrets.Store, _ *auth.Service) {
		sec.Put("k", []byte("备份时的"))
		if err := backup.Write(&buf, db, sec, pass, "test", dir); err != nil {
			t.Fatal(err)
		}
	})
	bob := add(data, "bob") // 备份以后才建的
	last := bob
	for range 2 { // 还原两次：第二次接着第一次的往后
		stage(data)
		id := add(data, "eve")
		if id <= last {
			t.Errorf("还原之后新用户的编号是 %d，之前已经用到了 %d", id, last)
		}
		last = id
	}
	// 库换好了，凭据还没写回去就断了（磁盘满、断电）：下次启动接着做完，不然签名密钥、动态码、网盘的密码全都没了。
	start(data, func(_ *sql.DB, sec *secrets.Store, _ *auth.Service) { sec.Put("k", []byte("备份以后改过")) })
	stage(data)
	if _, err := backup.ApplyDB(data); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(data, "snapshots", "pending.json") // 断之前已经升级过结构：记号要留到启动成功，不然退回旧版本时换不回快照
	os.MkdirAll(filepath.Dir(mark), 0o700)
	os.WriteFile(mark, []byte("{}"), 0o600)
	id := add(data, "eve")
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("接着还原时没有换库，不该清掉升级的记号：%v", err)
	}
	if id <= last {
		t.Errorf("接着还原之后，新用户的编号是 %d，之前已经用到了 %d", id, last)
	}
	start(data, func(_ *sql.DB, sec *secrets.Store, _ *auth.Service) {
		if v, err := sec.Get("k"); string(v) != "备份时的" {
			t.Errorf("凭据没有接着还原：%q %v", v, err)
		}
	})
	if id2 := add(data, "fay"); id2 != id+1 {
		t.Errorf("做完以后又还原了一遍：编号从 %d 到了 %d", id, id2)
	}

	other := filepath.Join(dir, "other") // 换了一台机器，没有原来的库：不知道用到过几号，也不能和备份以后建的重了
	stage(other)
	if id := add(other, "eve"); id <= bob {
		t.Errorf("新机器上还原之后，新用户的编号是 %d，原来的机器上已经用到了 %d", id, bob)
	}
}
