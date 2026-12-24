package gateway

import (
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/vfs"
)

type shareView struct {
	*share.Share
	Valid bool `json:"valid"`
}

func (s *Server) viewShare(r *http.Request, u *auth.User, sh *share.Share) shareView {
	v := shareView{sh, s.shareUsable(sh)} // 先按全局路径看权限，再换成给他看的
	shown := make([]string, len(sh.Paths))
	for i, p := range sh.Paths {
		shown[i] = shownPath(r, u, p)
	}
	sh.Paths = shown
	return v
}

// shareUsable 校验分享现在能不能用：分享本身有效、创建者还在且有分享权限、每个路径创建者仍然能读。
func (s *Server) shareUsable(sh *share.Share) bool {
	return sh.Valid() && s.shareCreator(sh) != nil
}

// shareCreator 返回分享的创建者；创建者不在了、被停用，或者对某个分享路径没了分享或读取权限时返回 nil。
func (s *Server) shareCreator(sh *share.Share) *auth.User {
	u, err := s.Auth.UserByID(sh.CreatorID)
	if err != nil || u.Disabled {
		return nil
	}
	for _, p := range sh.Paths {
		if s.Access.Decide(u, p, access.Share) != nil || s.Access.Decide(u, p, access.Read) != nil {
			return nil
		}
	}
	return u
}

// shareResolve 把分享里的相对路径换成全局路径，并按创建者的权限重新判定：
// 分享只是把创建者自己能读的东西给别人看，分享目录下面创建者不能读的子目录和文件（禁止规则、按组限定的存储）一律当作不存在。
func (s *Server) shareResolve(sh *share.Share, rel string) (string, error) {
	g, err := sh.Resolve(rel)
	if err != nil || g == "" {
		return g, err
	}
	u := s.shareCreator(sh)
	if u == nil || s.Access.Decide(u, g, access.Read) != nil {
		return "", share.ErrNotFound
	}
	return g, nil
}

func (s *Server) handleShares(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	creator := u.ID
	if viewAll(r, u) {
		creator = 0
	}
	list, err := s.Shares.List(creator)
	if err != nil {
		return err
	}
	out := []shareView{}
	for _, sh := range list {
		if !sharesAllowed(u, sh) {
			continue
		}
		out = append(out, s.viewShare(r, u, sh))
	}
	return writeJSON(w, out)
}

// shareInput 读出并核对请求里的分享；修改时 old 是原来的路径（见 linkPath）。
func (s *Server) shareInput(r *http.Request, u *auth.User, old ...string) (share.Input, error) {
	var in share.Input
	if err := readJSON(r, &in); err != nil {
		return in, err
	}
	if in.ID != "" && !u.IsAdmin() {
		// 自定义编号需要对根目录有分享权限之外的额外信任；第一版只给管理员。
		return in, badRequest("只有管理员可以自定义分享编号")
	}
	for i, p := range in.Paths {
		g, err := s.linkPath(r, u, p, access.Share, old...)
		if err != nil {
			return in, err
		}
		if err := s.Access.Decide(u, g, access.Read); err != nil {
			return in, err
		}
		// 分享出去的人不用输目录密码：创建者自己得先解锁分享范围里所有设了密码的目录。
		if err := s.checkTree(r, u, g); err != nil {
			return in, err
		}
		in.Paths[i] = g
	}
	if in.MaxAccess < 0 || in.ExpiresAt < 0 {
		return in, badRequest("有效期或次数不对")
	}
	return in, nil
}

func (s *Server) handleShareCreate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	in, err := s.shareInput(r, u)
	if err != nil {
		return err
	}
	sh, err := s.Shares.Create(u.ID, in, s.Auth.Hasher(r.Context(), u.ID))
	if err != nil {
		return err
	}
	note(r).Targets = sh.Paths // 编号就是分享链接，不记
	return writeJSON(w, s.viewShare(r, u, sh))
}

func (s *Server) ownShare(u *auth.User, id string) (*share.Share, error) {
	sh, err := s.Shares.Get(id)
	if err != nil {
		return nil, err
	}
	if sh.CreatorID != u.ID && !u.IsAdmin() || !sharesAllowed(u, sh) {
		return nil, share.ErrNotFound
	}
	return sh, nil
}

