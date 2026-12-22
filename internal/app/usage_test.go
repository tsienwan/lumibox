package app

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/search"
)

type usage map[string]any

// usage 统计目录 p（等任务结束），返回 dir 这一层的结果。
func (g *gwEnv) usage(c *client, p, dir string, fresh bool) usage {
	g.t.Helper()
	if code, ec := g.runTask(c, "/api/v1/fs/usage", map[string]any{"path": p, "fresh": fresh}); code != 200 {
		g.t.Fatalf("提交占用分析失败：%d %s", code, ec)
	}
	return g.usageOf(c, p, dir)
}

func (g *gwEnv) usageOf(c *client, p, dir string) usage {
	g.t.Helper()
	code, out := c.do("GET", "/api/v1/fs/usage?path="+url.QueryEscape(p)+"&dir="+url.QueryEscape(dir), nil)
	rep, _ := out["report"].(map[string]any)
	if code != 200 || rep == nil {
		g.t.Fatalf("读取占用分析失败：%d %v", code, out)
	}
	return rep
}

func (u usage) n(k string) int { return int(u[k].(float64)) }

// dirs 写成“名字:大小/文件数”，按返回的顺序。
func (u usage) dirs() string {
	var out []string
	for _, x := range u["dirs"].([]any) {
		m := x.(map[string]any)
		out = append(out, m["name"].(string)+":"+strconv.Itoa(int(m["size"].(float64)))+"/"+strconv.Itoa(int(m["files"].(float64))))
	}
	return strings.Join(out, " ")
}

func (u usage) top() string {
	var out []string
	for _, x := range u["top"].([]any) {
		m := x.(map[string]any)
		out = append(out, m["path"].(string))
	}
	return strings.Join(out, " ")
}

func TestUsageReport(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "片")
	g.fs.Mkdir(g.ctx, "/甲/片", "老")
	g.fs.Mkdir(g.ctx, "/甲", "空")
	g.fs.Mkdir(g.ctx, "/甲", "文")
	g.put("/甲", "根.txt", strings.Repeat("x", 7))
	g.put("/甲/片", "大.mkv", strings.Repeat("x", 500))
	g.put("/甲/片/老", "中.mkv", strings.Repeat("x", 300))
	g.put("/甲/文", "小.txt", strings.Repeat("x", 20))

	if code, out := c.do("GET", "/api/v1/fs/usage?path=/甲", nil); code != 200 || out["report"] != nil {
		t.Fatalf("还没统计过：%d %v", code, out)
	}
	rep := g.usage(c, "/甲", "", false)
	if rep["indexed"] != false || rep.n("size") != 827 || rep.n("files") != 4 || rep.n("own") != 7 || rep.dirs() != "片:800/2 文:20/1 空:0/0" {
		t.Fatalf("没有索引时逐个目录统计，结果不对：%v", rep)
	}
	if rep.top() != "/甲/片/大.mkv /甲/片/老/中.mkv /甲/文/小.txt /甲/根.txt" {
		t.Fatalf("最大的文件不对：%s", rep.top())
	}
	if sub := g.usageOf(c, "/甲", "/甲/片"); sub.n("size") != 800 || sub.n("own") != 500 || sub.dirs() != "老:300/1" {
		t.Fatalf("进到子目录结果不对：%v", sub)
	}

	// 有索引时用索引；索引之后才出现的，要逐个目录重新列才算得到。
	g.index(search.IndexParams{})
	os.WriteFile(filepath.Join(g.dir, "a", "文", "后来.txt"), make([]byte, 1000), 0o644)
	if rep = g.usage(c, "/甲", "", false); rep["indexed"] != true || rep.n("size") != 827 || rep.dirs() != "片:800/2 文:20/1 空:0/0" {
		t.Fatalf("用索引统计的结果不对：%v", rep)
	}
	if rep = g.usage(c, "/甲", "", true); rep["indexed"] != false || rep.n("size") != 1827 || rep.dirs() != "文:1020/2 片:800/2 空:0/0" {
		t.Fatalf("重新列出来的结果不对：%v", rep)
	}

	// 在页面上删掉文件、目录之后，结果跟着减，不用重新统计。
	g.remove(c, false, "/甲/片/大.mkv", "/甲/文")
	if rep = g.usageOf(c, "/甲", ""); rep.n("size") != 307 || rep.n("files") != 2 || rep.dirs() != "片:300/1 空:0/0" || rep.top() != "/甲/片/老/中.mkv /甲/根.txt" {
		t.Fatalf("删除之后没有更新：%v", rep)
	}
	if code, _ := c.do("GET", "/api/v1/fs/usage?path=/甲&dir=/甲/文", nil); code != 404 {
		t.Fatalf("删掉的目录应该没有了：%d", code)
	}
	// 从根目录统计：没有索引的存储去存储里列，有索引的用索引。
	if all := g.usage(c, "/", "", false); all["indexed"] != true || !strings.Contains(all.dirs(), "甲:") || !strings.Contains(all.dirs(), "乙:") {
		t.Fatalf("根目录的结果不对：%v", all)
	}
}

