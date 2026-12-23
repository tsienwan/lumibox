package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

func ranged(b []byte) driver.RangeReader {
	return driver.RangeReaderFunc(func(_ context.Context, off, n int64) (io.ReadCloser, error) {
		if n < 0 {
			n = int64(len(b)) - off
		}
		return io.NopCloser(bytes.NewReader(b[off:min(off+n, int64(len(b)))])), nil
	})
}

func list(name string, b []byte) ([]Entry, error) {
	es, done, err := List(context.Background(), ranged(b), int64(len(b)), name)
	if err == nil {
		done()
	}
	return es, err
}

func open(name, inner string, b []byte) (string, error) {
	rc, _, err := Open(context.Background(), ranged(b), int64(len(b)), name, inner)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	out, err := io.ReadAll(rc)
	return string(out), err
}

// allocated 返回 fn 一共申请了多少内存。库按文件头里写的个数一次要几百 GB 时，有的系统当场让程序退出，
// 有的先答应下来，两种情况这里都要能发现。
func allocated(fn func()) uint64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	fn()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// n7 是 7z 里的变长整数。
func n7(v uint64) []byte {
	if v < 0x80 {
		return []byte{byte(v)}
	}
	return binary.LittleEndian.AppendUint64([]byte{0xFF}, v)
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// sevenz 拼一个 7z：body 是数据区，head 是结尾头。
func sevenz(body, head []byte) []byte {
	le := binary.LittleEndian
	start := le.AppendUint64(nil, uint64(len(body)))
	start = le.AppendUint64(start, uint64(len(head)))
	start = le.AppendUint32(start, crc32.ChecksumIEEE(head))
	return cat([]byte("7z\xbc\xaf\x27\x1c\x00\x04"), le.AppendUint32(nil, crc32.ChecksumIEEE(start)), start, body, head)
}

// stream7 是只有一个编码器的数据流说明：从数据区的 pos 开始、压缩后 pack 字节、解开 size 字节。
func stream7(pos, pack, size int, method string, props []byte) []byte {
	coder := byte(len(method))
	if props != nil {
		coder |= 0x20
	}
	out := cat([]byte{6}, n7(uint64(pos)), n7(1), []byte{9}, n7(uint64(pack)), []byte{0}, // 数据流的位置和大小
		[]byte{7, 11, 1, 0, 1, coder}, []byte(method))
	if props != nil {
		out = cat(out, n7(uint64(len(props))), props)
	}
	return cat(out, []byte{12}, n7(uint64(size)), []byte{0, 0})
}

func names7(names ...string) []byte {
	b := []byte{0}
	for _, n := range names {
		for _, r := range n {
			b = binary.LittleEndian.AppendUint16(b, uint16(r))
		}
		b = append(b, 0, 0)
	}
	return cat([]byte{17}, n7(uint64(len(b))), b)
}

// packed7 把结尾头照 7-Zip 的习惯再包一层（这里用“只存储”）。
func packed7(body, head []byte) []byte {
	return sevenz(cat(body, head), cat([]byte{0x17}, stream7(len(body), len(head), len(head), "\x00", nil)))
}

func files7(n uint64, props ...[]byte) []byte {
	return cat([]byte{5}, n7(n), cat(props...), []byte{0})
}

const hugeCount = 0xFFFFFFFF

// 41 字节的 7z 声明有四十多亿个文件：库会照着这个数一次申请几百 GB，程序当场退出，recover 拦不住。
func TestSevenZipHugeCounts(t *testing.T) {
	crc := []byte{10, 1}          // 校验值，“每一个都有”
	one := []byte{7, 11, 1, 0, 1} // 一组数据、一个编码器
	none := []byte{0, 0, 0, 0, 0} // 接着读的话全是结束标记
	stream := []byte{1, 4, 6, 0}  // 头、数据流、位置
	small := []byte{1, 9, 1, 0}   // 一段数据，一个字节
	unpack := []byte{1, 0, 12, 1} // 只存储，解开一个字节
	most := binary.LittleEndian.AppendUint32([]byte{0xF0}, hugeCount)
	heads := map[string][]byte{
		"文件数":     cat([]byte{1, 5}, most, []byte{0, 0}),
		"数据流的个数":  cat(stream, most, crc, none),
		"编码器的入口数": cat(stream, small, one, []byte{0x11, 0}, most, []byte{1}, none),
		"编码器的参数":  cat(stream, small, one, []byte{0x21, 0}, most, none),
		"一组里的文件数": cat(stream, small, one, unpack, []byte{0, 8, 13}, most, []byte{9}, none),
	}
	if b := sevenz(nil, heads["文件数"]); len(b) != 41 {
		t.Fatalf("应该是 41 字节，得到 %d", len(b))
	}
	for name, head := range heads {
		for how, b := range map[string][]byte{"": sevenz(nil, head), "（头压缩过）": packed7(nil, head)} {
			t.Run(name+how, func(t *testing.T) {
				var err error
				if got := allocated(func() { _, err = list("a.7z", b) }); err == nil || got > 32<<20 {
					t.Fatalf("应该报错，并且不照着文件里写的数字申请内存：%v，申请了 %d MB", err, got>>20)
				}
			})
		}
	}
}

// 声明有文件却没有数据流的 7z 会让库空指针崩溃，要变成读不了。
func TestSevenZipPanics(t *testing.T) {
	for _, b := range [][]byte{sevenz(nil, cat([]byte{1}, files7(1, names7("a")), []byte{0})), packed7(nil, cat([]byte{1}, files7(1, names7("a")), []byte{0}))} {
		if _, err := list("a.7z", b); err == nil {
			t.Fatal("没有内容的 7z 应该读不了")
		}
	}
}

func TestSevenZip(t *testing.T) {
	body := []byte("你好，世界")
	head := cat([]byte{1, 4}, stream7(0, len(body), len(body), "\x00", nil), files7(1, names7("目录/说明.txt")), []byte{0})
	for how, b := range map[string][]byte{"头没压缩": sevenz(body, head), "头压缩过": packed7(body, head), "前面有别的内容": cat(make([]byte, 5000), packed7(body, head))} {
		t.Run(how, func(t *testing.T) {
			es, err := list("a.7z", b)
			if err != nil || len(es) != 2 || es[1].Path != "目录/说明.txt" || es[1].Size != int64(len(body)) {
				t.Fatalf("目录不对：%v %v", es, err)
			}
			if s, err := open("a.7z", "目录/说明.txt", b); err != nil || s != string(body) {
				t.Fatalf("内容不对：%q %v", s, err)
			}
		})
	}
}

// rar5 拼一个 RAR 5：每个文件都声明字典有 dict 字节。
func rar5(dict uint64, names ...string) []byte {
	var out bytes.Buffer
	out.WriteString("Rar!\x1a\x07\x01\x00")
	uv := func(vs ...uint64) (b []byte) {
		for _, v := range vs {
			b = binary.AppendUvarint(b, v)
		}
		return b
	}
	block := func(b, data []byte) {
		b = cat(uv(uint64(len(b))), b)
		out.Write(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)))
		out.Write(b)
		out.Write(data)
	}
	block(uv(1, 0, 0), nil)
	size := uint64(0)
	for d := uint64(128 << 10); d < dict; d <<= 1 {
		size++
	}
	for _, n := range names {
		data := make([]byte, 16)
		block(cat(uv(2, 2, uint64(len(data)), 0, 64<<30, 0, 3<<7|size<<10, 0, uint64(len(n))), []byte(n)), data)
	}
	block(uv(5, 0, 0), nil)
	return out.Bytes()
}

