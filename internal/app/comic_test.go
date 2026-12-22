package app

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// rarOf 拼一个只存储、不压缩的 RAR 4 文件。
func rarOf(files [][2]string) string {
	var out bytes.Buffer
	out.WriteString("Rar!\x1a\x07\x00")
	le := binary.LittleEndian
	block := func(body []byte, data string) {
		out.Write(le.AppendUint16(nil, uint16(crc32.ChecksumIEEE(body))))
		out.Write(body)
		out.WriteString(data)
	}
	block([]byte{0x73, 0, 0, 13, 0, 0, 0, 0, 0, 0, 0}, "")
	for _, f := range files {
		h := []byte{0x74, 0, 0x80}
		h = le.AppendUint16(h, uint16(32+len(f[0])))
		h = le.AppendUint32(h, uint32(len(f[1])))
		h = le.AppendUint32(h, uint32(len(f[1])))
		h = append(h, 2)
		h = le.AppendUint32(h, crc32.ChecksumIEEE([]byte(f[1])))
		h = le.AppendUint32(h, 0x5a210000)
		h = append(h, 20, 0x30)
		h = le.AppendUint16(h, uint16(len(f[0])))
		h = le.AppendUint32(h, 0x20)
		block(append(h, f[0]...), f[1])
	}
	block([]byte{0x7b, 0, 0x40, 7, 0}, "")
	return out.String()
}

// comicParts 拆开服务器发来的一串图片。
func comicParts(t *testing.T, b []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	for len(b) > 0 {
		n := int(binary.BigEndian.Uint32(b))
		name := string(b[4 : 4+n])
		size := int(binary.BigEndian.Uint64(b[4+n:]))
		b = b[12+n:]
		out[name] = string(b[:size])
		b = b[size:]
	}
	return out
}

func TestComicPages(t *testing.T) {
	g := newGW(t)
	g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	g.rule("/甲", "allow", access.List, access.Read)
	g.fs.Mkdir(g.ctx, "/甲", "禁")
	g.rule("/甲/禁", "deny", access.Read)
	files := [][2]string{{"第一话/2.jpg", "第二页"}, {"第一话/10.JPG", strings.Repeat("x", 70000)}, {"__MACOSX/第一话/2.jpg", "垃圾"}, {".x/3.png", "垃圾"}, {"说明.txt", "不要"}, {"ComicInfo.xml", "<ComicInfo/>"}}
	var tb, zb bytes.Buffer
	tw, zw := tar.NewWriter(&tb), zip.NewWriter(&zb)
	for _, f := range files {
		tw.WriteHeader(&tar.Header{Name: f[0], Size: int64(len(f[1])), Mode: 0o600, Typeflag: tar.TypeReg})
		tw.Write([]byte(f[1]))
		w, _ := zw.Create(f[0])
		w.Write([]byte(f[1]))
	}
	tw.Close()
	zw.Close()
	rar := rarOf(files)
	g.put("/甲", "a.cbr", rar)
	g.put("/甲", "b.cbt", tb.String())
	g.put("/甲", "其实是zip.cbr", zb.String())
	g.put("/甲", "a.rar", rar)
	g.put("/甲", "坏的.cbr", "Rar!\x1a\x07\x00乱七八糟的内容")
	g.put("/甲", "断了.cbr", rar[:len(rar)-60000])
	g.put("/甲/禁", "a.cbr", rar)

	bob := g.login("bob")
	get := func(c *client, p string) (int, []byte, error) {
		resp, err := c.c.Get(g.ts.URL + "/ad" + (&url.URL{Path: p}).EscapedPath() + "?pages=1")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, b, err
	}
	for _, p := range []string{"/甲/a.cbr", "/甲/b.cbt", "/甲/其实是zip.cbr"} {
		code, b, err := get(bob, p)
		if code != 200 || err != nil {
			t.Fatalf("%s：%d %v", p, code, err)
		}
		if m := comicParts(t, b); len(m) != 3 || m["第一话/2.jpg"] != "第二页" || len(m["第一话/10.JPG"]) != 70000 || m["ComicInfo.xml"] == "" {
			t.Fatalf("%s 的内容不对：%d 项", p, len(m))
		}
	}
	if code, _, _ := get(bob, "/甲/禁/a.cbr"); code != 403 {
		t.Fatalf("没有权限应该是 403：%d", code)
	}
	if code, _, _ := get(newClient(t, g.ts.URL), "/甲/a.cbr"); code != 401 {
		t.Fatalf("没登录应该是 401：%d", code)
	}
	for _, p := range []string{"/甲/a.rar", "/甲/坏的.cbr"} {
		if code, _, _ := get(bob, p); code == 200 {
			t.Fatalf("%s 不应该成功", p)
		}
	}
	// 发到一半读不下去：连接断开，不会当成完整的。
	if code, _, err := get(bob, "/甲/断了.cbr"); code == 200 && err == nil {
		t.Fatal("没有读全时不能正常结束")
	}
}
