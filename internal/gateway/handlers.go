package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/archive"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/trash"
	"github.com/tsienwan/lumibox/internal/vfs"
)

func contextBackground() context.Context { return context.Background() }

// ---- 启动信息、初始化、登录 ----

func (s *Server) handleBoot(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	site := s.Settings.Site()
	providers := []map[string]string{}
	for _, p := range s.Settings.OIDC().Providers {
		providers = append(providers, map[string]string{"id": p.ID, "name": p.Name})
	}
	_, host := s.origin(r)
	h, _, err := splitHost(host)
	if err != nil {
		h = host
	}
	out := map[string]any{
		"needs_setup": s.Auth.NeedsSetup(),
		"site":        map[string]any{"title": site.Title, "welcome": site.Welcome, "logo": s.Settings.LogoVersion()},
		"guest":       s.Settings.Guest().Enabled,
		"passkey":     h == "localhost" || !isIP(h),
		"oidc":        providers,
	}
	// 没登录的人看不到版本号，登录页不透露背后是什么程序。
	if u != nil {
		out["user"] = u
		out["avatar"] = s.Auth.AvatarVersion(u.ID)
		out["version"] = s.cfg.Version
		out["recent"] = s.Personal.RecentOn(u.ID)
		// 收藏一起给：侧栏和首页第一次画出来时就有，不用再等一次请求、读到了又把下面的内容推下去。读不出来时页面自己再读。
		if fs, err := s.favorites(r, u); err == nil {
			out["favorites"] = fs
		}
		if u.IsAdmin() {
			out["restore_pending"] = backupPending(s.cfg.DataDir)
			out["origins"] = s.origins(r)
			if l := s.proxies.list(); len(l) > 0 {
				out["untrusted_proxies"] = l
			}
		}
	}
	return writeJSON(w, out)
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in struct {
		Token    string `json:"token"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if _, err := s.Auth.Setup(in.Token, in.Name, in.Password); err != nil {
		return err
	}
	s.Log.Info("已创建管理员账号", "name", in.Name)
	tok, u, _, err := s.Auth.Login(r.Context(), in.Name, in.Password, s.clientIP(r), r.UserAgent(), true)
	if err != nil {
		return err
	}
	by(note(r), u)
	return s.replyLogin(w, r, tok, u, true)
}

func (s *Server) replyLogin(w http.ResponseWriter, r *http.Request, tok string, u *auth.User, persistent bool) error {
	http.SetCookie(w, s.sessionCookieFor(r, tok, persistent))
	return writeJSON(w, map[string]any{"user": u})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
		Remember bool   `json:"remember"` // 保持登录
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	tok, u, ticket, err := s.Auth.Login(r.Context(), in.Name, in.Password, s.clientIP(r), r.UserAgent(), in.Remember)
	if err != nil {
		if errors.Is(err, auth.ErrBadLogin) {
			s.loginFailed(r, activity.ViaWeb, failPassword, in.Name)
		}
		return err
	}
	by(note(r), u)
	if ticket != "" {
		note(r).Skip = true // 还差两步验证，登录完再记
		return writeJSON(w, map[string]string{"ticket": ticket})
	}
	return s.replyLogin(w, r, tok, u, in.Remember)
}

func (s *Server) handleLogin2FA(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	var in struct {
		Ticket string `json:"ticket"`
		Code   string `json:"code"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	tok, u, persistent, err := s.Auth.LoginSecondFactor(r.Context(), in.Ticket, in.Code, s.clientIP(r), r.UserAgent())
	if err != nil {
		if errors.Is(err, auth.ErrBadCode) {
			s.noteFailed(r, u, activity.ViaWeb, failCode)
		}
		return err
	}
	by(note(r), u)
	note(r).Detail = "totp"
	return s.replyLogin(w, r, tok, u, persistent)
}

func (s *Server) handlePasskeyBegin(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	origin, host := s.origin(r)
	id, opts, err := s.Auth.PasskeyLoginBegin(origin, host)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"ceremony": id, "options": opts})
}

func (s *Server) handlePasskeyFinish(w http.ResponseWriter, r *http.Request, _ *auth.User) error {
	origin, host := s.origin(r)
	remember := r.URL.Query().Get("remember") == "1"
	tok, u, err := s.Auth.PasskeyLoginFinish(r.Context(), origin, host, r.URL.Query().Get("ceremony"), s.clientIP(r), r.UserAgent(), remember, r.Body)
	if err != nil {
		if errors.Is(err, auth.ErrVerification) {
			s.noteFailed(r, nil, activity.ViaWeb, failPasskey)
		}
		return err
	}
	by(note(r), u)
	note(r).Detail = "passkey"
	return s.replyLogin(w, r, tok, u, remember)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	note(r).Skip = u == nil // 本来就没登录
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.Auth.Logout(c.Value)
	}
	http.SetCookie(w, s.cookie(r, "", -time.Second))
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 路径、权限、目录密码 ----

