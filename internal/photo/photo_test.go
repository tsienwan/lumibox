package photo

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"math/rand"
	"testing"
)

type tag struct {
	id, typ uint16
	n       uint32
	data    []byte
}

func be16(vs ...uint16) (b []byte) {
	for _, v := range vs {
		b = binary.BigEndian.AppendUint16(b, v)
	}
	return b
}

func be32(vs ...uint32) (b []byte) {
	for _, v := range vs {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	return b
}

func ascii(id uint16, s string) tag   { return tag{id, 2, uint32(len(s) + 1), append([]byte(s), 0)} }
func short(id, v uint16) tag          { return tag{id, 3, 1, be16(v)} }
func long(id uint16, v uint32) tag    { return tag{id, 4, 1, be32(v)} }
func rat(id uint16, vs ...uint32) tag { return tag{id, 5, uint32(len(vs) / 2), be32(vs...)} }

func dir(at uint32, tags ...tag) []byte {
	head, tail := be16(uint16(len(tags))), []byte{}
	off := at + 2 + uint32(len(tags))*12 + 4
	for _, t := range tags {
		head = append(append(head, be16(t.id, t.typ)...), be32(t.n)...)
		if len(t.data) <= 4 {
			head = append(head, append(bytes.Clone(t.data), 0, 0, 0, 0)[:4]...)
		} else {
			head = append(head, be32(off+uint32(len(tail)))...)
			tail = append(tail, t.data...)
		}
	}
	return append(append(head, 0, 0, 0, 0), tail...)
}

// sample 是一段完整的 EXIF（大端）。
func sample(orient uint16) []byte {
	base := func(ex, gps uint32) []byte {
		return dir(8, ascii(0x010F, "Example"), ascii(0x0110, "X100"), short(0x0112, orient), ascii(0x0132, "2024:01:01 00:00:00"), long(0x8769, ex), long(0x8825, gps))
	}
	ex := uint32(8 + len(base(0, 0)))
	e := dir(ex, rat(0x829A, 1, 125), rat(0x829D, 18, 10), short(0x8827, 200), ascii(0x9003, "2024:06:01 10:20:30"), ascii(0x9011, "+08:00"),
		rat(0x920A, 26, 1), short(0xA405, 26), ascii(0xA434, "Example 26mm\x01 F1.8"))
	g := ex + uint32(len(e))
	gps := dir(g, ascii(1, "S"), rat(2, 33, 1, 30, 1, 36, 1), ascii(3, "E"), rat(4, 151, 1, 12, 1, 0, 1), tag{5, 1, 1, []byte{0}}, rat(6, 123, 10))
	return bytes.Join([][]byte{[]byte("MM\x00*"), be32(8), base(ex, g), e, gps}, nil)
}

func jpeg(exif []byte) []byte {
	app := append([]byte("Exif\x00\x00"), exif...)
	return bytes.Join([][]byte{{0xFF, 0xD8, 0xFF, 0xE0}, be16(4), {0, 0}, {0xFF, 0xE1}, be16(uint16(len(app) + 2)), app,
		{0xFF, 0xC0}, be16(17), {8}, be16(3000, 4000), {3, 1, 0x22, 0, 2, 0x11, 1, 3, 0x11, 1}, {0xFF, 0xDA}, make([]byte, 5000)}, nil)
}

func bx(typ string, parts ...[]byte) []byte {
	b := bytes.Join(parts, nil)
	return append(append(be32(uint32(len(b)+8)), typ...), b...)
}

// heic 造一个和手机拍的结构一样的文件：EXIF 放在文件靠后的 mdat 里。
func heic(exif []byte) []byte {
	item := append(append(be32(6), "Exif\x00\x00"...), exif...)
	build := func(off uint32) []byte {
		meta := bx("meta", be32(0), bx("hdlr", be32(0, 0), []byte("pict"), make([]byte, 13)),
			bx("iinf", be32(0), be16(2), bx("infe", be32(2<<24), be16(1, 0), []byte("hvc1\x00")), bx("infe", be32(2<<24), be16(2, 0), []byte("Exif\x00"))),
			bx("iprp", bx("ipco", bx("ispe", be32(0, 512, 512)), bx("ispe", be32(0, 4000, 3000)))),
			bx("iloc", be32(1<<24), []byte{0x44, 0}, be16(2), be16(1, 0, 0, 1), be32(5000, 10), be16(2, 0, 0, 1), be32(off, uint32(len(item)))))
		return append(bx("ftyp", []byte("heic\x00\x00\x00\x00mif1heic")), append(meta, bx("free", make([]byte, 300000))...)...)
	}
	n := uint32(len(build(0)))
	return append(build(n+8), bx("mdat", item, make([]byte, 100))...)
}

func mov() []byte {
	mvhd := bx("mvhd", be32(0, 3800000000, 3800000000, 600, 6000))
	matrix := be32(0, 0x10000, 0, 0xFFFF0000, 0, 0, 0, 0, 0x40000000)
	tkhd := bx("tkhd", make([]byte, 40), matrix, be32(1920<<16, 1080<<16))
	key := func(s string) []byte { return bx("mdta", []byte(s)) }
	val := func(i uint32, s string) []byte { return bx(string(be32(i)), bx("data", be32(1, 0), []byte(s))) }
	meta := bx("meta", bx("hdlr", make([]byte, 24)),
		bx("keys", be32(0, 3), key("com.apple.quicktime.model"), key("com.apple.quicktime.creationdate"), key("com.apple.quicktime.location.ISO6709")),
		bx("ilst", val(1, "Phone 12"), val(2, "2024-06-01T18:26:40+0800"), val(3, "+31.2000+121.5000+010.0/")))
	return bytes.Join([][]byte{bx("ftyp", []byte("qt  \x00\x00\x00\x00")), bx("wide"), bx("mdat", make([]byte, 400000)), bx("moov", mvhd, bx("trak", tkhd), meta)}, nil)
}

// clip 是一段短视频，坐标写在 udta 里；xyz 是坐标那个盒子里的内容。
func clip(xyz string) []byte {
	mvhd := bx("mvhd", be32(0, 3800000000, 3800000000, 600, 6000), make([]byte, 80))
	return append(bx("ftyp", []byte("isom\x00\x00\x00\x00")), bx("moov", mvhd, bx("udta", bx("\xa9xyz", []byte(xyz))))...)
}

func png(exif []byte) []byte {
	chunk := func(typ string, d []byte) []byte {
		b := append([]byte(typ), d...)
		return bytes.Join([][]byte{be32(uint32(len(d))), b, be32(crc32.ChecksumIEEE(b))}, nil)
	}
	return bytes.Join([][]byte{[]byte("\x89PNG\r\n\x1a\n"), chunk("IHDR", append(be32(800, 600), 8, 2, 0, 0, 0)), chunk("eXIf", exif), chunk("IDAT", make([]byte, 100))}, nil)
}

func webp(exif []byte) []byte {
	le := func(v int) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(v)) }
	body := bytes.Join([][]byte{[]byte("WEBPVP8X"), le(10), {8, 0, 0, 0, 0x1F, 3, 0, 0x57, 2, 0}, []byte("VP8 "), le(100001), make([]byte, 100002), []byte("EXIF"), le(len(exif)), exif}, nil)
	return append(append([]byte("RIFF"), le(len(body))...), body...)
}

