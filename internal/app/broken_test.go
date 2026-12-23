package app

import (
	"encoding/binary"
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 存心做坏的文件只能让自己打不开，不能让整个程序退出：
// 解析它们的地方不在处理请求的协程里（或者是内存不够这种拦不住的错误），以前谁打开一次目录，所有人就都断线。
func TestBrokenFilesDoNotCrash(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	bob := g.login("bob")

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
