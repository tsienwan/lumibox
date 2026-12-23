package thumb

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testJPEG(t testing.TB, w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// withOrientation 在 JPEG 开头插一段只有方向标记的 EXIF。
func withOrientation(b []byte, o uint16) []byte {
	var tiff bytes.Buffer
	tiff.WriteString("MM")
	binary.Write(&tiff, binary.BigEndian, uint16(42))
	binary.Write(&tiff, binary.BigEndian, uint32(8))
	binary.Write(&tiff, binary.BigEndian, uint16(1))      // 一个条目
	binary.Write(&tiff, binary.BigEndian, uint16(0x0112)) // Orientation
	binary.Write(&tiff, binary.BigEndian, uint16(3))      // SHORT
	binary.Write(&tiff, binary.BigEndian, uint32(1))      // 个数
	binary.Write(&tiff, binary.BigEndian, o)              // 值
	binary.Write(&tiff, binary.BigEndian, uint16(0))      // 补齐
	binary.Write(&tiff, binary.BigEndian, uint32(0))      // 没有下一个 IFD
	seg := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1}
	out = binary.BigEndian.AppendUint16(out, uint16(len(seg)+2))
	out = append(out, seg...)
	return append(out, b[2:]...)
}

func dims(t *testing.T, b []byte) (int, int) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width, cfg.Height
}

func TestMakeScalesAndOrients(t *testing.T) {
	raw := testJPEG(t, 1600, 1200)
	out, err := Make(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, out); w != Size || h != 240 {
		t.Fatalf("横图缩成 %dx%d，应该是 %dx240", w, h, Size)
	}
	// 方向 6：竖着拍的照片，缩略图要转成竖的。
	out, err = Make(context.Background(), withOrientation(raw, 6))
	if err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, out); w != 240 || h != Size {
		t.Fatalf("方向 6 缩成 %dx%d，应该是 240x%d", w, h, Size)
	}
	// 小图不放大。
	out, err = Make(context.Background(), testJPEG(t, 100, 50))
	if err != nil {
		t.Fatal(err)
	}
	if w, h := dims(t, out); w != 100 || h != 50 {
		t.Fatalf("小图变成了 %dx%d", w, h)
	}
}

func TestMakePNGTransparent(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 400, 400)) // 全透明
	var buf bytes.Buffer
	png.Encode(&buf, img)
	out, err := Make(context.Background(), buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	dec, err := jpeg.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := dec.At(10, 10).RGBA(); r>>8 < 240 || g>>8 < 240 || b>>8 < 240 {
		t.Fatalf("透明处应该是白底，得到 %d %d %d", r>>8, g>>8, b>>8)
	}
}

func TestMakeRejects(t *testing.T) {
	if _, err := Make(context.Background(), []byte("不是图片")); err != ErrUnsupported {
		t.Fatalf("坏数据应该返回 ErrUnsupported，得到 %v", err)
	}
	// 声称有很多像素的 PNG（只看头，不真的解码）。
	var buf bytes.Buffer
	png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1)))
	b := buf.Bytes()
	binary.BigEndian.PutUint32(b[16:], 100000)
	binary.BigEndian.PutUint32(b[20:], 100000)
	if _, err := Make(context.Background(), b); err != ErrUnsupported {
		t.Fatalf("像素太多应该拒绝，得到 %v", err)
	}
}

func TestSupported(t *testing.T) {
	cases := map[string]bool{"a.JPG": true, "a.webp": true, "a.png": true, "a.heic": false, "a.txt": false, "a": false}
	for n, want := range cases {
		if Supported(n, 1000) != want {
			t.Errorf("%s: 应该是 %v", n, want)
		}
	}
	if Supported("a.jpg", MaxSource+1) || Supported("a.jpg", 0) {
		t.Error("太大或空文件不应该生成缩略图")
	}
}

func TestStoreCachesAndDedupes(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, 1<<30)
	raw := testJPEG(t, 800, 600)
	var calls atomic.Int32
	src := func(ctx context.Context) (io.ReadCloser, error) {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
	key := Key("/a.jpg", int64(len(raw)), time.Unix(1, 0))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Get(context.Background(), key, src); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("同时要 8 次应该只读一次原图，读了 %d 次", n)
	}
	if _, err := s.Get(context.Background(), key, src); err != nil || calls.Load() != 1 {
		t.Fatalf("第二次应该读缓存：err=%v calls=%d", err, calls.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, key[:2], key+".jpg")); err != nil {
		t.Fatal("缓存文件不在", err)
	}
	// 文件改了（修改时间变了），键就变了。
	if Key("/a.jpg", int64(len(raw)), time.Unix(2, 0)) == key {
		t.Fatal("修改时间变了键却没变")
	}
}