// userPath 把请求里的路径拼到用户根目录下，并判定权限。
func (s *Server) userPath(u *auth.User, p string, act access.Action) (string, error) {
	if u == nil {
		return "", access.ErrDenied
	}
	g, err := access.Join(u, p)
	if err != nil {
		return "", err
	}
	g = vfs.Clean(g)
	if act == access.List {
		if !s.Access.CanSee(u, g) {
			return "", access.ErrDenied
		}
		return g, nil
	}
	return g, s.Access.Decide(u, g, act)
}

// globalPath 判定一个从整个网盘算起的路径。在不在用户的根目录里也由 access.Decide 判定。
func (s *Server) globalPath(u *auth.User, p string, act access.Action) (string, error) {
	g, err := access.Join(&auth.User{Root: "/"}, p)
	if err != nil {
		return "", err
	}
	g = vfs.Clean(g)
	return g, s.Access.Decide(u, g, act)
}

// ---- 分享和收文件链接的路径 ----

// viewAll 报告管理员是不是在看所有人的（all=1）。这时路径从整个网盘算起，列出来和存回去都一样：
// 别人的目录不一定在他的根目录里，换不成他平时看到的路径。
func viewAll(r *http.Request, u *auth.User) bool {
	return u.IsAdmin() && r.URL.Query().Get("all") == "1"
}

// linkPath 把请求里的路径换成全局路径并判定权限，和 shownPath 相反：给出去的能原样交回来。
// old 是修改之前的全局路径。管理员改过根目录以后，它可能到了外面，显示的是从整个网盘算起的路径：
// 原样交回来时还是指它（照常按权限拒绝），不能再拼一层根目录，悄悄指到别处。
func (s *Server) linkPath(r *http.Request, u *auth.User, p string, act access.Action, old ...string) (string, error) {
	if viewAll(r, u) {
		return s.globalPath(u, p, act)
	}
	for _, g := range old {
		if p == access.Strip(u, g) {
			return g, s.Access.Decide(u, g, act)
		}
	}
	return s.userPath(u, p, act)
}

func shownPath(r *http.Request, u *auth.User, g string) string {
	if viewAll(r, u) {
		return g
	}
	return access.Strip(u, g)
}

// pwCookieName 按密码的哈希起名（每次设密码都不一样），不按路径：目录改了名，解锁过的不用再输一次。
func pwCookieName(hash string) string {
	h := sha256.Sum256([]byte(hash))
	return "lumibox_pw_" + hex.EncodeToString(h[:8])
}

// unlocked 报告某个设了密码的目录是否已经被这个浏览器解锁。改了密码之后旧的解锁自动失效。
func (s *Server) unlocked(r *http.Request, eff *meta.Effective) bool {
	return s.hasPassword(r, eff.PasswordHash) && (eff.AlsoHash == "" || s.hasPassword(r, eff.AlsoHash))
}

// hasPassword 报告这个浏览器有没有输过哈希是 hash 的目录密码。
func (s *Server) hasPassword(r *http.Request, hash string) bool {
	c, err := r.Cookie(pwCookieName(hash))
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
	return s.Signer.CheckMAC(sig, "unlock", hash, exp)
}

var errPasswordRequired = &apiError{http.StatusForbidden, "password_required", "这个目录需要密码"}

// checkPassword 检查目录密码。dir 是目录的全局路径（文件用它所在的目录）。管理员不受目录密码限制。
func (s *Server) checkPassword(r *http.Request, u *auth.User, dir string) error {
	// 加密库的空闲锁定对管理员也一样：防的是人走开后别人用这台电脑。
	if err := s.checkVault(r, dir, true); err != nil {
		return err
	}
	if u.IsAdmin() {
		return nil
	}
	eff := s.Meta.Resolve(dir)
	if eff.PasswordHash == "" || s.unlocked(r, eff) {
		return nil
	}
	return errPasswordRequired
}

