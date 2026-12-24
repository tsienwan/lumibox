package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Secrets 是认证服务需要的凭据库（动态码密钥放在 auth/ 下）。
type Secrets interface {
	Put(name string, value []byte) error
	Get(name string) ([]byte, error)
	Delete(name string) error
}

// SetSecrets 注入凭据库。只在启动时调用。
func (s *Service) SetSecrets(x Secrets) { s.secrets = x }

var (
	ErrBadCode     = errors.New("动态码不对或已经用过")
	ErrTicket      = errors.New("登录已过期，请重新输入密码")
	ErrNoSecrets   = errors.New("凭据库不可用")
	ErrTOTPPending = errors.New("没有正在绑定的动态码，请重新开始")
)

// ---------- 动态码（TOTP，RFC 6238：SHA-1、6 位、30 秒） ----------

const totpPeriod = 30

func totpAt(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000)
}

// matchTOTP 在前后各一个时间步的范围里找对得上的码，返回对上的时间步。
func matchTOTP(secret []byte, code string, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return 0, false
	}
	cur := now.Unix() / totpPeriod
	for _, step := range []int64{cur - 1, cur, cur + 1} {
		if subtle.ConstantTimeCompare([]byte(totpAt(secret, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

func totpRef(uid int64) string { return fmt.Sprintf("auth/totp/%d", uid) }

// HasTOTP 报告用户是否绑定了动态码。
func (s *Service) HasTOTP(uid int64) bool {
	var one int
	return s.db.QueryRow(`SELECT 1 FROM totp WHERE user_id = ?`, uid).Scan(&one) == nil
}

// checkTOTP 校验动态码；同一个时间步（或更早的）不能用第二次，防止重放。
func (s *Service) checkTOTP(uid int64, code string) bool {
	if s.secrets == nil {
		return false
	}
	secret, err := s.secrets.Get(totpRef(uid))
	if err != nil {
		return false
	}
	step, ok := matchTOTP(secret, code, time.Now())
	if !ok {
		return false
	}
	res, err := s.db.Exec(`UPDATE totp SET last_step = ? WHERE user_id = ? AND last_step < ?`, step, uid, step)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// VerifyTOTP 校验已登录用户的动态码（解锁加密库用）。同一个动态码不能用第二次；恢复码不算。
func (s *Service) VerifyTOTP(uid int64, code string) bool {
	return s.checkTOTP(uid, strings.ReplaceAll(strings.TrimSpace(code), " ", ""))
}

// checkRecovery 校验并消耗一个恢复码。
func (s *Service) checkRecovery(uid int64, code string) bool {
	code = strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(code), "-", ""), " ", ""))
	if len(code) != 10 {
		return false
	}
	res, err := s.db.Exec(`UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at = 0`,
		time.Now().Unix(), uid, hashToken(code))
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

type pendingTOTP struct {
	secret  []byte
	expires time.Time
}

// TOTPBegin 开始绑定动态码：生成密钥，返回验证器 App 扫的地址和手动输入用的密钥。确认之前不保存。
func (s *Service) TOTPBegin(u *User, issuer string) (secret, uri string, err error) {
	if s.secrets == nil {
		return "", "", ErrNoSecrets
	}
	raw := make([]byte, 20)
	rand.Read(raw)
	s.mu.Lock()
	s.pending[u.ID] = &pendingTOTP{secret: raw, expires: time.Now().Add(10 * time.Minute)}
	s.mu.Unlock()
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	if issuer == "" {
		issuer = "Files"
	}
	label := url.PathEscape(issuer + ":" + u.Name)
	q := url.Values{"secret": {enc}, "issuer": {issuer}, "algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"}}
	return enc, "otpauth://totp/" + label + "?" + q.Encode(), nil
}

// TOTPFinish 用验证器 App 上显示的码确认绑定，返回 10 个一次性恢复码（只显示这一次）。
func (s *Service) TOTPFinish(u *User, code string) ([]string, error) {
	s.mu.Lock()
	p := s.pending[u.ID]
	s.mu.Unlock()
	if p == nil || time.Now().After(p.expires) {
		return nil, ErrTOTPPending
	}
	step, ok := matchTOTP(p.secret, code, time.Now())
	if !ok {
		return nil, ErrBadCode
	}
	if err := s.secrets.Put(totpRef(u.ID), p.secret); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`INSERT INTO totp(user_id, last_step, enabled_at) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET last_step = excluded.last_step, enabled_at = excluded.enabled_at`, u.ID, step, time.Now().Unix()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(s.pending, u.ID)
	s.mu.Unlock()
	return s.NewRecoveryCodes(u.ID)
}

// NewRecoveryCodes 重新生成恢复码，旧的全部作废。
func (s *Service) NewRecoveryCodes(uid int64) ([]string, error) {
	if _, err := s.db.Exec(`DELETE FROM recovery_codes WHERE user_id = ?`, uid); err != nil {
		return nil, err
	}
	var out []string
	for i := 0; i < 10; i++ {
		b := make([]byte, 5)
		rand.Read(b)
		c := strings.ToLower(hex.EncodeToString(b))
		if _, err := s.db.Exec(`INSERT INTO recovery_codes(user_id, code_hash) VALUES (?, ?)`, uid, hashToken(c)); err != nil {
			return nil, err
		}
		out = append(out, c[:5]+"-"+c[5:])
	}
	return out, nil
}

// RecoveryLeft 返回还没用过的恢复码数量。
func (s *Service) RecoveryLeft(uid int64) int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM recovery_codes WHERE user_id = ? AND used_at = 0`, uid).Scan(&n)
	return n
}

// TOTPRemove 解除动态码（调用方先验证过密码）。
func (s *Service) TOTPRemove(uid int64) error {
	if _, err := s.db.Exec(`DELETE FROM totp WHERE user_id = ?`, uid); err != nil {
		return err
	}
	s.db.Exec(`DELETE FROM recovery_codes WHERE user_id = ?`, uid)
	if s.secrets != nil {
		s.secrets.Delete(totpRef(uid))
	}
	return nil
}

// VerifyPassword 校验用户的登录密码（解除两步验证等敏感操作前用）。调用方先用 Attempt 占名额。
func (s *Service) VerifyPassword(ctx context.Context, uid int64, pwd string) (bool, error) {
	var hash string
	if s.db.QueryRow(`SELECT pwd_hash FROM users WHERE id = ?`, uid).Scan(&hash) != nil {
		return false, nil
	}
	return CheckPassword(ctx, hash, pwd)
}

// ---------- 登录票据：密码对了、还差动态码 ----------

type ticket struct {
	uid        int64
	ip         string
	persistent bool
	expires    time.Time
	tries      int
}

func (s *Service) newTicket(uid int64, ip string, persistent bool) string {
	id := randToken(24)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, t := range s.tickets {
		if now.After(t.expires) {
			delete(s.tickets, k)
		}
	}
	s.tickets[id] = &ticket{uid: uid, ip: ip, persistent: persistent, expires: now.Add(5 * time.Minute)}
	return id
}

// LoginSecondFactor 用登录票据加动态码（或恢复码）完成登录。persistent 是第一步时勾的“保持登录”。
func (s *Service) LoginSecondFactor(ctx context.Context, ticketID, code, ip, ua string) (string, *User, bool, error) {
	done, err := s.Attempt(ctx, ip)
	if err != nil {
		return "", nil, false, err
	}
	ok := true
	defer func() { done(ok) }()
	s.mu.Lock()
	t := s.tickets[ticketID]
	if t != nil {
		t.tries++
		if t.tries > 5 {
			delete(s.tickets, ticketID)
			t = nil
		}
	}
	s.mu.Unlock()
	if t == nil || time.Now().After(t.expires) || t.ip != ip {
		return "", nil, false, ErrTicket
	}
	if ok = s.checkTOTP(t.uid, code) || s.checkRecovery(t.uid, code); !ok {
		u, _ := s.UserByID(t.uid) // 密码是对的，知道是谁：操作记录里用
		return "", u, false, ErrBadCode
	}
	s.mu.Lock()
	delete(s.tickets, ticketID)
	s.mu.Unlock()
	u, err := s.UserByID(t.uid)
	if err != nil || u.Disabled {
		return "", nil, false, ErrBadLogin
	}
	tok, err := s.newSession(u.ID, ip, ua, t.persistent)
	return tok, u, t.persistent, err
}

// ---------- 应用密码：给 WebDAV 等非网页客户端用，可以限定路径和只读，随时吊销 ----------

// AppPassword 是一个应用密码（不含明文）。
type AppPassword struct {
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Prefix    string   `json:"prefix"`
	ReadOnly  bool     `json:"read_only"`
	Paths     []string `json:"paths"` // 能访问的目录（全局路径，规范形式，见 NormalizeScopes）
	CreatedAt int64    `json:"created_at"`
	LastUsed  int64    `json:"last_used"`
}

// AppCredential 是应用密码校验通过后的身份和限制。
type AppCredential struct {
	User     *User
	Name     string // 应用密码或令牌的名字
	ReadOnly bool
	Paths    []string // 能访问的目录（全局路径），至少一个
}

// ErrNoAppPassword 表示没有这个应用密码，或者它是别人的。
var ErrNoAppPassword = errors.New("应用密码不存在")

// ErrNoReadOnly 表示修改时没写明是不是只读。漏填不能当成“不是只读”，那样会把只读的悄悄放开。
var ErrNoReadOnly = errors.New("要写明是不是只读（read_only）")

// AppPasswordUpdate 是修改应用密码的参数：整份替换，每一项都要填。
type AppPasswordUpdate struct {
	Name     string   `json:"name"`
	Paths    []string `json:"paths"`
	ReadOnly *bool    `json:"read_only"`
}

// checkCredential 核对应用密码、API 令牌的名字和能访问的目录（全局路径），返回整理好的：新建和修改都用它。
func checkCredential(name string, paths []string) (string, []string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 40 {
		return "", nil, errors.New("名字不能为空，最长 40 个字")
	}
	scopes, err := NormalizeScopes(paths)
	return name, scopes, err
}

var appEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// CreateAppPassword 生成应用密码，明文只返回这一次。paths 是全局路径，存之前整理成规范形式。
func (s *Service) CreateAppPassword(u *User, name string, paths []string, readOnly bool) (string, AppPassword, error) {
	name, scopes, err := checkCredential(name, paths)
	if err != nil {
		return "", AppPassword{}, err
	}
	b := make([]byte, 20)
	rand.Read(b)
	plain := strings.ToLower(appEnc.EncodeToString(b)) // 32 个字符
	prefix := plain[:8]
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO app_passwords(user_id, name, prefix, hash, read_only, paths, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		u.ID, name, prefix, appHash(plain), b2i(readOnly), EncodeScopes(scopes), now)
	if err != nil {
		return "", AppPassword{}, err
	}
	id, _ := res.LastInsertId()
	return plain, AppPassword{ID: id, Name: name, Prefix: prefix, ReadOnly: readOnly, Paths: scopes, CreatedAt: now}, nil
}

// 应用密码是 160 位随机数，用 SHA-256 足够（每个 WebDAV 请求都要校验，不能用慢哈希）。
func appHash(plain string) string {
	h := sha256.Sum256([]byte("lumibox-app:" + plain))
	return hex.EncodeToString(h[:])
}

// ListAppPasswords 列出用户的应用密码。
func (s *Service) ListAppPasswords(uid int64) ([]AppPassword, error) {
	rs, err := s.db.Query(`SELECT id, name, prefix, read_only, paths, created_at, last_used FROM app_passwords WHERE user_id = ? ORDER BY id`, uid)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []AppPassword{}
	for rs.Next() {
		var a AppPassword
		var ro int
		var raw string
		rs.Scan(&a.ID, &a.Name, &a.Prefix, &ro, &raw, &a.CreatedAt, &a.LastUsed)
		a.ReadOnly, a.Paths = ro != 0, DecodeScopes(raw)
		out = append(out, a)
	}
	return out, nil
}

// UpdateAppPassword 改 u 自己的一个应用密码，返回改之前和改之后的样子。密码本身不变；每个请求都重新查库，所以马上生效。
// 没有动目录时，存着的目录原样留着（见 keepScopes）。
func (s *Service) UpdateAppPassword(u *User, id int64, in AppPasswordUpdate) (old, now AppPassword, err error) {
	list, err := s.ListAppPasswords(u.ID)
	if err != nil {
		return old, now, err
	}
	i := slices.IndexFunc(list, func(a AppPassword) bool { return a.ID == id })
	if i < 0 {
		return old, now, ErrNoAppPassword
	}
	old, now = list[i], list[i]
	if now.Name, now.Paths, err = checkCredential(in.Name, in.Paths); err != nil {
		return old, now, err
	}
	if in.ReadOnly == nil {
		return old, now, ErrNoReadOnly
	}
	now.Paths, now.ReadOnly = keepScopes(u, old.Paths, now.Paths), *in.ReadOnly
	res, err := s.db.Exec(`UPDATE app_passwords SET name = ?, read_only = ?, paths = ? WHERE id = ? AND user_id = ?`,
		now.Name, b2i(now.ReadOnly), EncodeScopes(now.Paths), id, u.ID)
	if err != nil {
		return old, now, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return old, now, ErrNoAppPassword // 刚刚被吊销
	}
	return old, now, nil
}

// DeleteAppPassword 吊销应用密码。
func (s *Service) DeleteAppPassword(uid, id int64) error {
	res, err := s.db.Exec(`DELETE FROM app_passwords WHERE id = ? AND user_id = ?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoAppPassword
	}
	return nil
}

