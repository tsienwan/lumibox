package app

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 存心做坏的文件只能让自己打不开，不能让整个程序退出：下面几个都只有几十到一百多字节，
// 解析它们的地方不在处理请求的协程里（或者是内存不够这种拦不住的错误），以前谁打开一次目录，所有人就都断线。
func TestBrokenFilesDoNotCrash(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	bob := g.login("bob")

	t.Run("第一帧是空的 GIF", func(t *testing.T) {
		g.put("/甲", "空帧.gif", "GIF89a\x0a\x00\x0a\x00\x80\x00\x00"+strings.Repeat("\x00", 6)+"\x2c"+strings.Repeat("\x00", 9)+"\x02\x01\x2c\x00\x3b")
		if code, out := bob.do("GET", "/t/"+url.PathEscape("甲")+"/"+url.PathEscape("空帧.gif"), nil); code != 415 {
			t.Fatalf("应该没有缩略图：%d %v", code, out)
		}
	})

	t.Run("坐标只有两个字节的 MP4", func(t *testing.T) {
		bx := func(typ string, parts ...string) string {
			s := strings.Join(parts, "")
			return string(binary.BigEndian.AppendUint32(nil, uint32(len(s)+8))) + typ + s
		}
		g.fs.Mkdir(g.ctx, "/甲", "照片")
		g.put("/甲/照片", "坏的.mp4", bx("ftyp", "isom\x00\x00\x00\x00")+bx("moov", bx("mvhd", "\x00\x00\x00\x00\xe2\x7f\xce\x00", strings.Repeat("\x00", 92)), bx("udta", bx("\xa9xyz", "\x00\x00")))+strings.Repeat("\x00", 8))
		g.put("/甲/照片", "好的.jpg", photoFile("2023:05:01 08:00:00"))
		if r := g.photos(bob, "/甲/照片", ""); len(r.taken) != 2 || r.taken["/甲/照片/好的.jpg"] == 0 || r.taken["/甲/照片/坏的.mp4"] == 0 {
			t.Fatalf("旁边有坏文件时，照片视图应该照常：%v", r.taken)
		}
		if code, out := bob.do("GET", "/api/v1/fs/photo?path="+url.QueryEscape("/甲/照片/坏的.mp4"), nil); code != 200 || out["taken"] == nil {
			t.Fatalf("坏掉的只是坐标，别的信息应该照常：%d %v", code, out)
		}
	})
}

// 头像：文件很小、像素很多的拒绝；两个人同时传都成功。
func TestAvatarPixels(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	pic := func(w, h int) string {
		var b bytes.Buffer
		png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)))
		return b.String()
	}
	put := func(c *client, body string) (int, map[string]any) {
		return c.do(http.MethodPut, "/api/v1/me/avatar", body)
	}
	bob, admin := g.login("bob"), g.login("admin")
	if code, out := put(bob, pic(5000, 5000)); code != 400 || out["error"].(map[string]any)["message"] != "图片太大了，最多 2400 万像素" {
		t.Fatalf("2500 万像素应该拒绝：%d %v", code, out)
	}
	normal := pic(4000, 3000)
	var wg sync.WaitGroup
	for _, c := range []*client{bob, admin} {
		wg.Go(func() {
			if code, out := put(c, normal); code != 200 {
				t.Errorf("同时传正常大小的都应该成功：%d %v", code, out)
			}
		})
	}
	wg.Wait()
}
