// Package archive 在服务器上浏览和解压压缩包：zip、7z 按需随机读取（只下载用到的部分），
// tar 系列和 rar 只能从头顺序读。非 UTF-8 的 zip 文件名（常见的是 GBK）会自动转码。
package archive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/rescue"
)

// Entry 是压缩包里的一项。
type Entry struct {
	Path    string    `json:"path"` // 不以 / 开头，目录不带结尾的 /
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
	IsDir   bool      `json:"is_dir"`
}

// ErrUnsupported 表示不支持的格式。
var ErrUnsupported = errors.New("不支持这种压缩包格式")

// ErrEncrypted 表示压缩包有密码（暂不支持）。
var ErrEncrypted = errors.New("这个压缩包有密码，暂不支持在线浏览")

// ErrTooMany 表示压缩包里的文件太多或者目录太深，列不出来。
var ErrTooMany = errors.New("压缩包里的文件太多，没法列出来")

// ErrMemory 表示解开它要用的内存太多。
var ErrMemory = errors.New("解开这个压缩包要用太多内存")

// 列目录的上限，补齐的目录也算在内。每一层目录都补成一条，名字的总长会随层数平方增长，所以总长和层数也要限。
const (
	listEntries = 100_000
	listNames   = 32 << 20
	MaxDepth    = 256 // 最多多少层，解压时也按它

	entryCost = 210 // 列出来的每一项占多少内存，名字另算
	zipCost   = 110 // zip 目录里的每一项，另外还有它在文件里占的 2.2 倍
)

// Depth 返回路径有几层。
func Depth(p string) int { return strings.Count(p, "/") + 1 }

type kind int

const (
	kNone kind = iota
	kZip
	kTar
	kTarGz
	kTarBz2
	k7z
	kRar
)

func kindOf(name string) kind {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".zip"), strings.HasSuffix(n, ".cbz"), strings.HasSuffix(n, ".epub"):
		return kZip
	case strings.HasSuffix(n, ".tar.gz"), strings.HasSuffix(n, ".tgz"):
		return kTarGz
	case strings.HasSuffix(n, ".tar.bz2"), strings.HasSuffix(n, ".tbz2"):
		return kTarBz2
	case strings.HasSuffix(n, ".tar"):
		return kTar
	case strings.HasSuffix(n, ".7z"):
		return k7z
	case strings.HasSuffix(n, ".rar"), strings.HasSuffix(n, ".cbr"):
		return kRar
	}
	return kNone
}

// Supported 报告文件名是不是支持的压缩包。
func Supported(name string) bool { return kindOf(name) != kNone }

// readerAt 把 RangeReader 适配成 io.ReaderAt，带一个小的块缓存（zip、7z 会反复读目录区）。
type readerAt struct {
	ctx    context.Context
	rr     driver.RangeReader
	size   int64
	blocks []block // 最近用过的在前
}

type block struct {
	at   int64
	data []byte
}

const (
	blockSize  = 256 << 10
	keepBlocks = 8 // 7z 的一组数据最多要同时读四处（BCJ2）
)

