package gateway

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode"
)

// 备用地址：同一个站点可以从几个地址打开，比如一个直连、一个经另一台机器中转。
// 它们都必须是对外地址的域名本身或它的子域名：这样 Passkey（绑定在对外地址的域名上）在每个地址上都能用，
// 也不会让任意外部网站被当成“本站”。备用地址只扩大“哪些来源算本站”，来源校验本身不变。

// MaxAltOrigins 是备用地址的上限。
const MaxAltOrigins = 10

// normOrigin 把地址规整成浏览器 Origin 头的写法：协议和主机名小写，去掉默认端口。
func normOrigin(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

func loopbackHost(h string) bool {
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// AltOrigins 解析备用地址（空格、逗号或换行分隔），返回规整后的来源列表。
// 每个地址只能是 协议://域名[:端口]，不能带路径；必须是 https（只在本机回环地址上允许 http），
// 并且是对外地址的域名本身或它的子域名。
func AltOrigins(publicURL, raw string) ([]string, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || unicode.IsSpace(r) })
	if len(fields) == 0 {
		return nil, nil
	}
	if publicURL == "" {
		return nil, errors.New("设置备用地址之前要先设置对外地址（LUMIBOX_PUBLIC_URL）")
	}
	pu, err := url.Parse(publicURL)
	if err != nil || pu.Hostname() == "" {
		return nil, fmt.Errorf("对外地址 %q 无效", publicURL)
	}
	base := strings.ToLower(pu.Hostname())
	if net.ParseIP(base) != nil {
		return nil, errors.New("对外地址是 IP 时不能设置备用地址：先给对外地址配一个域名")
	}
	seen := map[string]bool{normOrigin(pu): true}
	var out []string
	for _, f := range fields {
		u, err := url.Parse(f)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("备用地址 %s 不对：只写 https://域名，可以带端口，不要带路径", f)
		}
		host := strings.ToLower(u.Hostname())
		switch strings.ToLower(u.Scheme) {
		case "https":
		case "http":
			if !loopbackHost(host) {
				return nil, fmt.Errorf("备用地址 %s 要用 https://（Passkey 和登录都要求安全来源）", f)
			}
		default:
			return nil, fmt.Errorf("备用地址 %s 不对：只写 https://域名，可以带端口，不要带路径", f)
		}
		if host != base && !strings.HasSuffix(host, "."+base) {
			return nil, fmt.Errorf("备用地址 %s 要是 %s 或它的子域名（比如 cn.%s），这样 Passkey 在这些地址上都能用", f, base, base)
		}
		o := normOrigin(u)
		if seen[o] {
			continue
		}
		seen[o] = true
		out = append(out, o)
	}
	if len(out) > MaxAltOrigins {
		return nil, fmt.Errorf("备用地址最多 %d 个", MaxAltOrigins)
	}
	return out, nil
}

// altOrigin 返回这个请求所在的备用地址；不是从备用地址来的返回空。
// 有 Origin 头时看它，没有（普通的页面跳转）时看 Host；两者都只在和登记过的备用地址完全一致时才算数。
func (s *Server) altOrigin(r *http.Request) string {
	if len(s.alt) == 0 {
		return ""
	}
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err == nil && s.alt[normOrigin(u)] {
			return normOrigin(u)
		}
		return ""
	}
	for _, scheme := range []string{"https", "http"} {
		if o := normOrigin(&url.URL{Scheme: scheme, Host: r.Host}); s.alt[o] {
			return o
		}
	}
	return ""
}

// origins 列出能打开本站的全部地址：对外地址在前，后面是备用地址。没设对外地址时只有当前这个。
// 设置页用它告诉管理员，单点登录要在身份提供方登记哪些回调地址。
func (s *Server) origins(r *http.Request) []string {
	if s.cfg.PublicURL == "" {
		o, _ := s.origin(r)
		return []string{o}
	}
	out := []string{}
	if u, err := url.Parse(s.cfg.PublicURL); err == nil {
		out = append(out, normOrigin(u))
	}
	return append(out, s.cfg.AltOrigins...)
}