// 建索引时没走到那么深的目录，和建完索引之后才挂上去的存储，补着去存储里列。
func TestUsageFillsIndexGaps(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	for _, d := range []string{"一", "一/二", "一/二/三"} {
		os.MkdirAll(filepath.Join(g.dir, "a", d), 0o755)
	}
	g.put("/甲/一", "a.bin", "11111")
	g.put("/甲/一/二/三", "b.bin", "2222222")
	g.index(search.IndexParams{Paths: []string{"/甲"}, Depth: 1})
	sub := filepath.Join(g.dir, "late")
	os.MkdirAll(sub, 0o755)
	g.storage("/甲/挂/后来", "local", map[string]any{"root": sub})
	g.put("/甲/挂/后来", "c.bin", "333")
	rep := g.usage(c, "/甲", "", false)
	if rep["indexed"] != true || rep.n("size") != 15 || rep.dirs() != "一:12/2 挂:3/1" {
		t.Fatalf("索引里没有的部分没有补上：%v", rep)
	}
}

// 锁着的加密库不算进去，管理员也一样；解锁之后统计的结果，锁上以后看不到里面的内容。
func TestUsageSkipsLockedVault(t *testing.T) {
	g := newGW(t)
	g.storage("/保险箱", "crypt", map[string]any{"remote": "/乙", "password": "correct horse", "salt": "battery",
		"filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32", "lock_minutes": 5.0})
	g.put("/保险箱", "日记.txt", strings.Repeat("d", 5000))
	c := g.login("admin")
	if rep := g.usage(c, "/", "", false); rep.n("skipped") != 1 || strings.Contains(rep.top(), "日记") {
		t.Fatalf("锁着的加密库不该算进去：%v", rep)
	}
	if code, _ := c.do("POST", "/api/v1/fs/usage", map[string]any{"path": "/保险箱"}); code != 403 {
		t.Fatalf("锁着的加密库不能统计：%d", code)
	}
	c.do("POST", "/api/v1/fs/vault/unlock", map[string]string{"path": "/保险箱", "password": "password1"})
	if rep := g.usage(c, "/", "", false); rep.n("skipped") != 0 || !strings.Contains(rep.top(), "/保险箱/日记.txt") {
		t.Fatalf("解锁之后应该算进去：%v", rep)
	}
	c.do("POST", "/api/v1/fs/vault/lock", map[string]string{"path": "/保险箱"})
	if rep := g.usageOf(c, "/", ""); strings.Contains(rep.top(), "日记") {
		t.Fatalf("锁上之后还看得到里面的文件：%s", rep.top())
	}
}

