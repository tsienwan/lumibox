// Package auth 管理用户、密码和会话。
// 会话令牌只交给浏览器（HttpOnly cookie），数据库里只存它的 SHA-256。
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 角色。
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

var (
	ErrBadLogin  = errors.New("用户名或密码不对")
	ErrRateLimit = errors.New("尝试次数太多，请稍后再试")
	ErrNoSession = errors.New("没有登录或登录已过期")
	ErrNameTaken = errors.New("这个用户名已经有人用了")
	ErrBadName   = errors.New("用户名只能包含字母、数字、点、下划线和连字符，长度 2～32")
	ErrSetupDone = errors.New("已经初始化过了")
	ErrBadSetup  = errors.New("初始化令牌不对或已经用过")
)

var userNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,31}$`)

// User 是一个账号。
type User struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Root     string `json:"root"`
	Disabled bool   `json:"disabled"`
	// Limit 不为空时，这个身份来自 API 令牌，只能在令牌限定的范围里操作（见 access.Engine.Decide）。
	Limit *Limit `json:"-"`
}

// Limit 是 API 令牌给用户加的限制：只能访问 Paths 里某个目录（全局路径）下面的内容；ReadOnly 时只能浏览和读取。
// Paths 至少有一个；空列表表示什么都不能访问，不是不限制。
type Limit struct {
	Name     string // 令牌的名字，操作记录里用
	Paths    []string
	ReadOnly bool
}

// Allows 报告全局路径 p 是否在限定目录里。l 为空（不是令牌）时总是 true。
func (u *User) Allows(p string) bool {
	if u == nil || u.Limit == nil {
		return true
	}
	return InScopes(u.Limit.Paths, p)
}

// Limited 返回带上令牌限制的用户副本，用于 HTTP 接口。原来的 User 不变。
func (c *AppCredential) Limited() *User {
	u := *c.User
	u.Limit = &Limit{Name: c.Name, Paths: c.Paths, ReadOnly: c.ReadOnly}
	return &u
}

// IsAdmin 报告是不是管理员。
func (u *User) IsAdmin() bool { return u != nil && u.Role == RoleAdmin }

// Service 是认证服务。
type Service struct {
	db *sql.DB

	secrets Secrets

	mu         sync.Mutex
	setupToken string // 首次启动时生成的一次性初始化令牌；用过或已有用户时为空
	fails      map[string]*failCount
	pending    map[int64]*pendingTOTP
	tickets    map[string]*ticket
	ceremonies map[string]*ceremony
	wa         map[string]*waEntry // 按访问地址缓存的 WebAuthn 配置
	oidcStates map[string]*oidcState

	policy atomic.Pointer[Policy] // 会话有效期，见 session.go

	// OnLocked 在一个地址连着失败、被暂停之后调用。启动时设置。
	OnLocked func(ip string)
}

type failCount struct {
	n     int
	until time.Time
	last  time.Time
}

// New 创建认证服务。
func New(db *sql.DB) *Service {
	return &Service{db: db, fails: map[string]*failCount{}, pending: map[int64]*pendingTOTP{}, tickets: map[string]*ticket{},
		ceremonies: map[string]*ceremony{}, wa: map[string]*waEntry{}}
}

// NeedsSetup 报告是否还没有任何用户。
func (s *Service) NeedsSetup() bool {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return false
	}
	return n == 0
}

// NewSetupToken 生成一次性的初始化令牌（只在还没有用户时）。
func (s *Service) NewSetupToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setupToken = randToken(24)
	return s.setupToken
}

// Setup 用初始化令牌创建第一个管理员。
func (s *Service) Setup(token, name, pwd string) (*User, error) {
	s.mu.Lock()
	ok := s.setupToken != "" && constEq(token, s.setupToken)
	s.mu.Unlock()
	if !s.NeedsSetup() {
		return nil, ErrSetupDone
	}
	if !ok {
		return nil, ErrBadSetup
	}
	u, err := s.CreateUser(name, pwd, RoleAdmin, "/")
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.setupToken = ""
	s.mu.Unlock()
	return u, nil
}

// CreateUser 新建用户。
func (s *Service) CreateUser(name, pwd, role, root string) (*User, error) {
	name = strings.TrimSpace(name)
	if !userNameRe.MatchString(name) {
		return nil, ErrBadName
	}
	if err := CheckStrength(pwd); err != nil {
		return nil, err
	}
	hash, err := HashPassword(pwd)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO users(name, pwd_hash, role, root, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		name, hash, role, root, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrNameTaken
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Name: name, Role: role, Root: root}, nil
}

// SetPassword 直接重设密码（命令行的重置密码用），并让该用户的全部会话失效。
func (s *Service) SetPassword(name, pwd string) error {
	if err := CheckStrength(pwd); err != nil {
		return err
	}
	hash, err := HashPassword(pwd)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE users SET pwd_hash = ?, updated_at = ? WHERE name = ?`, hash, time.Now().Unix(), name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("没有这个用户")
	}
	_, err = s.db.Exec(`DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE name = ?)`, name)
	return err
}

