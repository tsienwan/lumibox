package archive

import (
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/sysmem"
)

// 几 KB 的压缩包打开时可能要占几百 MB：目录里写着一百万个文件，或者要用很大的字典才解得开。
// 单个最多占多少各自核对过，可几个人同时打开，加起来照样能把小内存的机器撑满，整个程序被系统杀掉。
// 所以打开压缩包共用一份额度：内存在申请之前先从这里占，不够就排队；用完、出错、对方断开时还回去。

// ErrBusy 表示同时打开的压缩包太多，排了一阵还没轮到。
var ErrBusy = errors.New("同时打开的压缩包太多，服务器内存不够用，请稍后再试")

// busyAfter 是网页上的请求最多排多久；解压任务一直排到轮到为止。
const busyAfter = 30 * time.Second

// budget 是这份额度，分成两份：小的（多数的列目录、看 zip 里的一张图）和大的（解开要用几十 MB 以上的字典）。
// 大的常常一占就是很久（解压任务、网速慢的下载），分开算，别人才不至于连目录都打不开。
//
// 要用多少往往读到一半才知道，所以是边读边加的。几个人都加到一半、谁也加不上去就会互相等死，
// 因此另外允许一个人超出，同一时间只有一个：他不用等谁，总能做完。
type budget struct {
	small int64 // 占的不超过这么多算小的
	most  int64 // 一个人最多占多少，再多就不打开

	mu    sync.Mutex
	free  [2]int64      // 小的、大的各还剩多少
	over  *lease        // 允许超出的那一个，他占的不算在上面两份里
	freed chan struct{} // 有人让出时关掉，再换一个新的
}

// newBudget 按程序能用的内存 mem 分配额度。图片解码另有一份（见 imgload），两份都占满时还要给超出的那一个和别的留地方。
func newBudget(mem int64) *budget {
	return &budget{small: mem / 64, most: max(mem/2, 128<<20), free: [2]int64{mem / 16, mem / 6}, freed: make(chan struct{})}
}

var opening = newBudget(func() int64 {
	if m := sysmem.Limit(); m > 0 {
		return m
	}
	return 4 << 30
}())

// lease 是打开一个压缩包占的额度，和读它的数据流一起关掉。
type lease struct {
	ctx  context.Context
	b    *budget
	wait time.Duration // 最多排多久，0 是一直排
	used int64
	src  io.Closer
}

func (b *budget) open(ctx context.Context, wait time.Duration) *lease {
	return &lease{ctx: ctx, b: b, wait: wait}
}

func (b *budget) kind(used int64) int {
	if used > b.small {
		return 1
	}
	return 0
}

// more 再占 n 字节，要在申请内存之前调用。
func (l *lease) more(n int64) error {
	if l == nil {
		return nil
	}
	var late <-chan time.Time
	for {
		freed, err := l.try(n)
		if freed == nil {
			return err
		}
		if late == nil && l.wait > 0 {
			t := time.NewTimer(l.wait)
			defer t.Stop()
			late = t.C
		}
		select {
		case <-freed:
		case <-late:
			return ErrBusy
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
	}
}

// try 占得上就占。占不上时返回的通道在有人让出后关掉。
func (l *lease) try(n int64) (<-chan struct{}, error) {
	b := l.b
	b.mu.Lock()
	defer b.mu.Unlock()
	old, sum := l.used, l.used+n
	if n < 0 || sum > b.most {
		return nil, ErrMemory
	}
	if b.over == l {
		l.used = sum
		return nil, nil
	}
	from, to := b.kind(old), b.kind(sum)
	b.free[from] += old
	switch {
	case b.free[to] >= sum:
		b.free[to] -= sum
	case b.over == nil:
		b.over = l
	default:
		b.free[from] -= old
		return b.freed, nil
	}
	l.used = sum
	if old > 0 && (from != to || b.over == l) {
		b.wake()
	}
	return nil, nil
}

// wake 在有额度让出来之后叫醒排队的。超出的那一个要是已经放得下，就算回额度里，把超出的机会让给别人。
func (b *budget) wake() {
	if o := b.over; o != nil {
		if k := b.kind(o.used); b.free[k] >= o.used {
			b.free[k] -= o.used
			b.over = nil
		}
	}
	close(b.freed)
	b.freed = make(chan struct{})
}

// source 换上正在读的数据流，原来的关掉。
func (l *lease) source(rc io.Closer) {
	if l.src != nil {
		l.src.Close()
	}
	l.src = rc
}

// Close 关掉数据流，把额度还回去。可以重复调用。调用之前要先放开占内存的东西。
func (l *lease) Close() error {
	l.source(nil)
	b := l.b
	if l.used > b.small {
		// 大块的内存回收之后才真的空出来。不先回收就让给下一个，旧的新的会叠在一起，超过说好的总数。
		runtime.GC()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.over == l {
		b.over = nil
	} else {
		b.free[b.kind(l.used)] += l.used
	}
	l.used = 0
	b.wake()
	return nil
}
