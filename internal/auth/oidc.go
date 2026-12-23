package auth

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDCProvider 是一个单点登录提供方的配置。ClientSecret 只在运行时从凭据库取出。
type OIDCProvider struct {
	ID           string `json:"id"`   // 短名，出现在回调地址里
	Name         string `json:"name"` // 登录按钮上显示的名字
	Issuer       string `json:"issuer"`
	ClientID     string `json:"client_id"`
	AutoRegister bool   `json:"auto_register"` // 没绑定过的账号是否自动创建普通用户
	DefaultGroup int64  `json:"default_group"` // 自动创建的用户加入的组（0 表示不加）
}

var oidcIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidOIDCID 报告提供方短名是否合法。
func ValidOIDCID(id string) bool { return oidcIDRe.MatchString(id) }

// OIDCSecretName 是提供方的 client secret 在凭据库里的名字。
func OIDCSecretName(id string) string { return "auth/oidc/" + id }

// OIDCTTL 是从发起到回来最多隔多久。
const OIDCTTL = 10 * time.Minute

type oidcState struct {
	browser  string // 发起的浏览器手里那个随机值的摘要，回来时要对得上
	provider string
	verifier string
	nonce    string
	linkUID  int64 // 不为 0 表示已登录用户在绑定账号
	redirect string
	// persistent 是登录页上的“保持登录”。
	persistent bool
	expires    time.Time
}

var (
	ErrOIDCState    = errors.New("单点登录已过期，请重新开始")
	ErrOIDCNotBound = errors.New("这个账号还没有绑定。请先用密码登录，在个人设置里绑定，或者请管理员打开自动注册。")
	ErrOIDCTaken    = errors.New("这个身份已经绑定了别的账号")
)

func (s *Service) oauthConfig(ctx context.Context, p OIDCProvider, callback string) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	if s.secrets == nil {
		return nil, nil, ErrNoSecrets
	}
	secret, err := s.secrets.Get(OIDCSecretName(p.ID))
	if err != nil {
		return nil, nil, errors.New("单点登录还没有配置完整")
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prov, err := oidc.NewProvider(cctx, p.Issuer)
	if err != nil {
		return nil, nil, errors.New("连不上身份提供方")
	}
	cfg := &oauth2.Config{ClientID: p.ClientID, ClientSecret: string(secret), Endpoint: prov.Endpoint(), RedirectURL: callback,
		Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}
	return cfg, prov.Verifier(&oidc.Config{ClientID: p.ClientID}), nil
}

// OIDCRedirect 是发起单点登录的结果。
type OIDCRedirect struct {
	URL     string // 要跳转的地址
	State   string // 这一次的编号，回调地址里会带着
	Browser string // 只交给发起的浏览器（写进 cookie）的随机值，回调时要带回来
}

// OIDCStart 开始单点登录。linkUID 不为 0 表示给已登录用户绑定。
// persistent 是登录页上的“保持登录”（绑定时不用）。
func (s *Service) OIDCStart(ctx context.Context, p OIDCProvider, callback string, linkUID int64, redirect string, persistent bool) (*OIDCRedirect, error) {
	cfg, _, err := s.oauthConfig(ctx, p, callback)
	if err != nil {
		return nil, err
	}
	browser := randToken(24)
	st := &oidcState{browser: hashToken(browser), provider: p.ID, verifier: oauth2.GenerateVerifier(), nonce: randToken(16), linkUID: linkUID, redirect: redirect, persistent: persistent, expires: time.Now().Add(OIDCTTL)}
	id := randToken(24)
	s.mu.Lock()
	if s.oidcStates == nil {
		s.oidcStates = map[string]*oidcState{}
	}
	for k, v := range s.oidcStates {
		if time.Now().After(v.expires) {
			delete(s.oidcStates, k)
		}
	}
	s.oidcStates[id] = st
	s.mu.Unlock()
	return &OIDCRedirect{URL: cfg.AuthCodeURL(id, oauth2.S256ChallengeOption(st.verifier), oidc.Nonce(st.nonce)), State: id, Browser: browser}, nil
}

// OIDCResult 是单点登录回调的结果。
type OIDCResult struct {
	Token      string // 新会话（登录时）
	Persistent bool   // 登录时勾了“保持登录”
	User       *User
	Linked     bool // 是绑定操作
	Redirect   string
}

