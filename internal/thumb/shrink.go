package thumb

import (
	"image"
	"image/color"

	"golang.org/x/image/draw"
)

// shrink 把图按整数倍 f 缩小：每 f×f 个像素取平均，同时把透明的地方合成到白底上。
// 直接用高质量算法从几千万像素缩到几百像素很慢（核函数要覆盖整片源像素）；
// 先用块平均缩到目标的两倍左右，再精细缩放，速度快好几倍，画质看不出差别。
func shrink(img image.Image, f int) *image.RGBA {
	switch m := img.(type) {
	case *image.YCbCr:
		return shrinkYCbCr(m, f)
	case *image.RGBA:
		return shrinkPix(m.Pix, m.Stride, m.Bounds(), f, true)
	case *image.NRGBA:
		return shrinkPix(m.Pix, m.Stride, m.Bounds(), f, false)
	}
	// 少见的类型（调色板、灰度、CMYK……）先画到白底的 RGBA 上。
	b := img.Bounds()
	c := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(c, c.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(c, c.Bounds(), img, b.Min, draw.Over)
	return shrinkPix(c.Pix, c.Stride, c.Bounds(), f, true)
}

func shrinkYCbCr(src *image.YCbCr, f int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx()/f, b.Dy()/f
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	n := f * f
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var sy, scb, scr int
			for dy := 0; dy < f; dy++ {
				py := b.Min.Y + y*f + dy
				yo := src.YOffset(b.Min.X+x*f, py)
				for dx := 0; dx < f; dx++ {
					sy += int(src.Y[yo+dx])
					ci := src.COffset(b.Min.X+x*f+dx, py)
					scb += int(src.Cb[ci])
					scr += int(src.Cr[ci])
				}
			}
			r, g, bl := color.YCbCrToRGB(uint8(sy/n), uint8(scb/n), uint8(scr/n))
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = r, g, bl, 255
		}
	}
	return dst
}

// shrinkPix 处理每像素 4 字节的 RGBA 数据；premul 表示颜色已经乘过透明度。
func shrinkPix(pix []byte, stride int, b image.Rectangle, f int, premul bool) *image.RGBA {
	w, h := b.Dx()/f, b.Dy()/f
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	n := f * f
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var sr, sg, sb int
			for dy := 0; dy < f; dy++ {
				row := (y*f+dy)*stride + x*f*4
				for dx := 0; dx < f; dx++ {
					p := pix[row+dx*4 : row+dx*4+4]
					a := int(p[3])
					r, g, bl := int(p[0]), int(p[1]), int(p[2])
					if !premul {
						r, g, bl = r*a/255, g*a/255, bl*a/255
					}
					// 合成到白底：结果 = 颜色（已乘透明度）+ 白色 ×（1 − 透明度）
					sr += r + 255 - a
					sg += g + 255 - a
					sb += bl + 255 - a
				}
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = clamp(sr/n), clamp(sg/n), clamp(sb/n), 255
		}
	}
	return dst
}

func clamp(v int) uint8 {
	if v > 255 {
		return 255
	}
	if v < 0 {
		return 0
	}
	return uint8(v)
}