// CheckAppPassword 校验用户名加应用密码。登录密码不能用在这里。
func (s *Service) CheckAppPassword(ctx context.Context, name, plain, ip string) (*AppCredential, error) {
	done, err := s.Attempt(ctx, ip)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() { done(ok) }()
	plain = strings.ToLower(strings.TrimSpace(plain))
	if len(plain) != 32 {
		return nil, ErrBadLogin
	}
	var id, uid int64
	var hash, p, label string
	var ro int
	err = s.db.QueryRow(`SELECT a.id, a.user_id, a.name, a.hash, a.read_only, a.paths FROM app_passwords a JOIN users u ON u.id = a.user_id
		WHERE a.prefix = ? AND u.name = ? AND u.disabled = 0`, plain[:8], strings.TrimSpace(name)).Scan(&id, &uid, &label, &hash, &ro, &p)
	scopes := DecodeScopes(p)
	if err != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(appHash(plain))) != 1 || scopes == nil {
		return nil, ErrBadLogin
	}
	ok = true
	// 每分钟最多记一次最近使用时间。
	s.db.Exec(`UPDATE app_passwords SET last_used = ? WHERE id = ? AND last_used < ?`, time.Now().Unix(), id, time.Now().Unix()-60)
	u, err := s.UserByID(uid)
	if err != nil {
		return nil, ErrBadLogin
	}
	return &AppCredential{User: u, Name: label, ReadOnly: ro != 0, Paths: scopes}, nil
}
