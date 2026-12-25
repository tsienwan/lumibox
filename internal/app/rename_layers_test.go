package app

import (
	"crypto/rand"
	"errors"
	"io"
	"net/url"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/drivers/s3/s3test"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// renameStorage 给同一组改名准备不同层次的存储。明名模式下目录不加密，文件要加后缀。
func renameStorage(g *gwEnv, storage string) (string, *s3test.Server) {
	if storage == "本地" {
		return "/甲", nil
	}
	srv := bucket(g.env)
	root := "/桶"
	switch storage {
	case "密文", "别名套明名":
		cfg := m{"remote": root, "password": rand.Text(), "salt": rand.Text(), "filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32"}
		if storage == "别名套明名" {
			cfg["filename_mode"], cfg["dir_name_encrypt"], cfg["suffix"] = "off", false, ".bin"
		}
		root = "/加密"
		g.storage(root, "crypt", cfg)
	}
	if storage == "别名" || storage == "别名套明名" {
		g.storage("/别名", "alias", m{"paths": "资料:" + root})
		root = "/别名/资料"
	}
	return root, srv
}

// 分享的是跟着改名的文件，收件目录在它的上一层。访客拿原来的链接，旧路径后来又有了别人的内容。
func TestInsideLinksAndCopyCount(t *testing.T) {
	for _, storage := range []string{"本地", "S3", "别名", "密文", "别名套明名"} {
		t.Run(storage, func(t *testing.T) {
			g := newGW(t)
			root, srv := renameStorage(g, storage)
			admin, visitor := g.login("admin"), newClient(t, g.ts.URL)
			old, now := root+"/旧/S1", root+"/新/Season 01"
			g.dirs(root+"/旧", old)
			g.put(old, "第一集.txt", "原始内容")
			code, resp := admin.do("POST", "/api/v1/shares", m{"paths": []string{old + "/第一集.txt"}, "allow_download": true, "allow_preview": true, "proxy": true})
			if code != 200 {
				t.Fatalf("分享失败：%d %v", code, resp)
			}
			sid, rid := resp["id"].(string), g.link(admin, old)
			before := 0
			if srv != nil {
				before = srv.Calls("CopyObject")
			}
			tk := g.batch(admin, root, m{"from": "旧", "to": "新", "inside": []m{inner("S1", "Season 01"), inner("S1/第一集.txt", "S01E01.txt")}})
			if tk.State != task.Succeeded || g.exists(root+"/旧") {
				t.Fatalf("没有改好：%+v", tk)
			}
			if srv != nil && srv.Calls("CopyObject")-before != 1 {
				t.Fatalf("文件和两级目录一起改只应该复制一次，实际 %d 次", srv.Calls("CopyObject")-before)
			}
			g.dirs(root+"/旧", old)
			g.put(old, "第一集.txt", "别人的")
			res, err := visitor.c.Get(g.ts.URL + "/sd/" + sid + "/" + url.PathEscape("S01E01.txt") + "?download=1")
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 || string(body) != "原始内容" {
				t.Fatalf("原分享应该指向新名字：%d %v %q", res.StatusCode, err, body)
			}
			if msg := drop(visitor, rid, "收件.txt", "访客来件"); msg != "" {
				t.Fatalf("收件失败：%s", msg)
			}
			if g.exists(old+"/收件.txt") || g.read(now+"/收件.txt") != "访客来件" {
				t.Fatal("没有把访客来件存进改名后的目录")
			}
		})
	}
}

// 已经开始删旧文件时重启。第一个文件只剩新名字，目录和第二个文件还在原处。
func TestInsideLayerResume(t *testing.T) {
	for _, storage := range []string{"别名", "密文", "别名套明名"} {
		t.Run(storage, func(t *testing.T) {
			g := newGW(t)
			root, srv := renameStorage(g, storage)
			old, now := root+"/旧/S1", root+"/新/第一季"
			g.dirs(root+"/旧", old, root+"/新", now)
			g.put(now, "第一集.txt", "一")
			g.put(old, "b.txt", "二")
			inside := []vfs.Inner{{From: "S1", To: "第一季"}, {From: "S1/a.txt", To: "第一集.txt"}, {From: "S1/b.txt", To: "第二集.txt"}}
			for range 2 {
				if err := g.fs.RenameTree(g.ctx, root+"/旧", "新", inside, true); err != nil {
					t.Fatal(err)
				}
			}
			if g.exists(root+"/旧") || g.read(now+"/第一集.txt") != "一" || g.read(now+"/第二集.txt") != "二" || srv.Calls("CopyObject") != 1 {
				t.Fatalf("只应补一份，实际复制 %d 次，目录 %s", srv.Calls("CopyObject"), g.tree(root))
			}
		})
	}
}

// 组合改名不能越过只读别名或把嵌套挂载里的文件算成同一批。
func TestInsideLayerGuards(t *testing.T) {
	g := newGW(t)
	root, srv := renameStorage(g, "别名")
	g.dirs(root + "/旧")
	g.put(root+"/旧", "片.txt", "内容")
	g.user("bob", "/")
	g.rule(root, "allow", access.List, access.Read, access.Rename)
	g.rule(root+"/旧/片.txt", "deny", access.Rename)
	pair := m{"from": "旧", "to": "新", "inside": []m{inner("片.txt", "新片.txt")}}
	if code, _ := g.login("bob").do("POST", "/api/v1/fs/batch-rename", m{"dir": root, "pairs": []m{pair}}); code != 403 {
		t.Fatalf("子项被禁止改名，别名也应该拒绝：%d", code)
	}
	g.storage("/只读", "alias", m{"paths": "资料:/桶", "read_only": true})
	inside := []vfs.Inner{{From: "片.txt", To: "新片.txt"}}
	if err := g.fs.RenameTree(g.ctx, "/只读/资料/旧", "新", inside, false); err == nil {
		t.Fatal("不能通过只读别名改名")
	}
	g.storage("/桶/旧/挂载", "alias", m{"paths": "另外:/乙"})
	if err := g.fs.RenameTree(g.ctx, root+"/旧", "新", inside, false); !errors.Is(err, vfs.ErrVirtual) {
		t.Fatalf("底层有子挂载不能改：%v", err)
	}
	if srv.Calls("CopyObject") != 0 || g.exists(root+"/新") || g.read(root+"/旧/片.txt") != "内容" {
		t.Fatal("拒绝后不能改动文件")
	}
}

// 重启时目标下新增了挂载。直接操作 S3 也要拦在复制之前。
func TestInsideResumeTargetMount(t *testing.T) {
	g := newGW(t)
	srv := bucket(g.env)
	srv.Set("旧/片.txt", "内容")
	g.storage("/桶/新/子挂载", "alias", m{"paths": "另外:/乙"})
	if err := g.fs.RenameTree(g.ctx, "/桶/旧", "新", nil, true); !errors.Is(err, vfs.ErrVirtual) {
		t.Fatalf("外层目标有挂载时不应恢复：%v", err)
	}
	if srv.Calls("CopyObject") != 0 || srv.Keys() != "旧/片.txt" {
		t.Fatalf("源目录被动过：%s", srv.Keys())
	}
}

// 文件名加上加密后缀以后和目录重名，要在复制之前拒绝。
func TestInsideLayerNameConflict(t *testing.T) {
	g := newGW(t)
	root, srv := renameStorage(g, "别名套明名")
	g.dirs(root+"/旧", root+"/旧/子目录")
	g.put(root+"/旧", "片", "内容")
	tk := g.batch(g.login("admin"), root, m{"from": "旧", "to": "新", "inside": []m{inner("片", "新片"), inner("子目录", "新片.bin")}})
	if tk.State != task.Failed || srv.Calls("CopyObject") != 0 || g.exists(root+"/新") || g.read(root+"/旧/片") != "内容" {
		t.Fatalf("底层重名应该拒绝，文件留在原处：%+v", tk)
	}
}

// 对象已经复制到新目录，但原处删不掉。别名和底层目录各有自己的密码，两边都不能露出来。
func TestInsideAliasPartialStaysLocked(t *testing.T) {
	g := newGW(t)
	root, srv := renameStorage(g, "别名")
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	g.dirs(root+"/旧", root+"/旧/S1")
	g.put(root+"/旧/S1", "片.txt", "内容")
	passwords := map[string]string{root: rand.Text(), "/桶": rand.Text()}
	for dir, password := range passwords {
		g.lock(dir+"/旧/S1", password)
	}
	srv.Fail = func(op, _ string) string {
		if op == "DeleteObjects" {
			return "AccessDenied"
		}
		return ""
	}
	tk := g.batch(g.login("admin"), root, m{"from": "旧", "to": "新", "inside": []m{inner("S1", "第一季"), inner("S1/片.txt", "新片.txt")}})
	if tk.State != task.Failed || srv.Calls("CopyObject") != 1 {
		t.Fatalf("只应复制一次，删旧失败：%+v", tk)
	}
	for dir, password := range passwords {
		g.wantLocked("bob", dir+"/旧/S1", password)
		g.wantLocked("bob", dir+"/新/第一季", password)
	}
}
