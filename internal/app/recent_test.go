package app

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/personal"
)

// up 从网页的接口传一个小文件。
func (c *client) up(dir, name, body string) int {
	c.t.Helper()
	req, _ := http.NewRequest("PUT", c.base+"/api/v1/fs/upload?"+url.Values{"dir": {dir}, "name": {name}}.Encode(), strings.NewReader(body))
	req.Header.Set("Origin", c.base)
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// wantRecent 把“最近”写成“继续看 | 打开过 | 新增”三段比较；新增的一条写成“目录 几项 最近的名字”。
func (g *gwEnv) wantRecent(c *client, want string) {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/me/recent", nil)
	if code != 200 {
		g.t.Fatalf("读取失败：%d %v", code, out)
	}
	part := func(k string) string {
		var s []string
		for _, x := range out[k].([]any) {
			m := x.(map[string]any)
			switch k {
			case "continue":
				s = append(s, fmt.Sprintf("%v %v/%v", m["path"], m["pos"], m["total"]))
			case "opened":
				s = append(s, m["path"].(string))
			default:
				s = append(s, fmt.Sprintf("%v %v %v", m["dir"], m["n"], m["items"].([]any)[0].(map[string]any)["name"]))
			}
		}
		return strings.Join(s, ", ")
	}
	if got := part("continue") + " | " + part("opened") + " | " + part("added"); got != want {
		g.t.Fatalf("最近不对：\n得到 %s\n应为 %s", got, want)
	}
}

func TestRecent(t *testing.T) {
	g := newGW(t)
	g.fs.Mkdir(g.ctx, "/甲", "影片")
	g.put("/甲/影片", "a.mp4", "x")
	g.put("/甲/影片", "b.mp4", "x")
	c := g.login("admin")
	open := func(p string) int {
		code, _ := c.do("POST", "/api/v1/me/recent", map[string]string{"path": p})
		return code
	}
	seen := func(p string, pos, total float64) int {
		code, _ := c.do("PUT", "/api/v1/me/progress", map[string]any{"path": p, "seconds": pos, "total": total})
		return code
	}
	g.wantRecent(c, " |  | ")

	// 打开过的：再打开一次排到最前面，不重复。
	open("/甲/影片/a.mp4")
	open("/甲/影片/b.mp4")
	open("/甲/影片/a.mp4")
	seen("/甲/影片/a.mp4", 60, 600)
	seen("/甲/影片/b.mp4", 90, 0)
	seen("/甲/影片/b.mp4", 0, 600) // 看完了
	if code := seen("/甲/影片/b.mp4", -1, 0); code != 400 {
		t.Errorf("负数应该拒绝：%d", code)
	}
	if code := open("/甲/../乙/x"); code != 403 {
		t.Errorf("越界的路径应该拒绝：%d", code)
	}
	g.wantRecent(c, "/甲/影片/a.mp4 60/600 | /甲/影片/a.mp4, /甲/影片/b.mp4 | ")

	// 新增的：自己传的按目录合成一条；文件夹里的另算。
	c.up("/乙", "1.jpg", "x")
	c.up("/乙", "2.jpg", "x")
	c.up("/甲/影片", "c.mp4", "x")
	g.wantRecent(c, "/甲/影片/a.mp4 60/600 | /甲/影片/a.mp4, /甲/影片/b.mp4 | /甲/影片 1 c.mp4, /乙 2 2.jpg")

	// 改名跟着走，删掉就不列了，恢复之后又回来。
	c.do("POST", "/api/v1/fs/rename", map[string]string{"path": "/甲/影片", "name": "电影"})
	g.wantRecent(c, "/甲/电影/a.mp4 60/600 | /甲/电影/a.mp4, /甲/电影/b.mp4 | /甲/电影 1 c.mp4, /乙 2 2.jpg")
	g.remove(c, false, "/甲/电影/a.mp4")
	g.wantRecent(c, " | /甲/电影/b.mp4 | /甲/电影 1 c.mp4, /乙 2 2.jpg")
	g.restore(c, g.trash(c)[0].id)
	g.wantRecent(c, "/甲/电影/a.mp4 60/600 | /甲/电影/a.mp4, /甲/电影/b.mp4 | /甲/电影 1 c.mp4, /乙 2 2.jpg")
	// 在外面删的，列目录时发现。
	if err := g.fs.Remove(g.ctx, "/甲/电影/b.mp4"); err != nil {
		t.Fatal(err)
	}
	list(c, "/甲/电影")
	g.wantRecent(c, "/甲/电影/a.mp4 60/600 | /甲/电影/a.mp4 | /甲/电影 1 c.mp4, /乙 2 2.jpg")

	// 去掉一条；新增的按目录和时间去掉，别的目录不动。
	_, out := c.do("GET", "/api/v1/me/recent", nil)
	grp := out["added"].([]any)[1].(map[string]any)
	if code, out := c.do("POST", "/api/v1/me/recent/remove", map[string]any{"kind": "added", "dir": grp["dir"], "from": grp["from"], "at": grp["at"]}); code != 200 {
		t.Fatalf("去掉失败：%d %v", code, out)
	}
	c.do("POST", "/api/v1/me/recent/remove", map[string]any{"kind": "opened", "paths": []string{"/甲/电影/a.mp4"}})
	g.wantRecent(c, "/甲/电影/a.mp4 60/600 |  | /甲/电影 1 c.mp4")
	c.do("POST", "/api/v1/me/recent/remove", map[string]any{"kind": "continue", "paths": []string{"/甲/电影/a.mp4"}})
	g.wantRecent(c, " |  | /甲/电影 1 c.mp4")
	if code, _ := c.do("POST", "/api/v1/me/recent/remove", map[string]any{"kind": "别的"}); code != 400 {
		t.Errorf("没有的种类应该拒绝：%d", code)
	}

	// 清除。
	open("/甲/电影/a.mp4")
	seen("/甲/电影/a.mp4", 60, 600)
	c.do("DELETE", "/api/v1/me/recent", nil)
	g.wantRecent(c, " |  | ")

	// 关掉：不再记，已有的清掉，播放进度照常；再打开从头记起。
	open("/甲/电影/a.mp4")
	seen("/甲/电影/a.mp4", 70, 600)
	c.do("PUT", "/api/v1/me/recent", map[string]bool{"on": false})
	if _, out := c.do("GET", "/api/v1/boot", nil); out["recent"] != false {
		t.Errorf("关掉后不该显示入口：%v", out["recent"])
	}
	open("/甲/电影/a.mp4")
	c.up("/乙", "3.jpg", "x")
	g.wantRecent(c, " |  | ")
	if _, out := c.do("GET", "/api/v1/me/progress?path="+url.QueryEscape("/甲/电影/a.mp4"), nil); out["seconds"] != 70.0 {
		t.Errorf("关掉之后播放进度应该还在：%v", out)
	}
	c.do("PUT", "/api/v1/me/recent", map[string]bool{"on": true})
	g.wantRecent(c, "/甲/电影/a.mp4 70/600 |  | ")
}

// 只有本人看得到，每次都按现在的权限判定；看不到的不列出来。
func TestRecentRespectAccess(t *testing.T) {
	g := newGW(t)
	g.storage("/保险箱", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery",
		"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "lock_minutes": 5.0})
	g.fs.Mkdir(g.ctx, "/甲", "家")
	g.fs.Mkdir(g.ctx, "/甲", "收")
	g.put("/甲/家", "信.txt", "x")
	g.put("/甲", "外面.txt", "x")
	bobUser := g.user("bob", "/甲/家")
	r, err := g.acc.SaveRule(access.Rule{SubjectKind: access.SubjectEveryone, Path: "/甲/家", Actions: []access.Action{access.List, access.Read, access.Write}, Effect: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	bob, admin := g.login("bob"), g.login("admin")
	bob.do("POST", "/api/v1/me/recent", map[string]string{"path": "/信.txt"})
	bob.do("PUT", "/api/v1/me/progress", map[string]any{"path": "/信.txt", "seconds": 30, "total": 90})
	bob.up("/", "新.txt", "x")
	g.wantRecent(bob, "/信.txt 30/90 | /信.txt | / 1 新.txt")
	g.wantRecent(admin, " |  | ")
	admin.do("DELETE", "/api/v1/me/recent", nil) // 清的只是自己的
	g.wantRecent(bob, "/信.txt 30/90 | /信.txt | / 1 新.txt")
	anon := newClient(t, g.ts.URL)
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		if code, _ := anon.do(m, "/api/v1/me/recent", map[string]string{"path": "/x"}); code != http.StatusUnauthorized {
			t.Errorf("没登录 %s 应该拒绝：%d", m, code)
		}
	}
	// 收回权限就看不到，也记不进去；还回来又能看到。
	g.acc.DeleteRule(r.ID)
	g.wantRecent(bob, " |  | ")
	if code, _ := bob.do("POST", "/api/v1/me/recent", map[string]string{"path": "/信.txt"}); code != 403 {
		t.Errorf("没有权限的不能记：%d", code)
	}
	g.rule("/甲/家", "allow", access.List, access.Read)
	g.wantRecent(bob, "/信.txt 30/90 | /信.txt | / 1 新.txt")

	// 锁着的加密库里的不列出来。
	admin.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "password1"})
	if code := admin.up("/保险箱", "日记.txt", "x"); code != 200 {
		t.Fatalf("上传失败：%d", code)
	}
	admin.do("POST", "/api/v1/me/recent", map[string]string{"path": "/保险箱/日记.txt"})
	g.wantRecent(admin, " | /保险箱/日记.txt | /保险箱 1 日记.txt")
	admin.do("POST", "/api/v1/fs/vault/lock", map[string]string{"path": "/保险箱"})
	g.wantRecent(admin, " |  | ")

	// 收文件链接收到的，算在建链接的人名下；关掉“最近”的人不记。
	admin.do("DELETE", "/api/v1/me/recent", nil)
	if e := drop(anon, g.link(admin, "/甲/收"), "聚会.jpg", "x"); e != "" {
		t.Fatal(e)
	}
	g.wantRecent(admin, " |  | /甲/收 1 聚会.jpg")
	// 每种只留最近的一些。
	db := personal.New(g.db)
	for i := range 130 {
		if err := db.Record(bobUser.ID, personal.Opened, path.Join("/甲/家", fmt.Sprint(i)), false); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := db.Recents(bobUser.ID, personal.Opened)
	if len(got) != 100 {
		t.Fatalf("应该只留最近的 100 条：%d", len(got))
	}
	// 同一毫秒里连着记下的，也要后记的在前。
	for i, r := range got {
		if want := path.Join("/甲/家", fmt.Sprint(129-i)); r.Path != want {
			t.Fatalf("第 %d 条应该是 %s，得到 %s", i, want, r.Path)
		}
	}
}
