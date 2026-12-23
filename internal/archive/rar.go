package archive

import (
	"bytes"
	"errors"
	"io"

	"github.com/nwaples/rardecode/v2"

	"github.com/tsienwan/lumibox/internal/driver"
)

// rarDict 是先按多大的字典占内存，WinRAR 默认就是这么大。
const rarDict = 32 << 20

// rarCost 返回读一个 RAR 要先占多少内存，head 是文件开头的 12 个字节。
//
// RAR 4 和更早的压文本时可能用 PPM 算法，它的模型有多大写在压缩过的数据里，最多 341 MB，打开之前看不出来，库也不能限制。
// 真用到它的包很少，都按最多的算，1 GB 内存的机器上同时就只能有一个人看漫画；
// 按 100 MB 算，同时最多两个，两个都用足也还放得下。
func rarCost(head []byte, content bool) int64 {
	switch {
	case bytes.HasPrefix(head, []byte("Rar!\x1a\x07\x01\x00")): // RAR 5 以后的没有 PPM
		return rarDict + 2<<20
	case !content && len(head) >= 12 && bytes.HasPrefix(head, []byte("Rar!\x1a\x07\x00")) && head[10]&0x08 == 0:
		return 5 << 20 // 不是固实的，列目录时不用解压，只有最大 4 MB 的字典
	}
	return 100 << 20
}

// walkRar 顺序访问 RAR 里的每一项。字典有多大写在每个文件前面，库读到那里就直接申请，来不及先占内存，
// 所以先只许它用到 rarDict；碰到更大的，多占一些，从头再来，已经交出去的跳过。
func walkRar(room *lease, rr driver.RangeReader, content bool, visit func(Entry, func() (io.ReadCloser, error)) error) error {
	limit, done, paid := int64(rarDict), 0, false
	for {
		rc, err := rr.ReadRange(room.ctx, 0, -1)
		if err != nil {
			return err
		}
		room.source(rc)
		start := &headReader{Reader: rc}
		ar, err := safely(func() (*rardecode.Reader, error) {
			return rardecode.NewReader(start.seekable(rc), rardecode.MaxDictionarySize(limit))
		})
		if err != nil {
			return unreadable(err)
		}
		if !paid { // 库这时只读了开头，还没有申请字典
			if err := room.more(rarCost(start.head, content)); err != nil {
				return err
			}
			paid = true
		}
		n := 0
		err = eachRar(ar, func(e Entry, open func() (io.ReadCloser, error)) error {
			if n++; n <= done {
				return nil
			}
			done = n
			return visit(e, open)
		})
		if err != rardecode.ErrDictionaryTooLarge {
			return err
		}
		if limit >= maxDict {
			return ErrMemory
		}
		next := min(2*limit, maxDict)
		if done > 0 {
			next = maxDict // 从头再来要重新读一遍前面的，只来一次
		}
		if err := room.more(next - limit); err != nil {
			return err
		}
		limit = next
	}
}

// eachRar 顺序访问每一项，碰到比许可的更大的字典时返回 rardecode.ErrDictionaryTooLarge。
func eachRar(ar *rardecode.Reader, visit func(Entry, func() (io.ReadCloser, error)) error) error {
	for {
		h, err := safely(ar.Next)
		switch {
		case err == io.EOF:
			return nil
		case errors.Is(err, rardecode.ErrDictionaryTooLarge):
			return rardecode.ErrDictionaryTooLarge
		case err != nil:
			return unreadable(err)
		}
		e := Entry{Path: clean(h.Name), Size: h.UnPackedSize, ModTime: h.ModificationTime, IsDir: h.IsDir}
		if e.Path == "" {
			continue
		}
		if err := visit(e, func() (io.ReadCloser, error) { return io.NopCloser(ar), nil }); err != nil {
			return err
		}
	}
}

// headReader 记下开头的几个字节，不用为了看一眼多向网盘请求一次。
type headReader struct {
	io.Reader
	head []byte
}

func (h *headReader) Read(p []byte) (int, error) {
	n, err := h.Reader.Read(p)
	if left := 12 - len(h.head); left > 0 {
		h.head = append(h.head, p[:min(n, left)]...)
	}
	return n, err
}

// seekable 返回交给库的读取器。本地文件能直接跳到下一项，不能因为包了一层就变成从头读到尾。
func (h *headReader) seekable(rc io.Reader) io.Reader {
	if s, ok := rc.(io.Seeker); ok {
		return struct {
			io.Reader
			io.Seeker
		}{h, s}
	}
	return h
}