// openAt 先占住块缓存的内存，再返回按位置读压缩包的 readerAt。
func openAt(rr driver.RangeReader, size int64, room *lease) (*readerAt, error) {
	if err := room.more(min(size, keepBlocks*blockSize)); err != nil {
		return nil, err
	}
	return &readerAt{ctx: room.ctx, rr: rr, size: size}, nil
}

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.size {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && off < r.size {
		b := off / blockSize
		var buf []byte
		i := slices.IndexFunc(r.blocks, func(k block) bool { return k.at == b })
		if i >= 0 {
			buf = r.blocks[i].data
			copy(r.blocks[1:i+1], r.blocks[:i])
			r.blocks[0] = block{b, buf}
		} else {
			start := b * blockSize
			l := min(int64(blockSize), r.size-start)
			rc, err := r.rr.ReadRange(r.ctx, start, l)
			if err != nil {
				return n, err
			}
			buf, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return n, err
			}
			r.blocks = slices.Insert(r.blocks[:min(len(r.blocks), keepBlocks-1)], 0, block{b, buf})
		}
		at := off - b*blockSize
		if at >= int64(len(buf)) {
			return n, io.ErrUnexpectedEOF
		}
		c := copy(p[n:], buf[at:])
		n += c
		off += int64(c)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// zipMeter 给读目录的库用：读到多少，就先占这些内容建成表要用的内存。room 是 nil 时不管。
type zipMeter struct {
	r    io.ReaderAt
	room *lease
}

func (z *zipMeter) ReadAt(p []byte, off int64) (int, error) {
	n, err := z.r.ReadAt(p, off)
	if z.room != nil {
		files := bytes.Count(p[:n], []byte("PK\x01\x02")) + 1 // 每一项都这样开头，可能有一个正好断在两次之间
		if err := z.room.more(int64(files)*zipCost + int64(n)*22/10); err != nil {
			return 0, err
		}
	}
	return n, err
}

// zipCount 返回 zip 结尾说自己有几个文件，照库的找法找。
func zipCount(r io.ReaderAt, size int64) (uint64, error) {
	le := binary.LittleEndian
	b := make([]byte, min(size, 65<<10))
	at := size - int64(len(b))
	if _, err := r.ReadAt(b, at); err != nil && err != io.EOF {
		return 0, err
	}
	i := len(b) - 22
	for i >= 0 && string(b[i:i+4]) != "PK\x05\x06" {
		i--
	}
	if i < 0 {
		return 0, nil // 库会说这不是 zip
	}
	n := uint64(le.Uint16(b[i+10:]))
	// 文件太多、太大时，数目另外写在一处，它的位置写在紧挨着的前面 20 个字节里。
	b = make([]byte, 40)
	if at += int64(i) - 20; at < 0 {
		return n, nil
	}
	if _, err := r.ReadAt(b[:20], at); err != nil {
		return 0, err
	}
	pos := le.Uint64(b[8:])
	if string(b[:4]) != "PK\x06\x07" || pos >= uint64(size) {
		return n, nil
	}
	if _, err := r.ReadAt(b, int64(pos)); err != nil && err != io.EOF {
		return 0, err
	}
	return max(n, le.Uint64(b[32:])), nil
}

func zipName(f *zip.File) string {
	if f.NonUTF8 || !utf8.ValidString(f.Name) {
		if s, err := simplifiedchinese.GB18030.NewDecoder().String(f.Name); err == nil {
			return s
		}
	}
	return f.Name
}

func clean(p string) string {
	return strings.Trim(path.Clean("/"+strings.ReplaceAll(p, `\`, "/")), "/")
}

// List 列出压缩包里的全部条目（补齐只隐含存在的目录）。成功时，条目用完要调用 done 让出占的内存额度。
func List(ctx context.Context, rr driver.RangeReader, size int64, name string) (_ []Entry, done func(), err error) {
	room := opening.open(ctx, busyAfter)
	ok := false
	defer func() {
		if !ok { // 出错和崩溃都要让出
			room.Close()
		}
	}()
	var out []Entry
	seen := map[string]bool{}
	names := 0
	add := func(e Entry) error {
		if err := room.more(entryCost + int64(len(e.Path))); err != nil {
			return err
		}
		out, seen[e.Path], names = append(out, e), true, names+len(e.Path)
		if len(out) > listEntries || names > listNames || Depth(e.Path) > MaxDepth {
			return ErrTooMany
		}
		return nil
	}
	err = walk(room, rr, size, kindOf(name), false, func(e Entry, _ func() (io.ReadCloser, error)) error { return add(e) })
	if err != nil {
		return nil, nil, err
	}
	for _, e := range out {
		for d := path.Dir(e.Path); d != "." && d != "/" && !seen[d]; d = path.Dir(d) {
			if err := add(Entry{Path: d, IsDir: true}); err != nil {
				return nil, nil, err
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Path < out[b].Path })
	ok = true
	return out, func() { room.Close() }, nil
}

// opened 是从压缩包里打开的一个文件，关掉它时才关掉压缩包本身、让出占的内存额度。
type opened struct {
	io.ReadCloser
	room *lease
}

func (o *opened) Close() error {
	err := o.ReadCloser.Close()
	o.ReadCloser = io.NopCloser(strings.NewReader("")) // 放开解码器，内存才回收得掉
	return errors.Join(err, o.room.Close())
}

// Open 读出压缩包里的一个文件。
func Open(ctx context.Context, rr driver.RangeReader, size int64, name, inner string) (io.ReadCloser, int64, error) {
	inner = clean(inner)
	var found io.ReadCloser
	var fsize int64
	room := opening.open(ctx, busyAfter)
	defer func() {
		if found == nil {
			room.Close()
		}
	}()
	errFound := errors.New("found")
	err := walk(room, rr, size, kindOf(name), true, func(e Entry, open func() (io.ReadCloser, error)) error {
		if e.IsDir || e.Path != inner {
			return nil
		}
		rc, err := open()
		if err != nil {
			return err
		}
		found, fsize = rc, e.Size
		return errFound
	})
	if found != nil {
		return &opened{found, room}, fsize, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return nil, 0, driver.ErrNotFound
}

// Walk 顺序访问每一项（解压用）。open 只在回调里有效。内存额度不够时一直等到有为止。
func Walk(ctx context.Context, rr driver.RangeReader, size int64, name string, fn func(e Entry, open func() (io.ReadCloser, error)) error) error {
	room := opening.open(ctx, 0)
	defer room.Close()
	return walk(room, rr, size, kindOf(name), true, fn)
}

// safely 调用读压缩包的库，它碰到坏内容崩溃时当作读不了。
func safely[T any](fn func() (T, error)) (v T, err error) {
	defer rescue.Catch("读压缩包", &err)
	return fn()
}

// safeReader 读包里一个文件的内容。解压时上传的程序可能在它自己的协程里读，那里的崩溃没有人接。
type safeReader struct{ rc io.ReadCloser }

func (r safeReader) Read(p []byte) (n int, err error) {
	defer rescue.Catch("读压缩包里的文件", &err)
	return r.rc.Read(p)
}

func (r safeReader) Close() (err error) {
	defer rescue.Catch("读压缩包里的文件", &err)
	return r.rc.Close()
}

// unreadable 把库返回的错误换成能看懂的。
func unreadable(err error) error {
	var re *sevenzip.ReadError
	switch {
	case errors.Is(err, ErrTooMany), errors.Is(err, ErrMemory), errors.Is(err, ErrEncrypted), errors.Is(err, ErrBusy):
		return err
	case errors.Is(err, rardecode.ErrDictionaryTooLarge):
		return ErrMemory
	case errors.As(err, &re) && re.Encrypted, strings.Contains(strings.ToLower(err.Error()), "password"):
		return ErrEncrypted
	}
	return fmt.Errorf("读不了压缩包：%w", err)
}

// walk 顺序访问每一项。占的内存都记在 room 里；content 是会不会读里面的内容，不读的话不用给解压留内存。
func walk(room *lease, rr driver.RangeReader, size int64, k kind, content bool, visit func(Entry, func() (io.ReadCloser, error)) error) error {
	fn := func(e Entry, open func() (io.ReadCloser, error)) error {
		return visit(e, func() (io.ReadCloser, error) {
			rc, err := safely(open)
			if err != nil {
				return nil, err
			}
			return safeReader{rc}, nil
		})
	}
	switch k {
	case kZip:
		r, err := openAt(rr, size, room)
		if err != nil {
			return err
		}
		n, err := zipCount(r, size)
		if err != nil {
			return unreadable(err)
		}
		if err := room.more(int64(min(n, uint64(size)/30)) * 8); err != nil { // 库先按这个数申请一张表
			return err
		}
		m := &zipMeter{r, room}
		zr, err := safely(func() (*zip.Reader, error) { return zip.NewReader(m, size) })
		if err != nil {
			return unreadable(err)
		}
		m.room = nil
		for _, f := range zr.File {
			if f.Flags&0x1 != 0 {
				return ErrEncrypted
			}
			e := Entry{Path: clean(zipName(f)), Size: int64(f.UncompressedSize64), ModTime: f.Modified, IsDir: f.FileInfo().IsDir()}
			if e.Path == "" {
				continue
			}
			if err := fn(e, f.Open); err != nil {
				return err
			}
		}
		return nil
	case k7z:
		r, err := openAt(rr, size, room)
		if err != nil {
			return err
		}
		most := uint64(maxFiles7)
		if !content {
			most = listEntries // 再多也列不出来，不用读
		}
		var folders []folder7
		zr, err := safely(func() (zr *sevenzip.Reader, err error) {
			zr, folders, err = open7z(r, size, room, most)
			return zr, err
		})
		if err != nil {
			return unreadable(err)
		}
		if content { // 同时只有一个解码器，占得最多的那一组放得下就行
			cost := int64(0)
			for _, f := range folders {
				if f.check() == nil {
					cost = max(cost, f.cost)
				}
			}
			if err := room.more(cost); err != nil {
				return err
			}
		}
		var dec reader7
		var first *sevenzip.File // 这一组的第一个文件
		next := int64(0)         // 这一组的下一个文件从哪里开始
		for _, f := range zr.File {
			off := int64(0)
			if f.UncompressedSize > 0 {
				if first == nil || f.Stream != first.Stream {
					first, next = f, 0
				}
				off = next
				next += int64(f.UncompressedSize)
			}
			first := first
			e := Entry{Path: clean(f.Name), Size: int64(f.UncompressedSize), ModTime: f.Modified, IsDir: f.FileInfo().IsDir()}
			if e.Path == "" {
				continue
			}
			open := func() (io.ReadCloser, error) {
				if e.Size == 0 {
					return io.NopCloser(strings.NewReader("")), nil
				}
				if err := folders[f.Stream].check(); err != nil {
					return nil, err
				}
				return dec.open(first, f, off)
			}
			if err := fn(e, open); err != nil {
				return err
			}
		}
		return nil
	case kTar, kTarGz, kTarBz2:
		rc, err := rr.ReadRange(room.ctx, 0, -1)
		if err != nil {
			return err
		}
		room.source(rc)
		var r io.Reader = rc
		switch k {
		case kTarGz:
			gz, err := gzip.NewReader(rc)
			if err != nil {
				return unreadable(err)
			}
			r = gz
		case kTarBz2:
			if err := room.more(4 << 20); err != nil {
				return err
			}
			r = bzip2.NewReader(rc)
		}
		tr := tar.NewReader(r)
		for {
			h, err := safely(tr.Next)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return unreadable(err)
			}
			if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
				continue // 链接、设备文件之类跳过
			}
			e := Entry{Path: clean(h.Name), Size: h.Size, ModTime: h.ModTime, IsDir: h.Typeflag == tar.TypeDir}
			if e.Path == "" {
				continue
			}
			if err := fn(e, func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }); err != nil {
				return err
			}
		}
	case kRar:
		return walkRar(room, rr, content, fn)
	}
	return ErrUnsupported
}
