package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

// folders7 拼一个有很多组数据的 7z 目录。coder 返回第 i 组的算法（编号和参数），packs、sizes 是压缩后和解开后的大小，
// 每一组里的文件是 files[i]（大小）。文件名是 组-序号.txt。
func folders7(packs []int, files [][]int, coder func(i int) []byte) []byte {
	var pack, coders, unpack, counts, sizes, list bytes.Buffer
	var names []string
	for i, fs := range files {
		pack.Write(n7(uint64(packs[i])))
		coders.WriteByte(1)
		coders.Write(coder(i))
		counts.Write(n7(uint64(len(fs))))
		all := 0
		for k, n := range fs {
			if all += n; k < len(fs)-1 {
				sizes.Write(n7(uint64(n)))
			}
			names = append(names, fmt.Sprintf("%d-%d.txt", i, k))
		}
		unpack.Write(n7(uint64(all)))
	}
	n := n7(uint64(len(files)))
	list.Write(cat([]byte{1, 4, 6, 0}, n, []byte{9}, pack.Bytes(), []byte{0}))
	list.Write(cat([]byte{7, 11}, n, []byte{0}, coders.Bytes(), []byte{12}, unpack.Bytes(), []byte{0}))
	list.Write(cat([]byte{8, 13}, counts.Bytes(), []byte{9}, sizes.Bytes(), []byte{0, 0}))
	list.Write(cat(files7(uint64(len(names)), names7(names...)), []byte{0}))
	return list.Bytes()
}

// 非固实的 7z 每个文件是一组数据，几千个文件就是几千组。库读目录时一次没读满就报错，组数一多就总会碰上。
func TestSevenZipManyFolders(t *testing.T) {
	const n = 5000
	var body bytes.Buffer
	var packs []int
	var files [][]int
	for i := range n {
		s := fmt.Sprintf("content %d", i)
		body.WriteString(s)
		packs, files = append(packs, len(s)), append(files, []int{len(s)})
	}
	bcj := []byte("\x04\x03\x03\x01\x03") // 可执行文件的过滤器，没有跳转指令时原样不动
	lzma := []byte("\x23\x03\x01\x01\x05\x5D\x00\x00\x01\x00")
	for name, c := range map[string]struct {
		coder func(int) []byte
		read  bool
	}{
		"编号四个字节": {func(int) []byte { return bcj }, true},
		"带参数":    {func(int) []byte { return lzma }, false},
		"混着":     {func(i int) []byte { return [][]byte{bcj, lzma, []byte("\x21\x21\x01\x00")}[i%3] }, false},
	} {
		head := folders7(packs, files, c.coder)
		for how, b := range map[string][]byte{"目录没压缩": sevenz(body.Bytes(), head), "目录压缩过": packed7(body.Bytes(), head)} {
			t.Run(name+"、"+how, func(t *testing.T) {
				es, err := list("a.7z", b)
				if err != nil || len(es) != n {
					t.Fatalf("应该有 %d 个文件：%d %v", n, len(es), err)
				}
				for _, i := range []int{0, 1, n / 2, n - 1} {
					if !c.read {
						break
					}
					want := fmt.Sprintf("content %d", i)
					if s, err := open("a.7z", fmt.Sprintf("%d-0.txt", i), b); err != nil || s != want {
						t.Fatalf("第 %d 个的内容不对：%q %v", i, s, err)
					}
				}
			})
		}
	}
}

// plain2 是没有压缩的 LZMA2 数据，解它照样要申请参数里写的字典。
func plain2(s string) []byte {
	return cat([]byte{1, byte((len(s) - 1) >> 8), byte(len(s) - 1)}, []byte(s), []byte{0})
}

// lzma2 返回第 i 组的算法：LZMA2，字典 16 MB。
func lzma2(int) []byte { return []byte{0x21, 0x21, 1, 24} }

