package archive

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"path"
	"strings"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 漫画压缩包里只能从头顺序读的那几种（CBR、CB7、CBT）：一遍读完，把里面的图片按顺序发出去。
// 要是一页一页地取，每取一页都得从头读到那一页，越往后越慢，在网盘上还白费流量。

const comicPageMax = 64 << 20 // 一页最大多少，更大的跳过

// IsComic 报告文件名是不是漫画压缩包。
func IsComic(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".cbz", ".cbr", ".cb7", ".cbt":
		return true
	}
	return false
}

// comicPart 报告包里的一项要不要：图片，和写着阅读方向的 ComicInfo.xml。
func comicPart(p string) bool {
	for _, d := range strings.Split(p, "/") {
		if strings.HasPrefix(d, ".") || d == "__MACOSX" {
			return false
		}
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".jpg", ".jpeg", ".jfif", ".png", ".gif", ".webp", ".avif", ".bmp":
		return true
	}
	return strings.EqualFold(path.Base(p), "ComicInfo.xml")
}

// sniff 按内容认格式：漫画压缩包的扩展名经常是错的（CBR 里其实是 zip）。认不出时是 tar。
func sniff(ctx context.Context, rr driver.RangeReader) (kind, error) {
	rc, err := rr.ReadRange(ctx, 0, 8)
	if err != nil {
		return kNone, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 8))
	if err != nil {
		return kNone, err
	}
	switch {
	case bytes.HasPrefix(b, []byte("PK")):
		return kZip, nil
	case bytes.HasPrefix(b, []byte("Rar!")):
		return kRar, nil
	case bytes.HasPrefix(b, []byte("7z\xbc\xaf")):
		return k7z, nil
	}
	return kTar, nil
}

// ComicPages 把漫画压缩包里的图片依次写到 w，每一项是：名字的字节数（4 字节，大端）、名字、内容的字节数（8 字节，大端）、内容。
// 写了一部分才出错时，w 上的内容是不完整的，由调用方断开连接。
func ComicPages(ctx context.Context, rr driver.RangeReader, size int64, w io.Writer) error {
	k, err := sniff(ctx, rr)
	if err != nil {
		return err
	}
	room := opening.open(ctx, busyAfter)
	defer room.Close()
	return walk(room, rr, size, k, true, func(e Entry, open func() (io.ReadCloser, error)) error {
		if e.IsDir || e.Size > comicPageMax || !comicPart(e.Path) {
			return nil
		}
		rc, err := open()
		if err != nil {
			return err
		}
		defer rc.Close()
		var r io.Reader = rc
		n := e.Size
		if n < 0 { // 有的 rar 不写大小
			b, err := io.ReadAll(io.LimitReader(rc, comicPageMax+1))
			if err != nil || len(b) > comicPageMax {
				return err
			}
			r, n = bytes.NewReader(b), int64(len(b))
		}
		head := binary.BigEndian.AppendUint32(nil, uint32(len(e.Path)))
		head = binary.BigEndian.AppendUint64(append(head, e.Path...), uint64(n))
		if _, err := w.Write(head); err != nil {
			return err
		}
		_, err = io.CopyN(w, r, n)
		return err
	})
}
