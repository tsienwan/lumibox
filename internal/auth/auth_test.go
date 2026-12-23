package auth

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/store"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		hash, pwd string
		want      bool
	}{{h, "correct horse", true}, {h, "wrong horse", false}, {"garbage", "x", false}, {"", "", false}} {
		if ok, err := CheckPassword(t.Context(), c.hash, c.pwd); ok != c.want || err != nil {
			t.Fatalf("密码校验不对：%q %q：%v %v", c.hash, c.pwd, ok, err)
		}
	}
}

func TestSetupLoginSession(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(db)
	if !s.NeedsSetup() {
		t.Fatal("空库应该需要初始化")
	}
	tok := s.NewSetupToken()
	if _, err := s.Setup("wrong", "admin", "password1"); err != ErrBadSetup {
		t.Fatalf("错误的初始化令牌应该被拒绝：%v", err)
	}
	if _, err := s.Setup(tok, "admin", "short"); err != ErrWeakPassword {
		t.Fatalf("太短的密码应该被拒绝：%v", err)
	}
	if _, err := s.Setup(tok, "admin", "password1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Setup(tok, "admin2", "password1"); err != ErrSetupDone {
		t.Fatalf("初始化只能做一次：%v", err)
	}
	if _, _, _, err := s.Login(t.Context(), "admin", "nope-nope", "192.0.2.1", "", true); err != ErrBadLogin {
		t.Fatalf("错误密码应该失败：%v", err)
	}
	sess, u, _, err := s.Login(t.Context(), "ADMIN", "password1", "192.0.2.1", "ua", true)
	if err != nil || !u.IsAdmin() {
		t.Fatalf("登录失败：%v", err)
	}
	if got, _, err := s.Session(sess); err != nil || got.Name != "admin" {
		t.Fatalf("会话无效：%v", err)
	}
	s.Logout(sess)
	if _, _, err := s.Session(sess); err == nil {
		t.Fatal("退出后会话应该失效")
	}
}

func TestLoginRateLimit(t *testing.T) {
	db, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer db.Close()
	s := New(db)
	s.CreateUser("bob", "password1", RoleUser, "/")
	for i := 0; i < 5; i++ {
		s.Login(t.Context(), "bob", "bad-password", "198.51.100.7", "", true)
	}
	if _, _, _, err := s.Login(t.Context(), "bob", "password1", "198.51.100.7", "", true); err != ErrRateLimit {
		t.Fatalf("连续失败后应该被限流：%v", err)
	}
	if _, _, _, err := s.Login(t.Context(), "bob", "password1", "198.51.100.8", "", true); err != nil {
		t.Fatalf("别的地址不应该受影响：%v", err)
	}
	// 自己的账号登录成功不会清掉失败次数：不然猜几次别人的密码、再登录一次自己的，就能一直猜下去。
	s.CreateUser("eve", "password1", RoleUser, "/")
	for i := 0; i < 4; i++ {
		s.Login(t.Context(), "bob", "bad-password", "203.0.113.5", "", true)
	}
	if _, _, _, err := s.Login(t.Context(), "eve", "password1", "203.0.113.5", "", true); err != nil {
		t.Fatalf("还没到上限时应该能登录：%v", err)
	}
	s.Login(t.Context(), "bob", "bad-password", "203.0.113.5", "", true)
	if _, _, _, err := s.Login(t.Context(), "bob", "password1", "203.0.113.5", "", true); err != ErrRateLimit {
		t.Fatalf("成功登录别的账号不能清掉失败次数：%v", err)
	}
}

type memSecrets map[string][]byte

func (m memSecrets) Put(n string, v []byte) error { m[n] = append([]byte(nil), v...); return nil }
func (m memSecrets) Get(n string) ([]byte, error) {
	if v, ok := m[n]; ok {
		return v, nil
	}
	return nil, ErrNoSecrets
}
func (m memSecrets) Delete(n string) error { delete(m, n); return nil }

func TestTOTPLoginAndRecovery(t *testing.T) {
	db, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer db.Close()
	s := New(db)
	s.SetSecrets(memSecrets{})
	u, _ := s.CreateUser("carol", "password1", RoleUser, "/")
	if _, _, err := s.TOTPBegin(u, "测试"); err != nil {
		t.Fatal(err)
	}
	secret := s.pending[u.ID].secret
	now := time.Now()
	codes, err := s.TOTPFinish(u, totpAt(secret, now.Unix()/totpPeriod))
	if err != nil || len(codes) != 10 {
		t.Fatalf("绑定动态码失败：%v", err)
	}
	tok, _, ticket, err := s.Login(t.Context(), "carol", "password1", "192.0.2.9", "", true)
	if err != nil || tok != "" || ticket == "" {
		t.Fatalf("绑定动态码后应该返回票据：%q %q %v", tok, ticket, err)
	}
	// 同一个时间步的码不能用第二次。
	if _, _, _, err := s.LoginSecondFactor(t.Context(), ticket, totpAt(secret, now.Unix()/totpPeriod), "192.0.2.9", ""); err != ErrBadCode {
		t.Fatalf("重放的动态码应该被拒绝：%v", err)
	}
	if _, _, _, err := s.LoginSecondFactor(t.Context(), ticket, codes[0], "198.51.100.1", ""); err != ErrTicket {
		t.Fatalf("换了地址的票据应该无效：%v", err)
	}
	if tok, _, persistent, err := s.LoginSecondFactor(t.Context(), ticket, codes[0], "192.0.2.9", ""); err != nil || tok == "" || !persistent {
		t.Fatalf("恢复码应该能登录：%v", err)
	}
	_, _, ticket, _ = s.Login(t.Context(), "carol", "password1", "192.0.2.9", "", true)
	if _, _, _, err := s.LoginSecondFactor(t.Context(), ticket, codes[0], "192.0.2.9", ""); err != ErrBadCode {
		t.Fatalf("恢复码只能用一次：%v", err)
	}
	if s.RecoveryLeft(u.ID) != 9 {
		t.Fatal("剩余恢复码数量不对")
	}
}

func TestAppPassword(t *testing.T) {
	db, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer db.Close()
	s := New(db)
	u, _ := s.CreateUser("dave", "password1", RoleUser, "/")
	plain, item, err := s.CreateAppPassword(u, "手机", []string{"/照片/2024", "/照片", "/文档"}, true)
	if err != nil || len(plain) != 32 || !item.ReadOnly {
		t.Fatalf("生成应用密码失败：%v", err)
	}
	c, err := s.CheckAppPassword(t.Context(), "dave", plain, "192.0.2.1")
	if err != nil || c.User.ID != u.ID || !c.ReadOnly || strings.Join(c.Paths, ",") != "/文档,/照片" {
		t.Fatalf("应用密码校验失败：%v", err)
	}
	if _, err := s.CheckAppPassword(t.Context(), "dave", "password1", "192.0.2.1"); err == nil {
		t.Fatal("登录密码不能用于应用密码")
	}
	if _, err := s.CheckAppPassword(t.Context(), "eve", plain, "192.0.2.1"); err == nil {
		t.Fatal("别人的用户名不能用这个应用密码")
	}
	s.DeleteAppPassword(u.ID, item.ID)
	if _, err := s.CheckAppPassword(t.Context(), "dave", plain, "192.0.2.2"); err == nil {
		t.Fatal("吊销后应该失效")
	}
}
