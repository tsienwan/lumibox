package gateway

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
)

// 加密库的空闲锁定。
//
// 设了“空闲自动锁定”的加密层，在网页上要先用登录密码解锁才能看；一段时间没有访问就自动锁上，
// 防止人走开时别人在这台电脑上翻看。解锁状态只放在内存里，按“登录会话 + 存储”记，重启服务就全部锁上。
//
// 只管网页登录会话发出的请求。这些不受影响：
//   - 已经开始的上传（分片只在开始时检查）、下载和播放中已经建立的连接、后台任务；
//   - API 令牌和 MCP（AI 用的就是它们）、WebDAV、签名链接。
type vaultLocks struct {
	mu   sync.Mutex
	seen map[string]time.Time // 会话+存储 → 最近一次访问
}

var errVaultLocked = &apiError{http.StatusForbidden, "vault_locked", "加密库已锁定，请验证身份后解锁"}

// vaultSubject 返回这个请求在锁定上的身份：网页会话的固定编号（令牌轮换后不变）；不受锁定约束的请求（API 令牌）返回 ok=false。
// 访客没有会话，返回空字符串：永远是锁着的。
func vaultSubject(r *http.Request) (string, bool) {
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return "", false
	}
	if i := sessionOf(r); i != nil {
		return i.ID, true
	}
	return "", true
}

func vaultKey(sub string, id int64) string { return sub + "|" + strconv.FormatInt(id, 10) }

// checkVault 检查 g 所在的加密库对这个请求是否开着；开着时顺便记下这次访问（touch），重新计算空闲时间。
func (s *Server) checkVault(r *http.Request, g string, touch bool) error {
	id, _, after := s.FS.LockOf(g)
	if after <= 0 {
		return nil
	}
	sub, ok := vaultSubject(r)
	if !ok {
		return nil
	}
	if sub == "" {
		return errVaultLocked
	}
	v := &s.vaults
	v.mu.Lock()
	defer v.mu.Unlock()
	k := vaultKey(sub, id)
	last, ok := v.seen[k]
	now := time.Now()
	if !ok || now.Sub(last) > after {
		delete(v.seen, k)
		return errVaultLocked
	}
	if touch {
		v.seen[k] = now
	}
	return nil
}

func (s *Server) handleVaultUnlock(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	// 验证方式见 verifyIdentity。
	var in struct {
		Path string `json:"path"`
		identityProof
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.userPath(u, in.Path, access.List)
	if err != nil {
		return err
	}
	id, _, after := s.FS.LockOf(g)
	sub, _ := vaultSubject(r)
	if after <= 0 || sub == "" {
		return writeJSON(w, map[string]bool{"ok": true})
	}
	if err := s.verifyIdentity(r, u, in.identityProof); err != nil {
		return err
	}
	// 刚验证过身份，接下来一小段时间里做敏感操作不用再验证。
	s.Auth.MarkVerified(sub)
	v := &s.vaults
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[string]time.Time{}
	}
	// 顺手清掉早就过期的记录，免得一直攒着。
	now := time.Now()
	for k, t := range v.seen {
		if now.Sub(t) > 24*time.Hour {
			delete(v.seen, k)
		}
	}
	v.seen[vaultKey(sub, id)] = now
	return writeJSON(w, map[string]bool{"ok": true})
}

// handleVaultPasskey 开始用 Passkey 解锁：返回给浏览器的验证选项，只认这个用户名下的 Passkey。
// 浏览器验证完把结果连同 ceremony 交给 /vault/unlock。
func (s *Server) handleVaultPasskey(w http.ResponseWriter, r *http.Request, u *auth.User) error {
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

// handleVaultLock 立即锁上：页面上空闲到时、或者用户点“锁定”时调用。path 为空时锁上这个会话打开的所有加密库。
func (s *Server) handleVaultLock(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	sub, ok := vaultSubject(r)
	if !ok || sub == "" {
		return writeJSON(w, map[string]bool{"ok": true})
	}
	v := &s.vaults
	v.mu.Lock()
	defer v.mu.Unlock()
	if in.Path == "" {
		for k := range v.seen {
			if strings.HasPrefix(k, sub+"|") {
				delete(v.seen, k)
			}
		}
		return writeJSON(w, map[string]bool{"ok": true})
	}
	g, err := access.Join(u, in.Path)
	if err != nil {
		return err
	}
	if id, _, after := s.FS.LockOf(g); after > 0 {
		delete(v.seen, vaultKey(sub, id))
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// vaultInfo 是列目录时告诉页面的锁定信息：所在加密库的路径和空闲多久锁定，页面据此倒计时。
func (s *Server) vaultInfo(u *auth.User, g string) any {
	_, mp, after := s.FS.LockOf(g)
	if after <= 0 {
		return nil
	}
	return map[string]any{"path": lockedAt(u, mp), "lock_after": int(after / time.Second)}
}

// lockedAt 把锁着的地方（加密库的挂载位置、设了密码的目录）换成 u 看到的路径。它可能在 u 的根目录上面，
// 对他来说就是整个根目录：返回 /，不露出上面叫什么。
func lockedAt(u *auth.User, g string) string {
	if auth.InScopes([]string{g}, u.Root) {
		return "/"
	}
	return access.Strip(u, g)
}

// handleVaultTouch 页面上有操作（点击、按键、滚动）时定期调用，让服务器知道人还在：只看不点时也不会被锁上。
// 已经锁上时返回 vault_locked。
func (s *Server) handleVaultTouch(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	var in struct {
		Path string `json:"path"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := access.Join(u, in.Path)
	if err != nil {
		return err
	}
	if err := s.checkVault(r, g, true); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}
