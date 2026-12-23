package archive

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"math/bits"

	"github.com/bodgit/sevenzip"
	"github.com/klauspost/compress/zstd"

	"github.com/tsienwan/lumibox/internal/sysmem"
)

// 7z 的目录在文件结尾，里面写着有多少个文件、多少组数据。读 7z 的库照着写的数字先申请内存再往下读，
// 所以 41 个字节的文件写上四十多亿，就能让它一次要几百 GB：那是内存不够，recover 拦不住，整个程序退出。
// 目录本身通常也压缩过，光看外面看不出里面写了多少。
// 这里先把目录解开（大小有上限），照库的读法走一遍，数目都对得上，才把走过的这一份交给它。

const (
	maxHead7   = 64 << 20       // 目录解开后最多多大
	maxFiles7  = 1_000_000      // 最多多少个文件
	maxWork7   = 10_000_000_000 // 文件数乘以组数最多多少，数这么多大约要几秒
	maxCoders7 = 64             // 一组数据最多套几层算法，和 7-Zip 自己的上限一样

	zstdWindow = 128 << 20 // zstd 命令行默认也只接受到这么大

	// 照目录建出来的东西占多少内存（字节，实测的峰值再多算一点，见 TestSevenZipCost）。
	file7Cost   = 310 // 每个文件，名字另算
	folder7Cost = 500 // 每一组
	coder7Cost  = 130 // 每一层算法
)

var errHead7 = errors.New("文件头坏了")

// maxDict 是解开一个文件时，算法自己最多能要多少内存（字典）。它也是文件里写的，而且一打开就申请。
// 平常的压缩包用几 MB 到几十 MB；取内存的四分之一，是因为可能有几个人同时在打开。
var maxDict = func() int64 {
	if m := sysmem.Limit(); m > 0 {
		return min(1<<30, max(64<<20, m/4))
	}
	return 1 << 30
}()

func init() {
	// 库自带的 zstd 会先申请文件里写的窗口（可以到 512 MB），还在它自己的协程里解，那里的崩溃接不住。
	sevenzip.RegisterDecompressor([]byte{0x04, 0xF7, 0x11, 0x01}, func(_ []byte, _ uint64, in []io.ReadCloser) (io.ReadCloser, error) {
		if len(in) != 1 {
			return nil, errHead7
		}
		d, err := zstd.NewReader(in[0], zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(uint64(min(zstdWindow, maxDict))))
		if err != nil {
			return nil, err
		}
		return d.IOReadCloser(), nil
	})
	sevenzip.RegisterDecompressor([]byte(plain7), func(_ []byte, _ uint64, in []io.ReadCloser) (io.ReadCloser, error) {
		if len(in) != 1 {
			return nil, errHead7
		}
		return full7{in[0]}, nil
	})
}

// plain7 是自己定的一种算法编号：原样存着，每次都读满。
// 核对过的目录用它包一层再交给库，因为库读目录时有两处（算法的编号和参数）一次没读满就当作坏了，
// 而它给没包过的目录和“只存储”垫的缓冲，每 4096 字节都会断一次。几百组以上的包（非固实的一个文件就是一组）总会碰上。
const plain7 = "lumibox"

type full7 struct{ io.ReadCloser }

func (f full7) Read(p []byte) (int, error) {
	n, err := io.ReadFull(f.ReadCloser, p)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}

// folder7 是一组数据：解开它要多大的字典、一共占多少内存，解开后有多大，有没有加密。
type folder7 struct {
	dict, cost int64
	size       uint64
	aes        bool
}

func (f folder7) check() error {
	switch {
	case f.aes:
		return ErrEncrypted
	case f.dict > maxDict:
		return ErrMemory
	}
	return nil
}

