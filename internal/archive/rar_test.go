package archive

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

// stored 是 RAR 里没有压缩的一个文件。
type stored struct{ name, data string }

func storedRar3(files ...stored) []byte {
	le := binary.LittleEndian
	block := func(typ byte, flags uint16, rest []byte, data string) []byte {
		b := le.AppendUint16([]byte{typ}, flags)
		b = append(le.AppendUint16(b, uint16(7+len(rest))), rest...)
		return cat(le.AppendUint16(nil, uint16(crc32.ChecksumIEEE(b))), b, []byte(data))
	}
	out := cat([]byte("Rar!\x1a\x07\x00"), block(0x73, 0, make([]byte, 6), ""))
	for _, f := range files {
		h := le.AppendUint32(nil, uint32(len(f.data)))
		h = append(le.AppendUint32(h, uint32(len(f.data))), 2)
		h = le.AppendUint32(h, crc32.ChecksumIEEE([]byte(f.data)))
		h = append(le.AppendUint32(h, 0), 29, 0x30)
		h = le.AppendUint16(h, uint16(len(f.name)))
		h = append(le.AppendUint32(h, 0x20), f.name...)
		out = append(out, block(0x74, 0x8000, h, f.data)...)
	}
	return append(out, block(0x7b, 0, nil, "")...)
}

func storedRar5(files ...stored) []byte {
	out := []byte("Rar!\x1a\x07\x01\x00")
	block := func(data string, name string, vs ...uint64) {
		var b []byte
		for _, v := range vs {
			b = binary.AppendUvarint(b, v)
		}
		b = append(b, name...)
		b = append(binary.AppendUvarint(nil, uint64(len(b))), b...)
		out = append(binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(b)), b...)
		out = append(out, data...)
	}
	block("", "", 1, 0, 0)
	for _, f := range files {
		n := uint64(len(f.data))
		block(f.data, f.name, 2, 2, n, 0, n, 0, 0, 0, uint64(len(f.name)))
	}
	block("", "", 5, 0, 0)
	return out
}

// 看开头几个字节、从头再来都不能影响内容；本地文件照样能直接跳到下一项，不用整个读一遍。
func TestRarStored(t *testing.T) {
	budgetFor(t, 1<<30)
	files := []stored{{"a.txt", strings.Repeat("第一个 ", 100_000)}, {"b/c.txt", strings.Repeat("第二个 ", 80_000)}, {"d.txt", "最后"}}
	for name, b := range map[string][]byte{"RAR 4": storedRar3(files...), "RAR 5": storedRar5(files...)} {
		t.Run(name, func(t *testing.T) {
			read := int64(0)
			seekable := driver.RangeReaderFunc(func(_ context.Context, off, _ int64) (io.ReadCloser, error) {
				r := bytes.NewReader(b)
				r.Seek(off, io.SeekStart)
				return seekCloser{r, &read}, nil
			})
			for how, rr := range map[string]driver.RangeReader{"网盘": ranged(b), "本地": seekable} {
				es, done, err := List(context.Background(), rr, int64(len(b)), "a.rar")
				if err != nil || len(es) != 4 {
					t.Fatalf("%s：目录不对：%v %v", how, es, err)
				}
				done()
				if how == "本地" && read > 100<<10 {
					t.Errorf("列目录读了 %d KB", read>>10)
				}
				i := 0
				err = Walk(context.Background(), rr, int64(len(b)), "a.rar", func(e Entry, open func() (io.ReadCloser, error)) error {
					rc, err := open()
					if err != nil {
						return err
					}
					defer rc.Close()
					if s, err := io.ReadAll(rc); err != nil || e.Path != files[i].name || string(s) != files[i].data {
						return fmt.Errorf("%s 不对：%d 字节 %v", e.Path, len(s), err)
					}
					i++
					return nil
				})
				if err != nil || i != len(files) {
					t.Fatalf("%s：读了 %d 个，%v", how, i, err)
				}
				for _, f := range files {
					rc, n, err := Open(context.Background(), rr, int64(len(b)), "a.rar", f.name)
					if err != nil {
						t.Fatal(how, f.name, err)
					}
					if s, err := io.ReadAll(rc); err != nil || string(s) != f.data || n != int64(len(f.data)) {
						t.Fatalf("%s：%s 不对：%d 字节 %v", how, f.name, len(s), err)
					}
					rc.Close()
				}
			}
		})
	}
}

// seekCloser 像本地文件一样能跳着读，并且数一共读了多少。
type seekCloser struct {
	r    *bytes.Reader
	read *int64
}

func (s seekCloser) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	*s.read += int64(n)
	return n, err
}
func (s seekCloser) Seek(off int64, whence int) (int64, error) { return s.r.Seek(off, whence) }
func (s seekCloser) Close() error                              { return nil }

// 先只许 RAR 用小一点的字典，碰到更大的才多占一些、从头再来。已经交出去的不能再交一遍。
func TestRarDictionary(t *testing.T) {
	budgetFor(t, 4<<30)
	small, big := rar5(1<<20, "a", "b"), rar5(64<<20, "c", "d")
	b := cat(small[:len(small)-8], big[8+8:]) // 去掉结尾的标记，接上后面那几个文件
	var got []string
	err := Walk(context.Background(), ranged(b), int64(len(b)), "a.rar", func(e Entry, _ func() (io.ReadCloser, error)) error {
		got = append(got, e.Path)
		return nil
	})
	if s := strings.Join(got, " "); err != nil || s != "a b c d" {
		t.Fatalf("应该每个文件一次：%q %v", s, err)
	}
}
