// Package httpsec 判断请求是不是走的加密连接（API 令牌、WebDAV 的应用密码只在加密连接上被接受），以及客户端地址算哪一个来源（见 Source）。
package httpsec

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Encrypted 报告请求是不是走的加密连接，只有这样令牌、密码和数据才不会在路上被人看到或改掉：
//   - 直接用 TLS 连上来；
//   - 经反向代理转发，代理说明客户端用的是 https（X-Forwarded-Proto 或 Forwarded 的 proto）；
//   - 从本机回环地址直接连上来、没有经过任何代理（数据不出这台机器）。
//
// 这条检查是为了保护调用方自己：转发头可以伪造，但伪造它的只能是持有凭据的一方。
// 代理明确说是 http 时一律拒绝。
func Encrypted(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if proto := forwardedProto(r); proto != "" {
		return proto == "https"
	}
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Real-IP") != "" {
		return false // 经过了代理却没说明协议：当作明文
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// HTTPS 报告浏览器看到的是不是 https 地址：直接 TLS，或者反向代理说明客户端用的是 https。
// 用来决定 Cookie 要不要带 Secure（本机回环直连是 http 地址，不算）。
func HTTPS(r *http.Request) bool {
	return r.TLS != nil || forwardedProto(r) == "https"
}

// forwardedProto 取反向代理说明的协议（X-Forwarded-Proto 或 Forwarded 的 proto，多级代理取第一个），没有时为空。
func forwardedProto(r *http.Request) string {
	proto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]))
	if proto == "" {
		for _, part := range strings.Split(strings.Split(r.Header.Get("Forwarded"), ",")[0], ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok && strings.EqualFold(k, "proto") {
				proto = strings.ToLower(strings.Trim(v, `"`))
			}
		}
	}
	return proto
}
