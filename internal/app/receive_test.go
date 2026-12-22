package app

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

const recvLinks = "/api/v1/receive-links"

func (g *gwEnv) link(c *client, p string, more ...any) string {
	g.t.Helper()
	code, out := c.do("POST", recvLinks, linkBody(p, more...))
	if code != 200 {
		g.t.Fatalf("建链接失败：%d %v", code, out)
	}
	return out["id"].(string)
}

func linkBody(p string, more ...any) map[string]any {
	b := map[string]any{"path": p}
	for i := 0; i+1 < len(more); i += 2 {
		b[more[i].(string)] = more[i+1]
	}
	return b
}

func errCode(out map[string]any) string {
	if e, ok := out["error"].(map[string]any); ok {
		return e["code"].(string)
	}
	return ""
}

// start 开始传一个文件，返回会话编号和错误码。
func start(c *client, id, name string, size int, visitor string) (string, string) {
	_, out := c.do("POST", "/api/v1/r/"+id+"/uploads", map[string]any{"name": name, "size": size, "mtime": 1700000000000, "visitor": visitor})
	up, _ := out["id"].(string)
	return up, errCode(out)
}

func (c *client) piece(id, up string, i int, data []byte) int {
	c.t.Helper()
	req, _ := http.NewRequest("PUT", fmt.Sprintf("%s/api/v1/r/%s/uploads/%s/%d", c.base, id, up, i), bytes.NewReader(data))
	req.Header.Set("Origin", c.base)
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

// drop 从头传完一个小文件，返回空或错误码。
func drop(c *client, id, name, content string) string {
	c.t.Helper()
	up, bad := start(c, id, name, len(content), "")
	if bad != "" {
		return bad
	}
	if code := c.piece(id, up, 0, []byte(content)); code != 200 {
		return fmt.Sprint("分片 ", code)
	}
	_, out := c.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil)
	return errCode(out)
}

func TestReceive(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "收")
	g.put("/甲/收", "a.txt", "原来的")
	id := g.link(admin, "/甲/收", "title", "聚会照片")
	anon := newClient(t, g.ts.URL)

	// 看得到标题，看不到目录在哪里、里面有什么。
	_, info := anon.do("GET", "/api/v1/r/"+id, nil)
	if s := fmt.Sprint(info); !strings.Contains(s, "聚会照片") || strings.Contains(s, "/甲") || strings.Contains(s, "a.txt") {
		t.Errorf("%v", info)
	}
	// 重名的改名存，不覆盖，也不告诉上传的人改成了什么。
	up, _ := start(anon, id, "a.txt", 6, "")
	anon.piece(id, up, 0, []byte("新的"))
	code, out := anon.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil)
	if code != 200 || len(out) != 1 || out["ok"] != true {
		t.Fatalf("%d %v", code, out)
	}
	if g.read("/甲/收/a.txt") != "原来的" || g.read("/甲/收/a (1).txt") != "新的" {
		t.Error("应该改名存成 a (1).txt")
	}
	// 几个人同时传同名文件，一个都不能少。
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if e := drop(newClient(t, g.ts.URL), id, "同名.txt", fmt.Sprint("内容", i)); e != "" {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range 8 {
		n := "/甲/收/同名.txt"
		if i > 0 {
			n = fmt.Sprintf("/甲/收/同名 (%d).txt", i)
		}
		seen[g.read(n)] = true
	}
	if len(seen) != 8 {
		t.Errorf("同时传的互相覆盖了：%v", seen)
	}
	// 列表、下载、别的接口都走不通。
	for _, p := range []string{"/api/v1/s/" + id, "/api/v1/s/" + id + "/list", "/api/v1/r/" + id + "/list", "/api/v1/fs/list?path=/甲/收", recvLinks} {
		if code, _ := anon.do("GET", p, nil); code == 200 {
			t.Errorf("%s 不该能打开", p)
		}
	}
	for _, n := range []string{"../x.txt", "a/b.txt", "", "..", "x\u202etxt.exe", ".lumibox-trash"} {
		if e := drop(anon, id, n, "x"); e == "" {
			t.Errorf("%q 应该拒绝", n)
		}
	}
	// 跨站页面不能替人上传。
	req, _ := http.NewRequest("POST", g.ts.URL+"/api/v1/r/"+id+"/uploads", strings.NewReader(`{"name":"x","size":1}`))
	req.Header.Set("Origin", "https://evil.example.com")
	if resp, _ := anon.c.Do(req); resp.StatusCode != 403 {
		t.Error("跨站请求应该拒绝")
	}

	// 操作记录：记成从链接传来的，不出现链接编号。
	rows := g.activity(admin, "?group=file")
	if len(rows) == 0 || rows[0].action != "file.receive" || rows[0].via != "share" || rows[0].user != "" {
		t.Errorf("%+v", rows)
	}
	if _, all := admin.do("GET", "/api/v1/admin/activity", nil); strings.Contains(fmt.Sprint(all), id) {
		t.Error("操作记录里有链接编号")
	}

	// 停用、删除后立即不能用，没传完的也作废。
	up, _ = start(anon, id, "半截.bin", 10, "")
	admin.do("PUT", recvLinks+"/"+id, linkBody("/甲/收", "disabled", true))
	if code, _ := anon.do("GET", "/api/v1/r/"+id, nil); code != 404 {
		t.Error("停用后还能打开")
	}
	if code := anon.piece(id, up, 0, make([]byte, 10)); code != 404 {
		t.Error("停用后还能传", code)
	}
	admin.do("PUT", recvLinks+"/"+id, linkBody("/甲/收"))
	if code, _ := admin.do("DELETE", recvLinks+"/"+id, nil); code != 200 {
		t.Error(code)
	}
	if code, _ := anon.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil); code != 404 {
		t.Error("删除后还能提交")
	}
}

