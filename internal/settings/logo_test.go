package settings

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"testing"

	"github.com/tsienwan/lumibox/internal/store"
)

// 站点标志：不是图片的拒绝；宽图等比缩进正方形、上下留透明，整张图都保留；删除后回到没有标志。
func TestLogo(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	if s.LogoVersion() != 0 {
		t.Fatal("一开始不该有标志")
	}
	if _, err := s.SetLogo([]byte("<svg onload=alert(1)>")); err == nil {
		t.Fatal("不是图片的内容应该被拒绝")
	}
	// 1024×256 的红色宽图，后面夹带一段文字。
	src := image.NewRGBA(image.Rect(0, 0, 1024, 256))
	for y := 0; y < 256; y++ {
		for x := 0; x < 1024; x++ {
			src.Set(x, y, color.RGBA{R: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, src)
	buf.WriteString("SECRET-PAYLOAD")
	v, err := s.SetLogo(buf.Bytes())
	if err != nil || v == 0 || s.LogoVersion() != v {
		t.Fatalf("保存标志：%v %d", err, v)
	}
	data, _, err := s.Logo()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("SECRET-PAYLOAD")) {
		t.Fatal("夹带的内容不该留下")
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != LogoSize || b.Dy() != LogoSize {
		t.Fatalf("尺寸 %v，应为 %d×%d", b, LogoSize, LogoSize)
	}
	// 宽图缩成 256×64 放在正中：最上面一行透明，正中是红色，两端没被裁掉。
	if _, _, _, a := img.At(128, 0).RGBA(); a != 0 {
		t.Fatal("上方应该留透明")
	}
	for _, x := range []int{1, 128, 254} {
		if r, _, _, a := img.At(x, 128).RGBA(); r>>8 < 250 || a>>8 < 250 {
			t.Fatalf("(%d,128) 应该是红色", x)
		}
	}
	if err := s.DeleteLogo(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Logo(); !errors.Is(err, ErrNoLogo) || s.LogoVersion() != 0 {
		t.Fatal("删除后应该没有标志")
	}
}
