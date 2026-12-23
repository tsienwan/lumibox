package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func newLimiter() *Service { return New(nil) }

// guess 占名额并报告结果，返回有没有真的核对。
func guess(t *testing.T, s *Service, ip string, ok bool) bool {
	t.Helper()
	done, err := s.Attempt(t.Context(), ip)
	if errors.Is(err, ErrRateLimit) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	done(ok)
	return true
}

func TestAttemptCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newLimiter()
		locked := []string{}
		s.OnLocked = func(ip string) { locked = append(locked, ip) }
		// 输对不算失败，也不清零。
		for i := range MaxFails {
			if !guess(t, s, "192.0.2.1", true) || !guess(t, s, "192.0.2.1", false) {
				t.Fatalf("第 %d 次就被拦了", i+1)
			}
		}
		if guess(t, s, "192.0.2.1", true) || guess(t, s, "::ffff:192.0.2.1", true) {
			t.Error("应该暂停，同一个地址的 IPv4 映射写法也一样")
		}
		if !guess(t, s, "192.0.2.2", true) {
			t.Error("别的地址不受影响")
		}
		if len(locked) != 1 || locked[0] != "192.0.2.1" {
			t.Error(locked)
		}
		time.Sleep(LockFor + time.Second)
		if !guess(t, s, "192.0.2.1", false) {
			t.Error("过了暂停的时间应该能再试")
		}
		// 15 分钟没有失败就清零。
		for range MaxFails - 2 {
			guess(t, s, "192.0.2.1", false)
		}
		time.Sleep(forgetAfter + time.Second)
		guess(t, s, "192.0.2.1", false)
		if !guess(t, s, "192.0.2.1", true) {
			t.Error("很久以前的失败不该算进来")
		}
	})
}

// 名额满了先等：前面的对了就轮到后面的，暂停了就都拦下，请求断了就不等。
func TestAttemptWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newLimiter()
		var checked, refused, inUse, peak atomic.Int32
		batch := func(n int, ok bool) {
			var wg sync.WaitGroup
			for range n {
				wg.Go(func() {
					done, err := s.Attempt(t.Context(), "192.0.2.1")
					if err != nil {
						refused.Add(1)
						return
					}
					checked.Add(1)
					peak.Store(max(peak.Load(), inUse.Add(1)))
					time.Sleep(time.Millisecond)
					inUse.Add(-1)
					done(ok)
				})
			}
			wg.Wait()
		}
		if batch(100, true); checked.Load() != 100 || peak.Load() > MaxFails || len(s.fails) != 0 {
			t.Errorf("都对：核对了 %d 次，最多同时 %d 个，还留着 %d 条计数", checked.Load(), peak.Load(), len(s.fails))
		}
		checked.Store(0)
		if batch(100, false); checked.Load() != MaxFails || refused.Load() != 100-MaxFails {
			t.Errorf("都错：核对了 %d 次，拦下 %d 次", checked.Load(), refused.Load())
		}

		var dones []func(bool)
		for range MaxFails {
			done, err := s.Attempt(t.Context(), "192.0.2.3")
			if err != nil {
				t.Fatal(err)
			}
			dones = append(dones, done)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.Attempt(ctx, "192.0.2.3"); !errors.Is(err, context.DeadlineExceeded) {
			t.Error("请求断了就不该再等：", err)
		}
		for range maxWaiting {
			go func() {
				if done, err := s.Attempt(t.Context(), "192.0.2.3"); err == nil {
					done(true)
				}
			}()
		}
		synctest.Wait()
		if _, err := s.Attempt(t.Context(), "192.0.2.3"); err != ErrBusy {
			t.Error("排队的太多应该直接报忙：", err)
		}
		for _, done := range dones {
			done(true)
		}
		synctest.Wait()
		if s.fails["192.0.2.3"] != nil {
			t.Errorf("用完应该清掉：%+v", s.fails["192.0.2.3"])
		}
	})
}

// IPv6 一个 /64 算一个来源；整个 /48 另有一层宽得多的限制，单独一个 /64 碰不到它。
func TestAttemptIPv6(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newLimiter()
		n := 0
		for i := range 8 {
			if guess(t, s, fmt.Sprintf("2001:db8:1:1::%x", i+1), false) {
				n++
			}
		}
		if n != MaxFails {
			t.Errorf("同一个 /64 里换地址，核对了 %d 次", n)
		}
		for i := range 200 {
			if guess(t, s, fmt.Sprintf("2001:db8:1:%x::1", i+2), false) {
				n++
			}
		}
		if n != maxSiteFails {
			t.Errorf("同一个 /48 里换 /64，核对了 %d 次", n)
		}
		if !guess(t, s, "2001:db8:2::1", true) {
			t.Error("别的 /48 不受影响")
		}
		time.Sleep(LockFor + time.Second)
		if !guess(t, s, "2001:db8:1:ffff::1", true) {
			t.Error("过了暂停的时间应该能再试")
		}
		// 一个 /64 一直猜，不能把同一个 /48 里的别人也挡住。
		for range 30 {
			for guess(t, s, "2001:db8:3:1::1", false) {
			}
			if !guess(t, s, "2001:db8:3:2::1", true) {
				t.Fatal("别的 /64 被连累了")
			}
			time.Sleep(LockFor + time.Second)
		}
	})
}