func TestReceiveLimits(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	anon := newClient(t, g.ts.URL)
	id := g.link(admin, "/甲", "max_size", 10, "max_files", 3, "max_total", 20, "exts", []string{"txt"})
	if e := drop(anon, id, "a.exe", "x"); e != "bad_type" {
		t.Error(e)
	}
	if e := drop(anon, id, "a.txt", "12345678901"); e != "too_large" {
		t.Error(e)
	}
	// 没传完的也占名额。
	a, _ := start(anon, id, "a.txt", 10, "")
	b, _ := start(anon, id, "b.txt", 5, "")
	if _, e := start(anon, id, "c.txt", 6, ""); e != "full" {
		t.Error("总量被没传完的占着，应该拒绝", e)
	}
	// 声明的大小和实际传的不一样，不收。
	if anon.piece(id, b, 0, make([]byte, 6)) == 200 || anon.piece(id, b, 0, make([]byte, 4)) == 200 || anon.piece(id, b, 1, nil) == 200 {
		t.Error("大小不对的分片应该拒绝")
	}
	if code, _ := anon.do("DELETE", "/api/v1/r/"+id+"/uploads/"+b, nil); code != 200 {
		t.Error("取消失败")
	}
	c, e := start(anon, id, "c.txt", 6, "")
	if e != "" {
		t.Fatal("取消之后名额应该放出来", e)
	}
	anon.piece(id, a, 0, make([]byte, 10))
	anon.piece(id, c, 0, make([]byte, 6))
	for _, up := range []string{a, c} {
		if code, out := anon.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil); code != 200 {
			t.Fatal(out)
		}
	}
	if e := drop(anon, id, "d.txt", "12345"); e != "full" {
		t.Error(e)
	}
	if e := drop(anon, id, "d.txt", "1234"); e != "" {
		t.Error(e)
	}
	_, info := anon.do("GET", "/api/v1/r/"+id, nil)
	if info["full"] != true || info["left_files"] != 0.0 || info["left_bytes"] != 0.0 {
		t.Errorf("%v", info)
	}

	// 存储写不进去：名额退回，不把存储的错误说给上传的人。
	id = g.link(admin, "/乙", "max_files", 1)
	up, _ := start(anon, id, "x.txt", 1, "")
	anon.piece(id, up, 0, []byte("x"))
	l, _ := g.fs.ListStorages()
	for _, s := range l {
		if s.MountPath == "/乙" {
			g.fs.SetStorageDisabled(g.ctx, s.ID, true)
			defer g.fs.SetStorageDisabled(g.ctx, s.ID, false)
			if code, out := anon.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil); code != 502 || !strings.Contains(fmt.Sprint(out), "没有存成功") {
				t.Errorf("%d %v", code, out)
			}
			g.fs.SetStorageDisabled(g.ctx, s.ID, false)
		}
	}
	if code, out := anon.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil); code != 200 {
		t.Errorf("恢复后应该能接着提交：%v", out)
	}

	// 过期。
	id = g.link(admin, "/甲", "expires_at", time.Now().Unix()-1)
	if code, _ := anon.do("GET", "/api/v1/r/"+id, nil); code != 404 {
		t.Error("过期了还能打开")
	}
}

