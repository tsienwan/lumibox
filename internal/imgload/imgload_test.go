package imgload

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/color/palette"
	"image/gif"
	"image/jpeg"
	"image/png"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"
)

// progressive 拼一张逐行扫描的 JPEG：全灰，每个 8×8 的块只占 1 比特，所以文件很小，解码时全部系数都要留在内存里。
func progressive(w, h int) []byte {
	b := []byte{0xFF, 0xD8, 0xFF, 0xDB, 0, 67, 0}
	b = append(b, bytes.Repeat([]byte{1}, 64)...)
	b = append(b, 0xFF, 0xC2, 0, 17, 8, byte(h>>8), byte(h), byte(w>>8), byte(w), 3, 1, 0x11, 0, 2, 0x11, 0, 3, 0x11, 0)
	b = append(b, 0xFF, 0xC4, 0, 20, 0, 1)
	b = append(b, make([]byte, 16)...)
	b = append(b, 0xFF, 0xDA, 0, 12, 3, 1, 0, 2, 0, 3, 0, 0, 0, 0)
	b = append(b, make([]byte, ((w+7)/8*((h+7)/8)*3+7)/8)...)
	return append(b, 0xFF, 0xD9)
}

func encoded(t *testing.T, enc func(*bytes.Buffer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := enc(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func baselineJPEG(t *testing.T, m image.Image) []byte {
	return encoded(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, m, nil) })
}

// 估算要够用：解码实际申请的内存不能比估算的多，不然额度就管不住。
func TestEstimate(t *testing.T) {
	const w, h = 1600, 1200
	r := image.Rect(0, 0, w, h)
	encodePNG := func(m image.Image) []byte {
		return encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, m) })
	}
	clear := image.NewNRGBA(r)
	clear.Set(3, 3, color.NRGBA{1, 2, 3, 4})
	for name, raw := range map[string][]byte{
		"逐行 JPEG":  progressive(w, h),
		"普通 JPEG":  baselineJPEG(t, image.NewRGBA(r)),
		"黑白 JPEG":  baselineJPEG(t, image.NewGray(r)),
		"PNG":      encodePNG(clear),
		"16 位 PNG": encodePNG(image.NewNRGBA64(r)),
		"GIF":      encoded(t, func(b *bytes.Buffer) error { return gif.Encode(b, image.NewPaletted(r, palette.Plan9), nil) }),
	} {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || cfg.Width != w || cfg.Height != h {
			t.Fatalf("%s：%v %v", name, cfg, err)
		}
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		_, done, err := Decode(context.Background(), raw, w*h, 0)
		runtime.ReadMemStats(&b)
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		done()
		if got, want := int64(b.TotalAlloc-a.TotalAlloc), w*h*perPixel(raw, format, cfg.ColorModel)+1<<20; got > want {
			t.Errorf("%s 实际申请了 %.1f MB，估算是 %.1f MB", name, float64(got)/(1<<20), float64(want)/(1<<20))
		}
	}
}

// budget 把额度换成 n，测完换回去。
func budget(t *testing.T, n int64) {
	oldTotal, oldRoom := total, room
	total, room = n, semaphore.NewWeighted(n)
	t.Cleanup(func() { total, room = oldTotal, oldRoom })
}

func TestBudget(t *testing.T) {
	budget(t, 10<<20)
	ctx := context.Background()
	big := progressive(512, 512) // 估算 4 MB 多一点，额度里放得下两张
	var now, most atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, done, err := Decode(ctx, big, 1<<20, 0)
			if err != nil {
				t.Error(err)
				return
			}
			n := now.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			for i := 0; i < 1000 && most.Load() < 2; i++ { // 等到有两张同时在解，机器慢的时候也等得到
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(5 * time.Millisecond)
			now.Add(-1)
			done()
		})
	}
	wg.Wait()
	if most.Load() != 2 {
		t.Fatalf("同时最多解 %d 张，应该是 2 张", most.Load())
	}

	// 平常的照片不用排队。
	normal := baselineJPEG(t, image.NewRGBA(image.Rect(0, 0, 512, 512)))
	var held []func()
	for range 8 {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, done, err := Decode(c, normal, 1<<20, 0)
		cancel()
		if err != nil {
			t.Fatalf("普通照片应该能同时解：%v", err)
		}
		held = append(held, done)
	}
	// 排队时等的人走了，返回的是 ctx 的错误，不是“图片坏了”；让出额度之后再来就行。
	c, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, _, err := Decode(c, big, 1<<20, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应该等到超时：%v", err)
	}
	for _, done := range held {
		done()
	}
	// 一张就超过全部额度的，等别的都做完单独解；坏的图片不能占着额度不放。
	for range 5 {
		if _, _, err := Decode(ctx, big[:200], 1<<20, 0); err == nil {
			t.Fatal("截断的图片应该报错")
		}
	}
	if _, done, err := Decode(ctx, progressive(1024, 1024), 1<<20, 0); err != nil {
		t.Fatal(err)
	} else {
		done()
	}
}

func TestLimits(t *testing.T) {
	ctx := context.Background()
	line := encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, image.NewGray(image.Rect(0, 0, maxSide+1, 1))) })
	for name, c := range map[string]struct {
		raw  []byte
		want error
	}{
		"像素太多":  {progressive(1025, 1024), ErrTooLarge},
		"边太长":   {line, ErrTooLarge},
		"不是图片":  {[]byte("hello"), ErrFormat},
		"帧是空的":  {[]byte("GIF89a\x0a\x00\x0a\x00\x00\x00\x00\x2c\x00\x00\x00\x00\x00\x00\x00\x00\x80\x00\x00\x00\x00\x00\x00\x02\x01\x2c\x00\x3b"), ErrCorrupt},
		"内容不完整": {progressive(512, 512)[:200], ErrCorrupt},
	} {
		if _, _, err := Decode(ctx, c.raw, 1<<20, 0); err != c.want {
			t.Errorf("%s：得到 %v，应该是 %v", name, err, c.want)
		}
	}
}

func TestBaseline(t *testing.T) {
	if !baseline(baselineJPEG(t, image.NewRGBA(image.Rect(0, 0, 16, 16)))) || baseline(progressive(16, 16)) {
		t.Fatal("分不清普通的和逐行扫描的")
	}
	for n := range 40 { // 截断的不能越界
		baseline(progressive(16, 16)[:n])
	}
}
