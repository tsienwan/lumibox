package gateway

import (
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
)

func splitHost(h string) (string, string, error) { return net.SplitHostPort(h) }
func isIP(h string) bool                         { return net.ParseIP(strings.Trim(h, "[]")) != nil }
func backupPending(dir string) bool              { return backup.Pending(dir) }

// ---- 单点登录 ----

func (s *Server) oidcProvider(id string) (auth.OIDCProvider, bool) {
	for _, p := range s.Settings.OIDC().Providers {
		if p.ID == id {
			return auth.OIDCProvider{ID: p.ID, Name: p.Name, Issuer: p.Issuer, ClientID: p.ClientID, AutoRegister: p.AutoRegister, DefaultGroup: p.DefaultGroup}, true
		}
	}
	return auth.OIDCProvider{}, false
}

func (s *Server) oidcCallback(r *http.Request) string {
	origin, _ := s.origin(r)
	return origin + "/api/v1/auth/oidc/callback"
}

func safeRedirect(p string) string {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.HasPrefix(p, "/\\") {
		return "/"
	}
	return p
}

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	p, ok := s.oidcProvider(r.PathValue("id"))
	if !ok {
		return &apiError{http.StatusNotFound, "not_found", "没有这个单点登录提供方"}
	}
	to, err := s.Auth.OIDCStart(r.Context(), p, s.oidcCallback(r), 0, safeRedirect(r.URL.Query().Get("redirect")), r.URL.Query().Get("remember") == "1")
	if err != nil {
		http.Redirect(w, r, "/@login?login_error=unavailable", http.StatusFound)
		return nil
	}
	http.Redirect(w, r, to, http.StatusFound)
	return nil
}

func (s *Server) handleOIDCLink(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	p, ok := s.oidcProvider(r.PathValue("id"))
	if !ok {
		return &apiError{http.StatusNotFound, "not_found", "没有这个单点登录提供方"}
	}
	// 绑定之后就能用那个账号登录，算敏感操作。页面跳转前会先确认验证过身份，这里再兜一次底。
	if !sessionOf(r).SudoOK() {
		http.Redirect(w, r, "/@settings?s=security", http.StatusFound)
		return nil
	}
	to, err := s.Auth.OIDCStart(r.Context(), p, s.oidcCallback(r), u.ID, "/@settings?s=security", false)
	if err != nil {
		return err
	}
	http.Redirect(w, r, to, http.StatusFound)
	return nil
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	q := r.URL.Query()
	res, err := s.Auth.OIDCCallback(r.Context(), s.oidcProvider, s.oidcCallback(r), q.Get("state"), q.Get("code"), s.clientIP(r), r.UserAgent())
	if err != nil {
		code := "failed"
		switch {
		case errors.Is(err, auth.ErrOIDCState):
			code = "expired"
		case errors.Is(err, auth.ErrOIDCNotBound):
			code = "not_bound"
		}
		s.Log.Info("单点登录失败", "err", err)
		if code != "expired" {
			s.noteFailed(r, nil, activity.ViaWeb, failOIDC)
		}
		note(r).Skip = true
		http.Redirect(w, r, "/@login?login_error="+code, http.StatusFound)
		return nil
	}
	by(note(r), res.User)
	note(r).Detail = "oidc"
	if res.Linked {
		note(r).Action, note(r).Detail = "auth.oidc_link", ""
	}
	if res.Token != "" {
		http.SetCookie(w, s.sessionCookieFor(r, res.Token, res.Persistent))
	}
	http.Redirect(w, r, safeRedirect(res.Redirect), http.StatusFound)
	return nil
}

// ---- 个人设置 ----

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	pks, _ := s.Auth.ListPasskeys(u.ID)
	apps, _ := s.Auth.ListAppPasswords(u.ID)
	for i := range apps {
		apps[i].Paths = stripAll(u, apps[i].Paths)
	}
	providers := []map[string]string{}
	for _, p := range s.Settings.OIDC().Providers {
		providers = append(providers, map[string]string{"id": p.ID, "name": p.Name})
	}
	return writeJSON(w, map[string]any{
		"user": u, "totp": s.Auth.HasTOTP(u.ID), "recovery_left": s.Auth.RecoveryLeft(u.ID),
		"passkeys": pks, "app_passwords": apps, "oidc_links": s.Auth.OIDCLinks(u.ID), "providers": providers,
	})
}

func sessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookie); err == nil {
		return c.Value
	}
	return ""
}