// 解压时跳过的文件（目标里已经有了）可能正好是每组的最后一个，前面用过的解码器不能一直留着。
func TestSevenZipLeftover(t *testing.T) {
	const n = 16
	var body bytes.Buffer
	var packs []int
	var files [][]int
	for range n {
		b := plain2("firstsecond")
		body.Write(b)
		packs, files = append(packs, len(b)), append(files, []int{5, 6})
	}
	b := sevenz(body.Bytes(), folders7(packs, files, lzma2))
	live := func() int64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before, most := live(), int64(0)
	err := Walk(context.Background(), ranged(b), int64(len(b)), "a.7z", func(e Entry, open func() (io.ReadCloser, error)) error {
		if !strings.HasSuffix(e.Path, "-0.txt") {
			return nil
		}
		rc, err := open()
		if err != nil {
			return err
		}
		defer rc.Close()
		if s, err := io.ReadAll(rc); err != nil || string(s) != "first" {
			return fmt.Errorf("内容不对：%q %v", s, err)
		}
		most = max(most, live()-before)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if most > 40<<20 {
		t.Fatalf("同时只该有一个 16 MB 的字典，留着 %d MB", most>>20)
	}
}

// 一组里有很多文件时，跳过几个、只读一半、回头重读，内容都要对；整组只解一遍。
func TestSevenZipSkip(t *testing.T) {
	var body, all bytes.Buffer
	var packs []int
	var files [][]int
	want := map[string]string{}
	for i := range 3 {
		all.Reset()
		var sizes []int
		for k := range 50 {
			s := strings.Repeat(fmt.Sprintf("%d/%d ", i, k), k)
			all.WriteString(s)
			sizes = append(sizes, len(s)) // 第一个是空的
			want[fmt.Sprintf("%d-%d.txt", i, k)] = s
		}
		b := plain2(all.String())
		body.Write(b)
		packs, files = append(packs, len(b)), append(files, sizes)
	}
	b := sevenz(body.Bytes(), folders7(packs, files, lzma2))
	for _, step := range []int{1, 2, 3, 7, 49} {
		i := 0
		err := Walk(context.Background(), ranged(b), int64(len(b)), "a.7z", func(e Entry, open func() (io.ReadCloser, error)) error {
			if i++; i%step != 0 {
				return nil
			}
			for _, part := range []int{len(want[e.Path]) / 2, -1} { // 先只读一半，再重新打开读完
				if i%5 != 0 && part >= 0 {
					continue
				}
				rc, err := open()
				if err != nil {
					return err
				}
				var s []byte
				if part >= 0 {
					s = make([]byte, part)
					_, err = io.ReadFull(rc, s)
				} else {
					part = len(want[e.Path])
					s, err = io.ReadAll(rc)
				}
				rc.Close()
				if err != nil || string(s) != want[e.Path][:part] {
					return fmt.Errorf("%s 不对：%q %v", e.Path, s, err)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("每 %d 个读一个：%v", step, err)
		}
	}
	for _, name := range []string{"0-0.txt", "0-1.txt", "1-30.txt", "2-49.txt"} {
		if s, err := open("a.7z", name, b); err != nil || s != want[name] {
			t.Fatalf("%s 不对：%q %v", name, s, err)
		}
	}
}

// 网络断一下只影响正在读的那个文件；包本身坏了，这一组后面的文件不能一个个从头解到坏的地方。
func TestSevenZipBroken(t *testing.T) {
	var body bytes.Buffer
	const chunk, n = 60000, 40
	for i := range n { // 每个文件正好是一段没压缩的数据
		s := strings.Repeat(string(rune('a'+i%26)), chunk)
		body.Write(plain2(s)[:chunk+3])
	}
	body.WriteByte(0)
	var sizes []int
	for range n {
		sizes = append(sizes, chunk)
	}
	head := folders7([]int{body.Len()}, [][]int{sizes}, lzma2)
	walk := func(b []byte, rr driver.RangeReader) (good int, errs []error) {
		err := Walk(context.Background(), rr, int64(len(b)), "a.7z", func(e Entry, open func() (io.ReadCloser, error)) error {
			rc, err := open()
			if err != nil {
				errs = append(errs, err)
				return nil
			}
			defer rc.Close()
			if s, err := io.ReadAll(rc); err != nil || len(s) != chunk {
				errs = append(errs, fmt.Errorf("读了 %d 字节：%w", len(s), err))
			} else {
				good++
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return good, errs
	}

	good := sevenz(body.Bytes(), head)
	calls := 0
	flaky := driver.RangeReaderFunc(func(ctx context.Context, off, n int64) (io.ReadCloser, error) {
		if calls++; calls == 5 {
			return nil, errors.New("网络断了")
		}
		return ranged(good).ReadRange(ctx, off, n)
	})
	if ok, errs := walk(good, flaky); ok < n-2 || len(errs) == 0 {
		t.Fatalf("断一下之后应该接着能读：%d 个读出来了，%v", ok, errs)
	}

	bad := bytes.Clone(body.Bytes())
	bad[(chunk+3)*30] = 0x77 // 第 31 个文件开头不是一段数据的开头
	b := sevenz(bad, head)
	read := int64(0)
	count := driver.RangeReaderFunc(func(ctx context.Context, off, n int64) (io.ReadCloser, error) {
		read += n
		return ranged(b).ReadRange(ctx, off, n)
	})
	if ok, errs := walk(b, count); ok != 30 || len(errs) != n-30 {
		t.Fatalf("坏的地方之前的应该都读得出来：%d 个，%v", ok, errs)
	}
	if read > 4*int64(len(b)) {
		t.Fatalf("包只有 %d KB，来回读了 %d KB", len(b)>>10, read>>10)
	}
}
