// Package archive 在服务器上浏览和解压压缩包：zip、7z 按需随机读取（只下载用到的部分），
// tar 系列和 rar 只能从头顺序读。非 UTF-8 的 zip 文件名（常见的是 GBK）会自动转码。
package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/tsienwan/lumibox/internal/driver"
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
	ctx   context.Context
	rr    driver.RangeReader
	size  int64
	cache map[int64][]byte
}

const blockSize = 256 << 10

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.size {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && off < r.size {
		b := off / blockSize
		buf, ok := r.cache[b]
		if !ok {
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
			if len(r.cache) > 64 {
				r.cache = map[int64][]byte{}
			}
			r.cache[b] = buf
		}
		i := off - b*blockSize
		if i >= int64(len(buf)) {
			return n, io.ErrUnexpectedEOF
		}
		c := copy(p[n:], buf[i:])
		n += c
		off += int64(c)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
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

// List 列出压缩包里的全部条目（补齐只隐含存在的目录）。
func List(ctx context.Context, rr driver.RangeReader, size int64, name string) ([]Entry, error) {
	var out []Entry
	err := walk(ctx, rr, size, name, func(e Entry, _ func() (io.ReadCloser, error)) error {
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, e := range out {
		seen[e.Path] = true
	}
	for _, e := range out {
		for d := path.Dir(e.Path); d != "." && d != "/" && !seen[d]; d = path.Dir(d) {
			seen[d] = true
			out = append(out, Entry{Path: d, IsDir: true})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Path < out[b].Path })
	return out, nil
}

// Open 读出压缩包里的一个文件。
func Open(ctx context.Context, rr driver.RangeReader, size int64, name, inner string) (io.ReadCloser, int64, error) {
	inner = clean(inner)
	var found io.ReadCloser
	var fsize int64
	errFound := errors.New("found")
	err := walk(ctx, rr, size, name, func(e Entry, open func() (io.ReadCloser, error)) error {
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
		return found, fsize, nil
	}
	if err != nil && err != errFound {
		return nil, 0, err
	}
	return nil, 0, driver.ErrNotFound
}

// Walk 顺序访问每一项（解压用）。open 只在回调里有效。
func Walk(ctx context.Context, rr driver.RangeReader, size int64, name string, fn func(e Entry, open func() (io.ReadCloser, error)) error) error {
	return walk(ctx, rr, size, name, fn)
}

func walk(ctx context.Context, rr driver.RangeReader, size int64, name string, fn func(Entry, func() (io.ReadCloser, error)) error) error {
	switch kindOf(name) {
	case kZip:
		zr, err := zip.NewReader(&readerAt{ctx: ctx, rr: rr, size: size, cache: map[int64][]byte{}}, size)
		if err != nil {
			return fmt.Errorf("读不了压缩包：%w", err)
		}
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
		zr, err := sevenzip.NewReader(&readerAt{ctx: ctx, rr: rr, size: size, cache: map[int64][]byte{}}, size)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "password") {
				return ErrEncrypted
			}
			return fmt.Errorf("读不了压缩包：%w", err)
		}
		for _, f := range zr.File {
			e := Entry{Path: clean(f.Name), Size: int64(f.UncompressedSize), ModTime: f.Modified, IsDir: f.FileInfo().IsDir()}
			if e.Path == "" {
				continue
			}
			if err := fn(e, f.Open); err != nil {
				return err
			}
		}
		return nil
	case kTar, kTarGz, kTarBz2:
		rc, err := rr.ReadRange(ctx, 0, -1)
		if err != nil {
			return err
		}
		defer rc.Close()
		var r io.Reader = rc
		switch kindOf(name) {
		case kTarGz:
			gz, err := gzip.NewReader(rc)
			if err != nil {
				return fmt.Errorf("读不了压缩包：%w", err)
			}
			r = gz
		case kTarBz2:
			r = bzip2.NewReader(rc)
		}
		tr := tar.NewReader(r)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("读不了压缩包：%w", err)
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
		rc, err := rr.ReadRange(ctx, 0, -1)
		if err != nil {
			return err
		}
		defer rc.Close()
		ar, err := rardecode.NewReader(rc)
		if err != nil {
			return fmt.Errorf("读不了压缩包：%w", err)
		}
		for {
			h, err := ar.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "password") {
					return ErrEncrypted
				}
				return fmt.Errorf("读不了压缩包：%w", err)
			}
			e := Entry{Path: clean(h.Name), Size: h.UnPackedSize, ModTime: h.ModificationTime, IsDir: h.IsDir}
			if e.Path == "" {
				continue
			}
			if err := fn(e, func() (io.ReadCloser, error) { return io.NopCloser(ar), nil }); err != nil {
				return err
			}
		}
	}
	return ErrUnsupported
}
