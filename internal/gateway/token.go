package gateway

import (
	"net/http"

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