// open7z 核对目录之后打开一个 7z，并返回每一组数据的情况。文件超过 most 个时不打开。
func open7z(r io.ReaderAt, size int64, room *lease, most uint64) (*sevenzip.Reader, []folder7, error) {
	base, start, err := find7z(r, size)
	if err != nil {
		return nil, nil, err
	}
	le := binary.LittleEndian
	off, n := le.Uint64(start[12:]), le.Uint64(start[20:])
	if n == 0 { // 空的压缩包没有目录
		return new(sevenzip.Reader), nil, nil
	}
	left := uint64(size - base - int64(len(start)))
	if off > left || n > left-off {
		return nil, nil, errHead7
	}
	if n > maxHead7 {
		return nil, nil, ErrTooMany
	}
	if err := room.more(int64(n)); err != nil {
		return nil, nil, err
	}
	head := make([]byte, n)
	if _, err := r.ReadAt(head, base+int64(len(start))+int64(off)); err != nil && err != io.EOF {
		return nil, nil, err
	}
	if crc32.ChecksumIEEE(head) != le.Uint32(start[28:]) {
		return nil, nil, errHead7
	}
	body := io.NewSectionReader(r, base+int64(len(start)), int64(off))
	if head[0] == 0x17 {
		if head, err = unpack7(body, head[1:], room); err != nil {
			return nil, nil, err
		}
	}
	h := head7{b: head, room: room, most: most}
	if err := h.header(); err != nil {
		return nil, nil, err
	}
	f, fsize := join7(body, head)
	zr, err := sevenzip.NewReader(f, fsize)
	f.parts = f.parts[:2] // 目录已经读完，不用再留着
	return zr, h.folders, err
}

// find7z 找到 7z 从哪里开始（自解压的前面还有一段程序），返回开头那 32 个字节。
func find7z(r io.ReaderAt, size int64) (int64, []byte, error) {
	sign := []byte("7z\xbc\xaf\x27\x1c")
	b := make([]byte, min(size, 32))
	if _, err := r.ReadAt(b, 0); err != nil && err != io.EOF {
		return 0, nil, err
	}
	if !bytes.HasPrefix(b, sign) {
		b = make([]byte, min(size, 1<<20))
		if _, err := r.ReadAt(b, 0); err != nil && err != io.EOF {
			return 0, nil, err
		}
	}
	for at := 0; ; at++ {
		i := bytes.Index(b[at:], sign)
		if i < 0 || at+i+32 > len(b) {
			return 0, nil, errHead7
		}
		at += i
		if s := b[at : at+32]; crc32.ChecksumIEEE(s[12:]) == binary.LittleEndian.Uint32(s[8:]) {
			return int64(at), s, nil
		}
	}
}

// join7 把目录接在原来的数据后面，拼成一个完整的 7z。目录当作压缩过的一段（算法是 plain7），最后面才是说明它在哪里的那几十个字节。
func join7(body *io.SectionReader, head []byte) (*joined, int64) {
	le := binary.LittleEndian
	num := func(b []byte, v int64) []byte { return le.AppendUint64(append(b, 0xFF), uint64(v)) }
	desc := num([]byte{0x17, 0x06}, body.Size())
	desc = num(append(desc, 1, 0x09), int64(len(head)))
	desc = append(append(desc, 0, 0x07, 0x0B, 1, 0, 1, byte(len(plain7))), plain7...)
	desc = append(num(append(desc, 0x0C), int64(len(head))), 0, 0)
	data := body.Size() + int64(len(head))
	s := le.AppendUint64(nil, uint64(data))
	s = le.AppendUint64(s, uint64(len(desc)))
	s = le.AppendUint32(s, crc32.ChecksumIEEE(desc))
	s = append(le.AppendUint32([]byte("7z\xbc\xaf\x27\x1c\x00\x04"), crc32.ChecksumIEEE(s)), s...)
	return &joined{[]sized{bytes.NewReader(s), body, bytes.NewReader(head), bytes.NewReader(desc)}}, int64(len(s)) + data + int64(len(desc))
}

type sized interface {
	io.ReaderAt
	Size() int64
}

// joined 把几段接起来读。
type joined struct{ parts []sized }

func (j *joined) ReadAt(p []byte, off int64) (n int, err error) {
	for _, s := range j.parts {
		if off >= s.Size() {
			off -= s.Size()
			continue
		}
		want := int(min(int64(len(p)-n), s.Size()-off))
		m, err := s.ReadAt(p[n:n+want], off)
		if n += m; m < want {
			return n, err
		}
		if off = 0; n == len(p) {
			return n, nil
		}
	}
	return n, io.EOF
}

