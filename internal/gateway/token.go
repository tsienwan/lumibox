package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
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
		"paths":     shownScopes(u, u.Limit.Paths),
		"read_only": u.Limit.ReadOnly,
		// 能力：调用方先看这里再用新参数，旧版没有这一项。
		"rename_inside":   1, // /fs/batch-rename 认 inside
		"offline_place":   1, // 离线下载认 place。一个下载工具都没启用时也写：看工具列表会误当成旧版
		"offline_receipt": 1, // 单个链接或种子可以带 Idempotency-Key 提交、凭它找回原任务
	})
}

// insecureTransportMsg 是令牌从明文连接发来时的提示。
const insecureTransportMsg = "API 令牌只能通过 HTTPS 使用：明文连接上的令牌会被人截获和篡改。请改用 https 地址；反向代理要带上 X-Forwarded-Proto 请求头"

// joinScopes 把用户填的目录（按用户看到的路径）换成全局路径。没填时表示用户能访问的全部目录。
// 去重、去掉被包含的目录由 auth.NormalizeScopes 在保存时处理。
// 不去掉前后的空格：名字可以用空格开头、结尾，去掉就成了旁边另一个目录。
func joinScopes(u *auth.User, paths []string) ([]string, error) {
	if len(paths) == 0 {
		paths = []string{"/"}
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if !strings.HasPrefix(p, "/") {
			return nil, badRequest("目录要以 / 开头：" + p)
		}
		g, err := access.Join(u, p)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// newScopes 同 joinScopes，用在修改时：一个目录都没给就报错，不能因为漏填悄悄放宽成全部目录。
func newScopes(u *auth.User, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, badRequest(auth.ErrNoScope.Error())
	}
	return joinScopes(u, paths)
}

// credential 是应用密码、API 令牌上能改的几项（应用密码没有后两项）。
type credential struct {
	name          string
	paths         []string // 全局路径
	readOnly      bool
	allowSettings bool
	expiresAt     int64
}

// credentialChange 是操作记录里 auth.token_update、auth.app_update 的 detail（JSON）：只写改过的几项。
type credentialChange struct {
	Name          string       `json:"name,omitempty"`  // 新名字；旧名字是记录的对象
	Paths         *[2][]string `json:"paths,omitempty"` // 改之前、改之后，全局路径
	ReadOnly      *bool        `json:"read_only,omitempty"`
	AllowSettings *bool        `json:"allow_settings,omitempty"`
	ExpiresAt     *[2]int64    `json:"expires_at,omitempty"` // 改之前、改之后
}

// noteCredential 在操作记录里写明一个应用密码、API 令牌改了什么；什么都没改的不记。
func noteCredential(r *http.Request, old, now credential) {
	var c credentialChange
	if now.name != old.name {
		c.Name = now.name
	}
	if !slices.Equal(now.paths, old.paths) {
		c.Paths = &[2][]string{old.paths, now.paths}
	}
	if now.readOnly != old.readOnly {
		c.ReadOnly = &now.readOnly
	}
	if now.allowSettings != old.allowSettings {
		c.AllowSettings = &now.allowSettings
	}
	if now.expiresAt != old.expiresAt {
		c.ExpiresAt = &[2]int64{old.expiresAt, now.expiresAt}
	}
	b, _ := json.Marshal(c)
	e := note(r)
	e.Targets, e.Detail, e.Skip = []string{old.name}, string(b), c == credentialChange{}
}

// shownScopes 把应用密码、API 令牌限定的目录换成用户看到的路径，只有他进得去的部分（见 auth.ScopesIn）：
// 盖住整个根目录的显示成 /，在根目录外面的不列。修改时原样交回来，存着的目录就不变。
func shownScopes(u *auth.User, scopes []string) []string {
	out := auth.ScopesIn(u.Root, scopes)
	for i, g := range out {
		out[i] = access.Strip(u, g)
	}
	return out
}