// checkTree 检查一个文件或目录整棵子树上的目录密码：它自己所在的目录、它自己（目录时），以及下面每个设了密码的目录；
// 加密库的空闲锁定也一样，而且对管理员也管用（见 checkPassword）。
// 复制、移动、解压、分享会把整个目录带走，只查顶层的话，下面加了密码的目录就被绕过去了。
func (s *Server) checkTree(r *http.Request, u *auth.User, g string) error {
	for _, p := range append([]string{path.Dir(g), g}, s.FS.LocksUnder(g)...) {
		if err := s.checkVault(r, p, true); err != nil {
			return err
		}
	}
	if u.IsAdmin() {
		return nil
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return err
	}
	if err := s.checkPassword(r, u, g); err != nil {
		return err
	}
	for _, d := range s.Meta.LockedUnder(g) {
		if err := s.checkPassword(r, u, d); err != nil {
			return err
		}
	}
	return nil
}

var errSubtreeRules = &apiError{http.StatusForbidden, "forbidden", "这个目录下面有单独限制的子目录，不能整个改名、移动或删除，请联系管理员"}

// checkWhole 检查能不能把 g 整个改名、移动或删除：下面不能有更严的权限限制（见 access.Uniform），
// 设了密码的子目录要先解锁。others 是同一操作里还要核对的路径（例如改名后的新路径）。
func (s *Server) checkWhole(r *http.Request, u *auth.User, g string, others ...string) error {
	for _, p := range append([]string{g}, others...) {
		if !s.Access.Uniform(u, p) {
			return errSubtreeRules
		}
	}
	return s.checkTree(r, u, g)
}

