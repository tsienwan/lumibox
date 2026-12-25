package app

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	_ "github.com/tsienwan/lumibox/internal/drivers/s3"
	"github.com/tsienwan/lumibox/internal/drivers/s3/s3test"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/vfs"
)

type m = map[string]any

func bucket(e *env) *s3test.Server {
	srv := s3test.New(e.t)
	e.storage("/桶", "s3", m{"endpoint": srv.URL, "region": "us-east-1", "bucket": "files", "access_key": rand.Text(), "secret_key": rand.Text(), "path_style": true, "presign": false})
	return srv
}

// tree 列出 p 下面的全部文件和目录（相对路径，用 | 隔开）。
func (e *env) tree(p string) string {
	e.t.Helper()
	var out []string
	if err := e.fs.Walk(e.ctx, p, func(cur string, _ vfs.Item) error {
		if cur != p {
			out = append(out, strings.TrimPrefix(cur, p+"/"))
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	return strings.Join(out, "|")
}

// batch 提交一次批量改名，返回结束后的任务。
func (g *gwEnv) batch(c *client, dir string, pairs ...m) *task.Task {
	g.t.Helper()
	code, out := c.do("POST", "/api/v1/fs/batch-rename", m{"dir": dir, "pairs": pairs})
	if code != 200 {
		g.t.Fatalf("提交批量改名失败：%d %v", code, out)
	}
	return g.wait(int64(out["task"].(float64)))
}

func inner(from, to string) m { return m{"from": from, "to": to} }

// 一部剧连同里面的文件一起改名：本地存储和对象存储上结果一样，对象存储上每个文件只复制一次。
func TestRenameFolderWithInside(t *testing.T) {
	g := newGW(t)
	srv := bucket(g.env)
	admin := g.login("admin")
	for _, root := range []string{"/甲", "/桶"} {
		g.dirs(root+"/群星", root+"/群星/S1")
		g.put(root+"/群星", "poster.jpg", "封面")
		g.put(root+"/群星/S1", "群星 01.mkv", "一")
		g.put(root+"/群星/S1", "群星 02.mkv", "二")
		before := srv.Calls("CopyObject")
		tk := g.batch(admin, root, m{"from": "群星", "to": "群星渡口 (2020)", "inside": []m{
			inner("S1", "Season 01"), inner("S1/群星 01.mkv", "群星渡口 S01E01.mkv"), inner("S1/群星 02.mkv", "群星渡口 S01E02.mkv"), inner("poster.jpg", "poster.jpg"),
		}})
		if tk.State != task.Succeeded {
			t.Fatalf("%s：没改成：%+v", root, tk)
		}
		if got := g.tree(root); got != "群星渡口 (2020)|群星渡口 (2020)/Season 01|群星渡口 (2020)/Season 01/群星渡口 S01E01.mkv|群星渡口 (2020)/Season 01/群星渡口 S01E02.mkv|群星渡口 (2020)/poster.jpg" {
			t.Fatalf("%s：结果不对：%s", root, got)
		}
		if g.read(root+"/群星渡口 (2020)/Season 01/群星渡口 S01E02.mkv") != "二" {
			t.Fatalf("%s：文件对错了", root)
		}
		if n := srv.Calls("CopyObject") - before; root == "/桶" && n != 3 {
			t.Fatalf("3 个文件应该只复制 3 次，实际 %d 次", n)
		}
		// 文件夹名字不变，只改里面的；和普通的一对放在同一次里。
		g.put(root, "群星渡口 预告.mp4", "预告")
		tk = g.batch(admin, root, m{"from": "群星渡口 (2020)", "to": "群星渡口 (2020)", "inside": []m{inner("poster.jpg", "folder.jpg")}},
			m{"from": "群星渡口 预告.mp4", "to": "群星渡口 花絮.mp4"})
		if tk.State != task.Succeeded || !g.exists(root+"/群星渡口 (2020)/folder.jpg") || !g.exists(root+"/群星渡口 花絮.mp4") {
			t.Fatalf("%s：只改里面的没改成：%+v %s", root, tk, g.tree(root))
		}
	}
}

// 改不成时整个不动：新名字被占、里面的重名、里面没有这一项；里面改到一半失败的改回去。
func TestRenameInsideAllOrNothing(t *testing.T) {
	g := newGW(t)
	bucket(g.env)
	admin := g.login("admin")
	for _, root := range []string{"/甲", "/桶"} {
		g.dirs(root+"/旧", root+"/占了")
		g.put(root+"/旧", "a.mkv", "a")
		g.put(root+"/旧", "b.mkv", "b")
		g.put(root+"/占了", "x", "x")
		was := g.tree(root)
		for why, p := range map[string]m{
			"目标已经存在": {"from": "旧", "to": "占了", "inside": []m{inner("a.mkv", "c.mkv")}},
			"已经存在":   {"from": "旧", "to": "新", "inside": []m{inner("a.mkv", "b.mkv")}},
			"不存在":    {"from": "旧", "to": "新", "inside": []m{inner("a.mkv", "c.mkv"), inner("没有.mkv", "d.mkv")}},
		} {
			tk := g.batch(admin, root, p)
			if tk.State != task.Failed || len(tk.Failures) != 1 || !strings.Contains(tk.Failures[0].Error, why) {
				t.Fatalf("%s：应该失败并说明“%s”：%+v", root, why, tk)
			}
			if got := g.tree(root); got != was {
				t.Fatalf("%s：没改成就不该动：%s", root, got)
			}
		}
	}
	// 第二个系统不收（名字里有空字符，接口会先拦下，这里直接调用）：第一个改回去。
	was := g.tree("/甲")
	err := g.fs.RenameTree(g.ctx, "/甲/旧", "新", []vfs.Inner{{From: "a.mkv", To: "c.mkv"}, {From: "b.mkv", To: "d\x00"}}, false)
	if err == nil || !strings.Contains(err.Error(), "b.mkv") {
		t.Fatalf("应该说明是哪一个没改成：%v", err)
	}
	if got := g.tree("/甲"); got != was {
		t.Fatalf("改到一半失败应该改回去：%s", got)
	}
}

// 路径、权限和令牌限定的目录照样判；没有权限的在提交时就拒绝。
func TestRenameInsidePermissions(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	g.dirs("/甲/片", "/甲/片/旧", "/乙/别处")
	g.put("/甲/片/旧", "a.mkv", "a")
	g.put("/乙/别处", "z.mkv", "z")
	pair := func(in ...m) m { return m{"dir": "/甲/片", "pairs": []m{{"from": "旧", "to": "新", "inside": in}}} }
	for _, bad := range []m{inner("../别的.mkv", "x"), inner("/a.mkv", "x"), inner("a.mkv", "子/x"), inner("a.mkv", ".."), inner("", "x"), inner("a//b", "x"), inner(`..\x`, "x")} {
		if code, out := admin.do("POST", "/api/v1/fs/batch-rename", pair(bad)); code != 400 {
			t.Fatalf("%v 应该拒绝：%d %v", bad, code, out)
		}
	}
	if code, _ := admin.do("POST", "/api/v1/fs/batch-rename", pair(inner("a.mkv", "x"), inner("b.mkv", "x"))); code != 400 {
		t.Fatal("两个改成同一个名字应该拒绝")
	}

	call := func(tok string, body string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", g.ts.URL+"/api/v1/fs/batch-rename", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	body := `{"dir":"%","pairs":[{"from":"旧","to":"新","inside":[{"from":"a.mkv","to":"b.mkv"}]}]}`
	other, _, _ := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "只管乙", Paths: []string{"/乙"}})
	ro, _, _ := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "只读", Paths: []string{"/甲"}, ReadOnly: true})
	inside, _, _ := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "只管旧文件夹里面", Paths: []string{"/甲/片/旧"}})
	for name, tok := range map[string]string{"别的目录": other, "只读": ro, "只管里面": inside} {
		if code := call(tok, strings.Replace(body, "%", "/甲/片", 1)); code != 403 {
			t.Fatalf("%s的令牌应该拒绝：%d", name, code)
		}
	}

	// 里面有一个不许他改名的文件：整个拒绝，一个都不动。
	g.user("bob", "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Rename)
	bob := g.login("bob")
	g.rule("/甲/片/旧/a.mkv", "deny", access.Rename)
	if code, _ := bob.do("POST", "/api/v1/fs/batch-rename", pair(inner("a.mkv", "b.mkv"))); code != 403 {
		t.Fatalf("里面有不许改名的应该拒绝：%d", code)
	}
	if got := g.tree("/甲/片"); got != "旧|旧/a.mkv" {
		t.Fatalf("拒绝之后不该动：%s", got)
	}
	ok, _, _ := g.auth.CreateMCPToken(g.admin, auth.MCPTokenInput{Name: "管片", Paths: []string{"/甲/片"}})
	if code := call(ok, strings.Replace(body, "%", "/甲/片", 1)); code != 200 {
		t.Fatalf("范围里的应该放行：%d", code)
	}
	eventually(t, "改好", func() bool { return g.exists("/甲/片/新/b.mkv") })
}