// counter 记下一共读了多少。
type counter struct {
	b []byte
	n int
}

func (c *counter) ReadAt(p []byte, off int64) (int, error) {
	n, err := bytes.NewReader(c.b).ReadAt(p, off)
	c.n += n
	return n, err
}

func TestRead(t *testing.T) {
	check := func(name string, file []byte, w, h int) {
		t.Helper()
		src := &counter{b: file}
		in, err := Read(src, int64(len(file)))
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		if in.Taken != "2024-06-01T10:20:30" || in.Zone != "+08:00" || in.Make != "Example" || in.Model != "X100" || in.Lens != "Example 26mm F1.8" ||
			in.FNumber != 1.8 || in.Exposure != 1.0/125 || in.ISO != 200 || in.Focal != 26 || in.Focal35 != 26 || in.Width != w || in.Height != h {
			t.Fatalf("%s 读得不对：%+v", name, in)
		}
		if in.GPS == nil || in.GPS.Lat != -33.51 || in.GPS.Lon != 151.2 || in.GPS.Alt == nil || *in.GPS.Alt != 12.3 {
			t.Fatalf("%s 坐标不对：%+v", name, in.GPS)
		}
		if src.n > 8000 {
			t.Fatalf("%s 只该读一小段，读了 %d 字节", name, src.n)
		}
		if sec, wall := in.When(); sec != 1717237230 || !wall {
			t.Fatalf("%s 时间换算不对：%d %v", name, sec, wall)
		}
	}
	check("JPEG", jpeg(sample(1)), 4000, 3000)
	check("竖拍的 JPEG", jpeg(sample(6)), 3000, 4000)
	check("HEIC", heic(sample(1)), 4000, 3000)
	check("PNG", png(sample(1)), 800, 600)
	check("WebP", webp(sample(1)), 800, 600)

	b := mov()
	src := &counter{b: b}
	in, err := Read(src, int64(len(b)))
	if err != nil || in.Taken != "2024-06-01T18:26:40" || in.Zone != "+08:00" || in.Model != "Phone 12" || in.Width != 1080 || in.Height != 1920 || in.GPS == nil || in.GPS.Lat != 31.2 || src.n > 4000 {
		t.Fatalf("MOV 读得不对：%+v %v 读了 %d", in, err, src.n)
	}
}

