package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// budgetFor 换上一份按 mem 分配的额度，用例结束时要原样还回来。
func budgetFor(t *testing.T, mem int64) *budget {
	t.Helper()
	old, b := opening, newBudget(mem)
	opening = b
	t.Cleanup(func() {
		opening = old
		if err := b.idle(mem); err != nil {
			t.Error(err)
		}
	})
	return b
}

func (b *budget) idle(mem int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if want := newBudget(mem).free; b.over != nil || b.free != want {
		return fmt.Errorf("额度没有还清：剩 %v，应该是 %v，超出的 %v", b.free, want, b.over)
	}
	return nil
}

func TestBudget(t *testing.T) {
	const mb = 1 << 20
	b := budgetFor(t, 1<<30) // 小的 64 MB，大的 170 MB
	bg := context.Background()
	take := func(ctx context.Context, wait time.Duration, n int64) (*lease, error) {
		l := b.open(ctx, wait)
		return l, l.more(n)
	}
	first, err := take(bg, 0, 100*mb)
	if err != nil {
		t.Fatal(err)
	}
	second, err := take(bg, 0, 100*mb) // 放不下了，可以有一个超出
	if err != nil || b.over != second {
		t.Fatalf("应该允许一个超出：%v", err)
	}
	if err := second.more(300 * mb); err != nil {
		t.Fatalf("超出的那一个不用等：%v", err)
	}
	if err := second.more(200 * mb); err != ErrMemory {
		t.Fatalf("一个人最多占一半：%v", err)
	}
	if l, err := take(bg, 0, 10*mb); err != nil { // 大的占满了，小的照常
		t.Fatal(err)
	} else {
		l.Close()
	}

	third, err := take(bg, 20*time.Millisecond, 100*mb)
	if err != ErrBusy {
		t.Fatalf("排太久应该告诉对方稍后再试：%v", err)
	}
	third.Close()
	ctx, cancel := context.WithCancel(bg)
	time.AfterFunc(20*time.Millisecond, cancel)
	third, err = take(ctx, time.Hour, 100*mb)
	if err != context.Canceled {
		t.Fatalf("对方断开应该马上不等了：%v", err)
	}
	third.Close()

	got := make(chan error)
	third = b.open(bg, time.Hour)
	go func() { got <- third.more(100 * mb) }()
	select {
	case err := <-got:
		t.Fatalf("应该排队：%v", err)
	case <-time.After(20 * time.Millisecond):
	}
	first.Close()
	first.Close() // 多关一次不能多还
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	second.Close()
	third.Close()
}

// 很多人同时一点一点地加，不能互相等死，也不能超过说好的总数。
func TestBudgetNoDeadlock(t *testing.T) {
	const mem = 1 << 20
	b := budgetFor(t, mem)
	b.most = mem / 2 // 平常最少给 128 MB，这里的数目都很小
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var used, top atomic.Int64
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			r := rand.New(rand.NewSource(int64(i)))
			for range 40 {
				l := b.open(ctx, 0)
				for range r.Intn(6) {
					n := r.Int63n(mem / 12)
					if err := l.more(n); err != nil {
						if err != ErrMemory {
							t.Error(err)
						}
						break
					}
					if now := used.Add(n); now > top.Load() {
						top.Store(now)
					}
					time.Sleep(10 * time.Microsecond)
				}
				used.Add(-l.used)
				l.Close()
			}
		})
	}
	wg.Wait()
	if most := int64(mem/16 + mem/6 + mem/2); top.Load() > most {
		t.Fatalf("最多该占 %d，占到了 %d", most, top.Load())
	}
}

