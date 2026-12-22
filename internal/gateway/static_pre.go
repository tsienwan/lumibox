package gateway

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// preFiles 发送前端构建时预先压缩好的文件：构建时（web/scripts/precompress.mjs）给每个文本文件都放了
// 一份 .br（Brotli）和一份 .gz，和原文件一起编进程序，这里按浏览器支持的方式直接发，运行时不用现压。
// Go 标准库不带 Brotli，预先压好也就不需要新增依赖，保持 CGO_ENABLED=0 能构建。
// 浏览器只在 HTTPS 和本机地址上接受 Brotli，用 http:// 加 IP 访问时发的是 gzip 那一份，所以两份都要有。
type preFiles struct {
	fsys fs.FS
}

// 会预先压缩的类型和它们的 Content-Type，和 precompress.mjs 里的清单一致。
// 类型写死在这里，不查系统的 MIME 表：Windows 上注册表可能把 .js 登记成 text/plain。
var preTypes = map[string]string{
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8", // PDF 预览的工作线程
	".wasm": "application/wasm",               // HEIC 解码
	".ttf":  "font/ttf",                       // PDF 里没嵌字体时的替代字体
	".css":  "text/css; charset=utf-8",
	".html": "text/html; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json",
	".txt":  "text/plain; charset=utf-8",
}

// 按这个顺序挑：Brotli 更小，优先用它。
var preEncodings = []struct{ name, ext string }{{"br", ".br"}, {"gzip", ".gz"}}

// acceptsEncoding 判断浏览器接不接受某种压缩方式；q=0（以及 q=0.0、q=0.000）表示明确拒绝。
func acceptsEncoding(r *http.Request, enc string) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), enc) {
			continue
		}
		if k, v, ok := strings.Cut(strings.ReplaceAll(params, " ", ""), "="); ok && strings.EqualFold(k, "q") {
			if q, err := strconv.ParseFloat(v, 64); err == nil && q <= 0 {
				return false
			}
		}
		return true
	}
	return false
}

func acceptsGzip(r *http.Request) bool { return acceptsEncoding(r, "gzip") }

// serve 在浏览器支持、又有压缩好的那一份时发送它，返回是否已经处理；没处理的由调用方原样发送。
func (g *preFiles) serve(w http.ResponseWriter, r *http.Request, p string) bool {
	ctype := preTypes[strings.ToLower(path.Ext(p))]
	if g.fsys == nil || ctype == "" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	// 不管这次发没发压缩版，缓存都要按 Accept-Encoding 区分。
	w.Header().Add("Vary", "Accept-Encoding")
	if r.Header.Get("Range") != "" {
		return false
	}
	for _, enc := range preEncodings {
		if acceptsEncoding(r, enc.name) && g.send(w, r, p+enc.ext, ctype, enc.name) {
			return true
		}
	}
	return false
}

func (g *preFiles) send(w http.ResponseWriter, r *http.Request, file, ctype, enc string) bool {
	f, err := g.fsys.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Encoding", enc)
	h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		io.Copy(w, f)
	}
	return true
}

// gzipBytes、writeGzipped 给每次现拼的页面外壳用（见 serveIndex）：内容随设置变，没法预先压好，只有几 KB。
func gzipBytes(data []byte, level int) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, level)
	zw.Write(data)
	zw.Close()
	return buf.Bytes()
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