// Login 校验用户名和密码。绑定了动态码的用户返回登录票据（ticket 不为空），由 LoginSecondFactor 完成登录；
// 否则直接创建会话并返回会话令牌。ip 用于限流，必须是网关算出的真实客户端地址。
// persistent 是登录页上的“保持登录”，记在票据里，两步验证完成时照用。
func (s *Service) Login(name, pwd, ip, ua string, persistent bool) (string, *User, string, error) {
	if s.limited(ip) {
		return "", nil, "", ErrRateLimit
	}
	var u User
	var hash string
	var disabled int
	err := s.db.QueryRow(`SELECT id, name, role, root, disabled, pwd_hash FROM users WHERE name = ?`, strings.TrimSpace(name)).
		Scan(&u.ID, &u.Name, &u.Role, &u.Root, &disabled, &hash)
	if err != nil {
		// 用户不存在时也做一次同样代价的哈希，避免从耗时上猜出用户名是否存在。
		CheckPassword(dummyHash, pwd)
		s.fail(ip)
		return "", nil, "", ErrBadLogin
	}
	if !CheckPassword(hash, pwd) || disabled != 0 {
		s.fail(ip)
		return "", nil, "", ErrBadLogin
	}
	if s.HasTOTP(u.ID) {
		return "", &u, s.newTicket(u.ID, ip, persistent), nil
	}
	tok, err := s.newSession(u.ID, ip, ua, persistent)
	if err != nil {
		return "", nil, "", err
	}
	return tok, &u, "", nil
}

var dummyHash, _ = HashPassword("lumibox-dummy-password")

// 登录限流：同一个地址连续失败 5 次后锁 5 分钟；15 分钟没有失败就清零。
// 成功不会清零：登录、两步验证、目录密码、分享密码、应用密码和 API 令牌共用这一个计数，
// 要是任何一次成功都清零，攻击者猜几次别人的密码，再用自己的账号登录一次，就能一直猜下去。
func (s *Service) limited(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fails[ip]
	return f != nil && time.Now().Before(f.until)
}

// Allowed 报告这个地址现在是否允许再尝试（目录密码、分享密码也共用登录的限流）。
func (s *Service) Allowed(ip string) bool { return !s.limited(ip) }

// NoteFailure 记一次失败的尝试。
func (s *Service) NoteFailure(ip string) { s.fail(ip) }

// 连着失败几次后暂停多久。
const (
	MaxFails = 5
	LockFor  = 5 * time.Minute
)

func (s *Service) fail(ip string) {
	if s.countFail(ip) && s.OnLocked != nil {
		s.OnLocked(ip)
	}
}

// countFail 记一次失败，返回这个地址是不是刚好被暂停了。
func (s *Service) countFail(ip string) (locked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	f := s.fails[ip]
	if f == nil || now.Sub(f.last) > 15*time.Minute {
		f = &failCount{}
		s.fails[ip] = f
	}
	f.n++
	f.last = now
	if f.n >= MaxFails {
		f.until = now.Add(LockFor)
		f.n = 0
		locked = true
	}
	if len(s.fails) > 10000 { // 防止被大量地址撑爆内存
		for k, v := range s.fails {
			if now.Sub(v.last) > 15*time.Minute {
				delete(s.fails, k)
			}
		}
	}
	return locked
}

func randToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func constEq(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return ha == hb
}
