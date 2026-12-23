package gateway

import (
	"net/http"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/flow"
)

// carry 给要传文件内容的请求写上来历：是谁的、从哪个入口来、g 在哪个存储（见 internal/flow）。
// 只在真的要传内容的地方用，列目录、改设置这些不标，不限速也不计数。
func (s *Server) carry(r *http.Request, u *auth.User, g string) *http.Request {
	t := flow.Tag{Source: flow.Web, Loc: s.FS.Bottom(g)}
	if u != nil {
		t.User = u.ID
		if u.Limit != nil && u.Limit.Name != "" { // 凭签名来的限制没有令牌名，和别的签名地址一样算在网页里
			t.Source = flow.API
		}
	}
	return r.WithContext(flow.With(r.Context(), t))
}

// carryAPI 是 MCP 客户端传的。
func (s *Server) carryAPI(r *http.Request, u *auth.User, g string) *http.Request {
	return r.WithContext(flow.With(r.Context(), flow.Tag{User: u.ID, Source: flow.API, Loc: s.FS.Bottom(g)}))
}

// carryShare 是没有账号的人经分享、收文件链接传的，算在创建链接的人头上。
func (s *Server) carryShare(r *http.Request, creator int64, g string) *http.Request {
	return r.WithContext(flow.With(r.Context(), flow.Tag{User: creator, Source: flow.Share, Loc: s.FS.Bottom(g)}))
}

// applyLimits 让限速设置生效，进行中的传输也马上跟着变。
func (s *Server) applyLimits() {
	v := s.Settings.Limits()
	from, to, zone := v.Window()
	s.FS.Flow.SetLimits(flow.Limits{Download: v.Download << 10, Upload: v.Upload << 10, Task: v.Task << 10, From: from, To: to, Zone: zone})
}
