package gateway

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// gzipFiles 把内嵌前端里的文本文件（脚本、样式、图标）压缩一次后放在内存里，浏览器支持 gzip 时直接发压缩过的。
// 前端文件编进了程序、运行时不会变，所以按路径缓存就够了。不压缩的话，首次打开（以及每次升级后的第一次）
// 要下载上 MB 的脚本和样式，远程访问时很慢。只用标准库，保持 CGO_ENABLED=0 能构建。
type gzipFiles struct {
	fsys fs.FS
	m    sync.Map // 路径 → []byte（压缩后的内容）；压缩后不变小的存 nil
}

// 要压缩的类型和它们的 Content-Type。已经压缩过的格式（字体、图片）再压一遍没有用。
// 类型写死在这里，不查系统的 MIME 表：Windows 上注册表可能把 .js 登记成 text/plain。
var gzipTypes = map[string]string{
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8", // PDF 预览的工作线程
	".wasm": "application/wasm",               // HEIC 解码，压缩后能小一半左右
	".css":  "text/css; charset=utf-8",
	".html": "text/html; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json",
	".txt":  "text/plain; charset=utf-8",
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		// q=0（以及 q=0.0、q=0.000）表示明确拒绝。
		if k, v, ok := strings.Cut(strings.ReplaceAll(params, " ", ""), "="); ok && strings.EqualFold(k, "q") {
			if q, err := strconv.ParseFloat(v, 64); err == nil && q <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

func gzipBytes(data []byte, level int) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, level)
	zw.Write(data)
	zw.Close()
	return buf.Bytes()
}

// get 返回压缩后的内容；不该压缩或压缩后不更小时返回 nil。
func (g *gzipFiles) get(p string) []byte {
	if g.fsys == nil || gzipTypes[strings.ToLower(path.Ext(p))] == "" {
		return nil
	}
	if v, ok := g.m.Load(p); ok {
		return v.([]byte)
	}
	data, err := fs.ReadFile(g.fsys, p)
	if err != nil {
		return nil
	}
	var out []byte
	if z := gzipBytes(data, gzip.BestCompression); len(z) < len(data) {
		out = z
	}
	g.m.Store(p, out)
	return out
}

// serve 在浏览器支持时发压缩过的文件，返回是否已经处理。
func (g *gzipFiles) serve(w http.ResponseWriter, r *http.Request, p string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	// 不管这次发没发压缩版，缓存都要按 Accept-Encoding 区分。
	w.Header().Add("Vary", "Accept-Encoding")
	if !acceptsGzip(r) || r.Header.Get("Range") != "" {
		return false
	}
	z := g.get(p)
	if z == nil {
		return false
	}
	writeGzipped(w, r, gzipTypes[strings.ToLower(path.Ext(p))], z)
	return true
}

func writeGzipped(w http.ResponseWriter, r *http.Request, ctype string, z []byte) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Encoding", "gzip")
	h.Set("Content-Length", strconv.Itoa(len(z)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(z)
	}
}