func (s *Server) handleUnlock(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path     string `json:"path"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.userPath(u, in.Path, access.List)
	if err != nil {
		return err
	}
	eff := s.Meta.Resolve(g)
	hash := eff.PasswordHash
	if hash == "" {
		return writeJSON(w, map[string]bool{"ok": true})
	}
	if eff.AlsoHash != "" && s.hasPassword(r, hash) { // 要两个密码时一个一个来，页面会接着问下一个
		hash = eff.AlsoHash
	}
	ok, err := s.Auth.TryPassword(r.Context(), s.clientIP(r), hash, in.Password)
	if err != nil {
		return err
	}
	if !ok {
		s.noteFailed(r, u, activity.ViaWeb, failFolder, eff.PasswordPath)
		return &apiError{http.StatusForbidden, "bad_password", "密码不对"}
	}
	exp := strconv.FormatInt(time.Now().Add(7*24*time.Hour).Unix(), 10)
	http.SetCookie(w, &http.Cookie{Name: pwCookieName(hash), Value: exp + "." + s.Signer.MAC("unlock", hash, exp),
		Path: "/", HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode, MaxAge: 7 * 24 * 3600})
	return writeJSON(w, map[string]bool{"ok": true})
}

// ---- 列表 ----

type listItem struct {
	vfs.Item
	Sign string `json:"sign,omitempty"`
}

func subjectOf(u *auth.User) string {
	if u.IsGuest() {
		return "g"
	}
	return "u:" + strconv.FormatInt(u.ID, 10)
}

// sign 给全局路径 g 上的文件签下载地址，返回查询参数。u 是发起的人；他用的是限定了目录的 API 令牌时，
// 签名里带上这个范围：凭链接打开播放列表还能通到别的文件（见 servePlaylist），不带的话就跳出令牌的范围了。
func (s *Server) sign(u *auth.User, g string, ttl time.Duration) string {
	return s.Signer.Query(g, subjectOf(u), scopeOf(u, g), ttl)
}

// scopeOf 返回签名里要写的范围：一串目录，写成本人看到的路径，拿到链接的人不该知道他的根目录上面叫什么。
// 没有限定时返回空。除了播放列表，链接只通得到它自己，写上盖住它的那个目录就够了，不把别的目录名带出去。
func scopeOf(u *auth.User, g string) string {
	if u.Limit == nil {
		return ""
	}
	if auth.InScopes(u.Limit.Paths, vfs.Clean(u.Root)) {
		return "" // 限定的目录包住了整个根目录，等于没有限定
	}
	in := []string{}
	for _, p := range auth.ScopesIn(u.Root, u.Limit.Paths) {
		if isPlaylist(g) || auth.InScopes([]string{p}, g) {
			in = append(in, access.Strip(u, p))
		}
	}
	return auth.EncodeScopes(in)
}

// limitTo 把签名里的范围还原成签发时那样的限制。链接只能用来读，所以一律按只读。
func limitTo(u *auth.User, scope string) error {
	l := &auth.Limit{ReadOnly: true}
	for _, p := range auth.DecodeScopes(scope) {
		g, err := access.Join(u, p)
		if err != nil {
			return err
		}
		l.Paths = append(l.Paths, g)
	}
	u.Limit = l // 一个目录都没有时什么都打不开，不会放宽成全部目录
	return nil
}

func (s *Server) linkTTL() time.Duration {
	return time.Duration(s.Settings.Links().TTLHours) * time.Hour
}

var dirActions = []access.Action{access.Write, access.Rename, access.Move, access.Copy, access.Delete, access.Share, access.Offline, access.Archive, access.Read}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	g, err := s.userPath(u, q.Get("path"), access.List)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, g); err != nil {
		return err
	}
	listed := time.Now()
	items, missing, err := s.FS.ListPartial(r.Context(), g, q.Get("refresh") == "1")
	if errors.Is(err, vfs.ErrNotFound) {
		s.Personal.Gone(g)
	}
	if err != nil {
		return err
	}
	if missing == nil {
		s.Personal.Listed(g, items)
		if s.Settings.Index().AutoSync {
			s.Search.SyncDir(g, items, listed)
		}
	}
	vfs.SortItems(items)
	eff := s.Meta.Resolve(g)
	out := make([]listItem, 0, len(items))
	canRead := s.Access.Decide(u, g, access.Read) == nil
	ttl := s.linkTTL()
	for _, it := range items {
		child := path.Join(g, it.Name)
		if (!u.IsAdmin() && eff.Hidden(it.Name)) || s.FS.IsBacking(child) {
			continue
		}
		if !s.Access.CanSee(u, child) {
			continue
		}
		li := listItem{Item: it}
		if !it.IsDir && (canRead || s.Access.Decide(u, child, access.Read) == nil) {
			li.Sign = s.sign(u, child, ttl)
		}
		out = append(out, li)
	}
	return writeJSONz(w, r, map[string]any{"path": access.Strip(u, g), "items": out, "write": s.writable(u, g), "perms": s.permsAt(u, g), "meta": eff, "vault": s.vaultInfo(u, g),
		"delete": s.FS.ChildDeleteMode(g), "trash_days": s.Settings.Trash().Days})
}

// permsAt 返回在目录 g 里能做哪些动作。
func (s *Server) permsAt(u *auth.User, g string) []access.Action {
	perms := []access.Action{}
	for _, a := range dirActions {
		if s.Access.Decide(u, g, a) == nil {
			perms = append(perms, a)
		}
	}
	return perms
}

func (s *Server) writable(u *auth.User, g string) bool {
	return s.Access.Decide(u, g, access.Write) == nil && s.FS.Writable(g)
}

func (s *Server) handleStat(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.userPath(u, r.URL.Query().Get("path"), access.List)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return err
	}
	it, err := s.FS.Stat(r.Context(), g)
	if err != nil {
		return err
	}
	li := listItem{Item: it}
	if !it.IsDir && s.Access.Decide(u, g, access.Read) == nil {
		li.Sign = s.sign(u, g, s.linkTTL())
	}
	return writeJSON(w, li)
}

// ---- 写操作 ----

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := checkName(in.Name); err != nil {
		return err
	}
	g, err := s.userPath(u, in.Path, access.Write)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, g); err != nil {
		return err
	}
	it, err := s.FS.Mkdir(r.Context(), g, in.Name)
	if err != nil {
		return err
	}
	s.changed(path.Join(g, in.Name))
	note(r).Targets = []string{path.Join(g, in.Name)}
	return writeJSON(w, it)
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := checkName(in.Name); err != nil {
		return err
	}
	g, err := s.userPath(u, in.Path, access.Rename)
	if err != nil {
		return err
	}
	if err := s.checkWhole(r, u, g, path.Join(path.Dir(g), in.Name)); err != nil {
		return err
	}
	it, err := s.FS.Rename(r.Context(), g, in.Name)
	if err != nil {
		return err
	}
	s.changed(g)
	s.changed(path.Join(path.Dir(g), in.Name))
	note(r).Targets, note(r).Detail = []string{g}, in.Name
	return writeJSON(w, it)
}

func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Paths     []string `json:"paths"`
		Permanent bool     `json:"permanent"` // 不进回收站，直接彻底删除
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Paths) == 0 || len(in.Paths) > 1000 {
		return badRequest("一次最多删除 1000 项")
	}
	// 先全部判定权限，再动手，避免删到一半才发现没有权限。
	var targets []string
	for _, p := range in.Paths {
		g, err := s.userPath(u, p, access.Delete)
		if err != nil {
			return err
		}
		if err := s.checkWhole(r, u, g); err != nil {
			return err
		}
		targets = append(targets, g)
	}
	failed, trashed := []removeFailure{}, []int64{}
	e := note(r)
	for _, g := range targets {
		id, err := s.deletePath(r.Context(), u, g, in.Permanent)
		if err != nil {
			failed = append(failed, failureOf(u, g, err))
			continue
		}
		e.Targets = append(e.Targets, g)
		if id != 0 {
			trashed = append(trashed, id)
		}
	}
	noteDeleted(e, len(trashed))
	s.reportsDeleted(e.Targets)
	return writeJSON(w, map[string]any{"failed": failed, "trashed": trashed})
}

// removeFailure 是没有删掉的一项。
type removeFailure struct {
	Path  string `json:"path"`
	Error string `json:"error"`
	// Trash 表示是没能移进回收站：原来的文件没有动，可以改成彻底删除。
	Trash bool `json:"trash,omitempty"`
}

func failureOf(u *auth.User, g string, err error) removeFailure {
	var me *trash.MoveError
	return removeFailure{access.Strip(u, g), err.Error(), errors.As(err, &me)}
}

func checkName(n string) error {
	n = strings.TrimSpace(n)
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, "/\\\x00") {
		return badRequest("名字不合法")
	}
	if len(n) > 255 {
		return badRequest("名字太长")
	}
	return nil
}

// handleUpload 流式上传：请求体就是文件内容，目录和文件名放在查询参数里。
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	name := q.Get("name")
	if err := checkName(name); err != nil {
		return err
	}
	g, err := s.userPath(u, q.Get("dir"), access.Write)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, g); err != nil {
		return err
	}
	up := driver.Upload{Name: strings.TrimSpace(name), Size: r.ContentLength, Overwrite: q.Get("overwrite") == "1"}
	if up.Overwrite {
		if _, err := s.FS.Stat(r.Context(), path.Join(g, up.Name)); err == nil {
			if err := s.Access.Decide(u, path.Join(g, up.Name), access.Delete); err != nil {
				return err
			}
		}
	}
	if ms, err := strconv.ParseInt(q.Get("mtime"), 10, 64); err == nil && ms > 0 {
		up.ModTime = time.UnixMilli(ms)
	}
	r = s.carry(r, u, path.Join(g, up.Name))
	up.Reader = s.FS.Flow.FromClient(r.Context(), r.Body)
	it, err := s.FS.Put(r.Context(), g, up)
	if err != nil {
		return err
	}
	s.changed(path.Join(g, up.Name))
	note(r).Targets = []string{path.Join(g, up.Name)}
	return writeJSON(w, it)
}

// ---- 下载 ----

// requester 找出下载请求的身份：带签名时用签名里的主体（签名覆盖全局路径），否则用会话或访客。
// 返回全局路径；签名有效时跳过目录密码检查（签发时已经检查过）。签名里带着范围时，返回的用户有同样的限制（见 sign）。
func (s *Server) requester(r *http.Request, u *auth.User, userPath string) (*auth.User, string, bool, error) {
	q := r.URL.Query()
	if q.Get("s") != "" {
		subject := q.Get("u")
		var su *auth.User
		switch {
		case subject == "g":
			gs := s.Settings.Guest()
			if !gs.Enabled {
				return nil, "", false, access.ErrDenied
			}
			su = auth.Guest(gs.Root)
		case strings.HasPrefix(subject, "u:"):
			id, err := strconv.ParseInt(subject[2:], 10, 64)
			if err != nil {
				return nil, "", false, access.ErrDenied
			}
			if su, err = s.Auth.UserByID(id); err != nil || su.Disabled {
				return nil, "", false, access.ErrDenied
			}
		default:
			return nil, "", false, access.ErrDenied
		}
		g, err := access.Join(su, userPath)
		if err != nil {
			return nil, "", false, err
		}
		g = vfs.Clean(g)
		_, scope, err := s.Signer.Verify(g, q)
		if err != nil {
			return nil, "", false, err
		}
		if scope != "" {
			if err := limitTo(su, scope); err != nil {
				return nil, "", false, err
			}
		}
		return su, g, true, nil
	}
	if u == nil {
		return nil, "", false, &apiError{http.StatusUnauthorized, "unauthorized", "没有登录或登录已过期"}
	}
	g, err := access.Join(u, userPath)
	if err != nil {
		return nil, "", false, err
	}
	return u, vfs.Clean(g), false, nil
}

// embedded 判断请求是不是本站页面里嵌入加载的（图片、音视频、预览器用 fetch 取内容、内嵌框架）。
// 页面的内容安全策略只允许从本站加载这些内容，跳到网盘或对象存储的地址会被浏览器拦下，
// 所以这类请求改由服务器代理；地址栏打开、新标签打开和下载（Sec-Fetch-Dest 是 document 或没有）照旧跳转。
// 只认同源的请求，免得别的网站嵌入签名链接时让本站替它代理流量。
func embedded(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "", "document":
		return false
	}
	return true
}

// handleDownload 下载：能 302 的跳到直链，不能的（或要求代理的）由服务器代理（支持 Range）。
func (s *Server) handleDownload(forceProxy bool) handler {
	return func(w http.ResponseWriter, r *http.Request, u *auth.User) error {
		ru, g, signed, err := s.requester(r, u, "/"+r.PathValue("path"))
		if err != nil {
			return err
		}
		if err := s.Access.Decide(ru, g, access.Read); err != nil {
			return err
		}
		if !signed {
			if err := s.checkPassword(r, ru, path.Dir(g)); err != nil {
				return err
			}
		}
		attach := r.URL.Query().Get("download") == "1"
		if isPlaylist(g) && !attach && r.Method == http.MethodGet {
			return s.servePlaylist(w, r, ru, g)
		}
		return s.serveFile(w, s.carry(r, ru, g), g, forceProxy, attach)
	}
}

// serveFile 把全局路径 g 上的文件发给客户端。
func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, g string, forceProxy, attach bool) error {
	if !attach && embedded(r) {
		forceProxy = true
	}
	op, err := s.FS.Open(r.Context(), g, driver.OpenOptions{Redirect: !forceProxy, ClientIP: s.clientIP(r), UserAgent: r.UserAgent()})
	if err != nil {
		return err
	}
	l := op.Link
	if l.Closer != nil {
		defer l.Closer.Close()
	}
	if !forceProxy && !op.ProxyOnly && l.URL != "" {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, l.URL, http.StatusFound)
		return nil
	}
	rr := l.Reader
	if rr == nil {
		rr = s.FS.HTTPRangeReader(g, l.URL, l.Header)
	}
	size := l.Size
	if size <= 0 {
		if it, err := s.FS.Stat(r.Context(), g); err == nil {
			size = it.Size
		}
	}
	s.serveRange(w, r, op.Name, l.ModTime, size, rr, attach)
	return nil
}

// serveRange 把 rr 里的内容发给客户端，支持 Range。r 要先标上来历（见 carry）。
func (s *Server) serveRange(w http.ResponseWriter, r *http.Request, name string, mtime time.Time, size int64, rr driver.RangeReader, attach bool) {
	ctype, disp := contentType(name, attach)
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Disposition", disp+"; filename*=UTF-8''"+url.PathEscape(name))
	// 用户上传的内容在本站域名下打开：一律放进沙箱，脚本拿不到本站的任何东西。
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Accept-Ranges", "bytes")
	rs := &rangeSeeker{ctx: r.Context(), rr: rr, size: size, meter: s.FS.Flow}
	// 单段请求由 ServeContent 校验 If-Range、裁剪越界后再写入响应头。
	// 多段请求另起协程读文件，不能在那边读取仍然可能变化的响应头。
	if span := r.Header.Get("Range"); span != "" && !strings.Contains(span, ",") {
		rs.single = h
	}
	defer rs.Close()
	http.ServeContent(w, r, "", mtime, rs)
}

// contentType 决定响应类型和打开方式：只有图片、音视频、PDF、纯文本可以在浏览器里直接打开，其余一律下载。
func contentType(name string, attach bool) (string, string) {
	ct := mime.TypeByExtension(strings.ToLower(path.Ext(name)))
	if ct == "" {
		ct = "application/octet-stream"
	}
	base, _, _ := strings.Cut(ct, ";")
	inline := false
	switch {
	case base == "image/svg+xml":
		// SVG 能带脚本，当作下载。
	case strings.HasPrefix(base, "image/"), strings.HasPrefix(base, "video/"), strings.HasPrefix(base, "audio/"), base == "application/pdf":
		inline = true
	case strings.HasPrefix(base, "text/") && base != "text/html" && base != "text/xml":
		inline = true
		ct = "text/plain; charset=utf-8"
	}
	if base == "text/html" || base == "text/xml" || base == "image/svg+xml" || base == "application/xhtml+xml" {
		ct = "application/octet-stream"
	}
	if attach || !inline {
		return ct, "attachment"
	}
	return ct, "inline"
}

// rangeSeeker 把 RangeReader 适配成 io.ReadSeeker，交给 http.ServeContent 处理条件请求和 Range。
type rangeSeeker struct {
	ctx    context.Context
	rr     driver.RangeReader
	size   int64
	single http.Header
	meter  *flow.Meter
	off    int64
	cur    io.ReadCloser
	body   io.Reader // cur 包上限速
}

func (s *rangeSeeker) Read(p []byte) (int, error) {
	if s.off >= s.size {
		return 0, io.EOF
	}
	if s.cur == nil {
		// 把实际要发的长度传给网盘，避免播放器只探测开头两个字节也触发多路预取。
		length := int64(-1)
		if s.single.Get("Content-Range") != "" {
			if n, err := strconv.ParseInt(s.single.Get("Content-Length"), 10, 64); err == nil && n > 0 && n <= s.size-s.off {
				length = n
			}
		}
		rc, err := s.rr.ReadRange(s.ctx, s.off, length)
		if err != nil {
			return 0, err
		}
		s.cur, s.body = rc, s.meter.ToClient(s.ctx, rc)
	}
	n, err := s.body.Read(p)
	s.off += int64(n)
	return n, err
}

func (s *rangeSeeker) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = s.off + offset
	case io.SeekEnd:
		abs = s.size + offset
	}
	if abs < 0 {
		return 0, errors.New("位置不能是负数")
	}
	if abs != s.off && s.cur != nil {
		s.cur.Close()
		s.cur = nil
	}
	s.off = abs
	return abs, nil
}

func (s *rangeSeeker) Close() error {
	if s.cur != nil {
		return s.cur.Close()
	}
	return nil
}

// ---- 压缩包 ----

func (s *Server) handleArchiveList(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	g, err := s.userPath(u, r.URL.Query().Get("path"), access.Read)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, path.Dir(g)); err != nil {
		return err
	}
	if !archive.Supported(g) {
		return archive.ErrUnsupported
	}
	rr, size, done, err := s.FS.RangeReaderFor(r.Context(), g)
	if err != nil {
		return err
	}
	defer done()
	entries, free, err := archive.List(r.Context(), rr, size, path.Base(g))
	if err != nil {
		return err
	}
	defer free()
	return writeEntries(w, entries)
}

// writeEntries 一项一项地写。最多有十万项，整个编码好再发要另占几十到几百 MB，几个人同时打开就放不下了。
func writeEntries(w http.ResponseWriter, entries []archive.Entry) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	bw := bufio.NewWriter(w)
	enc := json.NewEncoder(bw)
	bw.WriteString(`{"entries":[`)
	for i := range entries {
		if i > 0 {
			bw.WriteByte(',')
		}
		if err := enc.Encode(&entries[i]); err != nil {
			return err
		}
	}
	bw.WriteString("]}\n")
	return bw.Flush()
}

func (s *Server) handleArchiveEntry(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	ru, g, signed, err := s.requester(r, u, "/"+r.PathValue("path"))
	if err != nil {
		return err
	}
	if err := s.Access.Decide(ru, g, access.Read); err != nil {
		return err
	}
	if !signed {
		if err := s.checkPassword(r, ru, path.Dir(g)); err != nil {
			return err
		}
	}
	inner := r.URL.Query().Get("inner")
	r = s.carry(r, ru, g)
	rr, size, done, err := s.FS.RangeReaderFor(r.Context(), g)
	if err != nil {
		return err
	}
	defer done()
	if r.URL.Query().Get("pages") == "1" {
		return s.sendComic(w, r, rr, size, g)
	}
	rc, esize, err := archive.Open(r.Context(), rr, size, path.Base(g), inner)
	if err != nil {
		return err
	}
	defer rc.Close()
	ctype, disp := contentType(path.Base(inner), r.URL.Query().Get("download") == "1")
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Disposition", disp+"; filename*=UTF-8''"+url.PathEscape(path.Base(inner)))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'self'")
	h.Set("Content-Length", strconv.FormatInt(esize, 10))
	if r.Method == http.MethodHead {
		return nil
	}
	io.Copy(w, s.FS.Flow.ToClient(r.Context(), rc))
	return nil
}

// sendComic 把只能从头顺序读的漫画压缩包一遍读完，图片依次发出去（格式见 archive.ComicPages）。
func (s *Server) sendComic(w http.ResponseWriter, r *http.Request, rr driver.RangeReader, size int64, g string) error {
	if !archive.IsComic(g) {
		return archive.ErrUnsupported
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return nil
	}
	cw := &countWriter{w: w}
	err := archive.ComicPages(r.Context(), rr, size, cw)
	if err != nil && cw.n > 0 {
		// 已经发出去一部分，不能再换成错误回复；断开连接，对方就知道没有收全。
		s.Log.Warn("读漫画中断", "path", g, "error", err)
		panic(http.ErrAbortHandler)
	}
	return err
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
}

// ---- 任务类操作 ----

func (s *Server) submitCopy(w http.ResponseWriter, r *http.Request, u *auth.User, move bool) error {
	var in struct {
		Src      []string `json:"src"`
		Dst      string   `json:"dst"`
		Conflict string   `json:"conflict"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if len(in.Src) == 0 || len(in.Src) > 1000 {
		return badRequest("一次最多 1000 项")
	}
	act := access.Copy
	kind := transfer.KindCopy
	if move {
		act, kind = access.Move, transfer.KindMove
	}
	dst, err := s.userPath(u, in.Dst, access.Write)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, dst); err != nil {
		return err
	}
	var src []string
	for _, p := range in.Src {
		g, err := s.userPath(u, p, act)
		if err != nil {
			return err
		}
		if err := s.checkTree(r, u, g); err != nil {
			return err
		}
		src = append(src, g)
	}
	switch in.Conflict {
	case transfer.ConflictSkip, transfer.ConflictOverwrite, transfer.ConflictRename:
	default:
		in.Conflict = transfer.ConflictSkip
	}
	title := path.Base(src[0])
	if len(src) > 1 {
		title += " 等 " + strconv.Itoa(len(src)) + " 项"
	}
	title += " → " + access.Strip(u, dst)
	note(r).Targets, note(r).Detail = src, dst
	id, err := s.Tasks.Submit(kind, u.ID, title, transfer.CopyParams{V: 1, Src: src, Dst: dst, Conflict: in.Conflict})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"task": id})
}

