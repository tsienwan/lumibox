package app

import (
	"bytes"
	"image"
	"image/jpeg"
	"io"
	"net/url"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
)

// 缩略图和下载一样判定权限：不能读的文件、没解锁的密码目录里的图都拿不到缩略图。
func TestThumbRespectsAccess(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/甲/禁", "deny", access.Read)

	var buf bytes.Buffer
	jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 800, 400)), nil)
	pic := buf.String()
	g.fs.Mkdir(g.ctx, "/甲", "禁")
	g.fs.Mkdir(g.ctx, "/甲", "锁")
	g.put("/甲", "p.jpg", pic)
	g.put("/甲", "a.txt", "text")
	g.put("/甲/禁", "q.jpg", pic)
	g.put("/甲/锁", "r.jpg", pic)
	g.put("/乙", "s.jpg", pic)
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	bob := g.login("bob")

	get := func(p string) (int, string, []byte) {
		t.Helper()
		resp, err := bob.c.Get(bob.base + "/t" + (&url.URL{Path: p}).EscapedPath() + "?v=1")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), b
	}
	code, ct, b := get("/甲/p.jpg")
	if code != 200 || ct != "image/jpeg" {
		t.Fatalf("能读的图片应该给缩略图：%d %s %s", code, ct, b)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(b)); err != nil || cfg.Width != 320 || cfg.Height != 160 {
		t.Fatalf("缩略图尺寸不对：%+v %v", cfg, err)
	}
	for _, p := range []string{"/甲/禁/q.jpg", "/甲/锁/r.jpg", "/乙/s.jpg"} {
		if code, _, _ := get(p); code == 200 {
			t.Errorf("%s 不应该拿到缩略图", p)
		}
	}
	if code, _, _ := get("/甲/a.txt"); code != 415 {
		t.Errorf("文本文件应该返回 415，得到 %d", code)
	}
}
