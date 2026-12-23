package archive

import (
	"bytes"
	"fmt"
	"testing"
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
