package gateway

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// handleTokenInfo 让调用方确认 API 令牌能用：返回令牌属于谁、限定在哪个目录、是不是只读。
func (s *Server) handleTokenInfo(w http.ResponseWriter, _ *http.Request, u *auth.User) error {
	if u.Limit == nil {
		return badRequest("这个接口要用 API 令牌调用（Authorization: Bearer …）")
	}
	return writeJSON(w, map[string]any{
		"user":      map[string]any{"id": u.ID, "name": u.Name, "role": u.Role},
		"path":      access.Strip(u, u.Limit.Path),
		"read_only": u.Limit.ReadOnly,
	})
}

// insecureTransportMsg 是令牌从明文连接发来时的提示。
const insecureTransportMsg = "API 令牌只能通过 HTTPS 使用：明文连接上的令牌会被人截获和篡改。请改用 https 地址；反向代理要带上 X-Forwarded-Proto 请求头"

// tokenTransportOK 报告带令牌的请求是不是走的加密连接，只有这样令牌和数据才不会在路上被人看到或改掉：
//   - 直接用 TLS 连上来；
//   - 经反向代理转发，代理说明客户端用的是 https（X-Forwarded-Proto 或 Forwarded 的 proto）；
//   - 从本机回环地址直接连上来、没有经过任何代理（数据不出这台机器）。
//
// 这条检查是为了保护调用方自己：转发头可以伪造，但伪造它的只能是持有令牌的一方。
// 代理明确说是 http 时一律拒绝。
func tokenTransportOK(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]))
	if proto == "" {
		for _, part := range strings.Split(strings.Split(r.Header.Get("Forwarded"), ",")[0], ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok && strings.EqualFold(k, "proto") {
				proto = strings.ToLower(strings.Trim(v, `"`))
			}
		}
	}
	if proto != "" {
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