// OIDCCallback 处理回调：校验 state、换 token、校验 ID Token，然后登录、绑定或自动注册。
// browser 是 OIDCStart 交给浏览器的随机值，current 是这个浏览器现在登录的用户（没登录时为 0）：
// 回调地址是可以发给别人的，不核对的话，别人点开就会登录进发起人的账号，或者把自己的身份绑到发起人的账号上。
func (s *Service) OIDCCallback(ctx context.Context, lookup func(id string) (OIDCProvider, bool), callback, state, code, browser string, current int64, ip, ua string) (*OIDCResult, error) {
	s.mu.Lock()
	st := s.oidcStates[state]
	delete(s.oidcStates, state)
	s.mu.Unlock()
	if st == nil || time.Now().After(st.expires) || !constEq(hashToken(browser), st.browser) || st.linkUID != 0 && st.linkUID != current {
		return nil, ErrOIDCState
	}
	p, ok := lookup(st.provider)
	if !ok {
		return nil, ErrOIDCState
	}
	cfg, verifier, err := s.oauthConfig(ctx, p, callback)
	if err != nil {
		return nil, err
	}
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(st.verifier))
	if err != nil {
		return nil, errors.New("身份提供方拒绝了这次登录")
	}
	raw, _ := tok.Extra("id_token").(string)
	idt, err := verifier.Verify(ctx, raw)
	if err != nil || idt.Nonce != st.nonce {
		return nil, errors.New("身份提供方返回的凭证无效")
	}
	var claims struct {
		PreferredUsername string `json:"preferred_username"`
		Email             string `json:"email"`
	}
	idt.Claims(&claims)
	sub := idt.Subject
	if st.linkUID != 0 {
		if _, err := s.db.Exec(`INSERT INTO oidc_links(provider, subject, user_id, created_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(provider, subject) DO NOTHING`, p.ID, sub, st.linkUID, time.Now().Unix()); err != nil {
			return nil, err
		}
		// 已经绑在别的账号上的不改过来：要换，先在原来的账号里解绑。
		var owner int64
		if err := s.db.QueryRow(`SELECT user_id FROM oidc_links WHERE provider = ? AND subject = ?`, p.ID, sub).Scan(&owner); err != nil {
			return nil, err
		}
		if owner != st.linkUID {
			return nil, ErrOIDCTaken
		}
		u, err := s.UserByID(st.linkUID)
		return &OIDCResult{User: u, Linked: true, Redirect: st.redirect}, err
	}
	var uid int64
	if s.db.QueryRow(`SELECT user_id FROM oidc_links WHERE provider = ? AND subject = ?`, p.ID, sub).Scan(&uid) != nil {
		if !p.AutoRegister {
			return nil, ErrOIDCNotBound
		}
		u, err := s.autoRegister(ctx, p, sub, claims.PreferredUsername, claims.Email)
		if err != nil {
			return nil, err
		}
		uid = u.ID
	}
	u, err := s.UserByID(uid)
	if err != nil || u.Disabled {
		return nil, ErrBadLogin
	}
	t, err := s.newSession(u.ID, ip, ua, st.persistent)
	return &OIDCResult{Token: t, Persistent: st.persistent, User: u, Redirect: st.redirect}, err
}

var nameClean = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// autoRegister 给第一次用单点登录的人建一个普通用户（随机密码，只能通过单点登录或管理员重设后登录）。
func (s *Service) autoRegister(ctx context.Context, p OIDCProvider, sub, preferred, email string) (*User, error) {
	base := preferred
	if base == "" {
		base, _, _ = strings.Cut(email, "@")
	}
	base = nameClean.ReplaceAllString(base, "")
	if len(base) < 2 {
		base = "user"
	}
	if len(base) > 24 {
		base = base[:24]
	}
	name := base
	var u *User
	var err error
	for i := 0; i < 20; i++ {
		u, err = s.createUser(ctx, name, randToken(24), RoleUser, "/")
		if err == nil {
			break
		}
		if !errors.Is(err, ErrNameTaken) {
			return nil, err
		}
		name = base + "-" + strings.ToLower(randToken(3))
	}
	if err != nil {
		return nil, err
	}
	if p.DefaultGroup > 0 {
		s.db.Exec(`INSERT OR IGNORE INTO user_groups(user_id, group_id) VALUES (?, ?)`, u.ID, p.DefaultGroup)
	}
	_, err = s.db.Exec(`INSERT INTO oidc_links(provider, subject, user_id, created_at) VALUES (?, ?, ?, ?)`, p.ID, sub, u.ID, time.Now().Unix())
	return u, err
}

// OIDCLinks 返回用户绑定了哪些提供方。
func (s *Service) OIDCLinks(uid int64) []string {
	rs, err := s.db.Query(`SELECT provider FROM oidc_links WHERE user_id = ?`, uid)
	if err != nil {
		return nil
	}
	defer rs.Close()
	out := []string{}
	for rs.Next() {
		var p string
		rs.Scan(&p)
		out = append(out, p)
	}
	return out
}

// OIDCUnlink 解除绑定。
func (s *Service) OIDCUnlink(uid int64, provider string) error {
	_, err := s.db.Exec(`DELETE FROM oidc_links WHERE user_id = ? AND provider = ?`, uid, provider)
	return err
}
