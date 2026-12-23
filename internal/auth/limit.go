package auth

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/tsienwan/lumibox/internal/httpsec"
)

// 猜密码的限速。登录、两步验证、再验证身份、目录密码、分享和收文件链接的密码、应用密码、API 令牌共用。
//
// 按来源计（IPv4 是一个地址，IPv6 是一个 /64，见 httpsec.Source），不按账号：按账号锁的话，
// 别人在外面一直试错，就能让主人也登不进来。一个来源连着 5 次没通过就暂停 5 分钟；15 分钟没有失败就清零。
//
// 成功不会清零：要是任何一次成功都清零，攻击者猜几次别人的密码，再用自己的账号登录一次，就能一直猜下去。
//
// 核对之前先占一个名额，知道对错之后再还（Attempt）：没通过的次数加上正在核对的，合起来不超过 5。
// 要是先查次数、核对完再记，同时发来的一批请求都赶在记下失败之前通过了检查，发多少就能猜多少。
// 名额满了就等前面的核对完，不直接拒绝：同步软件会同时发来很多 WebDAV 请求，密码都是对的，不能误伤。

// 连着失败几次后暂停多久。
const (
	MaxFails = 5
	LockFor  = 5 * time.Minute
)

const (
	forgetAfter = 15 * time.Minute
	// 能拿到一整个 /48 的人还可以在六万多个 /64 之间换，所以整段再限一层：5 分钟里最多 50 次。
	// 放得很宽，因为有的运营商把一个 /48 分给很多人用，不能让其中一个人把大家都挡住（单个 /64 5 分钟里最多记 5 次）。
	maxSiteFails = 50
	// 同一个来源最多多少个请求在等名额。
	maxWaiting = 256
)

var (
	ErrRateLimit = errors.New("尝试次数太多，请稍后再试")
	ErrBusy      = errors.New("服务器正忙，请稍后再试")
)

type failCount struct {
	n     int // 没通过的次数
	until time.Time
	last  time.Time // 最近一次没通过；整段的计数里是这一轮开始的时间

	busy    int           // 正在核对的
	waiting int           // 在等名额的
	freed   chan struct{} // 有人等的时候才有；还了名额就关掉它，叫醒大家再看一次
}

// Attempt 在核对密码、动态码、令牌之前占一个名额，ip 必须是网关算出的真实客户端地址。
// 被暂停时返回 ErrRateLimit；名额满了就等，ctx 取消时不再等。
// 知道结果之后一定要调一次 done：没通过传 false；通过了，或者没核对成（请求断了、服务器忙），传 true。
// 要用 defer 调：核对到一半崩溃了也得把名额还回去，不然这个来源会一直少一个。
func (s *Service) Attempt(ctx context.Context, ip string) (done func(ok bool), err error) {
	return s.attempt(ctx, httpsec.Source(ip), ip)
}

// attempt 同 Attempt，按 key 计数。
func (s *Service) attempt(ctx context.Context, key, ip string) (func(ok bool), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		now := time.Now()
		if s.paused(key, now) || s.paused(httpsec.Site(ip), now) {
			s.mu.Unlock()
			return nil, ErrRateLimit
		}
		f := s.fails[key]
		if f == nil {
			f = &failCount{}
			s.fails[key] = f
		}
		if now.Sub(f.last) > forgetAfter {
			f.n = 0
		}
		if f.n+f.busy < MaxFails {
			f.busy++
			s.mu.Unlock()
			return func(ok bool) { s.finish(key, ip, ok) }, nil
		}
		if f.waiting >= maxWaiting {
			s.mu.Unlock()
			return nil, ErrBusy
		}
		if f.freed == nil {
			f.freed = make(chan struct{})
		}
		freed := f.freed
		f.waiting++
		s.mu.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
		}
		s.mu.Lock()
		f.waiting--
		s.drop(key)
		s.mu.Unlock()
	}
}

func (s *Service) paused(key string, now time.Time) bool {
	f := s.fails[key]
	return f != nil && now.Before(f.until)
}

// finish 还名额，没通过的记一次失败。
func (s *Service) finish(key, ip string, ok bool) {
	s.mu.Lock()
	f := s.fails[key]
	f.busy--
	locked := !ok && s.countFail(f, ip)
	if f.freed != nil {
		close(f.freed)
		f.freed = nil
	}
	s.drop(key)
	s.mu.Unlock()
	if locked && s.OnLocked != nil {
		s.OnLocked(httpsec.Source(ip))
	}
}

// drop 去掉没有失败、也没人在用的计数，不让正常的来源一直占着内存。
func (s *Service) drop(key string) {
	if f := s.fails[key]; f != nil && f.n == 0 && f.busy == 0 && f.waiting == 0 && !time.Now().Before(f.until) {
		delete(s.fails, key)
	}
}

// countFail 记一次失败，返回这个来源是不是刚好被暂停了。
func (s *Service) countFail(f *failCount, ip string) (locked bool) {
	now := time.Now()
	f.n++
	f.last = now
	if f.n >= MaxFails {
		f.until = now.Add(LockFor)
		f.n = 0
		locked = true
	}
	if site := httpsec.Site(ip); site != "" {
		w := s.fails[site]
		if w == nil || !now.Before(w.until) && now.Sub(w.last) > LockFor {
			w = &failCount{last: now}
			s.fails[site] = w
		}
		if w.n++; w.n >= maxSiteFails {
			w.until = now.Add(LockFor)
		}
	}
	if len(s.fails) > 10000 && now.Sub(s.swept) > time.Minute { // 防止被大量地址撑爆内存
		s.swept = now
		for k, v := range s.fails {
			if now.Sub(v.last) > forgetAfter && v.busy == 0 && v.waiting == 0 {
				delete(s.fails, k)
			}
		}
	}
	return locked
}

// TryPassword 核对一个设在目录、分享或收文件链接上的密码，次数和登录一起限，算哈希的名额另排一队（见 byLink）。hash 为空时总是不对。
func (s *Service) TryPassword(ctx context.Context, ip, hash, pwd string) (bool, error) {
	done, err := s.Attempt(ctx, ip)
	if err != nil {
		return false, err
	}
	ok := true
	defer func() { done(ok) }()
	good, err := byLink.check(ctx, hash, pwd)
	ok = good || err != nil
	return good, err
}

// Hasher 返回给用户 uid 设的新密码（目录、分享、收文件链接）算哈希的函数。
// 一个人同时最多算几个，多的等着：不然他一次建很多带密码的分享，就把名额全占了，别人登录不了。
func (s *Service) Hasher(ctx context.Context, uid int64) func(pwd string) (string, error) {
	return func(pwd string) (string, error) {
		done, err := s.attempt(ctx, "hash|"+strconv.FormatInt(uid, 10), "")
		if err != nil {
			return "", err
		}
		defer done(true)
		return hashPassword(ctx, pwd)
	}
}
