package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"regexp"
	"testing"
)

// 构建产物里要有压缩好的文件，而且和原文件对得上：发给浏览器的就是它们，对不上会让人看到旧版本的页面。
func TestPrecompressed(t *testing.T) {
	files := FS()
	if files == nil {
		t.Skip("前端还没有构建")
	}
	for _, page := range []string{"index.html"} {
		html, err := fs.ReadFile(files, page)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{page}
		for _, m := range regexp.MustCompile(`(?:src|href)="/(assets/[^"]+\.(?:js|css))"`).FindAllSubmatch(html, -1) {
			names = append(names, string(m[1]))
		}
		if len(names) < 3 {
			t.Fatalf("%s 里没找到脚本和样式：%v", page, names)
		}
		for _, name := range names {
			raw, err := fs.ReadFile(files, name)
			if err != nil {
				t.Fatal(err)
			}
			z, err := fs.ReadFile(files, name+".gz")
			if err != nil {
				if len(raw) < 1024 {
					continue // 太小的文件压完不变小，不留压缩版
				}
				t.Fatalf("%s 没有压缩版，在 web 目录里重新运行 npm run build：%v", name, err)
			}
			zr, err := gzip.NewReader(bytes.NewReader(z))
			if err != nil {
				t.Fatal(err)
			}
			if out, err := io.ReadAll(zr); err != nil || !bytes.Equal(out, raw) {
				t.Errorf("%s.gz 和原文件对不上，在 web 目录里重新运行 npm run build", name)
			}
			// 标准库解不开 Brotli，只看它在不在、是不是更小。
			if br, err := fs.Stat(files, name+".br"); err != nil || br.Size() >= int64(len(raw)) {
				t.Errorf("%s.br 不对：%v", name, err)
			}
		}
	}
}
