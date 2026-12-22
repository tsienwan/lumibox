package flow

import (
	"sync"
	"time"
)

// 三类传输各限各的，每一类由所有人分。
const (
	download = iota
	upload
	task
	classes
)

// Limits 是限速的设置，字节每秒，0 表示不限。
type Limits struct {
	Download, Upload, Task int64
	// 只在每天的 [From, To) 这段时间里限（从 0 点算起的分钟数，To 可以早于 From，表示跨过半夜）；相等表示全天。
	From, To int
	Zone     *time.Location
}

type limits struct {
	rates    [classes]int64
	from, to int
	zone     *time.Location
	changed  chan struct{} // 设置改了就关掉，叫醒正在等的
}

// SetLimits 换上新的限速，进行中的传输马上按新的来。
func (m *Meter) SetLimits(l Limits) {
	var n *limits
	if l.Download > 0 || l.Upload > 0 || l.Task > 0 {
		n = &limits{rates: [classes]int64{l.Download, l.Upload, l.Task}, from: l.From, to: l.To, zone: l.Zone, changed: make(chan struct{})}
		if n.zone == nil {
			n.zone = time.Local
		}
	}
	old := m.limits.Swap(n)
	for i := range m.buckets {
		m.buckets[i].reset()
	}
	if old != nil {
		close(old.changed)
	}
}

// rate 返回这类传输现在的上限，0 表示不限。
func (l *limits) rate(class int, now time.Time) int64 {
	r := l.rates[class]
	if r <= 0 || l.from == l.to {
		return r
	}
	t := now.In(l.zone)
	at := t.Hour()*60 + t.Minute()
	inside := l.from <= at && at < l.to
	if l.from > l.to {
		inside = at >= l.from || at < l.to
	}
	if !inside {
		return 0
	}
	return r
}

func (l lane) rate() int64 {
	if l.tag.Source == "" {
		return 0
	}
	cur := l.m.limits.Load()
	if cur == nil {
		return 0
	}
	return cur.rate(l.class, time.Now())
}

// slice 是限速时一次最多传多少：大约二十分之一秒的量。切得小，几十个连接一起传时每个都不会停太久，
// 不会被对面当成断线，新来的也很快轮得到。
func slice(rate int64) int { return int(min(32<<10, max(1<<10, rate/20))) }

// wait 按 rate 给 n 个字节排队，等到这些字节该传完的时候返回；传输取消了返回原因。
func (l lane) wait(n int, rate int64) error {
	cur := l.m.limits.Load()
	d := l.m.buckets[l.class*2+l.dir].reserve(n, rate)
	if d <= 0 || cur == nil {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-cur.changed:
		return nil
	case <-l.ctx.Done():
		return l.ctx.Err()
	}
}

// credit 是空闲之后可以一下子多传的量，免得每一小段都要睡一觉。
const credit = 100 * time.Millisecond

// bucket 记着排好队的字节什么时候传完。
type bucket struct {
	mu   sync.Mutex
	next time.Time
}

func (b *bucket) reserve(n int, rate int64) time.Duration {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if low := now.Add(-credit); b.next.Before(low) {
		b.next = low
	}
	b.next = b.next.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
	return b.next.Sub(now)
}

func (b *bucket) reset() {
	b.mu.Lock()
	b.next = time.Time{}
	b.mu.Unlock()
}