// unpack7 解开压缩过的目录。desc 说明它压在哪里、怎么压的，这一段也要先核对，再当成只有一个文件的 7z 交给库去解。
func unpack7(body *io.SectionReader, desc []byte, room *lease) ([]byte, error) {
	h := head7{b: desc}
	if h.streams(); h.bad || len(h.b) != 0 || len(h.folders) != 1 {
		return nil, errHead7
	}
	d := h.folders[0]
	if err := d.check(); err != nil {
		return nil, err
	}
	if d.size > maxHead7 {
		return nil, ErrTooMany
	}
	if err := room.more(d.cost + int64(d.size)); err != nil {
		return nil, err
	}
	head := append([]byte{0x01, 0x04}, desc...)
	zr, err := sevenzip.NewReader(join7(body, append(head, 0x05, 1, 0, 0)))
	if err != nil {
		return nil, err
	}
	f := zr.File[0]
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var out bytes.Buffer
	out.Grow(int(d.size) + bytes.MinRead) // 一次要够，不然边读边换大的，占的比算的多
	if _, err := out.ReadFrom(rc); err != nil {
		return nil, err
	}
	if out.Len() == 0 || f.CRC32 != 0 && f.CRC32 != crc32.ChecksumIEEE(out.Bytes()) {
		return nil, errHead7
	}
	return out.Bytes(), nil
}

// reader7 一组一组顺着读 7z 里的文件，手上只留一个解码器。
// 库自己会给每一组各留着没读到底的解码器，好接着读下一个文件；跳过了每组里最后一个文件的话，有多少组就占多少份字典。
type reader7 struct {
	folder int
	at     int64 // 读到这一组的哪里了
	rc     io.Reader
	bad    [2]int64 // 上次在哪一组的哪里读坏了
	err    error    // 这一组后面的都读不了
}

// open 打开一个文件，off 是它在自己那一组里的位置，first 是那一组的第一个文件。上一个打开的不能再读。
func (r *reader7) open(first, f *sevenzip.File, off int64) (io.ReadCloser, error) {
	if r.err != nil && r.folder == f.Stream && r.at <= off {
		return nil, r.err
	}
	if r.rc == nil || r.folder != f.Stream || r.at > off {
		r.rc, r.err = nil, nil // 先放开旧的，再要新的内存
		g := *first
		g.UncompressedSize = math.MaxInt64 // 一直读到这一组结束，后面的文件接着用
		rc, err := g.Open()
		if err != nil {
			return nil, err
		}
		r.folder, r.at, r.rc = f.Stream, 0, rc // 不用关：底下没有要关的东西，关了反而会被库留下来
	}
	n, err := io.CopyN(io.Discard, r.rc, off-r.at)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	if r.at += n; err != nil {
		r.fail(err)
		return nil, err
	}
	return &file7{r: r, left: int64(f.UncompressedSize)}, nil
}

// fail 扔掉读坏了的解码器。也许只是网络断了一下，所以下一个文件从这一组的开头重新解；
// 又坏在同一个地方就是包坏了，这一组后面的不再一个个从头试。
func (r *reader7) fail(err error) {
	here := [2]int64{int64(r.folder) + 1, r.at}
	if r.bad == here {
		r.err = err
	}
	r.rc, r.bad = nil, here
}

type file7 struct {
	r    *reader7
	left int64
}

func (f *file7) Read(p []byte) (int, error) {
	if f.left <= 0 || f.r == nil {
		return 0, io.EOF
	}
	n, err := f.r.rc.Read(p[:min(int64(len(p)), f.left)])
	f.left -= int64(n)
	if f.r.at += int64(n); err != nil && err != io.EOF {
		f.r.fail(err)
		f.r = nil
	}
	return n, err
}

func (f *file7) Close() error {
	f.r = nil
	return nil
}

// head7 照库的读法走一遍目录，只数数目，不留内容。读到不对的地方就记下 bad，之后读到的都是 0。
type head7 struct {
	b       []byte
	bad     bool
	many    bool   // 数目超过了上限
	most    uint64 // 最多多少个文件
	room    *lease // 数出来有多少，就先占多少内存
	full    error  // 没占到
	folders []folder7
}

func (h *head7) next(n uint64) []byte {
	if h.bad || n > uint64(len(h.b)) {
		h.bad, h.b = true, nil
		return nil
	}
	p := h.b[:n]
	h.b = h.b[n:]
	return p
}

