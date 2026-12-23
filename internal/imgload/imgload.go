// Package imgload 解码来历不明的图片，并看住占用的内存。
//
// 几百 KB 的图片文件解开可能要占几百 MB（逐行扫描的 JPEG 每个像素约 15 字节），几张一起解，小内存的机器就会被系统杀掉。
// 缩略图、头像和站点标志都从这里解码，共用一份额度：先看尺寸估算要占多少，额度不够就排队。
package imgload

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	_ "image/gif" // 注册 GIF 解码（只取第一帧）
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/semaphore"

	"github.com/tsienwan/lumibox/internal/rescue"
	"github.com/tsienwan/lumibox/internal/sysmem"
)

var (
	ErrFormat   = errors.New("认不出图片的格式")
	ErrTooLarge = errors.New("图片的尺寸太大")
	ErrCorrupt  = errors.New("图片的内容坏了")
)

// maxSide 是最长的边：几千万像素排成一条线时，缩小它比解码它还要多占几十倍内存。
const maxSide = 100_000

// total 是同时解码的图片一共能占多少内存（估算值），room 是还剩多少。单张就超过的，等别的都做完再单独解。
var (
	total = func() int64 {
		n := int64(400 << 20)
		if m := sysmem.Limit(); m > 0 {
			n = min(n, m/2)
		}
		return n
	}()
	room = semaphore.NewWeighted(total)
)

// Decode 解码一张图片，像素数不超过 maxPixels。extra 是解码之后，调用方每个像素还要再占多少字节（比如再复制一份）。
// 成功时，图片用完要调用 done 让出额度。ctx 在排队时结束的，返回它的错误。
func Decode(ctx context.Context, raw []byte, maxPixels, extra int64) (img image.Image, done func(), err error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, nil, ErrFormat
	}
	px := int64(cfg.Width) * int64(cfg.Height)
	if cfg.Width > maxSide || cfg.Height > maxSide || px > maxPixels {
		return nil, nil, ErrTooLarge
	}
	cost := px*(perPixel(raw, format, cfg.ColorModel)+extra) + int64(len(raw))
	if m := sysmem.Limit(); m > 0 && cost > m/4*3 {
		return nil, nil, ErrTooLarge // 这台机器的内存连单独解它一张都不够
	}
	cost = min(cost, total)
	if err := room.Acquire(ctx, cost); err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			room.Release(cost)
		}
	}()
	defer rescue.Catch("解码图片", &err)
	if img, _, err = image.Decode(bytes.NewReader(raw)); err != nil {
		return nil, nil, ErrCorrupt
	}
	// 实际解出来的可能和文件开头写的不一样：GIF 的第一帧可以是 0×0。
	if b := img.Bounds(); b.Dx() <= 0 || b.Dy() <= 0 || int64(b.Dx())*int64(b.Dy()) > px {
		return nil, nil, ErrCorrupt
	}
	return img, func() { room.Release(cost) }, nil
}

// perPixel 估算解码时每个像素占多少字节，宁可多算。
func perPixel(raw []byte, format string, m color.Model) int64 {
	switch {
	case format == "jpeg":
		parts, n := int64(3), int64(4)
		switch m { // 不是 YCbCr 的，之后还要再转成 RGBA
		case color.GrayModel:
			parts, n = 1, 5
		case color.RGBAModel:
			n = 8
		case color.CMYKModel:
			parts, n = 4, 12
		}
		if !baseline(raw) {
			n += 4 * parts // 全部系数都要留到最后，每个 4 字节
		}
		return n
	case m == color.RGBA64Model, m == color.NRGBA64Model:
		return 12
	case format == "webp":
		return 8
	}
	return 6
}

// baseline 报告 JPEG 是不是从上到下一遍扫完的（相机和手机拍的基本都是）。认不准时当作不是，按更占内存的算。
func baseline(b []byte) bool {
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		switch m := b[i+1]; {
		case m == 0xC0, m == 0xC1:
			return true
		case m < 0xC0, m == 0xC2, m >= 0xD0 && m <= 0xDA, m == 0xFF:
			return false
		}
		i += 2 + int(binary.BigEndian.Uint16(b[i+2:]))
	}
	return false
}
