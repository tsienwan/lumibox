package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// API 令牌（代码和数据库里沿用 MCP 令牌的名字）：给 AI 客户端（MCP）和其他应用（HTTP 接口）用的 Bearer 令牌，
// 和 WebDAV 的应用密码分开管理。
// 可以限定目录、只读、是否允许设置类操作、有效期；随时吊销。明文只在创建时返回一次。

const mcpTokenPrefix = "lbx_"

// MCPToken 是一个 MCP 令牌（不含明文）。
type MCPToken struct {
	ID            int64    `json:"id"`
	Name          string   `json:"name"`
	Prefix        string   `json:"prefix"`
	ReadOnly      bool     `json:"read_only"`
	Paths         []string `json:"paths"` // 能访问的目录（全局路径，规范形式，见 NormalizeScopes）
	AllowSettings bool     `json:"allow_settings"`
	ExpiresAt     int64    `json:"expires_at"`
	CreatedAt     int64    `json:"created_at"`
	LastUsed      int64    `json:"last_used"`
}

// MCPCredential 是 MCP 令牌校验通过后的身份和限制。
type MCPCredential struct {
	AppCredential
	TokenID       int64
	AllowSettings bool
}

// MCPTokenInput 是新建 MCP 令牌的参数。
type MCPTokenInput struct {
	Name          string   `json:"name"`
	Paths         []string `json:"paths"`
	ReadOnly      bool     `json:"read_only"`
	AllowSettings bool     `json:"allow_settings"`
	ExpiresAt     int64    `json:"expires_at"` // 0 表示不过期
}

func mcpHash(plain string) string {
	h := sha256.Sum256([]byte("lumibox-mcp:" + plain))
	return hex.EncodeToString(h[:])
}

// CreateMCPToken 生成 MCP 令牌，明文只返回这一次。Paths 是全局路径，存之前整理成规范形式。
func (s *Service) CreateMCPToken(u *User, in MCPTokenInput) (string, MCPToken, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 40 {
		return "", MCPToken{}, errors.New("名字不能为空，最长 40 个字")
	}
	scopes, err := NormalizeScopes(in.Paths)
	if err != nil {
		return "", MCPToken{}, err
	}
	if in.ExpiresAt != 0 && in.ExpiresAt < time.Now().Unix() {
		return "", MCPToken{}, errors.New("有效期要晚于现在")
	}
	b := make([]byte, 20)
	rand.Read(b)
	body := strings.ToLower(appEnc.EncodeToString(b))
	plain := mcpTokenPrefix + body
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO mcp_tokens(user_id, name, prefix, hash, read_only, paths, allow_settings, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, name, body[:8], mcpHash(plain), b2i(in.ReadOnly), encodeScopes(scopes), b2i(in.AllowSettings), in.ExpiresAt, now)
	if err != nil {
		return "", MCPToken{}, err
	}
	id, _ := res.LastInsertId()
	return plain, MCPToken{ID: id, Name: name, Prefix: body[:8], ReadOnly: in.ReadOnly, Paths: scopes, AllowSettings: in.AllowSettings, ExpiresAt: in.ExpiresAt, CreatedAt: now}, nil
}

// ListMCPTokens 列出用户的 MCP 令牌。
func (s *Service) ListMCPTokens(uid int64) ([]MCPToken, error) {
	rs, err := s.db.Query(`SELECT id, name, prefix, read_only, paths, allow_settings, expires_at, created_at, last_used FROM mcp_tokens WHERE user_id = ? ORDER BY id`, uid)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []MCPToken{}
	for rs.Next() {
		var t MCPToken
		var ro, st int
		var raw string
		rs.Scan(&t.ID, &t.Name, &t.Prefix, &ro, &raw, &st, &t.ExpiresAt, &t.CreatedAt, &t.LastUsed)
		t.ReadOnly, t.AllowSettings, t.Paths = ro != 0, st != 0, decodeScopes(raw)
		out = append(out, t)
	}
	return out, nil
}

// DeleteMCPToken 吊销 MCP 令牌。
func (s *Service) DeleteMCPToken(uid, id int64) error {
	res, err := s.db.Exec(`DELETE FROM mcp_tokens WHERE id = ? AND user_id = ?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("API 令牌不存在")
	}
	return nil
}

// ErrMCPToken 表示 MCP 令牌无效。
var ErrMCPToken = errors.New("API 令牌无效、已过期或已吊销")

// CheckMCPToken 校验 Bearer 令牌。只认 API 令牌，登录密码、会话、应用密码都不行。
func (s *Service) CheckMCPToken(ctx context.Context, plain, ip string) (*MCPCredential, error) {
	done, err := s.Attempt(ctx, ip)
	if err != nil {
		return nil, err
	}
	good := false
	defer func() { done(good) }()
	plain = strings.TrimSpace(plain)
	body, ok := strings.CutPrefix(plain, mcpTokenPrefix)
	if !ok || len(body) != 32 {
		return nil, ErrMCPToken
	}
	var id, uid, exp int64
	var hash, p, label string
	var ro, st int
	err = s.db.QueryRow(`SELECT t.id, t.user_id, t.name, t.hash, t.read_only, t.paths, t.allow_settings, t.expires_at FROM mcp_tokens t
		JOIN users u ON u.id = t.user_id WHERE t.prefix = ? AND u.disabled = 0`, body[:8]).Scan(&id, &uid, &label, &hash, &ro, &p, &st, &exp)
	scopes := decodeScopes(p)
	if err != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(mcpHash(plain))) != 1 || (exp != 0 && time.Now().Unix() > exp) || scopes == nil {
		return nil, ErrMCPToken
	}
	good = true
	s.db.Exec(`UPDATE mcp_tokens SET last_used = ? WHERE id = ? AND last_used < ?`, time.Now().Unix(), id, time.Now().Unix()-60)
	u, err := s.UserByID(uid)
	if err != nil {
		return nil, ErrMCPToken
	}
	return &MCPCredential{AppCredential: AppCredential{User: u, Name: label, ReadOnly: ro != 0, Paths: scopes}, TokenID: id, AllowSettings: st != 0}, nil
}