// sharesAllowed 报告分享的每个路径是否都在 API 令牌限定的目录里（不是令牌时总是 true）。
func sharesAllowed(u *auth.User, sh *share.Share) bool {
	for _, p := range sh.Paths {
		if !u.Allows(p) {
			return false
		}
	}
	return true
}

func (s *Server) handleShareUpdate(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	sh, err := s.ownShare(u, r.PathValue("id"))
	if err != nil {
		return err
	}
	in, err := s.shareInput(r, u, sh.Paths...)
	if err != nil {
		return err
	}
	sh, err = s.Shares.Update(r.PathValue("id"), in, s.Auth.Hasher(r.Context(), u.ID))
	if err != nil {
		return err
	}
	note(r).Targets = sh.Paths
	return writeJSON(w, s.viewShare(r, u, sh))
}

func (s *Server) handleShareDelete(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	sh, err := s.ownShare(u, r.PathValue("id"))
	if err != nil {
		return err
	}
	note(r).Targets = sh.Paths
	if err := s.Shares.Delete(r.PathValue("id")); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 公开的分享访问 ----

const passShare = "share"

// passCookie 记着浏览器输对过哪个链接的密码。kind 是链接的种类：passShare 或 passReceive。
func passCookie(kind, id string) string { return "lumibox_" + kind + "_" + id }

// loadShare 取出公开访问的分享并记一次访问（同一地址 30 分钟内只计一次，次数用完后新的访问者被拒绝）。
func (s *Server) loadShare(r *http.Request) (*share.Share, error) {
	sh, err := s.Shares.Get(r.PathValue("id"))
	if err != nil || !sh.Open() || s.shareCreator(sh) == nil {
		return nil, share.ErrNotFound
	}
	if err := s.Shares.Visit(sh.ID, s.clientIP(r)); err != nil {
		return nil, share.ErrNotFound
	}
	return sh, nil
}

func (s *Server) shareUnlocked(r *http.Request, sh *share.Share) bool {
	return s.passed(r, passShare, sh.ID, sh.PasswordHash())
}

// passed 报告这个浏览器是不是输对过链接的密码（没设密码时总是 true）。改了密码之后旧的自动失效。
func (s *Server) passed(r *http.Request, kind, id, hash string) bool {
	if hash == "" {
		return true
	}
	c, err := r.Cookie(passCookie(kind, id))
	if err != nil {
		return false
	}
	exp, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	e, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || time.Now().Unix() > e {
		return false
	}
	return s.Signer.CheckMAC(sig, kind, id, hash, exp)
}

// enterPass 核对请求里的密码，对了就在浏览器里记 24 小时；猜错的按地址限速并写进操作记录。
func (s *Server) enterPass(w http.ResponseWriter, r *http.Request, kind, fail, id, hash string, targets ...string) error {
	var in struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ok, err := s.Auth.TryPassword(r.Context(), s.clientIP(r), hash, in.Password)
	if err != nil {
		return err
	}
	if !ok {
		s.noteFailed(r, nil, activity.ViaShare, fail, targets...)
		return &apiError{http.StatusForbidden, "bad_password", "密码不对"}
	}
	exp := strconv.FormatInt(time.Now().Add(24*time.Hour).Unix(), 10)
	http.SetCookie(w, &http.Cookie{Name: passCookie(kind, id), Value: exp + "." + s.Signer.MAC(kind, id, hash, exp),
		Path: "/", HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode, MaxAge: 24 * 3600})
	return writeJSON(w, map[string]bool{"ok": true})
}

var errShareLocked = &apiError{http.StatusForbidden, "password_required", "这个分享需要密码"}

func (s *Server) handleShareInfo(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	sh, err := s.loadShare(r)
	if err != nil {
		return err
	}
	title := path.Base(sh.Paths[0])
	if len(sh.Paths) > 1 {
		title += " 等 " + strconv.Itoa(len(sh.Paths)) + " 项"
	}
	return writeJSON(w, map[string]any{
		"id": sh.ID, "has_password": sh.HasPassword, "unlocked": s.shareUnlocked(r, sh), "expires_at": sh.ExpiresAt,
		"allow_download": sh.AllowDownload, "allow_preview": sh.AllowPreview, "creator": sh.Creator, "title": title,
	})
}

func (s *Server) handleShareUnlock(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	sh, err := s.loadShare(r)
	if err != nil {
		return err
	}
	return s.enterPass(w, r, passShare, failShare, sh.ID, sh.PasswordHash(), sh.Paths...)
}

func (s *Server) handleShareList(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	sh, err := s.loadShare(r)
	if err != nil {
		return err
	}
	if !s.shareUnlocked(r, sh) {
		return errShareLocked
	}
	rel := vfs.Clean(r.URL.Query().Get("path"))
	g, err := s.shareResolve(sh, rel)
	if err != nil {
		return err
	}
	var items []vfs.Item
	readme := ""
	if g == "" {
		for _, p := range sh.Paths {
			it, err := s.FS.Stat(r.Context(), p)
			if err != nil {
				continue
			}
			it.Name = path.Base(p)
			items = append(items, it)
		}
	} else {
		it, err := s.FS.Stat(r.Context(), g)
		if err != nil {
			return err
		}
		if !it.IsDir {
			it.Name = path.Base(g)
			items = []vfs.Item{it}
		} else {
			if items, err = s.FS.List(r.Context(), g, false); err != nil {
				return err
			}
			eff := s.Meta.Resolve(g)
			readme = eff.Readme
			creator := s.shareCreator(sh)
			kept := items[:0]
			for _, it := range items {
				if !eff.Hidden(it.Name) && !s.FS.IsBacking(path.Join(g, it.Name)) && creator != nil && s.Access.Decide(creator, path.Join(g, it.Name), access.Read) == nil {
					kept = append(kept, it)
				}
			}
			items = kept
		}
	}
	vfs.SortItems(items)
	if items == nil {
		items = []vfs.Item{}
	}
	return writeJSONz(w, r, map[string]any{"path": rel, "items": items, "readme": readme})
}

func (s *Server) handleShareDownload(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	sh, err := s.loadShare(r)
	if err != nil {
		return err
	}
	if !s.shareUnlocked(r, sh) {
		return errShareLocked
	}
	attach := r.URL.Query().Get("download") == "1"
	if attach && !sh.AllowDownload || !attach && !sh.AllowPreview && !sh.AllowDownload {
		return &apiError{http.StatusForbidden, "forbidden", "这个分享不允许下载"}
	}
	if !attach && !sh.AllowPreview {
		attach = true
	}
	g, err := s.shareResolve(sh, "/"+r.PathValue("path"))
	if err != nil || g == "" {
		return share.ErrNotFound
	}
	// 翻看图片时底下那一排小图：发缩略图，不发原图，也不算看过。
	if !attach && r.URL.Query().Get("thumb") == "1" {
		return s.serveThumb(w, s.carryShare(r, sh.CreatorID, g), g)
	}
	if r.Method == http.MethodGet {
		action := share.Viewed
		if attach {
			action = share.Downloaded
		}
		w = &onServed{ResponseWriter: w, do: func() {
			if err := s.Shares.Log(sh.ID, s.clientIP(r), action, vfs.Clean("/"+r.PathValue("path"))); err != nil {
				s.Log.Warn("分享的访问记录没写进去", "err", err)
			}
		}}
	}
	return s.serveFile(w, s.carryShare(r, sh.CreatorID, g), g, sh.Proxy, attach)
}

// onServed 在真的开始发文件（或者跳转到直链）时调用一次 do；出错的不算。
type onServed struct {
	http.ResponseWriter
	do func()
}

func (o *onServed) WriteHeader(code int) {
	if do := o.do; do != nil && code < 400 {
		o.do = nil
		do()
	}
	o.ResponseWriter.WriteHeader(code)
}

func (o *onServed) Unwrap() http.ResponseWriter { return o.ResponseWriter }

// handleShareVisits 返回一个分享的访问记录和每天的合计，只有创建的人和管理员能看。
func (s *Server) handleShareVisits(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	sh, err := s.ownShare(u, r.PathValue("id"))
	if err != nil {
		return err
	}
	list, days, err := s.Shares.Visits(sh.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"items": list, "days": days, "today": time.Now().Format(time.DateOnly), "keep": s.Settings.Activity().Days})
}