func (h *head7) byte() byte {
	if p := h.next(1); p != nil {
		return p[0]
	}
	return 0
}

func (h *head7) want(ok bool) {
	if !ok {
		h.bad, h.b = true, nil
	}
}

// num 读一个变长整数：第一个字节开头有几个 1，后面就还有几个字节。
func (h *head7) num() uint64 {
	first := h.byte()
	n := bits.LeadingZeros8(^first)
	var b [8]byte
	copy(b[:], h.next(uint64(n)))
	v := binary.LittleEndian.Uint64(b[:])
	if n < 7 {
		v |= uint64(first&(0x7F>>n)) << (8 * n)
	}
	return v
}

// count 读一个数目，不能超过 most。
func (h *head7) count(most uint64) uint64 {
	v := h.num()
	if v > most {
		h.many = true
		h.want(false)
		return 0
	}
	return v
}

// take 先占 n 字节内存。
func (h *head7) take(n int64) {
	if h.bad {
		return
	}
	if h.full = h.room.more(n); h.full != nil {
		h.want(false)
	}
}

// flags 跳过“哪几个有”，返回有几个。
func (h *head7) flags(n uint64) (has uint64) {
	if h.byte() != 0 {
		return n
	}
	return h.bits(n)
}

func (h *head7) bits(n uint64) (has uint64) {
	for i, b := range h.next((n + 7) / 8) {
		if left := n - uint64(i)*8; left < 8 {
			b &= 0xFF << (8 - left)
		}
		has += uint64(bits.OnesCount8(b))
	}
	return has
}

func (h *head7) crcs(n uint64) { h.next(4 * h.flags(n)) }

// header 走完整个目录。
func (h *head7) header() error {
	h.want(h.byte() == 0x01)
	id := h.byte()
	if id == 0x04 {
		h.streams()
		id = h.byte()
	}
	if id == 0x05 {
		files := h.count(h.most)
		h.take(int64(files) * file7Cost)
		h.files(files)
		id = h.byte()
		// 每个文件属于哪一组，库是从头一组一组数过去的。
		if files*uint64(len(h.folders)) > maxWork7 {
			return ErrTooMany
		}
	}
	h.want(id == 0 && len(h.b) == 0)
	if h.full != nil {
		return h.full
	}
	if h.many {
		return ErrTooMany
	}
	if h.bad {
		return errHead7
	}
	return nil
}

// streams 走一遍数据流的说明。
func (h *head7) streams() {
	id := h.byte()
	if id == 0x06 { // 数据流的位置和大小
		h.num()
		n := h.count(maxFiles7)
		if id = h.byte(); id == 0x09 {
			for i := uint64(0); i < n && !h.bad; i++ {
				h.num()
			}
			id = h.byte()
		}
		if id == 0x0A {
			h.crcs(n)
			id = h.byte()
		}
		h.want(id == 0)
		id = h.byte()
	}
	var last []uint64 // 每一组解开后的大小
	if id == 0x07 {   // 每一组用什么算法
		h.want(h.byte() == 0x0B)
		n := h.count(maxFiles7)
		h.want(h.byte() == 0)
		h.take(int64(n) * folder7Cost)
		var coders [][]coder7
		for i := uint64(0); i < n && !h.bad; i++ {
			coders = append(coders, h.folder())
		}
		h.want(h.byte() == 0x0C)
		for _, cs := range coders {
			var f folder7
			var size uint64
			for _, c := range cs {
				size = h.num()
				f.aes = f.aes || c.aes
				if c.clamp {
					c.dict = min(c.dict, size)
				}
				f.dict += int64(c.dict)
				f.cost += int64(c.dict) + c.rest
			}
			f.size = size
			h.folders = append(h.folders, f)
			last = append(last, size)
		}
		if id = h.byte(); id == 0x0A {
			h.crcs(n)
			id = h.byte()
		}
		h.want(id == 0)
		id = h.byte()
	}
	if id == 0x08 { // 每一组里有几个文件
		files, sizes := uint64(len(last)), uint64(0)
		if id = h.byte(); id == 0x0D {
			files = 0
			for range last {
				n := h.count(maxFiles7)
				files += n
				sizes += max(n, 1) - 1 // 最后一个的大小是算出来的，不写
			}
			if files > maxFiles7 {
				h.many = true
				h.want(false)
			}
			id = h.byte()
		}
		if id == 0x09 {
			for i := uint64(0); i < sizes && !h.bad; i++ {
				h.num()
			}
			id = h.byte()
		}
		if id == 0x0A {
			h.crcs(files)
			id = h.byte()
		}
		h.want(id == 0)
		id = h.byte()
	}
	h.want(id == 0)
}

