package app

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/local"
)

// sized 是上传之前要知道大小的存储（OneDrive 的样子）。
type sized struct{ *local.Local }

func (d sized) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if up.Size < 0 {
		return driver.Entry{}, errors.New("要先知道大小")
	}
	return d.Local.Put(ctx, dir, up)
}

func init() {
	driver.Register(driver.Info{Slug: "test-sized", Name: "test-sized", Category: driver.CategoryLocal, Config: local.Config{}, NoCache: true, SizeFirst: true,
		New: func() driver.Driver { return sized{&local.Local{}} }})
}

// zipOf 列出存储里一个 zip 的内容：“路径=内容”，目录以斜杠结尾。
func (g *gwEnv) zipOf(p string) string {
	g.t.Helper()
	b := g.read(p)
	zr, err := zip.NewReader(strings.NewReader(b), int64(len(b)))
	if err != nil {
		g.t.Fatalf("%s 不是完整的 zip：%v", p, err)
	}
	var out []string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			g.t.Fatal(err)
		}
		c, err := io.ReadAll(rc)
		if err != nil {
			g.t.Fatal(err)
		}
		if strings.HasSuffix(f.Name, "/") {
			out = append(out, f.Name)
		} else {
			out = append(out, f.Name+"="+string(c))
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestCompress(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	g := newGW(t)
	g.remote("/远程")
	g.storage("/要大小", "test-sized", map[string]any{"root": t.TempDir()})
	g.storage("/要大小密", "crypt", map[string]any{"remote": "/要大小", "password": "correct horse", "salt": "battery", "filename_mode": "standard", "dir_name_encrypt": true, "encoding": "base32"})
	admin := g.login("admin")
	g.fs.Mkdir(g.ctx, "/甲", "册")
	g.fs.Mkdir(g.ctx, "/甲/册", "空")
	g.put("/甲/册", "一.txt", "一一")
	g.put("/甲/册", "二.jpg", "二")
	g.put("/甲", "外.txt", "外")
	const want = "册/ 册/一.txt=一一 册/二.jpg=二 册/空/ 外.txt=外"
	pack := func(c *client, dst, name string, paths ...string) (int, string) {
		return g.runTask(c, "/api/v1/fs/compress", map[string]any{"paths": paths, "dst": dst, "name": name})
	}
	for _, dst := range []string{"/乙", "/甲/册", "/远程", "/要大小", "/要大小密", "/私密"} {
		if code, e := pack(admin, dst, "包", "/甲/册", "/甲/外.txt"); code != 200 {
			t.Fatalf("%s：%d %s", dst, code, e)
		}
		if got := g.zipOf(dst + "/包.zip"); got != want {
			t.Errorf("%s 里的包：%s", dst, got)
		}
		if dst == "/甲/册" {
			g.remove(admin, true, "/甲/册/包.zip")
		}
	}
	if l, _ := os.ReadDir(tmp); len(l) != 0 {
		t.Errorf("临时文件没有清理：%v", l)
	}
	// 同名的不覆盖。
	pack(admin, "/乙", "包.ZIP", "/甲/外.txt")
	pack(admin, "/乙", "包.zip", "/甲/外.txt")
	if g.zipOf("/乙/包.zip") != want || g.zipOf("/乙/包 (1).zip") != "外.txt=外" {
		t.Error("同名的应该加编号")
	}
	for _, name := range []string{"", "  ", ".zip", "a/b", strings.Repeat("长", 100)} {
		if code, _ := pack(admin, "/乙", name, "/甲/外.txt"); code != 400 {
			t.Errorf("名字 %.10q：%d", name, code)
		}
	}
	if code, _ := pack(admin, "/乙", "x"); code != 400 {
		t.Errorf("什么都没选：%d", code)
	}

	// 普通用户：要有复制的权限；下面有不能读的文件就略过并记成失败，锁着的目录要先解锁。
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read, access.Copy)
	g.rule("/乙", "allow", access.List, access.Read, access.Write)
	g.rule("/甲/册/一.txt", "deny", access.Copy)
	bob := g.login("bob")
	if code, e := pack(bob, "/乙", "鲍", "/甲/册"); code != 200 {
		t.Fatalf("%d %s", code, e)
	}
	if got := g.zipOf("/乙/鲍.zip"); got != "册/ 册/二.jpg=二 册/空/" {
		t.Errorf("不能复制的也打进去了：%s", got)
	}
	for _, c := range [][2]string{{"/甲", "/乙/鲍.zip"}, {"/甲", "/甲/外.txt"}, {"/乙", "/远程"}, {"/乙", "/乙/鲍.zip"}, {"/乙", "/甲/册/一.txt"}} {
		if code, _ := pack(bob, c[0], "不行", c[1]); code != 403 {
			t.Errorf("压缩 %s 到 %s：%d", c[1], c[0], code)
		}
	}
	if code, _ := newClient(t, g.ts.URL).do("POST", "/api/v1/fs/compress", map[string]any{"paths": []string{"/甲/外.txt"}, "dst": "/乙", "name": "x"}); code != 401 {
		t.Errorf("没登录：%d", code)
	}
}

// 取消之后马上停，目标里不留半个包。
func TestCompressCancel(t *testing.T) {
	g := newGW(t)
	g.remote("/远程")
	admin := g.login("admin")
	g.put("/甲", "大.bin", noise(1<<20))
	g.limits(admin, map[string]any{"task": 64})
	_, out := admin.do("POST", "/api/v1/fs/compress", map[string]any{"paths": []string{"/甲/大.bin"}, "dst": "/远程", "name": "包"})
	id := int64(out["task"].(float64))
	time.Sleep(700 * time.Millisecond)
	start := time.Now()
	if err := g.tasks.Cancel(id); err != nil {
		t.Fatal(err)
	}
	g.wait(id)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("取消之后过了 %v 才停", d)
	}
	var state string
	g.db.QueryRow(`SELECT state FROM tasks WHERE id = ?`, id).Scan(&state)
	items, err := g.fs.List(g.ctx, "/远程", true)
	if state != "canceled" || err != nil || len(items) != 0 {
		t.Errorf("状态 %s，目标里留下了 %v（%v）", state, items, err)
	}
}
