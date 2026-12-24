package app

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
)

// gwEnv 是在 env 上再组装一个网关，用来测权限从接口层到任务层的整条路。
type gwEnv struct {
	*env
	srv    *gateway.Server
	ts     *httptest.Server
	metas  *meta.Store
	shares *share.Store
	days   int // 回收站保留天数（见 bin）
}

func newGW(t *testing.T, conf ...func(*gateway.Config)) *gwEnv {
	t.Helper()
	e := newEnv(t)
	db, _ := OpenDB(e.dir + "/data")
	t.Cleanup(func() { db.Close() })
	st, _ := settings.New(db)
	metas, _ := meta.New(db)
	signer, _ := linksign.New(e.sec)
	shares := share.New(db)
	cfg := gateway.Config{Version: "test", DataDir: e.dir + "/data"}
	for _, f := range conf {
		f(&cfg)
	}
	srv := gateway.New(cfg, gateway.Deps{DB: db, Auth: e.auth, Access: e.acc, FS: e.fs, Settings: st,
		Meta: metas, Signer: signer, Shares: shares, Tasks: e.tasks, Transfer: e.xfer, Search: e.idx, Secrets: e.sec,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &gwEnv{env: e, srv: srv, ts: ts, metas: metas, shares: shares}
}

func (g *gwEnv) login(name string) *client {
	g.t.Helper()
	c := newClient(g.t, g.ts.URL)
	if code, out := c.do("POST", "/api/v1/auth/login", map[string]string{"name": name, "password": "password1"}); code != 200 {
		g.t.Fatalf("%s 登录失败：%d %v", name, code, out)
	}
	return c
}

func (g *gwEnv) rule(p, effect string, acts ...access.Action) {
	g.t.Helper()
	if _, err := g.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: p, Actions: acts, Effect: effect}); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gwEnv) exists(p string) bool {
	_, err := g.fs.Stat(g.ctx, p)
	return err == nil
}

// runTask 提交一个任务类请求，等它结束。接口直接拒绝时返回状态码和错误码。
func (g *gwEnv) runTask(c *client, p string, body any) (int, string) {
	g.t.Helper()
	code, out := c.do("POST", p, body)
	if code != 200 {
		ec, _ := out["error"].(map[string]any)["code"].(string)
		return code, ec
	}
	g.wait(int64(out["task"].(float64)))
	return 200, ""
}

