package cnbase

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tsienwan/lumibox/internal/driver"
)

func TestTreeLookupAndInvalidate(t *testing.T) {
	calls := 0
	listing := map[string][]driver.Entry{
		"r":  {{Name: "a", ID: "1", IsDir: true}, {Name: "f", ID: "2"}},
		"1":  {{Name: "b", ID: "3"}},
		"1x": {{Name: "c", ID: "4"}},
	}
	tr := NewTree("r", func(_ context.Context, _ string, id string) ([]driver.Entry, error) {
		calls++
		return listing[id], nil
	})
	ctx := context.Background()
	e, err := tr.Lookup(ctx, "/a/b")
	if err != nil || e.ID != "3" || calls != 2 {
		t.Fatalf("逐级解析：%+v %v %d", e, err, calls)
	}
	if _, err := tr.Lookup(ctx, "/a/b"); err != nil || calls != 2 {
		t.Fatal("第二次应当命中缓存")
	}
	if _, err := tr.Lookup(ctx, "/f/x"); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("文件下面不能再有东西：%v", err)
	}
	// 目录 a 被换成了另一个 ID：它下面的缓存要一起丢掉。
	listing["r"] = []driver.Entry{{Name: "a", ID: "1x", IsDir: true}}
	if _, err := tr.List(ctx, "/", "r"); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Lookup(ctx, "/a/b"); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("旧目录的子项应当失效：%v", err)
	}
	if _, err := tr.Lookup(ctx, "/f"); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("消失的项应当失效：%v", err)
	}
}

func TestStreamPartsConcurrency(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 103)
	var cur, peak int32
	var mu sync.Mutex
	got := map[int]int{}
	err := StreamParts(context.Background(), bytes.NewReader(data), 103, 10, 3, func(_ context.Context, i int, b []byte) error {
		n := atomic.AddInt32(&cur, 1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		mu.Lock()
		got[i] = len(b)
		mu.Unlock()
		atomic.AddInt32(&cur, -1)
		return nil
	})
	if err != nil || len(got) != 11 || got[10] != 3 || peak > 3 {
		t.Fatalf("分片：%v %v 峰值 %d", err, got, peak)
	}
	err = StreamParts(context.Background(), bytes.NewReader(data[:50]), 103, 10, 2, func(context.Context, int, []byte) error { return nil })
	if err == nil {
		t.Fatal("数据比声明的短时应当报错")
	}
}

func TestRetry(t *testing.T) {
	n := 0
	err := Retry(context.Background(), 5, func() error {
		n++
		if n < 3 {
			return RetryNow
		}
		return Permanent(errors.New("stop"))
	})
	if err == nil || err.Error() != "stop" || n != 3 {
		t.Fatalf("重试：%v %d", err, n)
	}
	if err := Retry(context.Background(), 5, func() error { n++; return driver.ErrNotFound }); !errors.Is(err, driver.ErrNotFound) {
		t.Fatal("ErrNotFound 不应重试")
	}
}

func TestValidName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b"} {
		if ValidName(bad) == nil {
			t.Fatalf("%q 应当不合法", bad)
		}
	}
	if ValidName("正常 名字.txt") != nil {
		t.Fatal("正常名字应当合法")
	}
}