func TestReadUserData(t *testing.T) {
	b := clip("\x00\x12\x15\xc7+31.2000+121.5000/")
	if in, err := Read(bytes.NewReader(b), int64(len(b))); err != nil || in.GPS == nil || in.GPS.Lat != 31.2 || in.GPS.Lon != 121.5 {
		t.Fatalf("安卓视频的坐标不对：%+v %v", in, err)
	}
	// 坐标盒子比它开头固定的 4 个字节还短，后面接着别的内容。
	for n := range 5 {
		b := append(clip("\x00\x00\x00\x00"[:n]), make([]byte, 20)...)
		if in, err := Read(bytes.NewReader(b), int64(len(b))); err != nil || in.GPS != nil || in.Taken == "" {
			t.Fatalf("坐标只有 %d 个字节时，别的信息应该照常：%+v %v", n, in, err)
		}
	}
}

func TestReadNothing(t *testing.T) {
	if _, err := Read(bytes.NewReader([]byte("hello world, not a photo")), 24); err != ErrFormat {
		t.Fatalf("不认识的文件：%v", err)
	}
	plain := jpeg(nil)
	if in, err := Read(bytes.NewReader(plain), int64(len(plain))); err != nil || in.Taken != "" || in.GPS != nil || in.Width != 4000 {
		t.Fatalf("没有 EXIF 的图片：%+v %v", in, err)
	}
	// 相机没设过时间、没定到位的，当作没有。
	x := dir(8, ascii(0x0132, "0000:00:00 00:00:00"), long(0x8825, 200))
	x = append(append([]byte("MM\x00*\x00\x00\x00\x08"), x...), make([]byte, 200)...)
	copy(x[200:], dir(200, ascii(1, "N"), rat(2, 0, 1, 0, 1, 0, 1), ascii(3, "E"), rat(4, 0, 1, 0, 1, 0, 1)))
	j := jpeg(x)
	if in, _ := Read(bytes.NewReader(j), int64(len(j))); in.Taken != "" || in.GPS != nil {
		t.Fatalf("没填的时间和坐标不能当真：%+v %+v", in, in.GPS)
	}
}

// 截断的、被改坏的文件不能让程序崩溃或读个没完。
func TestReadBroken(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, good := range [][]byte{jpeg(sample(1)), heic(sample(1)), mov(), append(mov()[:16:16], mov()[400032:]...), clip("\x00\x12\x15\xc7+31.2+121.5/"), png(sample(1)), webp(sample(1)), sample(1)} {
		for i := 0; i < 3000; i++ {
			b := bytes.Clone(good[:min(len(good), 6000)])
			if i%3 == 0 {
				b = b[:r.Intn(len(b))]
			}
			for k := r.Intn(12); k >= 0 && len(b) > 0; k-- {
				b[r.Intn(len(b))] = byte(r.Intn(256))
			}
			src := &counter{b: b}
			Read(src, int64(len(good)))
			if src.n > 4<<20 {
				t.Fatalf("读了 %d 字节", src.n)
			}
		}
	}
}
