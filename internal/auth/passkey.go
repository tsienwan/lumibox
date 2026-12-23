package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Passkey 的格式版本（passkeys.version 列）。
const passkeyVersion = 1

var (
	ErrNoPasskey    = errors.New("用 IP 地址访问时用不了 Passkey（浏览器只允许在域名上使用）：请改用域名访问")
	ErrCeremony     = errors.New("验证已过期，请重新开始")
	ErrVerification = errors.New("Passkey 验证没有通过")
	// ErrNoUserPasskey 表示用户还没有添加 Passkey。
	ErrNoUserPasskey = errors.New("还没有添加 Passkey")
)

type waEntry struct{ wa *webauthn.WebAuthn }

type ceremony struct {
	kind    string
	data    webauthn.SessionData
	user    *waUser
	origin  string
	expires time.Time
}

// waUser 适配 webauthn.User。
type waUser struct {
	u     *User
	creds []webauthn.Credential
}

func (w *waUser) WebAuthnID() []byte                         { return []byte(strconv.FormatInt(w.u.ID, 10)) }
func (w *waUser) WebAuthnName() string                       { return w.u.Name }
func (w *waUser) WebAuthnDisplayName() string                { return w.u.Name }
func (w *waUser) WebAuthnCredentials() []webauthn.Credential { return w.creds }

// webAuthn 按访问地址（scheme://host）取 WebAuthn 配置。浏览器会校验来源和 RP ID 是否匹配，伪造 Host 没有用。
func (s *Service) webAuthn(origin, host string) (*webauthn.WebAuthn, error) {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if h != "localhost" && net.ParseIP(h) != nil {
		return nil, ErrNoPasskey
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.wa[origin]; e != nil {
		return e.wa, nil
	}
	wa, err := webauthn.New(&webauthn.Config{RPDisplayName: "Files", RPID: h, RPOrigins: []string{origin}})
	if err != nil {
		return nil, err
	}
	if len(s.wa) > 16 {
		s.wa = map[string]*waEntry{}
	}
	s.wa[origin] = &waEntry{wa}
	return wa, nil
}

func (s *Service) putCeremony(c *ceremony) string {
	id := randToken(16)
	c.expires = time.Now().Add(5 * time.Minute)
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.ceremonies {
		if time.Now().After(v.expires) {
			delete(s.ceremonies, k)
		}
	}
	s.ceremonies[id] = c
	return id
}

func (s *Service) takeCeremony(id, kind, origin string) (*ceremony, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.ceremonies[id]
	delete(s.ceremonies, id)
	if !ok || c.kind != kind || c.origin != origin || time.Now().After(c.expires) {
		return nil, ErrCeremony
	}
	return c, nil
}

func (s *Service) loadWAUser(uid int64) (*waUser, error) {
	u, err := s.UserByID(uid)
	if err != nil {
		return nil, err
	}
	rs, err := s.db.Query(`SELECT credential FROM passkeys WHERE user_id = ? AND version = ?`, uid, passkeyVersion)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	w := &waUser{u: u}
	for rs.Next() {
		var raw string
		rs.Scan(&raw)
		var c webauthn.Credential
		if json.Unmarshal([]byte(raw), &c) == nil {
			w.creds = append(w.creds, c)
		}
	}
	return w, nil
}

// PasskeyAddBegin 开始给已登录用户注册一把 Passkey。
func (s *Service) PasskeyAddBegin(u *User, origin, host string) (string, any, error) {
	wa, err := s.webAuthn(origin, host)
	if err != nil {
		return "", nil, err
	}
	w, err := s.loadWAUser(u.ID)
	if err != nil {
		return "", nil, err
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range w.creds {
		exclude = append(exclude, c.Descriptor())
	}
	opts, data, err := wa.BeginRegistration(w,
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired}),
		webauthn.WithExclusions(exclude))
	if err != nil {
		return "", nil, err
	}
	return s.putCeremony(&ceremony{kind: "add", data: *data, user: w, origin: origin}), opts, nil
}