// 解压要用多大的内存（字典）也是文件里写的：几十个字节就能要走 4 GB。
func TestHugeDictionary(t *testing.T) {
	const want = 0x7FFF0000
	le := binary.LittleEndian
	lzma := le.AppendUint32([]byte{0x5D}, want)
	head := func(method string, props []byte) []byte {
		return cat([]byte{1, 4}, stream7(0, 64, 8<<30, method, props), files7(1, names7("a.txt")), []byte{0})
	}
	body := make([]byte, 64)
	zstd := cat(le.AppendUint32(nil, 0xFD2FB528), []byte{0x00, 19 << 3, 1, 0, 0}, make([]byte, 55)) // 窗口 512 MB
	for name, b := range map[string][]byte{
		"LZMA":  sevenz(body, head("\x03\x01\x01", lzma)),
		"LZMA2": sevenz(body, head("\x21", []byte{39})),
		"PPMd":  sevenz(body, head("\x03\x04\x01", le.AppendUint32([]byte{6}, 0xFFFFFFFF-64))),
		"Zstd":  sevenz(zstd, head("\x04\xf7\x11\x01", []byte{1})),
	} {
		t.Run(name, func(t *testing.T) {
			if es, err := list("a.7z", b); err != nil || len(es) != 1 {
				t.Fatalf("列目录用不到字典，应该照常：%v %v", es, err)
			}
			var err error
			if got := allocated(func() { _, err = open("a.7z", "a.txt", b) }); err == nil || got > 32<<20 {
				t.Fatalf("应该报错，并且不照着文件里写的数字申请内存：%v，申请了 %d MB", err, got>>20)
			}
		})
	}
	t.Run("RAR", func(t *testing.T) {
		b := rar5(4<<30, "a.txt", "b.txt")
		var err error
		if got := allocated(func() { _, err = list("a.rar", b) }); err == nil || got > 32<<20 {
			t.Fatalf("应该报错，并且不照着文件里写的数字申请内存：%v，申请了 %d MB", err, got>>20)
		}
	})
	if es, err := list("a.rar", rar5(32<<20, "a.txt", "b.txt")); err != nil || len(es) != 2 {
		t.Fatalf("平常大小的字典应该照常：%v %v", es, err)
	}
}