func TestUsageRespectsAccess(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/甲")
	g.auth.CreateUser("eve", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Delete)
	g.rule("/甲/禁", "deny", access.List)
	for _, d := range []string{"锁", "禁", "开", "开/深"} {
		os.MkdirAll(filepath.Join(g.dir, "a", d), 0o755)
	}
	g.put("/甲/锁", "秘密.bin", strings.Repeat("s", 400))
	g.put("/甲/禁", "看不到.bin", strings.Repeat("n", 300))
	g.put("/甲/开", ".secret", strings.Repeat("h", 200))
	g.put("/甲/开", "行.bin", strings.Repeat("o", 100))
	g.put("/甲/开/深", "深.bin", strings.Repeat("d", 50))
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.metas.Save(meta.Meta{Path: "/甲/开", Hide: &meta.Field[[]string]{Value: []string{`^\.secret`}}}, auth.HashPassword)
	bob := g.login("bob")

	for _, indexed := range []bool{false, true} {
		if indexed {
			g.index(search.IndexParams{})
		}
		rep := g.usage(bob, "/", "", false)
		if rep["indexed"] != indexed || rep.n("size") != 150 || rep.dirs() != "开:150/2 锁:0/0" && rep.dirs() != "开:150/2" || rep.top() != "/开/行.bin /开/深/深.bin" {
			t.Fatalf("普通用户的结果里混进了不该看到的（索引 %v）：%v", indexed, rep)
		}
		if rep.n("skipped") != 1 {
			t.Fatalf("没有解锁的目录应该说明：%v", rep)
		}
	}
	// 输过密码之后重新统计就算进去；换个没解锁的浏览器看同一份结果，里面的文件名不给看。
	if code, _ := bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/锁", "password": "opensesame"}); code != 200 {
		t.Fatal("解锁失败")
	}
	if rep := g.usage(bob, "/", "", false); rep.n("size") != 550 || !strings.HasPrefix(rep.top(), "/锁/秘密.bin") {
		t.Fatalf("解锁之后应该算进去：%v", rep)
	}
	other := g.login("bob")
	if rep := g.usageOf(other, "/", ""); strings.Contains(rep.top(), "秘密") {
		t.Fatalf("没解锁的浏览器看到了密码目录里的文件：%s", rep.top())
	}
	if code, _ := other.do("GET", "/api/v1/fs/usage?path=/&dir=/锁", nil); code != 403 {
		t.Fatalf("没解锁时不能进密码目录：%d", code)
	}
	if code, _ := other.do("POST", "/api/v1/fs/usage", map[string]any{"path": "/锁"}); code != 403 {
		t.Fatalf("没解锁时不能统计密码目录：%d", code)
	}
	// 收回权限之后，旧结果里的内容也跟着看不到。
	g.rule("/甲/开/深", "deny", access.List, access.Read)
	if rep := g.usageOf(bob, "/", "/开"); rep.dirs() != "" || strings.Contains(rep.top(), "深.bin") {
		t.Fatalf("收回权限之后不该再列出来：%v", rep)
	}
	// 结果只给统计的人自己看；没有权限的目录不能统计；没登录不能用。
	eve := g.login("eve")
	if _, out := eve.do("GET", "/api/v1/fs/usage?path=/甲", nil); out["report"] != nil {
		t.Fatalf("看到了别人的结果：%v", out)
	}
	if code, _ := eve.do("POST", "/api/v1/fs/usage", map[string]any{"path": "/甲/禁"}); code != 403 {
		t.Fatalf("没有权限的目录不能统计：%d", code)
	}
	if code, _ := bob.do("POST", "/api/v1/fs/usage", map[string]any{"path": "/开/行.bin"}); code != 400 {
		t.Fatalf("文件不能统计：%d", code)
	}
	if code, _ := newClient(t, g.ts.URL).do("POST", "/api/v1/fs/usage", map[string]any{"path": "/"}); code != 401 {
		t.Fatalf("没登录不能统计：%d", code)
	}
}
