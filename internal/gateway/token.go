package gateway

import (
	"net/http"
	"strings"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// handleTokenInfo 让调用方确认 API 令牌能用：返回令牌属于谁、限定在哪些目录、是不是只读。
func (s *Server) handleTokenInfo(w http.ResponseWriter, _ *http.Request, u *auth.User) error {
	if u.Limit == nil {
		return badRequest("这个接口要用 API 令牌调用（Authorization: Bearer …）")
	}
	return writeJSON(w, map[string]any{
		"user":      map[string]any{"id": u.ID, "name": u.Name, "role": u.Role},
		"paths":     stripAll(u, u.Limit.Paths),
		"read_only": u.Limit.ReadOnly,
	})
}

// insecureTransportMsg 是令牌从明文连接发来时的提示。
const insecureTransportMsg = "API 令牌只能通过 HTTPS 使用：明文连接上的令牌会被人截获和篡改。请改用 https 地址；反向代理要带上 X-Forwarded-Proto 请求头"

// joinScopes 把用户填的目录（按用户看到的路径）换成全局路径。没填时表示用户能访问的全部目录。
// 去重、去掉被包含的目录由 auth.NormalizeScopes 在保存时处理。
func joinScopes(u *auth.User, paths []string) ([]string, error) {
	if len(paths) == 0 {
		paths = []string{"/"}
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if !strings.HasPrefix(strings.TrimSpace(p), "/") {
			return nil, badRequest("目录要以 / 开头：" + p)
		}
		g, err := access.Join(u, strings.TrimSpace(p))
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// stripAll 把一组全局路径换回用户看到的路径。
func stripAll(u *auth.User, gs []string) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		out = append(out, access.Strip(u, g))
	}
	return out
}