func (s *Server) handleMyPassword(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	sid := ""
	if i := sessionOf(r); i != nil {
		sid = i.ID
	}
	if err := s.Auth.ChangePassword(r.Context(), u, in.Old, in.New, s.clientIP(r), sid); err != nil {
		if errors.Is(err, auth.ErrOldPassword) {
			s.noteFailed(r, u, activity.ViaWeb, failPassword)
			return badRequest(err.Error())
		}
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleTOTPBegin(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	issuer := s.Settings.Site().Title
	secret, uri, err := s.Auth.TOTPBegin(u, issuer)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]string{"secret": secret, "uri": uri})
}

func (s *Server) handleTOTPFinish(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Code string `json:"code"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	codes, err := s.Auth.TOTPFinish(u, in.Code)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"recovery_codes": codes})
}

func (s *Server) checkMyPassword(r *http.Request, u *auth.User, pwd string) error {
	done, err := s.Auth.Attempt(r.Context(), s.clientIP(r))
	if err != nil {
		return err
	}
	ok, err := s.Auth.VerifyPassword(r.Context(), u.ID, pwd)
	done(ok || err != nil)
	if err != nil {
		return err
	}
	if !ok {
		s.noteFailed(r, u, activity.ViaWeb, failPassword)
		return badRequest("密码不对")
	}
	return nil
}

func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.checkMyPassword(r, u, in.Password); err != nil {
		return err
	}
	if err := s.Auth.TOTPRemove(u.ID); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleRecovery(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.checkMyPassword(r, u, in.Password); err != nil {
		return err
	}
	if !s.Auth.HasTOTP(u.ID) {
		return badRequest("还没有开启两步验证")
	}
	codes, err := s.Auth.NewRecoveryCodes(u.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"recovery_codes": codes})
}

func (s *Server) handleMyPasskeyBegin(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	origin, host := s.origin(r)
	id, opts, err := s.Auth.PasskeyAddBegin(u, origin, host)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"ceremony": id, "options": opts})
}

func (s *Server) handleMyPasskeyFinish(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	origin, host := s.origin(r)
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	if len([]rune(name)) > 40 {
		return badRequest("名字最长 40 个字")
	}
	if name != "" {
		note(r).Targets = []string{name}
	}
	if err := s.Auth.PasskeyAddFinish(u, origin, host, q.Get("ceremony"), name, r.Body); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleMyPasskeyDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	pks, _ := s.Auth.ListPasskeys(u.ID)
	for _, k := range pks {
		if k.ID == r.PathValue("id") && k.Name != "" {
			note(r).Targets = []string{k.Name}
		}
	}
	if err := s.Auth.DeletePasskey(u.ID, r.PathValue("id")); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleAppPasswordCreate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Name     string   `json:"name"`
		Paths    []string `json:"paths"`
		ReadOnly bool     `json:"read_only"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := joinScopes(u, in.Paths)
	if err != nil {
		return err
	}
	plain, item, err := s.Auth.CreateAppPassword(u, in.Name, g, in.ReadOnly)
	if err != nil {
		return badRequest(err.Error())
	}
	item.Paths = stripAll(u, item.Paths)
	note(r).Targets = []string{item.Name}
	return writeJSON(w, map[string]any{"password": plain, "item": item})
}

func (s *Server) handleAppPasswordDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	apps, _ := s.Auth.ListAppPasswords(u.ID)
	for _, a := range apps {
		if a.ID == id {
			note(r).Targets = []string{a.Name}
		}
	}
	if err := s.Auth.DeleteAppPassword(u.ID, id); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleOIDCUnlink(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	note(r).Targets = []string{r.PathValue("id")}
	if err := s.Auth.OIDCUnlink(u.ID, r.PathValue("id")); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleGetProgress(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := access.Join(u, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	sec, ok := s.Personal.Progress(u.ID, g)
	if !ok {
		return writeJSON(w, map[string]any{"seconds": nil})
	}
	return writeJSON(w, map[string]any{"seconds": sec})
}

func (s *Server) handleSetProgress(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path    string  `json:"path"`
		Seconds float64 `json:"seconds"` // 视频、音频是秒，分页的文档是页码
		Total   float64 `json:"total"`   // 总长；不知道时不给
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := access.Join(u, in.Path)
	if err != nil {
		return err
	}
	if err := s.Personal.SetProgress(u.ID, g, in.Seconds, in.Total); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}
