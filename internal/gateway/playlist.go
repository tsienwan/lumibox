package gateway

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// HLS 播放列表（.m3u8）里的分片通常写成相对地址。浏览器带着会话 cookie 能直接取到，
// 但外部播放器、签名链接访问时没有 cookie：这里把相对地址改写成带签名的 /d/ 地址。
// 加密层里的视频分片也因此能在线播放（每个分片由服务器按需解密）。

const maxPlaylist = 2 << 20

var uriAttr = regexp.MustCompile(`URI="([^"]*)"`)

func isPlaylist(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".m3u8") || strings.HasSuffix(n, ".m3u")
}

// servePlaylist 读出播放列表并改写其中的相对地址。g 是播放列表的全局路径，u 是请求者。
func (s *Server) servePlaylist(w http.ResponseWriter, r *http.Request, u *auth.User, g string) error {
	rc, size, _, err := s.FS.OpenReader(r.Context(), g)
	if err != nil {
		return err
	}
	defer rc.Close()
	if size > maxPlaylist {
		return badRequest("播放列表太大")
	}
	raw, err := io.ReadAll(io.LimitReader(rc, maxPlaylist+1))
	if err != nil {
		return err
	}
	dir := path.Dir(g)
	ttl := s.linkTTL()
	sub := subjectOf(u)
	rewrite := func(uri string) string {
		uri = strings.TrimSpace(uri)
		if uri == "" || strings.HasPrefix(uri, "/") || strings.Contains(uri, "://") || strings.HasPrefix(uri, "data:") {
			return uri
		}
		ref, err := url.Parse(uri)
		if err != nil || ref.IsAbs() {
			return uri
		}
		// 允许 ../ 指向播放列表以外的目录，但仍然要有读权限（下面判定）。
		target := path.Join(dir, ref.Path)
		if s.Access.Decide(u, target, access.Read) != nil {
			return uri
		}
		var b strings.Builder
		b.WriteString("/d")
		for _, seg := range strings.Split(strings.TrimPrefix(access.Strip(u, target), "/"), "/") {
			b.WriteString("/" + url.PathEscape(seg))
		}
		b.WriteString("?" + s.Signer.Query(target, sub, ttl))
		return b.String()
	}
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), maxPlaylist)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "#"):
			line = uriAttr.ReplaceAllStringFunc(line, func(m string) string {
				return `URI="` + rewrite(uriAttr.FindStringSubmatch(m)[1]) + `"`
			})
		case strings.TrimSpace(line) != "":
			line = rewrite(line)
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	h := w.Header()
	h.Set("Content-Type", "application/vnd.apple.mpegurl")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	_, err = w.Write(out.Bytes())
	return err
}
