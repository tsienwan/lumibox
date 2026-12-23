package auth

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/store"
)

func newSessionTest(t *testing.T) *Service {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New(db)
	if _, err := s.CreateUser("erin", "password1", RoleUser, "/"); err != nil {
		t.Fatal(err)
	}
	return s
}

// age 把会话的各个时间往前拨 d，模拟过了这么久。
func age(t *testing.T, s *Service, sid, col string, d time.Duration) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE sessions SET `+col+` = `+col+` - ? WHERE sid = ?`, int64(d/time.Second), sid); err != nil {
		t.Fatal(err)
	}
}

func login(t *testing.T, s *Service, persistent bool) (string, *SessionInfo) {
	t.Helper()
	tok, _, _, err := s.Login(t.Context(), "erin", "password1", "192.0.2.1", "ua", persistent)
	if err != nil {
		t.Fatal(err)
	}
	_, info, err := s.Session(tok)
	if err != nil || info.ID == "" || info.Persistent != persistent || !info.SudoOK() {
		t.Fatalf("新会话不对：%+v %v", info, err)
	}
	return tok, info
}

func TestSessionRotate(t *testing.T) {
	s := newSessionTest(t)
	tok, info := login(t, s, true)
	if nt, err := s.Rotate(tok, info); err != nil || nt != "" {
		t.Fatalf("还没到时间不应该换令牌：%q %v", nt, err)
	}
	age(t, s, info.ID, "rotated_at", rotateEvery+time.Minute)
	nt, err := s.Rotate(tok, info)
	if err != nil || nt == "" || nt == tok {
		t.Fatalf("到时间应该换新令牌：%v", err)
	}
	// 新令牌能用，编号不变；旧令牌在宽限期内还能用，但不会再换。
	if _, i2, err := s.Session(nt); err != nil || i2.ID != info.ID || i2.ByPrev {
		t.Fatalf("新令牌无效：%v", err)
	}
	_, old, err := s.Session(tok)
	if err != nil || !old.ByPrev {
		t.Fatalf("宽限期内旧令牌应该还能用：%v", err)
	}
	if again, _ := s.Rotate(tok, old); again != "" {
		t.Fatal("旧令牌不能再换出新令牌")
	}
	// 过了宽限期还拿旧令牌来：整个会话作废，新令牌也不能用了。
	age(t, s, info.ID, "prev_until", rotateGrace+time.Second)
	if _, _, err := s.Session(tok); err != ErrSessionReused {
		t.Fatalf("过了宽限期的旧令牌应该被当成盗用：%v", err)
	}
	if _, _, err := s.Session(nt); err != ErrNoSession {
		t.Fatalf("盗用之后新令牌也应该失效：%v", err)
	}
}

func TestSessionRotateRace(t *testing.T) {
	s := newSessionTest(t)
	tok, info := login(t, s, true)
	age(t, s, info.ID, "rotated_at", rotateEvery+time.Minute)
	a, _ := s.Rotate(tok, info)
	b, _ := s.Rotate(tok, info)
	if a == "" || b != "" {
		t.Fatalf("同一个令牌只能换一次：%q %q", a, b)
	}
}

func TestSessionPolicy(t *testing.T) {
	s := newSessionTest(t)
	tok, info := login(t, s, true)
	age(t, s, info.ID, "seen_at", 8*24*time.Hour)
	if _, _, err := s.Session(tok); err != ErrNoSession {
		t.Fatal("默认闲置 7 天应该退出")
	}

	// 不限制：闲置一年、登录两年都还在。
	s.SetPolicy(Policy{})
	tok, info = login(t, s, true)
	age(t, s, info.ID, "seen_at", 365*24*time.Hour)
	age(t, s, info.ID, "created_at", 2*365*24*time.Hour)
	if _, _, err := s.Session(tok); err != nil {
		t.Fatalf("不限制时会话应该一直有效：%v", err)
	}

	// 最长时间：从登录起算，一直在用也要重新登录。
	s.SetPolicy(Policy{Idle: time.Hour, Max: 24 * time.Hour})
	tok, info = login(t, s, true)
	age(t, s, info.ID, "created_at", 25*time.Hour)
	if _, _, err := s.Session(tok); err != ErrNoSession {
		t.Fatal("超过最长时间应该退出")
	}

	// 没勾“保持登录”：闲置时长最多 12 小时，即使设置是不限制。
	s.SetPolicy(Policy{})
	tok, info = login(t, s, false)
	age(t, s, info.ID, "seen_at", 11*time.Hour)
	if _, _, err := s.Session(tok); err != nil {
		t.Fatalf("12 小时内应该还在：%v", err)
	}
	age(t, s, info.ID, "seen_at", 13*time.Hour)
	if _, _, err := s.Session(tok); err != ErrNoSession {
		t.Fatal("没勾保持登录的会话闲置超过 12 小时应该退出")
	}
}

func TestSessionSudo(t *testing.T) {
	s := newSessionTest(t)
	tok, info := login(t, s, true)
	age(t, s, info.ID, "verified_at", sudoWindow+time.Minute)
	_, info, _ = s.Session(tok)
	if info.SudoOK() {
		t.Fatal("太久没验证身份，敏感操作应该要求再验证")
	}
	s.MarkVerified(info.ID)
	if _, info, _ = s.Session(tok); !info.SudoOK() {
		t.Fatal("再验证之后应该可以做敏感操作")
	}
	var nilInfo *SessionInfo
	if nilInfo.SudoOK() {
		t.Fatal("没有会话时不能算验证过")
	}
}

func TestSessionList(t *testing.T) {
	s := newSessionTest(t)
	a, ia := login(t, s, true)
	b, ib := login(t, s, false)
	c, _ := login(t, s, true)
	list, err := s.ListSessions(1, ia.ID)
	if err != nil || len(list) != 3 {
		t.Fatalf("应该列出 3 个会话：%v %v", list, err)
	}
	cur := 0
	for _, v := range list {
		if v.Current {
			cur++
			if v.ID != ia.ID {
				t.Fatal("当前设备标错了")
			}
		}
	}
	if cur != 1 {
		t.Fatal("应该正好标出一个当前设备")
	}
	if err := s.RevokeSession(1, ib.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(b); err != ErrNoSession {
		t.Fatal("退出的设备应该失效")
	}
	if err := s.RevokeSession(2, ia.ID); err != ErrNoSuchSession {
		t.Fatal("不能退出别人的会话")
	}
	if n, err := s.RevokeOtherSessions(1, ia.ID); err != nil || n != 1 {
		t.Fatalf("应该退出 1 个其他设备：%d %v", n, err)
	}
	if _, _, err := s.Session(c); err != ErrNoSession {
		t.Fatal("其他设备应该都退出了")
	}
	if _, _, err := s.Session(a); err != nil {
		t.Fatal("当前设备应该保留")
	}
}
