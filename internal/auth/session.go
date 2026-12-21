package auth

import (
	"database/sql"
	"errors"
	"time"
)

// 登录会话。
//
// 浏览器拿到的是会话令牌（HttpOnly cookie），数据库里只存它的 SHA-256；另有一个固定不变的编号 sid，
// 用来在“登录设备”里列出、单独退出，以及给加密库的解锁状态当钥匙。sid 不能当令牌用。
//
// 有效期由管理员设定（Policy）：闲置多久退出、从登录起最多多久必须重新登录，两项都可以设为不限制。
// 没勾“保持登录”的会话只活到关掉浏览器（cookie 不带有效期），闲置时长也最多 shortIdle。
//
// 令牌定期更换：页面每隔一会儿调一次 Rotate，令牌用满 rotateEvery 就换新的。旧令牌只在 rotateGrace 内还认
// （同时发出的请求不至于失败）；过了这段时间还有人拿旧令牌来，说明令牌被别人拿走了，整个会话作废，两边都得重新登录。
// 这样即使允许一直在线，被偷走的 cookie 也用不了多久，而且一用就会被发现。
//
// 敏感操作（加 Passkey、开应用密码、管理员改设置等）要求最近 sudoWindow 内验证过身份（登录、解锁或再验证）；
// 期间每做一次敏感操作就往后顺延，连续操作不会被反复打断。
const (
	rotateEvery = 12 * time.Hour
	rotateGrace = 2 * time.Minute
	shortIdle   = 12 * time.Hour
	sudoWindow  = 10 * time.Minute
)

var (
	// ErrSessionReused 表示有人拿已经换掉的旧令牌来访问；会话已经作废。
	ErrSessionReused = errors.New("登录凭据在别处被使用过，为了安全已经退出，请重新登录")
	ErrNoSuchSession = errors.New("这个登录设备已经退出了")
)

// Policy 是会话的有效期。0 表示不限制。
type Policy struct {
	Idle time.Duration // 闲置多久自动退出
	Max  time.Duration // 从登录起最多多久必须重新登录
}

// DefaultPolicy 是出厂设置：闲置 7 天退出，最长 30 天。
var DefaultPolicy = Policy{Idle: 7 * 24 * time.Hour, Max: 30 * 24 * time.Hour}

// SetPolicy 设置会话有效期，对已有的会话立即生效。
func (s *Service) SetPolicy(p Policy) { s.policy.Store(&p) }

func (s *Service) currentPolicy() Policy {
	if p := s.policy.Load(); p != nil {
		return *p
	}
	return DefaultPolicy
}

// idleLimit 返回会话的闲置上限；0 表示不限制。
func (p Policy) idleLimit(persistent bool) time.Duration {
	if persistent {
		return p.Idle
	}
	if p.Idle == 0 || p.Idle > shortIdle {
		return shortIdle
	}
	return p.Idle
}

// SessionInfo 是当前请求所用会话的信息。
type SessionInfo struct {
	ID         string // 固定编号 sid
	Persistent bool
	VerifiedAt time.Time // 最近一次验证身份的时间
	ByPrev     bool      // 用的是刚换下来的旧令牌（宽限期内）
}

// SudoOK 报告最近是否验证过身份，可以做敏感操作。
func (i *SessionInfo) SudoOK() bool {
	return i != nil && time.Since(i.VerifiedAt) <= sudoWindow
}