// 复制、移动、解压会把整个目录带走：子目录上的密码、禁止规则，以及目标里禁止写入、不能删除的地方都要守住。
func TestTransferRespectsSubtree(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Copy, access.Move, access.Write)
	g.rule("/乙", "allow", access.List, access.Read, access.Write)
	g.rule("/甲/d2/禁", "deny", access.Read)
	g.rule("/乙/只读", "deny", access.Write)

	for _, d := range []string{"d1", "d2", "只读"} {
		g.fs.Mkdir(g.ctx, "/甲", d)
	}
	g.fs.Mkdir(g.ctx, "/甲/d1", "锁")
	g.put("/甲/d1/锁", "秘密.txt", "secret")
	g.metas.Save(meta.Meta{Path: "/甲/d1/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.fs.Mkdir(g.ctx, "/甲/d2", "禁")
	g.put("/甲/d2/禁", "x.txt", "denied")
	g.put("/甲/d2", "ok.txt", "fine")
	g.put("/甲/只读", "x.txt", "sneak")
	g.fs.Mkdir(g.ctx, "/乙", "只读")
	g.put("/甲", "同名.txt", "new")
	g.put("/乙", "同名.txt", "old")
	bob := g.login("bob")

	// 下面有没解锁的密码目录：整个复制、移动都拒绝。
	if code, ec := g.runTask(bob, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/d1"}, "dst": "/乙"}); code != 403 || ec != "password_required" {
		t.Fatalf("复制带密码子目录的目录应该要求密码：%d %s", code, ec)
	}
	if code, ec := g.runTask(bob, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/d1"}, "dst": "/甲/d2"}); code != 403 || ec != "password_required" {
		t.Fatalf("移动带密码子目录的目录应该要求密码：%d %s", code, ec)
	}
	// 禁止读的子目录：跨存储复制不带走它，能读的照常复制。
	g.runTask(bob, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/d2"}, "dst": "/乙"})
	if g.exists("/乙/d2/禁/x.txt") || !g.exists("/乙/d2/ok.txt") {
		t.Fatal("复制不能带走禁止读的子目录，能读的要复制过去")
	}
	// 同一存储内移动：子树里有规则时不能整个交给驱动，禁止读的子目录留在原处。
	g.fs.Mkdir(g.ctx, "/甲", "目标")
	g.runTask(bob, "/api/v1/fs/move", map[string]any{"src": []string{"/甲/d2"}, "dst": "/甲/目标"})
	if g.exists("/甲/目标/d2/禁/x.txt") || !g.exists("/甲/d2/禁/x.txt") {
		t.Fatal("移动不能带走禁止读的子目录")
	}
	// 目标里禁止写入的子目录：同名目录复制进去也不能写进去。
	g.runTask(bob, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/只读"}, "dst": "/乙"})
	if g.exists("/乙/只读/x.txt") {
		t.Fatal("不能复制进禁止写入的目录")
	}
	// 没有删除权限时不能覆盖已有文件。
	g.runTask(bob, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/同名.txt"}, "dst": "/乙", "conflict": "overwrite"})
	if g.read("/乙/同名.txt") != "old" {
		t.Fatal("没有删除权限不能覆盖已有文件")
	}
	// 管理员不受这些限制。
	admin := g.login("admin")
	g.runTask(admin, "/api/v1/fs/copy", map[string]any{"src": []string{"/甲/d1"}, "dst": "/乙"})
	if g.read("/乙/d1/锁/秘密.txt") != "secret" {
		t.Fatal("管理员应该能复制带密码的目录")
	}
}

// 分享只是把创建者自己能读的东西给别人看：下面的密码目录、禁止读取的子目录不能借分享绕过去；访问次数限制对每个公开接口都算数。
func TestShareRespectsSubtree(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Share)
	g.rule("/甲/t/禁", "deny", access.Read)
	for _, d := range []string{"s", "t"} {
		g.fs.Mkdir(g.ctx, "/甲", d)
	}
	g.fs.Mkdir(g.ctx, "/甲/s", "锁")
	g.put("/甲/s/锁", "秘密.txt", "secret")
	g.metas.Save(meta.Meta{Path: "/甲/s/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.fs.Mkdir(g.ctx, "/甲/t", "禁")
	g.put("/甲/t/禁", "x.txt", "denied")
	g.put("/甲/t", "ok.txt", "fine")
	bob := g.login("bob")

	// 分享范围里有没解锁的密码目录：不能创建。
	if code, out := bob.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/s"}, "allow_download": true}); code != 403 {
		t.Fatalf("分享带密码子目录的目录应该要求密码：%d %v", code, out)
	}
	code, out := bob.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/t"}, "allow_download": true, "allow_preview": true, "max_access": 1})
	if code != 200 {
		t.Fatalf("创建分享失败：%d %v", code, out)
	}
	id := out["id"].(string)
	anon := newClient(t, g.ts.URL)
	// 不经过分享首页，直接列目录：照样计一次访问，并且看不到创建者不能读的子目录。
	code, out = anon.do("GET", "/api/v1/s/"+id+"/list?path=/t", nil)
	if code != 200 {
		t.Fatalf("列分享目录失败：%d %v", code, out)
	}
	for _, it := range out["items"].([]any) {
		if it.(map[string]any)["name"] == "禁" {
			t.Fatal("分享里不能看到创建者不能读的子目录")
		}
	}
	if code, _ := anon.do("GET", "/api/v1/s/"+id+"/list?path=/t/禁", nil); code != 404 {
		t.Fatalf("分享里不能进创建者不能读的子目录：%d", code)
	}
	if code, _ := anon.do("GET", "/sd/"+id+"/t/禁/x.txt?download=1", nil); code != 404 {
		t.Fatalf("分享里不能下载创建者不能读的文件：%d", code)
	}
	if code, _ := anon.do("GET", "/sd/"+id+"/t/ok.txt?download=1", nil); code != 200 {
		t.Fatalf("分享里能读的文件应该能下载：%d", code)
	}
	// 次数限制是 1：已经计过数的访问者还能接着看，新的访问者被拒绝。
	if code, _ := anon.do("GET", "/api/v1/s/"+id, nil); code != 200 {
		t.Fatalf("计过数的访问者应该还能看：%d", code)
	}
	sh, _ := g.shares.Get(id)
	if sh.Accessed != 1 {
		t.Fatalf("直接列目录也要计数：%d", sh.Accessed)
	}
	if err := g.shares.Visit(id, "203.0.113.9"); err == nil {
		t.Fatal("次数用完后新的访问者应该被拒绝")
	}
}

// 整个改名、删除会把下面禁止读取的子目录一起挪走（规则按路径生效）；WebDAV 不能输入目录密码，也要守住密码目录、隐藏项和覆盖权限。
func TestWholeOpsAndWebDAV(t *testing.T) {
	g := newGW(t)
	bobU, _ := g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Rename, access.Delete, access.WebDAV)
	g.rule("/乙", "allow", access.List, access.Read, access.Write, access.WebDAV)
	g.rule("/甲/p/禁", "deny", access.Read)
	g.fs.Mkdir(g.ctx, "/甲", "p")
	g.fs.Mkdir(g.ctx, "/甲/p", "禁")
	g.put("/甲/p/禁", "x.txt", "denied")
	g.fs.Mkdir(g.ctx, "/甲", "锁")
	g.put("/甲/锁", "a.txt", "secret")
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.put("/甲", ".secret.txt", "hidden")
	g.metas.Save(meta.Meta{Path: "/甲", Hide: &meta.Field[[]string]{Value: []string{`^\.secret`}}}, auth.HashPassword)
	g.put("/乙", "old.txt", "old")
	bob := g.login("bob")

	if code, _ := bob.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/p", "name": "q"}); code != 403 {
		t.Fatalf("下面有禁止读取的子目录时不能整个改名：%d", code)
	}
	if code, _ := bob.do("POST", "/api/v1/fs/remove", map[string]any{"paths": []string{"/甲/p"}}); code != 403 {
		t.Fatalf("下面有禁止读取的子目录时不能整个删除：%d", code)
	}
	if !g.exists("/甲/p/禁/x.txt") {
		t.Fatal("禁止读取的子目录不能被挪走或删掉")
	}

	pwd, _, _ := g.auth.CreateAppPassword(bobU, "挂载", []string{"/"}, false)
	dav := func(method, p string, body string) (int, string) {
		req, _ := http.NewRequest(method, g.ts.URL+"/dav"+p, strings.NewReader(body))
		req.SetBasicAuth("bob", pwd)
		if method == "PROPFIND" {
			req.Header.Set("Depth", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	esc := func(s string) string { return "/" + url.PathEscape(s) }
	code, body := dav("PROPFIND", esc("甲")+"/", "")
	if code != 207 {
		t.Fatalf("WebDAV 列目录失败：%d", code)
	}
	if strings.Contains(body, url.PathEscape("锁")) || strings.Contains(body, "锁") || strings.Contains(body, ".secret") {
		t.Fatal("WebDAV 不能列出设了密码的目录和隐藏项")
	}
	if code, _ := dav("GET", esc("甲")+esc("锁")+"/a.txt", ""); code < 400 {
		t.Fatalf("WebDAV 不能读设了密码的目录：%d", code)
	}
	if code, _ := dav("PUT", esc("乙")+"/old.txt", "new"); code < 400 || g.read("/乙/old.txt") != "old" {
		t.Fatalf("没有删除权限时 WebDAV 不能覆盖已有文件：%d", code)
	}
	if code, _ := dav("MOVE", esc("甲")+"/p", ""); code < 400 {
		t.Fatalf("WebDAV 也不能整个挪走下面有禁止规则的目录：%d", code)
	}
}

// 几个管理请求同时来，互不影响（靠 -race 抓共用变量）。
func TestAdminRequestsInParallel(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, out := admin.do("PUT", "/api/v1/admin/settings/index", map[string]any{"auto_sync": true}); code != 200 {
				t.Errorf("保存设置失败：%d %v", code, out)
			}
		}()
	}
	wg.Wait()
}