// 几个人同时打开要用大字典的包：轮着来，都能打开，排队的可以随时走。
func TestOpenAtOnce(t *testing.T) {
	budgetFor(t, 128<<20) // 大的 21 MB：放得下一个 16 MB 的字典，另外允许一个超出
	body := plain2("hello")
	b := sevenz(body, folders7([]int{len(body)}, [][]int{{5}}, lzma2))
	openIt := func(ctx context.Context) (io.ReadCloser, error) {
		rc, _, err := Open(ctx, ranged(b), int64(len(b)), "a.7z", "0-0.txt")
		return rc, err
	}
	var now, top atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			rc, err := openIt(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			if n := now.Add(1); n > top.Load() {
				top.Store(n)
			}
			time.Sleep(10 * time.Millisecond)
			s, err := io.ReadAll(rc)
			now.Add(-1)
			rc.Close()
			if err != nil || string(s) != "hello" {
				t.Errorf("内容不对：%q %v", s, err)
			}
		})
	}
	wg.Wait()
	if top.Load() > 2 {
		t.Fatalf("同时最多该有 2 个，有 %d 个", top.Load())
	}

	one, err1 := openIt(context.Background())
	two, err2 := openIt(context.Background())
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	defer one.Close()
	defer two.Close()
	if es, err := list("a.7z", b); err != nil || len(es) != 1 {
		t.Fatalf("列目录用不到字典，不该跟着等：%v %v", es, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := openIt(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("请求取消了应该马上不等：%v，等了 %v", err, time.Since(start))
	}
}

// 还额度之前，占过的大块内存要真的空出来，不然下一个马上申请，两份会叠在一起。
func TestCloseFreesMemory(t *testing.T) {
	budgetFor(t, 128<<20)
	body := plain2("hello")
	b := sevenz(body, folders7([]int{len(body)}, [][]int{{5}}, lzma2))
	heap := func() int64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	runtime.GC()
	before := heap()
	rc, _, err := Open(context.Background(), ranged(b), int64(len(b)), "a.7z", "0-0.txt")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := io.ReadAll(rc); err != nil || string(s) != "hello" {
		t.Fatalf("内容不对：%q %v", s, err)
	}
	rc.Close()
	if left := heap() - before; left > 4<<20 {
		t.Fatalf("关掉以后还占着 %d MB", left>>20)
	}
	if s, err := io.ReadAll(rc); err != nil || len(s) != 0 {
		t.Fatalf("关掉以后读不到东西：%q %v", s, err)
	}
	rc.Close()
}

// 出错、崩溃和正常结束都要把额度还回去（budgetFor 在最后核对）。
func TestBudgetReturned(t *testing.T) {
	const mem = 1 << 30
	b := budgetFor(t, mem)
	body := plain2("hello")
	good := sevenz(body, folders7([]int{len(body)}, [][]int{{5}}, lzma2))
	files := map[string][]byte{
		"a.7z": good, "坏的.7z": good[:len(good)-1], "a.zip": zipOf("a.txt", "b/c.txt"), "坏的.zip": []byte("PK"),
		"a.rar": rar5(64<<20, "a.txt"), "字典太大.rar": rar5(4<<30, "a.txt"), "坏的.rar": []byte("Rar!"), "坏的.tar.gz": []byte("??"), "a.txt": nil,
	}
	for name, f := range files {
		size := int64(len(f))
		es, done, err := List(context.Background(), ranged(f), size, name)
		if err == nil {
			if b.idle(mem) == nil {
				t.Errorf("%s：条目还在用，额度不能先还", name)
			}
			done()
			for _, e := range es {
				if rc, _, err := Open(context.Background(), ranged(f), size, name, e.Path); err == nil {
					rc.Close()
				}
			}
		} else if es != nil || done != nil {
			t.Errorf("%s：出错时不该返回别的", name)
		}
		if _, _, err := Open(context.Background(), ranged(f), size, name, "没有这个"); err == nil {
			t.Errorf("%s：不该打开", name)
		}
		func() {
			defer func() { recover() }()
			Walk(context.Background(), ranged(f), size, name, func(Entry, func() (io.ReadCloser, error)) error { panic("崩溃") })
		}()
		if err := b.idle(mem); err != nil {
			t.Fatalf("%s：%v", name, err)
		}
	}
}

// zip 的结尾也写着有多少个文件，库会先照着申请一张表：1 GB 的空文件就能要走近 300 MB。
func TestZipCount(t *testing.T) {
	many := make([]string, 70_000) // 超过 65535 个，数目写在另一处
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	for _, names := range [][]string{nil, {"a"}, many} {
		b := zipOf(names...)
		if n, err := zipCount(bytes.NewReader(b), int64(len(b))); err != nil || n != uint64(len(names)) {
			t.Fatalf("应该有 %d 个：%d %v", len(names), n, err)
		}
	}

	budgetFor(t, 1<<30)
	le := binary.LittleEndian
	const size, count = 64 << 30, 1 << 31
	end := cat([]byte("PK\x06\x06"), le.AppendUint64(nil, 44), make([]byte, 12), le.AppendUint64(nil, count), le.AppendUint64(nil, count), le.AppendUint64(nil, 100), le.AppendUint64(nil, size-100))
	end = cat(end, []byte("PK\x06\x07\x00\x00\x00\x00"), le.AppendUint64(nil, size), []byte{1, 0, 0, 0}, []byte("PK\x05\x06\x00\x00\x00\x00"), bytes.Repeat([]byte{0xFF}, 12), []byte{0, 0})
	rr := driver.RangeReaderFunc(func(_ context.Context, off, n int64) (io.ReadCloser, error) { // 前面 64 GB 都是空的
		b := make([]byte, n)
		if off+n > size {
			copy(b[max(size-off, 0):], end[max(off-size, 0):])
		}
		return io.NopCloser(bytes.NewReader(b)), nil
	})
	if _, _, err := List(context.Background(), rr, size+int64(len(end)), "a.zip"); err != ErrMemory {
		t.Fatalf("说自己有二十亿个文件的应该打不开：%v", err)
	}
}

// 照目录估的内存不能比实际少，也不能多出太多，不然大一点的正常压缩包就打不开了。
func TestSevenZipCost(t *testing.T) {
	if raceOn {
		t.Skip("带竞态检查时量出来的内存不准")
	}
	const n = 20000
	one := func(int) []byte { return []byte{0x21, 0x21, 1, 0} }
	var flat, pairs [][]int
	for range n {
		flat, pairs = append(flat, []int{1}), append(pairs, []int{1, 1})
	}
	for name, head := range map[string][]byte{
		"固实":     folders7([]int{1}, [][]int{ints(1, 5*n)}, one),
		"非固实":    folders7(ints(1, n), flat, one),
		"一组两个文件": folders7(ints(1, n), pairs, one),
	} {
		b := sevenz(make([]byte, n), head)
		l := newBudget(1<<40).open(context.Background(), 0)
		var err error
		got := int64(allocated(func() { _, _, err = open7z(bytes.NewReader(b), int64(len(b)), l, maxFiles7) }))
		if err != nil {
			t.Fatal(name, err)
		}
		t.Logf("%s：估 %d KB，申请了 %d KB", name, l.used>>10, got>>10)
		if l.used < got*9/10 || l.used > got*2 {
			t.Errorf("%s：估了 %d KB，实际申请了 %d KB", name, l.used>>10, got>>10)
		}
	}
}

// zip 的目录有多大也是读到哪里算到哪里，名字长短不一样时都要差不多。
func TestZipCost(t *testing.T) {
	for _, name := range []string{"%d", "平常的目录/平常的名字 %d.jpg", strings.Repeat("长", 100) + "%d"} {
		var names []string
		for i := range 20000 {
			names = append(names, fmt.Sprintf(name, i))
		}
		b := zipOf(names...)
		l := newBudget(1<<40).open(context.Background(), 0)
		m := &zipMeter{bytes.NewReader(b), l}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		zr, err := zip.NewReader(m, int64(len(b)))
		runtime.GC()
		runtime.ReadMemStats(&after)
		if err != nil || len(zr.File) != len(names) {
			t.Fatal(err)
		}
		got := int64(after.HeapAlloc - before.HeapAlloc)
		t.Logf("估 %d KB，占了 %d KB", l.used>>10, got>>10)
		if l.used < got || l.used > got*2 {
			t.Errorf("%q：估了 %d KB，实际占了 %d KB", name, l.used>>10, got>>10)
		}
	}
}

// ints 是 n 个 v。
func ints(v, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// 几十万个文件的正常 7z 列不出来，解压要照常。
func TestWalkManyFiles(t *testing.T) {
	budgetFor(t, 1<<30)
	const n = 300_000
	b := sevenz(make([]byte, n), folders7([]int{n}, [][]int{ints(1, n)}, func(int) []byte { return []byte{1, 0} }))
	if _, err := list("a.7z", b); err != ErrTooMany {
		t.Fatalf("太多应该说清楚：%v", err)
	}
	got := 0
	err := Walk(context.Background(), ranged(b), int64(len(b)), "a.7z", func(e Entry, open func() (io.ReadCloser, error)) error {
		if got++; got%1000 != 0 {
			return nil
		}
		rc, err := open()
		if err != nil {
			return err
		}
		defer rc.Close()
		_, err = io.ReadFull(rc, make([]byte, 1))
		return err
	})
	if err != nil || got != n {
		t.Fatalf("应该有 %d 个：%d %v", n, got, err)
	}
}
