package app

import (
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/meta"
)

// photoFile 是一张带拍摄时间和坐标的 JPEG（只有开头，没有画面）。
func photoFile(taken string) string {
	be := func(n int, v uint32) string {
		b := []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
		return string(b[4-n:])
	}
	tag := func(id, typ, n uint32, val string) string { return be(2, id) + be(2, typ) + be(4, n) + val }
	// 主目录在 8，时间字符串在 62，坐标目录在 90，经纬度在 150 和 174。
	exif := "MM\x00*" + be(4, 8) + be(2, 3) +
		tag(0x0110, 2, 4, "X10\x00") + tag(0x0132, 2, 20, be(4, 62)) + tag(0x8825, 4, 1, be(4, 90)) + be(4, 0)
	exif += strings.Repeat("\x00", 62-len(exif)) + taken + "\x00"
	exif += strings.Repeat("\x00", 90-len(exif)) + be(2, 4) +
		tag(1, 2, 2, "N\x00\x00\x00") + tag(2, 5, 3, be(4, 150)) + tag(3, 2, 2, "E\x00\x00\x00") + tag(4, 5, 3, be(4, 174)) + be(4, 0)
	exif += strings.Repeat("\x00", 150-len(exif))
	for _, v := range []uint32{31, 12, 0, 121, 30, 0} {
		exif += be(4, v) + be(4, 1)
	}
	app := "Exif\x00\x00" + exif
	return "\xff\xd8\xff\xe1" + be(2, uint32(len(app)+2)) + app + "\xff\xc0" + be(2, 11) + "\x08" + be(2, 300) + be(2, 400) + "\x01\x01\x11\x00\xff\xda" + strings.Repeat("x", 100)
}

func TestPhotoInfo(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	g.rule("/甲/禁", "deny", access.Read)
	g.acc.SaveRule(access.Rule{SubjectKind: access.SubjectGuest, Path: "/甲", Actions: []access.Action{access.List, access.Read}, Effect: "allow"})
	for _, d := range []string{"禁", "锁"} {
		g.fs.Mkdir(g.ctx, "/甲", d)
		g.put("/甲/"+d, "a.jpg", photoFile("2024:06:01 10:20:30"))
	}
	g.metas.Save(meta.Meta{Path: "/甲/锁", Password: &meta.Field[string]{Value: "opensesame"}}, auth.HashPassword)
	g.put("/甲", "a.jpg", photoFile("2024:06:01 10:20:30"))
	g.put("/甲", "说明.jpg", "这不是照片")
	info := func(c *client, p string) (int, map[string]any) {
		return c.do("GET", "/api/v1/fs/photo?path="+url.QueryEscape(p), nil)
	}
	bob, admin, guest := g.login("bob"), g.login("admin"), newClient(t, g.ts.URL)
	if code, _ := admin.do("PUT", "/api/v1/admin/settings/guest", map[string]any{"enabled": true, "root": "/"}); code != 200 {
		t.Fatalf("打开访客访问失败：%d", code)
	}
	code, in := info(bob, "/甲/a.jpg")
	if code != 200 || in["taken"] != "2024-06-01T10:20:30" || in["model"] != "X10" || in["width"] != 400.0 || in["gps"].(map[string]any)["lat"] != 31.2 {
		t.Fatalf("拍摄信息不对：%d %v", code, in)
	}
	if code, in := info(bob, "/甲/说明.jpg"); code != 200 || len(in) != 0 {
		t.Fatalf("认不出格式时应该是空的：%d %v", code, in)
	}
	if code, in := info(guest, "/甲/a.jpg"); code != 200 || in["model"] != "X10" || in["gps"] != nil {
		t.Fatalf("访客不能看到坐标：%d %v", code, in)
	}
	for p, want := range map[string]int{"/甲/禁/a.jpg": 403, "/甲/锁/a.jpg": 403, "/甲/没有.jpg": 404, "/乙/x.jpg": 403} {
		if code, _ := info(bob, p); code != want {
			t.Fatalf("%s 应该是 %d：%d", p, want, code)
		}
	}
	// 分享里从不带坐标；要先输入密码；只能看分享里的文件。
	code, sh := admin.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲"}, "password": "opensesame", "allow_preview": true, "allow_download": true})
	if code != 200 {
		t.Fatalf("建分享失败：%d %v", code, sh)
	}
	id := sh["id"].(string)
	in2 := func(p string) (int, map[string]any) {
		return guest.do("GET", "/api/v1/s/"+id+"/photo?path="+url.QueryEscape(p), nil)
	}
	if code, _ := in2("/甲/a.jpg"); code != 403 {
		t.Fatalf("没输密码就看到了：%d", code)
	}
	guest.do("POST", "/api/v1/s/"+id+"/unlock", map[string]string{"password": "opensesame"})
	if code, in := in2("/甲/a.jpg"); code != 200 || in["model"] != "X10" || in["gps"] != nil {
		t.Fatalf("分享里的拍摄信息不对：%d %v", code, in)
	}
	if code, _ := in2("/甲/../乙/x.jpg"); code != 404 {
		t.Fatalf("不能看分享之外的文件：%d", code)
	}
}