// 目录密码、拒绝规则、收藏跟着走到最后的名字上，旧名字和中间的名字上不留。
func TestSettingsFollowInside(t *testing.T) {
	for _, storage := range []string{"本地", "S3", "别名", "密文", "别名套明名"} {
		g := newGW(t)
		root, _ := renameStorage(g, storage)
		g.user("bob", "/")
		g.rule("/", "allow", access.List, access.Read)
		admin := g.login("admin")
		g.dirs(root+"/旧", root+"/旧/S1")
		g.put(root+"/旧/S1", "旧 01.mkv", "一")
		g.lock(root+"/旧/S1", "opensesame")
		g.rule(root+"/旧/S1/旧 01.mkv", "deny", access.Read)
		if code, out := admin.do("POST", "/api/v1/me/favorites", m{"paths": []string{root + "/旧/S1/旧 01.mkv"}}); code != 200 {
			t.Fatal(out)
		}
		if tk := g.batch(admin, root, m{"from": "旧", "to": "新", "inside": []m{inner("S1", "Season 01"), inner("S1/旧 01.mkv", "新 S01E01.mkv")}}); tk.State != task.Succeeded {
			t.Fatalf("%s：没改成：%+v", root, tk)
		}
		now := root + "/新/Season 01/新 S01E01.mkv"
		g.wantLocked("bob", path.Dir(now), "opensesame")
		if n := len(g.metas.List()); n != 1 {
			t.Fatalf("%s：目录设置应该只剩一条：%v", root, g.metas.List())
		}
		var deny []string
		for _, r := range g.acc.Rules() {
			if r.Effect == "deny" {
				deny = append(deny, r.Path)
			}
		}
		if len(deny) != 1 || deny[0] != now {
			t.Fatalf("%s：拒绝规则应该只在新名字上：%v", root, deny)
		}
		_, out := admin.do("GET", "/api/v1/me/favorites", nil)
		if f := out["items"].([]any)[0].(m); f["path"] != now || f["state"] != "ok" {
			t.Fatalf("%s：收藏没跟过去：%v", root, f)
		}
	}
}