func TestStoreRemembersFailures(t *testing.T) {
	s := New(t.TempDir(), 1<<30)
	var calls atomic.Int32
	src := func(ctx context.Context) (io.ReadCloser, error) {
		calls.Add(1)
		return io.NopCloser(bytes.NewReader([]byte("坏的"))), nil
	}
	for i := 0; i < 3; i++ {
		if _, err := s.Get(context.Background(), "ff00", src); err != ErrUnsupported {
			t.Fatalf("应该是 ErrUnsupported，得到 %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("失败过的文件不应该马上重试，读了 %d 次", calls.Load())
	}
}

func TestPrune(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, 2500)
	old := time.Now().Add(-48 * time.Hour)
	for i, k := range []string{"aa01", "aa02", "aa03", "aa04"} {
		s.write(k, make([]byte, 1000))
		ts := old.Add(time.Duration(i) * time.Hour)
		os.Chtimes(s.file(k), ts, ts)
	}
	s.Prune()
	for _, k := range []string{"aa01", "aa02"} {
		if _, err := os.Stat(s.file(k)); err == nil {
			t.Errorf("%s 最久没用，应该删掉", k)
		}
	}
	if _, err := os.Stat(s.file("aa04")); err != nil {
		t.Error("最近用过的不应该删")
	}
}

func BenchmarkMake12MP(b *testing.B) {
	raw := testJPEG(b, 4000, 3000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Make(context.Background(), raw); err != nil {
			b.Fatal(err)
		}
	}
}

// 等的人都走了（页面滚过去了），排队中的生成就放弃，不占名额。
func TestStoreDropsAbandoned(t *testing.T) {
	s := New(t.TempDir(), 1<<30)
	// 先把所有名额占满。
	for i := 0; i < cap(s.sem); i++ {
		s.sem <- struct{}{}
	}
	var calls atomic.Int32
	src := func(ctx context.Context) (io.ReadCloser, error) {
		calls.Add(1)
		return io.NopCloser(bytes.NewReader(testJPEG(t, 50, 50))), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := s.Get(ctx, "ab01", src); done <- err }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; err == nil {
		t.Fatal("取消后应该返回错误")
	}
	// 放出名额：被放弃的那张不应该再生成。
	for i := 0; i < cap(s.sem); i++ {
		<-s.sem
	}
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatalf("没人等的缩略图不应该生成，读了 %d 次原图", calls.Load())
	}
}

// brokenGIF 是开头写着 10×10、第一帧却写着 w×h 的 GIF。
func brokenGIF(w, h byte) []byte {
	return bytes.Join([][]byte{[]byte("GIF89a"), {10, 0, 10, 0, 0x80, 0, 0}, make([]byte, 6), {0x2C, 0, 0, 0, 0, w, 0, h, 0, 0}, {2, 1, 0x2C, 0, 0x3B}}, nil)
}

// 帧的宽或高是 0 时，缩小时除以零。生成是在另外的协程里做的，那里的崩溃没有人接，34 个字节就能让整个程序退出。
func TestStoreSurvivesEmptyFrames(t *testing.T) {
	s := New(t.TempDir(), 1<<30)
	for i, wh := range [][2]byte{{0, 0}, {10, 0}, {0, 10}} {
		raw := brokenGIF(wh[0], wh[1])
		if len(raw) != 34 {
			t.Fatalf("应该是 34 字节，得到 %d", len(raw))
		}
		src := func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil }
		if _, err := s.Get(context.Background(), "ee0"+string(rune('0'+i)), src); err != ErrUnsupported {
			t.Fatalf("%v 的帧应该返回 ErrUnsupported，得到 %v", wh, err)
		}
	}
}

// 排队等内存时等的人走了，不能记成“这个文件做不了缩略图”。
func TestMakeCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Make(ctx, testJPEG(t, 100, 50)); err != context.Canceled {
		t.Fatalf("应该返回 ctx 的错误，得到 %v", err)
	}
}
