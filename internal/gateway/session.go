package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 登录会话：有效期设置、令牌轮换、再验证身份、登录设备列表。规则见 auth/session.go。

type sessionCtxKey struct{}

// sessionOf 返回这个请求所用的网页会话；没登录、访客或者用 API 令牌访问时为空。
func sessionOf(r *http.Request) *auth.SessionInfo {
	i, _ := r.Context().Value(sessionCtxKey{}).(*auth.SessionInfo)
	return i
}

func withSession(r *http.Request, i *auth.SessionInfo) *http.Request {
	if i == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), sessionCtxKey{}, i))
}

// persistentCookieAge 是“保持登录”的 cookie 有效期。会话真正的有效期由服务器按设置判断，
// 令牌轮换时 cookie 会重新下发，所以这里取浏览器允许的最长时间（400 天）就行。
const persistentCookieAge = 400 * 24 * time.Hour

// sessionCookieFor 生成登录用的 cookie：没勾“保持登录”时不带有效期，关掉浏览器就没了。
func (s *Server) sessionCookieFor(r *http.Request, tok string, persistent bool) *http.Cookie {
	if persistent {
		return s.cookie(r, tok, persistentCookieAge)
	}
	return s.cookie(r, tok, 0)
}

// applyLoginPolicy 把设置里的登录有效期交给认证服务；启动时和保存设置后调用。
func (s *Server) applyLoginPolicy() {
	v := s.Settings.Login()
	s.Auth.SetPolicy(auth.Policy{Idle: time.Duration(v.IdleMinutes) * time.Minute, Max: time.Duration(v.MaxMinutes) * time.Minute})
}

var errReauth = &apiError{http.StatusForbidden, "reauth_required", "这个操作需要先验证身份"}

// sudo 要求网页会话最近验证过身份（见 auth.SessionInfo.SudoOK）；成功做完一次就往后顺延。
// 用 API 令牌访问的请求不受影响：令牌本身就是单独授予、可以随时吊销的凭据。
func (s *Server) sudo(h handler) handler {
	return func(w http.ResponseWriter, r *http.Request, u *auth.User) error {
		i := sessionOf(r)
		if i == nil {
			if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				return h(w, r, u)
			}
			return errReauth
		}
		if !i.SudoOK() {
			return errReauth
		}
		if err := h(w, r, u); err != nil {
			return err
		}
		s.Auth.MarkVerified(i.ID)
		return nil
	}
}

// identityProof 是再验证身份时提交的内容：登录密码、动态码、Passkey（ceremony + credential）三选一。
type identityProof struct {
	Password   string          `json:"password"`
	Code       string          `json:"code"`
	Ceremony   string          `json:"ceremony"`
	Credential json.RawMessage `json:"credential"`
}

// verifyIdentity 让已登录的用户再证明一次是本人：加了 Passkey 的可以用 Passkey；绑定了动态码的用动态码，
// 不再接受登录密码；没绑定动态码的用登录密码。失败计入登录限流。
func (s *Server) verifyIdentity(r *http.Request, u *auth.User, in identityProof) error {
	done, err := s.Auth.Attempt(r.Context(), s.clientIP(r))
	if err != nil {
		return err
	}
	ok := true
	defer func() { done(ok) }()
	bad, err := s.checkIdentity(r, u, in)
	if ok = bad == ""; !ok {
		s.noteFailed(r, u, activity.ViaWeb, bad)
	}
	return err
}

// checkIdentity 核对交上来的凭证。没通过时 bad 是哪一种（操作记录里用）；没用对方式、没核对成的只返回错误。
func (s *Server) checkIdentity(r *http.Request, u *auth.User, in identityProof) (bad string, err error) {
	refuse := func(msg string) error { return &apiError{http.StatusForbidden, "bad_password", msg} }
	switch {
	case in.Ceremony != "":
		origin, host := s.origin(r)
		if err := s.Auth.PasskeyVerifyFinish(u, origin, host, in.Ceremony, bytes.NewReader(in.Credential)); err != nil {
			return failPasskey, refuse(err.Error())
		}
	case in.Code != "":
		if !s.Auth.VerifyTOTP(u.ID, in.Code) {
			return failCode, refuse("动态码不对或已经用过")
		}
	case s.Auth.HasTOTP(u.ID):
		return "", refuse("这个账号绑定了动态码，请用动态码或 Passkey 验证")
	default:
		ok, err := s.Auth.VerifyPassword(r.Context(), u.ID, in.Password)
		if err != nil {
			return "", err
		}
		if !ok {
			return failPassword, refuse("密码不对")
		}
	}
	return "", nil
}

// handleRefresh 由页面定期调用：令牌用满一段时间就换新的，通过 Set-Cookie 交回浏览器。
func (s *Server) handleRefresh(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	i := sessionOf(r)
	if i == nil {
		return writeJSON(w, map[string]bool{"ok": true})
	}
	nt, err := s.Auth.Rotate(sessionToken(r), i)
	if err != nil {
		return err
	}
	if nt != "" {
		http.SetCookie(w, s.sessionCookieFor(r, nt, i.Persistent))
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// handleReauth 再验证身份，之后一段时间里可以做敏感操作。
func (s *Server) handleReauth(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	i := sessionOf(r)
	if i == nil {
		return errReauth
	}
	var in identityProof
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.verifyIdentity(r, u, in); err != nil {
		return err
	}
	s.Auth.MarkVerified(i.ID)
	return writeJSON(w, map[string]bool{"ok": true})
}

// handleReauthPasskey 开始用 Passkey 再验证：返回给浏览器的验证选项，只认这个用户名下的 Passkey。
func (s *Server) handleReauthPasskey(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	origin, host := s.origin(r)
	id, opts, err := s.Auth.PasskeyVerifyBegin(u, origin, host)
	if err != nil {
		if errors.Is(err, auth.ErrNoUserPasskey) || errors.Is(err, auth.ErrNoPasskey) {
			return &apiError{http.StatusBadRequest, "bad_request", err.Error()}
		}
		return err
	}
	return writeJSON(w, map[string]any{"ceremony": id, "options": opts})
}

// handleSudoCheck 只检查最近验证过身份没有：页面在跳转到别处（例如绑定单点登录）之前先问一下，没验证过就先弹出验证框。
func (s *Server) handleSudoCheck(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	cur := ""
	if i := sessionOf(r); i != nil {
		cur = i.ID
	}
	list, err := s.Auth.ListSessions(u.ID, cur)
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) handleSessionRevoke(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	if err := s.Auth.RevokeSession(u.ID, r.PathValue("id")); err != nil {
		if errors.Is(err, auth.ErrNoSuchSession) {
			return badRequest(err.Error())
		}
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleSessionRevokeOthers(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	i := sessionOf(r)
	if i == nil {
		return errReauth
	}
	n, err := s.Auth.RevokeOtherSessions(u.ID, i.ID)
	if err != nil {
		return err
	}
	note(r).N, note(r).Skip = int(n), n == 0
	return writeJSON(w, map[string]int64{"revoked": n})
}