func TestReceiveSessions(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	id, other := g.link(admin, "/甲"), g.link(admin, "/甲")
	a, b := newClient(t, g.ts.URL), newClient(t, g.ts.URL)
	const big = 8<<20 + 3
	va, vb := strings.Repeat("a", 20), strings.Repeat("b", 20)
	ua, _ := start(a, id, "视频.mp4", big, va)
	ub, _ := start(b, id, "视频.mp4", big, vb)
	if ua == ub {
		t.Fatal("两个人传同名同大小的文件不能拼到一起")
	}
	if again, _ := start(a, id, "视频.mp4", big, va); again != ua {
		t.Error("同一个浏览器应该能接着传")
	}
	if code := a.piece(other, ua, 0, nil); code != 404 {
		t.Error("会话只属于自己的链接", code)
	}
	if code, _ := admin.do("POST", "/api/v1/fs/upload/"+ua+"/complete", nil); code != 404 {
		t.Error("不能从普通上传接口碰到", code)
	}
	first := bytes.Repeat([]byte("x"), 8<<20)
	a.piece(id, ua, 1, []byte("end"))
	if code, _ := a.do("POST", "/api/v1/r/"+id+"/uploads/"+ua+"/complete", nil); code != 400 {
		t.Error("没收齐不能提交", code)
	}
	a.piece(id, ua, 0, first)
	if code, out := a.do("POST", "/api/v1/r/"+id+"/uploads/"+ua+"/complete", nil); code != 200 {
		t.Fatal(out)
	}
	if s := g.read("/甲/视频.mp4"); len(s) != big || !strings.HasSuffix(s, "xend") {
		t.Error("内容不对", len(s))
	}
	// 同一个地址同时开太多个：拒绝。
	last := ""
	for i := range 25 {
		if _, last = start(b, id, fmt.Sprint(i), 1, ""); last != "" {
			break
		}
	}
	if last != "rate_limited" {
		t.Error("应该有同时上传的上限", last)
	}
}

func TestReceivePermissions(t *testing.T) {
	g := newGW(t)
	admin := g.login("admin")
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.auth.CreateUser("eve", "password1", auth.RoleUser, "/")
	g.fs.Mkdir(g.ctx, "/甲", "只读")
	g.rule("/甲", "allow", access.List, access.Read, access.Write, access.Share)
	g.rule("/甲/只读", "deny", access.Write)
	g.rule("/乙", "allow", access.List, access.Read, access.Write)
	bob, eve, anon := g.login("bob"), g.login("eve"), newClient(t, g.ts.URL)
	for _, p := range []string{"/甲/只读", "/乙", "/甲/没有", "/", ""} {
		if code, _ := bob.do("POST", recvLinks, linkBody(p)); code == 200 {
			t.Errorf("%q 不该能建", p)
		}
	}
	g.put("/甲", "f.txt", "x")
	if code, _ := bob.do("POST", recvLinks, linkBody("/甲/f.txt")); code != 400 {
		t.Error("文件不能当目录", code)
	}
	pw := "open-sesame"
	id := g.link(bob, "/甲", "password", pw)

	// 别人看不到也改不了；管理员可以。
	if _, out := eve.do("GET", recvLinks+"?all=1", nil); len(out["items"].([]any)) != 0 {
		t.Error("看到了别人的链接")
	}
	if code, _ := eve.do("DELETE", recvLinks+"/"+id, nil); code != 404 {
		t.Error("删掉了别人的链接", code)
	}
	if _, out := admin.do("GET", recvLinks+"?all=1", nil); len(out["items"].([]any)) != 1 || strings.Contains(fmt.Sprint(out), "argon") {
		t.Errorf("%v", out)
	}

	// 密码：没输之前只看得到标题；改了密码旧的失效。
	_, info := anon.do("GET", "/api/v1/r/"+id, nil)
	if info["unlocked"] != false || info["creator"] != nil {
		t.Errorf("%v", info)
	}
	if e := drop(anon, id, "x.txt", "x"); e != "password_required" {
		t.Error(e)
	}
	if code, _ := anon.do("POST", "/api/v1/r/"+id+"/unlock", map[string]string{"password": "wrong"}); code != 403 {
		t.Error(code)
	}
	if code, _ := anon.do("POST", "/api/v1/r/"+id+"/unlock", map[string]string{"password": pw}); code != 200 {
		t.Error(code)
	}
	if e := drop(anon, id, "x.txt", "x"); e != "" {
		t.Error(e)
	}
	bob.do("PUT", recvLinks+"/"+id, linkBody("/甲", "password", "another-one"))
	if e := drop(anon, id, "y.txt", "y"); e != "password_required" {
		t.Error("改了密码，旧的应该失效", e)
	}
	bob.do("PUT", recvLinks+"/"+id, linkBody("/甲", "password", ""))

	// 传到一半，建链接的人没了写入权限：后面的都不收。
	up, _ := start(anon, id, "z.txt", 1, "")
	anon.piece(id, up, 0, []byte("z"))
	g.rule("/甲", "deny", access.Write)
	if code, _ := anon.do("POST", "/api/v1/r/"+id+"/uploads/"+up+"/complete", nil); code != 404 || g.exists(path.Join("/甲", "z.txt")) {
		t.Error("没有权限了还能写进去", code)
	}
}
