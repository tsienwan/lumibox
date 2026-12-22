package gateway

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/settings"
)

// 头像：只接受当前用户给自己设置；读取要求登录。返回的一律是服务器重新编码过的 PNG。

func (s *Server) handleAvatarSet(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return badRequest("图片太大了，请换一张小一点的（不超过 1 MiB）")
	}
	at, err := s.Auth.SetAvatar(u.ID, raw)
	if err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]int64{"avatar": at})
}

func (s *Server) handleAvatarDelete(w http.ResponseWriter, _ *http.Request, u *auth.User) error {
	if err := s.Auth.DeleteAvatar(u.ID); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleAvatarGet(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return &apiError{http.StatusNotFound, "not_found", "没有头像"}
	}
	data, _, err := s.Auth.Avatar(id)
	if errors.Is(err, auth.ErrNoAvatar) {
		return &apiError{http.StatusNotFound, "not_found", "没有头像"}
	}
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	// 地址里带着版本号（?v=更新时间），换头像后地址会变，可以放心缓存。
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	_, err = w.Write(data)
	return err
}

// 站点标志：只有管理员能改；读取不要求登录（登录页、浏览器标签图标都要用），没设置时 404，界面用默认标志。

func (s *Server) handleLogoSet(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return badRequest("图片太大了，请换一张小一点的（不超过 1 MiB）")
	}
	at, err := s.Settings.SetLogo(raw)
	if err != nil {
		return badRequest(err.Error())
	}
	note(r).Targets = []string{"logo"}
	return writeJSON(w, map[string]int64{"logo": at})
}

func (s *Server) handleLogoDelete(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	note(r).Targets = []string{"logo"}
	if err := s.Settings.DeleteLogo(); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleLogoGet(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	data, at, err := s.Settings.Logo()
	if errors.Is(err, settings.ErrNoLogo) {
		return &apiError{http.StatusNotFound, "not_found", "没有设置站点标志"}
	}
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	// 地址里带着当前版本号（?v=更新时间）时可以一直缓存，换标志后地址会变；不带或带着旧版本号的不缓存。
	if r.URL.Query().Get("v") == strconv.FormatInt(at, 36) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	_, err = w.Write(data)
	return err
}
