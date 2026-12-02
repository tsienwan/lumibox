package auth

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"testing"

	"github.com/tsienwan/lumibox/internal/store"
)

func TestAvatar(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(db)
	u, err := s.CreateUser("alice", "password1", RoleUser, "/")
	if err != nil {
		t.Fatal(err)
	}
	if s.AvatarVersion(u.ID) != 0 {
		t.Fatal("新用户不该有头像")
	}
	if _, err := s.SetAvatar(u.ID, []byte("<svg onload=alert(1)>")); err == nil {
		t.Fatal("不是图片的内容应该被拒绝")
	}
	// 600×400 的 JPEG：左半红、右半蓝，结尾夹带一段文字。
	src := image.NewRGBA(image.Rect(0, 0, 600, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 600; x++ {
			c := color.RGBA{R: 255, A: 255}
			if x >= 300 {
				c = color.RGBA{B: 255, A: 255}
			}
			src.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, src, &jpeg.Options{Quality: 90})
	buf.WriteString("TRAILING-PAYLOAD")
	at, err := s.SetAvatar(u.ID, buf.Bytes())
	if err != nil || at == 0 {
		t.Fatalf("保存头像失败：%v", err)
	}
	data, got, err := s.Avatar(u.ID)
	if err != nil || got != at {
		t.Fatalf("读取头像失败：%v", err)
	}
	if bytes.Contains(data, []byte("TRAILING-PAYLOAD")) {
		t.Fatal("头像应该重新编码，不能带出原文件里的内容")
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("保存的应该是 PNG：%v", err)
	}
	if b := img.Bounds(); b.Dx() != AvatarSize || b.Dy() != AvatarSize {
		t.Fatalf("头像应该是 %d×%d，实际 %v", AvatarSize, AvatarSize, b)
	}
	// 居中裁剪：左边是红、右边是蓝。
	if r, _, _, _ := img.At(10, 128).RGBA(); r>>8 < 200 {
		t.Fatal("左边应该是红色")
	}
	if _, _, b, _ := img.At(245, 128).RGBA(); b>>8 < 200 {
		t.Fatal("右边应该是蓝色")
	}
	if err := s.DeleteAvatar(u.ID); err != nil || s.AvatarVersion(u.ID) != 0 {
		t.Fatal("删除头像失败")
	}
	if _, _, err := s.Avatar(u.ID); err != ErrNoAvatar {
		t.Fatalf("删除后应该是没有头像：%v", err)
	}
}