func (s *Server) handleCopy(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.submitCopy(w, r, u, false)
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	return s.submitCopy(w, r, u, true)
}

func (s *Server) handleBatchRename(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Dir   string            `json:"dir"`
		Pairs []transfer.Rename `json:"pairs"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	total := len(in.Pairs)
	for _, p := range in.Pairs {
		total += len(p.Inside)
	}
	if len(in.Pairs) == 0 || total > 10000 {
		return badRequest("一次最多 10000 项")
	}
	g, err := s.userPath(u, in.Dir, access.Rename)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, g); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range in.Pairs {
		if err := checkName(p.From); err != nil {
			return err
		}
		if err := checkName(p.To); err != nil {
			return err
		}
		if err := s.checkInside(u, path.Join(g, p.From), p.Inside); err != nil {
			return err
		}
		if err := s.checkWhole(r, u, path.Join(g, p.From), path.Join(g, p.To)); err != nil {
			return err
		}
		if seen[p.To] {
			return badRequest("新名字有重复：" + p.To)
		}
		seen[p.To] = true
	}
	note(r).Targets, note(r).N = []string{g}, len(in.Pairs)
	id, err := s.Tasks.Submit(transfer.KindRename, u.ID, "批量重命名 "+strconv.Itoa(len(in.Pairs))+" 项（"+access.Strip(u, g)+"）",
		transfer.RenameParams{V: 1, Dir: g, Pairs: in.Pairs})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"task": id})
}

// checkInside 检查一个文件夹里面跟着改的名字：路径只能在文件夹里面，新名字还在原来那一层，每一项都要能改名。
func (s *Server) checkInside(u *auth.User, dir string, inside []vfs.Inner) error {
	from, to := map[string]bool{}, map[string]bool{}
	for _, in := range inside {
		for _, n := range strings.Split(in.From, "/") {
			if err := checkName(n); err != nil {
				return err
			}
		}
		if err := checkName(in.To); err != nil {
			return err
		}
		now := path.Join(path.Dir(in.From), strings.TrimSpace(in.To))
		if from[in.From] || to[now] {
			return badRequest("新名字有重复：" + now)
		}
		from[in.From], to[now] = true, true
		if err := s.Access.Decide(u, path.Join(dir, in.From), access.Rename); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) handleDecompress(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path     string `json:"path"`
		Dst      string `json:"dst"`
		NewDir   bool   `json:"new_dir"`
		Conflict string `json:"conflict"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	src, err := s.userPath(u, in.Path, access.Archive)
	if err != nil {
		return err
	}
	if !archive.Supported(src) {
		return archive.ErrUnsupported
	}
	if err := s.checkPassword(r, u, path.Dir(src)); err != nil {
		return err
	}
	dst, err := s.userPath(u, in.Dst, access.Write)
	if err != nil {
		return err
	}
	if err := s.checkPassword(r, u, dst); err != nil {
		return err
	}
	note(r).Targets, note(r).Detail = []string{src}, dst
	id, err := s.Tasks.Submit(transfer.KindDecompress, u.ID, "解压 "+path.Base(src)+" → "+access.Strip(u, dst),
		transfer.DecompressParams{V: 1, Archive: src, Dst: dst, NewDir: in.NewDir, Conflict: in.Conflict})
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"task": id})
}
