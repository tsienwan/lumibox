package webdav

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/tsienwan/lumibox/internal/driver"
)

// ---- PROPFIND 的响应 ----

type multistatus struct {
	Responses []davResponse `xml:"DAV: response"`
}

type davResponse struct {
	Href     string        `xml:"DAV: href"`
	Propstat []davPropstat `xml:"DAV: propstat"`
}

type davPropstat struct {
	Prop   davProp `xml:"DAV: prop"`
	Status string  `xml:"DAV: status"`
}

type davProp struct {
	ResourceType struct {
		Collection *struct{} `xml:"DAV: collection"`
	} `xml:"DAV: resourcetype"`
	ContentLength string `xml:"DAV: getcontentlength"`
	LastModified  string `xml:"DAV: getlastmodified"`
}

// davEntry 是解析后的一项：Path 是解码后的服务器路径（不带结尾的 /）。
type davEntry struct {
	driver.Entry
	Path string
}

// parseMultistatus 解析 207 响应。每一项只取状态为 200 的 propstat；href 可以是绝对 URL 或路径。
func parseMultistatus(r io.Reader) ([]davEntry, error) {
	var ms multistatus
	if err := xml.NewDecoder(r).Decode(&ms); err != nil {
		return nil, fmt.Errorf("WebDAV 服务器的响应格式不对：%w", err)
	}
	out := make([]davEntry, 0, len(ms.Responses))
	for _, resp := range ms.Responses {
		p, ok := hrefPath(resp.Href)
		if !ok {
			continue
		}
		e := davEntry{Path: p}
		e.Name = path.Base(p)
		if p == "/" {
			e.Name = ""
		}
		for _, ps := range resp.Propstat {
			if !statusOK(ps.Status) {
				continue
			}
			if ps.Prop.ResourceType.Collection != nil {
				e.IsDir = true
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.ContentLength), 10, 64); err == nil {
				e.Size = n
			}
			if t, err := http.ParseTime(strings.TrimSpace(ps.Prop.LastModified)); err == nil {
				e.ModTime = t
			}
		}
		if e.IsDir {
			e.Size = 0
		}
		out = append(out, e)
	}
	return out, nil
}

// hrefPath 把 href 变成解码后的路径，去掉结尾的 /。
func hrefPath(href string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return "", false
	}
	p := u.Path
	if p == "" {
		return "", false
	}
	return path.Clean("/" + p), true
}

// statusOK 判断 "HTTP/1.1 200 OK" 这样的状态行；没有状态时当作成功。
func statusOK(s string) bool {
	f := strings.Fields(s)
	return len(f) < 2 || f[1] == "200"
}

// splitSelf 从 Depth: 1 的结果里分出目录自己和子项。self 是服务器上目录的解码路径。
// 有的服务器 href 的编码和请求的不一样，按解码后的路径比较；都对不上时按惯例第一项是自己。
func splitSelf(ents []davEntry, self string) (*davEntry, []davEntry) {
	self = path.Clean("/" + self)
	for i := range ents {
		if ents[i].Path == self {
			rest := append(append([]davEntry{}, ents[:i]...), ents[i+1:]...)
			return &ents[i], rest
		}
	}
	if len(ents) == 0 {
		return nil, nil
	}
	return &ents[0], ents[1:]
}

// ---- Digest 认证（RFC 2617，MD5，qop=auth 或没有 qop） ----

type digestChallenge struct {
	realm, nonce, opaque, algorithm, qop string
}

// parseDigestChallenge 解析 Digest 后面的参数：key=value 或 key="value"，用逗号分隔。
func parseDigestChallenge(s string) digestChallenge {
	var ch digestChallenge
	for _, kv := range splitParams(s) {
		k, v, _ := strings.Cut(kv, "=")
		v = strings.Trim(strings.TrimSpace(v), `"`)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "realm":
			ch.realm = v
		case "nonce":
			ch.nonce = v
		case "opaque":
			ch.opaque = v
		case "algorithm":
			ch.algorithm = v
		case "qop":
			ch.qop = v
		}
	}
	return ch
}

// splitParams 按逗号切分，引号里的逗号不算。
func splitParams(s string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		out = append(out, t)
	}
	return out
}

func hasToken(list, tok string) bool {
	for _, t := range strings.Split(list, ",") {
		if strings.EqualFold(strings.TrimSpace(t), tok) {
			return true
		}
	}
	return false
}

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// digestHeader 计算 Authorization: Digest 头。
func digestHeader(ch digestChallenge, user, pass, method, uri string, nc uint32, cnonce string) string {
	ha1 := md5hex(user + ":" + ch.realm + ":" + pass)
	ha2 := md5hex(method + ":" + uri)
	q := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }
	parts := []string{
		"username=" + q(user), "realm=" + q(ch.realm), "nonce=" + q(ch.nonce), "uri=" + q(uri),
	}
	var resp string
	if ch.qop != "" {
		ncs := fmt.Sprintf("%08x", nc)
		resp = md5hex(ha1 + ":" + ch.nonce + ":" + ncs + ":" + cnonce + ":auth:" + ha2)
		parts = append(parts, "qop=auth", "nc="+ncs, "cnonce="+q(cnonce))
	} else {
		resp = md5hex(ha1 + ":" + ch.nonce + ":" + ha2)
	}
	parts = append(parts, "response="+q(resp))
	if ch.algorithm != "" {
		parts = append(parts, "algorithm="+ch.algorithm)
	}
	if ch.opaque != "" {
		parts = append(parts, "opaque="+q(ch.opaque))
	}
	return "Digest " + strings.Join(parts, ", ")
}