// PasskeyAddFinish 保存新注册的 Passkey。
func (s *Service) PasskeyAddFinish(u *User, origin, host, ceremonyID, name string, body io.Reader) error {
	wa, err := s.webAuthn(origin, host)
	if err != nil {
		return err
	}
	c, err := s.takeCeremony(ceremonyID, "add", origin)
	if err != nil || c.user.u.ID != u.ID {
		return ErrCeremony
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(body)
	if err != nil {
		return ErrVerification
	}
	cred, err := wa.CreateCredential(c.user, c.data, parsed)
	if err != nil {
		return ErrVerification
	}
	if name == "" {
		name = "Passkey"
	}
	raw, _ := json.Marshal(cred)
	_, err = s.db.Exec(`INSERT INTO passkeys(id, user_id, name, credential, version, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		cred.ID, u.ID, name, string(raw), passkeyVersion, time.Now().Unix())
	return err
}

// PasskeyLoginBegin 开始 Passkey 登录（不需要先输入用户名）。
func (s *Service) PasskeyLoginBegin(origin, host string) (string, any, error) {
	wa, err := s.webAuthn(origin, host)
	if err != nil {
		return "", nil, err
	}
	opts, data, err := wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return "", nil, err
	}
	return s.putCeremony(&ceremony{kind: "login", data: *data, origin: origin}), opts, nil
}

// PasskeyLoginFinish 校验断言并创建会话。Passkey 本身带用户验证，算作两个因素，不再要动态码。
func (s *Service) PasskeyLoginFinish(ctx context.Context, origin, host, ceremonyID, ip, ua string, persistent bool, body io.Reader) (string, *User, error) {
	wa, err := s.webAuthn(origin, host)
	if err != nil {
		return "", nil, err
	}
	// 先把请求读完再占名额：慢慢发的请求不能把名额一直占着。
	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return "", nil, ErrVerification
	}
	done, err := s.Attempt(ctx, ip)
	if err != nil {
		return "", nil, err
	}
	ok := true
	defer func() { done(ok) }()
	c, err := s.takeCeremony(ceremonyID, "login", origin)
	if err != nil {
		return "", nil, err
	}
	var found *waUser
	cred, err := wa.ValidateDiscoverableLogin(func(_, handle []byte) (webauthn.User, error) {
		uid, err := strconv.ParseInt(string(handle), 10, 64)
		if err != nil {
			return nil, err
		}
		w, err := s.loadWAUser(uid)
		found = w
		return w, err
	}, c.data, parsed)
	if err != nil || found == nil || found.u.Disabled {
		ok = false
		return "", nil, ErrVerification
	}
	raw, _ := json.Marshal(cred)
	s.db.Exec(`UPDATE passkeys SET credential = ?, last_used = ? WHERE id = ?`, string(raw), time.Now().Unix(), cred.ID)
	tok, err := s.newSession(found.u.ID, ip, ua, persistent)
	return tok, found.u, err
}

// PasskeyVerifyBegin 让已登录的用户用自己名下的 Passkey 再验证一次身份（解锁加密库用），不创建会话。
func (s *Service) PasskeyVerifyBegin(u *User, origin, host string) (string, any, error) {
	wa, err := s.webAuthn(origin, host)
	if err != nil {
		return "", nil, err
	}
	w, err := s.loadWAUser(u.ID)
	if err != nil {
		return "", nil, err
	}
	if len(w.creds) == 0 {
		return "", nil, ErrNoUserPasskey
	}
	opts, data, err := wa.BeginLogin(w, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return "", nil, err
	}
	return s.putCeremony(&ceremony{kind: "verify", data: *data, user: w, origin: origin}), opts, nil
}

// PasskeyVerifyFinish 校验 PasskeyVerifyBegin 发起的断言：必须是同一个用户名下的 Passkey，并且做了用户验证。
func (s *Service) PasskeyVerifyFinish(u *User, origin, host, ceremonyID string, body io.Reader) error {
	wa, err := s.webAuthn(origin, host)
	if err != nil {
		return err
	}
	c, err := s.takeCeremony(ceremonyID, "verify", origin)
	if err != nil {
		return err
	}
	if c.user == nil || c.user.u.ID != u.ID {
		return ErrCeremony
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return ErrVerification
	}
	w, err := s.loadWAUser(u.ID)
	if err != nil {
		return err
	}
	cred, err := wa.ValidateLogin(w, c.data, parsed)
	if err != nil {
		return ErrVerification
	}
	raw, _ := json.Marshal(cred)
	s.db.Exec(`UPDATE passkeys SET credential = ?, last_used = ? WHERE id = ?`, string(raw), time.Now().Unix(), cred.ID)
	return nil
}

// PasskeyInfo 是 Passkey 列表里的一项。
type PasskeyInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt int64  `json:"created_at"`
	LastUsed  int64  `json:"last_used"`
}

// ListPasskeys 列出用户的 Passkey。
func (s *Service) ListPasskeys(uid int64) ([]PasskeyInfo, error) {
	rs, err := s.db.Query(`SELECT hex(id), name, created_at, last_used FROM passkeys WHERE user_id = ? ORDER BY created_at`, uid)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []PasskeyInfo{}
	for rs.Next() {
		var p PasskeyInfo
		rs.Scan(&p.ID, &p.Name, &p.CreatedAt, &p.LastUsed)
		out = append(out, p)
	}
	return out, nil
}

// DeletePasskey 删除一把 Passkey。
func (s *Service) DeletePasskey(uid int64, hexID string) error {
	res, err := s.db.Exec(`DELETE FROM passkeys WHERE user_id = ? AND hex(id) = upper(?)`, uid, hexID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("Passkey 不存在")
	}
	return nil
}
