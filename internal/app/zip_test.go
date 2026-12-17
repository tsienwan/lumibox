package app

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
)

// zipGet 打包 paths 并下载，返回包里每个文件的内容（目录以 / 结尾，内容为空）。准备失败时返回状态码和错误码。
func (g *gwEnv) zipGet(c *client, paths ...string) (map[string]string, map[string]any, int, string) {
	g.t.Helper()
	code, out := c.do("POST", "/api/v1/fs/zip", map[string]any{"paths": paths})
	if code != 200 {
		ec, _ := out["error"].(map[string]any)["code"].(string)
		return nil, out, code, ec
	}
	resp, err := c.c.Get(c.base + out["url"].(string))
	if err != nil {
		g.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" {
		g.t.Fatalf("下载打包失败：%d %s", resp.StatusCode, raw)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		g.t.Fatalf("不是有效的 zip：%v", err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			g.t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	return files, out, 200, ""
}

func names(m map[string]string) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// 打包下载只装进当前用户能下载的东西：禁止读取、看不见、隐藏的项和没解锁的密码目录都不能借打包带出来。
func TestZipRespectsSubtree(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.auth.CreateUser("eve", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/甲/d/禁", "deny", access.Read)
	g.rule("/甲/d/隐", "deny", access.List, access.Read)

	g.fs.Mkdir(g.ctx, "/甲", "d")
	for _, d := range []string{"禁", "隐", "锁", "空"} {
		g.fs.Mkdir(g.ctx, "/甲/d", d)
	}
	g.put("/甲/d", "ok.txt", "fine")
	g.put("/甲/d", "草稿.tmp", "hidden")
	g.put("/甲/d/禁", "x.txt", "denied")
	g.put("/甲/d/隐", "y.txt", "invisible")
	g.put("/甲/d/锁", "秘密.txt", "secret")
	g.metas.Save(meta.Meta{Path: "/甲/d/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.metas.Save(meta.Meta{Path: "/甲/d", Hide: &meta.Field[[]string]{Value: []string{`\.tmp$`}}}, auth.HashPassword)
	g.put("/甲", "a.txt", "A")
	g.put("/乙", "z.txt", "Z")
	bob := g.login("bob")

	files, out, code, ec := g.zipGet(bob, "/甲/d")
	if code != 200 {
		t.Fatalf("打包目录失败：%d %s", code, ec)
	}
	want := "d/, d/ok.txt, d/禁/, d/空/"
	if got := names(files); got != want || files["d/ok.txt"] != "fine" {
		t.Fatalf("包里的内容不对：%s，应该是 %s", got, want)
	}
	if out["name"] != "d.zip" || out["files"].(float64) != 1 || out["skipped"].(float64) != 2 {
		t.Fatalf("打包概况不对：%v", out)
	}

	// 选中的项本身不能读、看不见、被隐藏、在没解锁的密码目录里或者就是这个目录：整个请求拒绝。
	for _, p := range []string{"/甲/d/禁/x.txt", "/甲/d/隐", "/甲/d/草稿.tmp", "/乙", "/", "/甲/d/锁/秘密.txt"} {
		if _, _, code, _ := g.zipGet(bob, p); code != 403 {
			t.Fatalf("不应该能打包 %s：%d", p, code)
		}
	}
	if _, _, code, ec := g.zipGet(bob, "/甲/d/锁"); code != 403 || ec != "password_required" {
		t.Fatalf("打包带密码的目录应该要求密码：%d %s", code, ec)
	}

	// 解锁之后密码目录就能打进包里；多选时用所在目录的名字。
	if code, out := bob.do("POST", "/api/v1/fs/unlock", map[string]string{"path": "/甲/d/锁", "password": "opensesame"}); code != 200 {
		t.Fatalf("解锁失败：%d %v", code, out)
	}
	files, out, _, _ = g.zipGet(bob, "/甲/d", "/甲/a.txt")
	if files["d/锁/秘密.txt"] != "secret" || files["a.txt"] != "A" || out["name"] != "甲.zip" {
		t.Fatalf("解锁之后应该能打包密码目录：%s %v", names(files), out)
	}

	// 下载地址只给发起打包的人用。
	_, out = bob.do("POST", "/api/v1/fs/zip", map[string]any{"paths": []string{"/甲/a.txt"}})
	eve := g.login("eve")
	resp, err := eve.c.Get(eve.base + out["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("别人不能用这个下载地址：%d", resp.StatusCode)
	}

	// 管理员不受规则、隐藏和目录密码限制。
	admin := g.login("admin")
	files, _, _, _ = g.zipGet(admin, "/甲/d")
	for _, n := range []string{"d/禁/x.txt", "d/隐/y.txt", "d/锁/秘密.txt", "d/草稿.tmp"} {
		if _, ok := files[n]; !ok {
			t.Fatalf("管理员的包里应该有 %s：%s", n, names(files))
		}
	}
}