func (s *Service) newSession(uid int64, ip, ua string, persistent bool) (string, error) {
	tok := randToken(32)
	now := time.Now().Unix()
	if len(ua) > 200 {
		ua = ua[:200]
	}
	_, err := s.db.Exec(`INSERT INTO sessions(id_hash, user_id, created_at, seen_at, expires_at, ip, ua, sid, persistent, rotated_at, verified_at)
		VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)`,
		hashToken(tok), uid, now, now, ip, ua, randToken(12), boolInt(persistent), now, now)
	return tok, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Session 按会话令牌找到用户；闲置太久、超过最长时间或被停用的会话会被删除。
// 拿已经换掉的旧令牌来（过了宽限期）时整个会话作废，返回 ErrSessionReused。
func (s *Service) Session(tok string) (*User, *SessionInfo, error) {
	if tok == "" {
		return nil, nil, ErrNoSession
	}
	h := hashToken(tok)
	var u User
	var info SessionInfo
	var idHash, prevHash string
	var created, seen, prevUntil, verified int64
	var disabled, persistent int
	err := s.db.QueryRow(`SELECT u.id, u.name, u.role, u.root, u.disabled, s.id_hash, s.prev_hash, s.prev_until,
		s.created_at, s.seen_at, s.sid, s.persistent, s.verified_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id_hash = ? OR s.prev_hash = ?`, h, h).
		Scan(&u.ID, &u.Name, &u.Role, &u.Root, &disabled, &idHash, &prevHash, &prevUntil, &created, &seen, &info.ID, &persistent, &verified)
	if err != nil {
		return nil, nil, ErrNoSession
	}
	now := time.Now()
	if idHash != h {
		if now.Unix() > prevUntil {
			s.db.Exec(`DELETE FROM sessions WHERE sid = ?`, info.ID)
			return nil, nil, ErrSessionReused
		}
		info.ByPrev = true
	}
	info.Persistent = persistent != 0
	info.VerifiedAt = time.Unix(verified, 0)
	p := s.currentPolicy()
	idle := p.idleLimit(info.Persistent)
	if disabled != 0 || (idle > 0 && now.Sub(time.Unix(seen, 0)) > idle) || (p.Max > 0 && now.Sub(time.Unix(created, 0)) > p.Max) {
		s.db.Exec(`DELETE FROM sessions WHERE sid = ?`, info.ID)
		return nil, nil, ErrNoSession
	}
	// 每分钟最多刷新一次“最近使用时间”，避免每个请求都写库。
	if now.Unix()-seen > 60 {
		s.db.Exec(`UPDATE sessions SET seen_at = ? WHERE sid = ?`, now.Unix(), info.ID)
	}
	return &u, &info, nil
}

// Rotate 在令牌用满 rotateEvery 时换一个新令牌并返回它；还不到时间、或者用的是旧令牌时返回空串。
// 两个请求同时来换时只有一个能换成（按旧令牌的哈希做条件更新），另一个继续用宽限期里的旧令牌。
func (s *Service) Rotate(tok string, info *SessionInfo) (string, error) {
	if info == nil || info.ByPrev {
		return "", nil
	}
	h := hashToken(tok)
	now := time.Now()
	var rotated int64
	if err := s.db.QueryRow(`SELECT rotated_at FROM sessions WHERE id_hash = ?`, h).Scan(&rotated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if now.Sub(time.Unix(rotated, 0)) < rotateEvery {
		return "", nil
	}
	nt := randToken(32)
	res, err := s.db.Exec(`UPDATE sessions SET id_hash = ?, prev_hash = id_hash, prev_until = ?, rotated_at = ? WHERE id_hash = ?`,
		hashToken(nt), now.Add(rotateGrace).Unix(), now.Unix(), h)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", nil
	}
	return nt, nil
}

// MarkVerified 记下这个会话刚刚验证过身份（再验证、解锁加密库），或者刚做过一次敏感操作（顺延）。
func (s *Service) MarkVerified(sid string) {
	if sid != "" {
		s.db.Exec(`UPDATE sessions SET verified_at = ? WHERE sid = ?`, time.Now().Unix(), sid)
	}
}

// Logout 删除会话（令牌是当前的还是宽限期里的旧令牌都行）。
func (s *Service) Logout(tok string) {
	if tok != "" {
		h := hashToken(tok)
		s.db.Exec(`DELETE FROM sessions WHERE id_hash = ? OR prev_hash = ?`, h, h)
	}
}

// SessionView 是“登录设备”列表里的一项。
type SessionView struct {
	ID         string `json:"id"`
	CreatedAt  int64  `json:"created_at"`
	SeenAt     int64  `json:"seen_at"`
	IP         string `json:"ip"`
	UA         string `json:"ua"`
	Persistent bool   `json:"persistent"`
	Current    bool   `json:"current"`
}

// ListSessions 列出用户还有效的会话，最近用过的在前。current 是当前请求的 sid。
func (s *Service) ListSessions(uid int64, current string) ([]SessionView, error) {
	rs, err := s.db.Query(`SELECT sid, created_at, seen_at, ip, ua, persistent FROM sessions WHERE user_id = ? ORDER BY seen_at DESC`, uid)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	p := s.currentPolicy()
	now := time.Now()
	out := []SessionView{}
	for rs.Next() {
		var v SessionView
		var persistent int
		if err := rs.Scan(&v.ID, &v.CreatedAt, &v.SeenAt, &v.IP, &v.UA, &persistent); err != nil {
			return nil, err
		}
		v.Persistent = persistent != 0
		// 已经过期、只是还没被访问到而删除的不列出来。
		if idle := p.idleLimit(v.Persistent); idle > 0 && now.Sub(time.Unix(v.SeenAt, 0)) > idle {
			continue
		}
		if p.Max > 0 && now.Sub(time.Unix(v.CreatedAt, 0)) > p.Max {
			continue
		}
		v.Current = v.ID == current
		out = append(out, v)
	}
	return out, rs.Err()
}

// RevokeSession 让用户自己的一个会话退出。
func (s *Service) RevokeSession(uid int64, sid string) error {
	res, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND sid = ?`, uid, sid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoSuchSession
	}
	return nil
}

// RevokeOtherSessions 让用户除 keep 以外的会话全部退出，返回退出了几个。
func (s *Service) RevokeOtherSessions(uid int64, keep string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND sid != ?`, uid, keep)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