// coder7 是一层算法。
type coder7 struct {
	dict  uint64
	rest  int64 // 除了字典还要占多少
	clamp bool  // 字典不会超过解开后的大小
	aes   bool
}

func (h *head7) folder() []coder7 {
	var out []coder7
	in := uint64(0)
	n := h.count(maxCoders7)
	h.take(int64(n) * coder7Cost)
	for i := uint64(0); i < n && !h.bad; i++ {
		v := h.byte()
		id := string(h.next(uint64(v & 0x0F)))
		if v&0x10 != 0 {
			in += h.count(maxCoders7)
			h.want(h.num() == 1) // 有几个出口的算法，库本来也不支持
		} else {
			in++
		}
		var p []byte
		if v&0x20 != 0 {
			p = h.next(h.num())
		}
		c := coder7{aes: id == "\x06\xf1\x07\x01", rest: 128 << 10}
		switch {
		case id == "\x03\x01\x01" && len(p) >= 5: // LZMA
			c.dict, c.clamp = uint64(binary.LittleEndian.Uint32(p[1:])), true
			c.rest += 0x600 << (min(p[0], 224)%9 + min(p[0], 224)/9%5) // 按前面几位分开记的概率表，最大 6 MB
		case id == "\x21" && len(p) >= 1 && p[0] <= 40: // LZMA2
			c.dict = uint64(2|p[0]&1) << (p[0]/2 + 11)
		case id == "\x03\x04\x01" && len(p) >= 5: // PPMd
			c.dict = uint64(binary.LittleEndian.Uint32(p[1:]))
		case id == "\x04\x02\x02": // BZip2
			c.rest = 4 << 20
		case id == "\x04\xf7\x11\x01": // Zstandard，窗口写在数据里，这里看不到
			c.rest = min(zstdWindow, maxDict) + 1<<20
		case id == "\x04\xf7\x11\x02": // Brotli
			c.rest = 32 << 20
		case id == "\x04\xf7\x11\x04": // LZ4
			c.rest = 17 << 20
		}
		out = append(out, c)
	}
	h.want(n > 0 && in >= n && in <= maxCoders7)
	if h.bad {
		return nil
	}
	for range n - 1 { // 哪个入口接哪个出口
		h.num()
		h.num()
	}
	if packed := in - (n - 1); packed != 1 {
		for range packed {
			h.num()
		}
	}
	return out
}

// files 走一遍文件的说明：名字、时间、属性……每一样都写着自己占多少字节，和内容要对得上。
func (h *head7) files(n uint64) {
	empty, seen := uint64(0), 0
	for !h.bad {
		id := h.byte()
		if id == 0 {
			return
		}
		size := h.num()
		if id == 0x19 { // 凑字节用的
			h.next(size)
			continue
		}
		h.want(id < 32 && seen&(1<<id) == 0)
		seen |= 1 << id
		rest := uint64(len(h.b)) - size
		h.want(size <= uint64(len(h.b)))
		switch id {
		case 0x0E: // 哪些没有内容（目录和空文件）
			empty = h.bits(n)
		case 0x0F: // 其中哪些是空文件
			h.bits(empty)
		case 0x11: // 名字
			h.want(size > 0)
			h.next(size)
			h.take(int64(size / 2 * 3)) // 从 UTF-16 转成 UTF-8，汉字两个字节变三个
		case 0x12, 0x13, 0x14, 0x15: // 三种时间和属性
			has := h.flags(n)
			h.want(h.byte() == 0)
			if id == 0x15 {
				h.next(4 * has)
			} else {
				h.next(8 * has)
			}
		default:
			h.want(false)
		}
		h.want(uint64(len(h.b)) == rest)
	}
}