// 改到一半程序退出：下次启动从那一对接着做完，不会说已经存在，也不会漏。
func TestRenameSurvivesRestart(t *testing.T) {
	// 真的退出时旧的那次就没了；这里它还在同一个程序里，不让它反复重试，不然服务恢复以后它接着收拾，和新的那次打架。
	defer func(n int) { minio.MaxRetry = n }(minio.MaxRetry)
	minio.MaxRetry = 1
	e := newEnv(t)
	srv := bucket(e)
	for _, k := range []string{"旧/a", "旧/b", "旧/c", "别的"} {
		srv.Set(k, k)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, quit := context.WithCancel(e.ctx)
	var n atomic.Int32
	var down atomic.Bool
	srv.Fail = func(op, _ string) string {
		switch {
		case op == "CopyObject" && n.Add(1) == 2:
			down.Store(true) // 第二个文件复制到一半时退出；之后什么都做不了，和被强行结束一样
			quit()
			return "hang"
		case down.Load():
			return "hang"
		}
		return ""
	}
	first := task.New(ctx, e.db, log)
	run := func(m *task.Manager) { e.xfer.Register(m, 1) }
	e.tasks = nil
	run(first)
	id, err := first.Submit(transfer.KindRename, e.admin.ID, "改名", transfer.RenameParams{V: 1, Dir: "/桶", Pairs: []transfer.Rename{
		{From: "旧", To: "新", Inside: []vfs.Inner{{From: "a", To: "a2"}}}, {From: "别的", To: "另一个"}}})
	noErr(t, err)
	<-ctx.Done()
	eventually(t, "停下来", func() bool {
		var cp string
		e.db.QueryRow(`SELECT checkpoint FROM tasks WHERE id = ?`, id).Scan(&cp)
		return cp == "0+"
	})
	time.Sleep(3 * time.Second) // 等它收拾不成、真的停下来
	down.Store(false)
	if got := srv.Keys(); !strings.Contains(got, "旧/a") || !strings.Contains(got, "旧/c") {
		t.Fatalf("旧的应该都在：%s", got)
	}
	e.tasks = task.New(e.ctx, e.db, log)
	run(e.tasks)
	if tk := e.wait(id); tk.State != task.Succeeded || tk.DoneItems != 2 {
		t.Fatalf("重启之后应该接着做完：%+v", tk)
	}
	if got := srv.Keys(); got != "另一个 新/a2 新/b 新/c" {
		t.Fatalf("结果不对：%s", got)
	}
}

// 失败之后重试：只再改没改成的，不会什么都没做就说成功。
func TestRetryFailedRename(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	g.put("/甲", "a", "a")
	g.put("/甲", "b", "b")
	g.put("/甲", "占", "占")
	tk := g.batch(admin, "/甲", m{"from": "a", "to": "a2"}, m{"from": "b", "to": "占"})
	if tk.State != task.Failed || len(tk.Failures) != 1 {
		t.Fatalf("应该有一项失败：%+v", tk)
	}
	noErr(t, g.tasks.Retry(tk.ID))
	if tk = g.wait(tk.ID); tk.State != task.Failed || len(tk.Failures) != 1 {
		t.Fatalf("还占着，重试应该还是失败：%+v", tk)
	}
	noErr(t, g.fs.Remove(g.ctx, "/甲/占"), g.tasks.Retry(tk.ID))
	if tk = g.wait(tk.ID); tk.State != task.Succeeded || tk.DoneItems != 2 || g.tree("/甲") != "a2|占" || g.read("/甲/占") != "b" {
		t.Fatalf("让开之后重试应该改成：%+v %s", tk, g.tree("/甲"))
	}
}

// 取消之后重试：从头再来。
func TestCancelRename(t *testing.T) {
	g := newGW(t)
	srv := bucket(g.env)
	admin := g.login("admin")
	srv.Set("旧/a", "a")
	srv.Set("旧/b", "b")
	var id atomic.Int64
	started := make(chan struct{})
	srv.After = func(op, key string) bool {
		if op == "CopyObject" && key == "新/b" {
			close(started)
			for id.Load() == 0 {
				time.Sleep(time.Millisecond)
			}
			g.tasks.Cancel(id.Load())
			time.Sleep(100 * time.Millisecond)
		}
		return false
	}
	_, out := admin.do("POST", "/api/v1/fs/batch-rename", m{"dir": "/桶", "pairs": []m{{"from": "旧", "to": "新"}}})
	id.Store(int64(out["task"].(float64)))
	<-started
	if tk := g.wait(id.Load()); tk.State != task.Canceled || len(tk.Failures) != 0 {
		t.Fatalf("应该是取消：%+v", tk)
	}
	if got := srv.Keys(); got != "旧/a 旧/b" {
		t.Fatalf("取消之后应该和没动过一样：%s", got)
	}
	srv.After = nil
	noErr(t, g.tasks.Retry(id.Load()))
	if tk := g.wait(id.Load()); tk.State != task.Succeeded || srv.Keys() != "新/a 新/b" {
		t.Fatalf("重试应该改成：%+v %s", tk, srv.Keys())
	}
}

// 对象存储上新的已经齐了、旧的没删掉：两边都有内容，两边都还要密码。
func TestHalfDoneRenameStaysLocked(t *testing.T) {
	g := newGW(t)
	srv := bucket(g.env)
	g.user("bob", "/")
	g.rule("/", "allow", access.List, access.Read)
	srv.Set("旧/a.txt", "a")
	g.lock("/桶/旧", "opensesame")
	srv.Fail = func(op, _ string) string {
		if op == "DeleteObjects" {
			return "AccessDenied"
		}
		return ""
	}
	tk := g.batch(g.login("admin"), "/桶", m{"from": "旧", "to": "新"})
	if tk.State != task.Failed || srv.Keys() != "新/a.txt 旧/a.txt" {
		t.Fatalf("应该失败，两边都在：%+v %s", tk, srv.Keys())
	}
	g.wantLocked("bob", "/桶/新", "opensesame")
	g.wantLocked("bob", "/桶/旧", "opensesame")
}

// 漫画：作品的文件夹、里面一话一个的图片文件夹、分卷的文件一起改名，图片和封面都不动。名字里有点的文件夹不当成有扩展名。
// 对象存储上每个文件仍然只复制一次。只改里面的文件夹、作品的文件夹不变，也行。
func TestRenameComicFolder(t *testing.T) {
	g := newGW(t)
	srv := bucket(g.env)
	admin := g.login("admin")
	for _, root := range []string{"/甲", "/桶"} {
		g.dirs(root+"/漫游", root+"/漫游/漫游 Ch.001", root+"/漫游/漫游 Ch.007.5", root+"/漫游/番外")
		for _, p := range []string{"漫游 Ch.001/001.jpg", "漫游 Ch.001/002.jpg", "漫游 Ch.007.5/001.jpg", "番外/001.jpg", "漫游 Vol.01.cbz", "poster.jpg"} {
			g.put(root+"/漫游/"+strings.TrimSuffix(path.Dir(p), "."), path.Base(p), p)
		}
		before := srv.Calls("CopyObject")
		tk := g.batch(admin, root, m{"from": "漫游", "to": "星港漫游 (林某)", "inside": []m{
			inner("漫游 Ch.001", "星港漫游 Ch.001"), inner("漫游 Ch.007.5", "星港漫游 Ch.007.5"), inner("漫游 Vol.01.cbz", "星港漫游 Vol.01.cbz"),
		}})
		if tk.State != task.Succeeded {
			t.Fatalf("%s：没改成：%+v", root, tk)
		}
		dir := root + "/星港漫游 (林某)"
		for now, was := range map[string]string{"星港漫游 Ch.001/001.jpg": "漫游 Ch.001/001.jpg", "星港漫游 Ch.001/002.jpg": "漫游 Ch.001/002.jpg", "星港漫游 Ch.007.5/001.jpg": "漫游 Ch.007.5/001.jpg",
			"番外/001.jpg": "番外/001.jpg", "星港漫游 Vol.01.cbz": "漫游 Vol.01.cbz", "poster.jpg": "poster.jpg"} {
			if got := g.read(dir + "/" + now); got != was {
				t.Errorf("%s：%s 的内容是 %q", root, now, got)
			}
		}
		if n := strings.Count(g.tree(dir), "|") + 1; n != 9 || g.exists(root+"/漫游") {
			t.Fatalf("%s：应该是 6 个文件、3 个文件夹，旧的不在了：%s", root, g.tree(root))
		}
		if n := srv.Calls("CopyObject") - before; root == "/桶" && n != 6 {
			t.Fatalf("6 个文件应该只复制 6 次，实际 %d 次", n)
		}

		before = srv.Calls("CopyObject")
		tk = g.batch(admin, root, m{"from": "星港漫游 (林某)", "to": "星港漫游 (林某)", "inside": []m{inner("番外", "星港漫游 Ch.008")}})
		if tk.State != task.Succeeded || g.read(dir+"/星港漫游 Ch.008/001.jpg") != "番外/001.jpg" || g.exists(dir+"/番外") || !g.exists(dir+"/poster.jpg") {
			t.Fatalf("%s：只改里面的一个文件夹没改成：%+v %s", root, tk, g.tree(dir))
		}
		if n := srv.Calls("CopyObject") - before; root == "/桶" && n != 1 {
			t.Fatalf("只改一个文件夹，别的不该复制：复制了 %d 次", n)
		}
	}
}
