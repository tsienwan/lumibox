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