// 打开 tar、RAR 里的一个文件之后，读完之前压缩包本身不能先关掉；关掉这个文件时要一起关。
func TestOpenKeepsSource(t *testing.T) {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	w.WriteHeader(&tar.Header{Name: "a.txt", Mode: 0o600, Size: 5})
	w.Write([]byte("hello"))
	w.Close()
	src := &closer{Reader: bytes.NewReader(b.Bytes())}
	rr := driver.RangeReaderFunc(func(context.Context, int64, int64) (io.ReadCloser, error) { return src, nil })
	rc, _, err := Open(context.Background(), rr, int64(b.Len()), "a.tar", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := io.ReadAll(rc); err != nil || string(s) != "hello" {
		t.Fatalf("内容不对：%q %v", s, err)
	}
	if rc.Close(); !src.closed {
		t.Fatal("压缩包没有关掉")
	}
}

// closer 像文件一样，关掉以后就不能再读。
type closer struct {
	io.Reader
	closed bool
}

func (c *closer) Read(p []byte) (int, error) {
	if c.closed {
		return 0, errors.New("已经关掉了")
	}
	return c.Reader.Read(p)
}

func (c *closer) Close() error { c.closed = true; return nil }

func zipOf(names ...string) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, n := range names {
		w.Create(n)
	}
	w.Close()
	return b.Bytes()
}

// 只有一个条目、路径有几千层的 zip：每一层都补成一条的话，名字总长随层数平方增长，32 KB 的包就能列出 64 MB。
func TestListLimits(t *testing.T) {
	deep := zipOf(strings.Repeat("a/", 8000) + "x")
	start := time.Now()
	var err error
	if got := allocated(func() { _, err = list("a.zip", deep) }); err == nil || got > 16<<20 {
		t.Fatalf("8000 层应该报错并很快返回：%v，申请了 %d MB", err, got>>20)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("用了 %v", d)
	}

	var many []string
	for i := range 5000 {
		many = append(many, fmt.Sprintf("甲/%d/乙/%d.txt", i%100, i))
	}
	es, err := list("a.zip", zipOf(many...))
	if err != nil || len(es) != 5000+1+100+100 {
		t.Fatalf("几千个文件的包应该照常，补齐的目录也在：%d %v", len(es), err)
	}
	if es, err := list("a.zip", zipOf(strings.Repeat("a/", 100)+"x")); err != nil || len(es) != 101 {
		t.Fatalf("一百层应该照常：%d %v", len(es), err)
	}

	// 条目太多时列不出来，但仍然能逐个读（解压、打开其中一个文件）。
	many = many[:0]
	for i := range 100_001 {
		many = append(many, fmt.Sprint(i))
	}
	big := zipOf(many...)
	if _, err := list("a.zip", big); err == nil || errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("十万零一个应该报错：%v", err)
	}
	n := 0
	err = Walk(context.Background(), ranged(big), int64(len(big)), "a.zip", func(Entry, func() (io.ReadCloser, error)) error { n++; return nil })
	if err != nil || n != len(many) {
		t.Fatalf("解压不该受这个限制：%d %v", n, err)
	}
	if _, err := open("a.zip", "100000", big); err != nil {
		t.Fatalf("打开其中一个文件不该受这个限制：%v", err)
	}
}

// 目录被改坏时，核对过才交给库的那些，都不能让它申请太多内存或者数个没完。
func TestSevenZipMutated(t *testing.T) {
	body := make([]byte, 40)
	stream := cat([]byte{6, 0, 2, 9, 30, 10, 0}, // 两段数据
		[]byte{7, 11, 2, 0, 1, 0x23, 3, 1, 1, 5, 0x5D, 0, 0, 1, 0, 1, 1, 0, 12, 60, 10, 0}, // 一组 LZMA、一组只存储
		[]byte{8, 13, 3, 1, 9, 20, 20, 0, 0})
	attr := cat([]byte{21, 22, 1, 0}, make([]byte, 20))
	good := cat([]byte{1, 4}, stream, files7(5, []byte{14, 1, 0x10}, []byte{15, 1, 0x80}, names7("a", "b/c", "b/d", "空", "e"), []byte{25, 2, 0, 0}, attr), []byte{0})
	if es, err := list("a.7z", sevenz(body, good)); err != nil || len(es) != 6 {
		t.Fatalf("改之前应该读得出来：%v %v", es, err)
	}
	r := rand.New(rand.NewSource(1))
	read := 0
	for range 30000 {
		m := bytes.Clone(good)
		for k := r.Intn(3); k >= 0; k-- {
			i := r.Intn(len(m))
			switch r.Intn(4) {
			case 0:
				m[i] = byte(r.Intn(256))
			case 1:
				m[i] ^= 1 << r.Intn(8)
			case 2:
				m[i] = 0xFF
			case 3:
				m = slices.Insert(m, i, 0xF0, 0xFF, 0xFF, 0xFF, 0x7F)
			}
		}
		h := head7{b: m, most: maxFiles7}
		if h.header() != nil {
			continue
		}
		if got := allocated(func() { list("a.7z", sevenz(body, m)) }); got > 4<<20 {
			t.Fatalf("申请了 %d KB：%x", got>>10, m)
		}
		read++
	}
	if read < 1000 {
		t.Fatalf("只有 %d 份通过核对，没测到东西", read)
	}
}