// 同时在算的哈希不超过名额；排队的跟着请求取消，太多了直接报忙。
func TestHashSlots(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	for range cap(hashing) {
		hashing <- struct{}{}
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	full := maxQueued + cap(signIn.turn)
	for range full {
		wg.Go(func() {
			if ok, err := CheckPassword(ctx, h, "correct horse"); ok || !errors.Is(err, context.Canceled) {
				t.Errorf("名额占满时应该一直等到取消：%v %v", ok, err)
			}
		})
	}
	for deadline := time.Now().Add(5 * time.Second); int(signIn.count.Load()) < full; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("没排上队", signIn.count.Load())
		}
	}
	if _, err := CheckPassword(t.Context(), h, "correct horse"); err != ErrBusy {
		t.Error("排队的太多应该直接报忙：", err)
	}
	cancel()
	wg.Wait()
	for range cap(hashing) {
		<-hashing
	}
	if ok, err := CheckPassword(t.Context(), h, "correct horse"); !ok || err != nil {
		t.Error("名额放出来之后应该能核对：", ok, err)
	}
	if signIn.count.Load() != 0 || len(signIn.turn) != 0 || len(hashing) != 0 {
		t.Error("名额没还回来：", signIn.count.Load(), len(signIn.turn), len(hashing))
	}
}

// 分享、目录的密码把自己那一组占满时，最多用掉一个名额，登录照常；反过来登录排满时，它们也不会多占。
func TestLinkPasswordsQueueApart(t *testing.T) {
	s := newSessionTest(t)
	h, err := HashPassword("4321")
	if err != nil {
		t.Fatal(err)
	}
	byLink.turn <- struct{}{} // 这一组正在算的那一个，一直没算完
	hashing <- struct{}{}
	byLink.count.Add(1)
	defer func() { <-byLink.turn; <-hashing; byLink.count.Add(-1) }()
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for i := range maxQueued {
		wg.Go(func() { s.TryPassword(ctx, fmt.Sprintf("2001:db8:0:%x::1", i), h, "4321") })
	}
	for deadline := time.Now().Add(5 * time.Second); int(byLink.count.Load()) < maxQueued+cap(byLink.turn); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("没排上队", byLink.count.Load())
		}
	}
	if _, err := s.TryPassword(t.Context(), "2001:db8:1::1", h, "4321"); err != ErrBusy {
		t.Error("这一组排满了应该直接报忙：", err)
	}
	if _, _, _, err := s.Login(t.Context(), "erin", "password1", "192.0.2.1", "", true); err != nil {
		t.Error("不该影响登录：", err)
	}
}

// 没核对成的不能算密码不对，也不能算猜错。
func TestBusyIsNotAFailure(t *testing.T) {
	s := newSessionTest(t)
	for range cap(hashing) {
		hashing <- struct{}{}
	}
	for range MaxFails + 1 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		if _, _, _, err := s.Login(ctx, "erin", "password1", "192.0.2.1", "", true); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		cancel()
	}
	for range cap(hashing) {
		<-hashing
	}
	if _, _, _, err := s.Login(t.Context(), "erin", "password1", "192.0.2.1", "", true); err != nil {
		t.Error("应该能登录：", err)
	}
}

// broken 是一个参数不对的哈希：核对它会让算哈希的库直接崩溃。
const broken = "$argon2id$v=19$m=64,t=0,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5"

// 核对到一半崩溃了，占着的名额也要还回去：不然每崩一次少一个，几次之后这个来源就一直等下去。
func TestPanicReturnsSlot(t *testing.T) {
	s := newSessionTest(t)
	u, err := s.UserByName("erin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE users SET pwd_hash = ?`, broken); err != nil {
		t.Fatal(err)
	}
	for name, check := range map[string]func(ctx context.Context) error{
		"登录": func(ctx context.Context) error {
			_, _, _, err := s.Login(ctx, "erin", "password1", "192.0.2.1", "", true)
			return err
		},
		"改密码": func(ctx context.Context) error {
			return s.ChangePassword(ctx, u, "password1", "password2", "192.0.2.2", "")
		},
		"目录和分享的密码": func(ctx context.Context) error {
			_, err := s.TryPassword(ctx, "192.0.2.3", broken, "4321")
			return err
		},
	} {
		for i := range MaxFails + 1 {
			err, crashed := func() (err error, crashed bool) {
				defer func() { crashed = recover() != nil }()
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				return check(ctx), false
			}()
			if !crashed {
				t.Fatalf("%s：第 %d 次没有走到核对那一步：%v", name, i+1, err)
			}
		}
	}
	if len(signIn.turn) != 0 || len(byLink.turn) != 0 || len(hashing) != 0 {
		t.Error("算哈希的名额也要还回来")
	}
}
