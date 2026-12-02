// Package imgthumb 把上传的图片解码、缩小并重新编码成 PNG，头像和站点标志共用。
// 重新编码是为了只留像素：原文件里的元数据、多余的块和夹带的内容都不会再发出去。
package imgthumb

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif" // 允许上传 GIF（只取第一帧）
	_ "image/jpeg"
	"image/png"
)

// MaxSide 是接受的图片最大边长（像素），防止解码超大图片耗尽内存。
const MaxSide = 8192

// Decode 检查尺寸后解码 PNG、JPEG、GIF。
func Decode(raw []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("只支持 PNG、JPEG、GIF 图片")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxSide || cfg.Height > MaxSide {
		return nil, errors.New("图片尺寸不对，边长不能超过 8192 像素")
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("图片读不出来")
	}
	return img, nil
}

// EncodePNG 编码成 PNG。
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Square 居中裁成正方形后缩到 size×size（小图不放大）；透明部分保留。
func Square(src image.Image, size int) *image.NRGBA {
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	full := image.NewNRGBA(image.Rect(0, 0, side, side))
	draw.Draw(full, full.Bounds(), src, image.Pt(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2), draw.Src)
	if side <= size {
		return full
	}
	return resize(full, size, size)
}

// Contain 等比缩到能放进 size×size（小图不放大），再居中放进透明的正方形画布，整张图都保留。
func Contain(src image.Image, size int) *image.NRGBA {
	b := src.Bounds()
	full := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(full, full.Bounds(), src, b.Min, draw.Src)
	w, h := b.Dx(), b.Dy()
	side := max(w, h)
	if side > size {
		w, h = max(1, w*size/side), max(1, h*size/side)
		full = resize(full, w, h)
		side = size
	}
	dst := image.NewNRGBA(image.Rect(0, 0, side, side))
	off := image.Pt((side-w)/2, (side-h)/2)
	draw.Draw(dst, image.Rectangle{Min: off, Max: off.Add(image.Pt(w, h))}, full, image.Point{}, draw.Src)
	return dst
}

// resize 按区域平均缩小到 w×h，按透明度加权，免得透明像素的颜色渗进边缘。
func resize(src *image.NRGBA, w, h int) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy0, sy1 := y*sh/h, (y+1)*sh/h
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for x := 0; x < w; x++ {
			sx0, sx1 := x*sw/w, (x+1)*sw/w
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			var r, g, bl, a, n uint64
			for yy := sy0; yy < sy1; yy++ {
				for xx := sx0; xx < sx1; xx++ {
					c := src.NRGBAAt(xx, yy)
					r += uint64(c.R) * uint64(c.A)
					g += uint64(c.G) * uint64(c.A)
					bl += uint64(c.B) * uint64(c.A)
					a += uint64(c.A)
					n++
				}
			}
			if a == 0 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{R: uint8(r / a), G: uint8(g / a), B: uint8(bl / a), A: uint8(a / n)})
		}
	}
	return dst
}
