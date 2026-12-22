package flow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func tagged(src Source) context.Context {
	return With(context.Background(), Tag{User: 1, Source: src})
}

// took 读完 r，返回花了多久。
func took(t *testing.T, r io.Reader, want int) time.Duration {
	t.Helper()
	start := time.Now()
	b, err := io.ReadAll(r)
	if err != nil || len(b) != want {
		t.Fatalf("读到 %d 字节，应为 %d：%v", len(b), want, err)
	}
	return time.Since(start)
}

func between(t *testing.T, what string, d, low, high time.Duration) {
	t.Helper()
	if d < low || d > high {
		t.Errorf("%s 用了 %v，应在 %v 到 %v 之间", what, d, low, high)
	}
}

func TestLimitRate(t *testing.T) {
	var m Meter
	data := make([]byte, 400<<10)
	between(t, "不限速", took(t, m.ToClient(tagged(Web), bytes.NewReader(data)), len(data)), 0, 200*time.Millisecond)

	m.SetLimits(Limits{Download: 1 << 20, Task: 400 << 10})
	// 400 KB 按 1 MB/s 是 0.4 秒，减去开头可以多传的 0.1 秒。
	between(t, "下载", took(t, m.ToClient(tagged(Web), bytes.NewReader(data)), len(data)), 200*time.Millisecond, time.Second)
	between(t, "上传没有限", took(t, m.FromClient(tagged(Web), bytes.NewReader(data)), len(data)), 0, 200*time.Millisecond)
	between(t, "任务按任务的来", took(t, m.FromRemote(tagged(Task), bytes.NewReader(data)), len(data)), 700*time.Millisecond, 2*time.Second)
	between(t, "没写来历的不限", took(t, m.ToClient(context.Background(), bytes.NewReader(data)), len(data)), 0, 200*time.Millisecond)

	var buf bytes.Buffer
	start := time.Now()
	if n, err := m.Writer(tagged(Web), &buf).Write(data); n != len(data) || err != nil || buf.Len() != len(data) {
		t.Fatalf("写了 %d %v", n, err)
	}
	between(t, "边算边写", time.Since(start), 200*time.Millisecond, time.Second)
}

// 几个一起传的分同一份额度；进和出各算各的。
func TestLimitShared(t *testing.T) {
	var m Meter
	m.SetLimits(Limits{Download: 1 << 20})
	data := make([]byte, 100<<10)
	start := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { io.Copy(io.Discard, m.ToClient(tagged(Web), bytes.NewReader(data))) })
	}
	wg.Go(func() {
		io.Copy(io.Discard, m.FromRemote(tagged(Web), bytes.NewReader(make([]byte, 400<<10))))
	})
	wg.Wait()
	between(t, "四个一起", time.Since(start), 200*time.Millisecond, time.Second)
}

// 改了设置，正在传的马上跟着变：从很慢改成不限，立刻就传完；从不限改成限，后面就慢下来。
func TestLimitChange(t *testing.T) {
	var m Meter
	m.SetLimits(Limits{Upload: 1 << 10})
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		io.Copy(io.Discard, m.FromClient(tagged(Web), bytes.NewReader(make([]byte, 200<<10))))
		done <- time.Since(start)
	}()
	time.Sleep(200 * time.Millisecond)
	m.SetLimits(Limits{})
	select {
	case d := <-done:
		between(t, "放开之后", d, 200*time.Millisecond, time.Second)
	case <-time.After(3 * time.Second):
		t.Fatal("放开限速之后还在慢慢传")
	}

	r := m.FromClient(tagged(Web), bytes.NewReader(make([]byte, 300<<10)))
	io.CopyN(io.Discard, r, 100<<10)
	m.SetLimits(Limits{Upload: 1 << 20})
	between(t, "开始限之后", took(t, r, 200<<10), 50*time.Millisecond, time.Second)
}

func TestLimitCancel(t *testing.T) {
	var m Meter
	m.SetLimits(Limits{Download: 1 << 10})
	ctx, cancel := context.WithCancel(tagged(Web))
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err := io.Copy(io.Discard, m.ToClient(ctx, bytes.NewReader(make([]byte, 1<<20))))
	if !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("取消之后应该马上停：%v，用了 %v", err, time.Since(start))
	}
}

func TestLimitWindow(t *testing.T) {
	zone := time.FixedZone("test", 8*3600)
	at := func(h, m int) time.Time { return time.Date(2030, 1, 2, h, m, 0, 0, zone).UTC() }
	day := &limits{rates: [classes]int64{5}, from: 8 * 60, to: 23 * 60, zone: zone}
	night := &limits{rates: [classes]int64{5}, from: 22 * 60, to: 6 * 60, zone: zone}
	for _, c := range []struct {
		l    *limits
		h, m int
		want int64
	}{{day, 7, 59, 0}, {day, 8, 0, 5}, {day, 22, 59, 5}, {day, 23, 0, 0}, {night, 21, 59, 0}, {night, 22, 0, 5}, {night, 0, 0, 5}, {night, 5, 59, 5}, {night, 6, 0, 0}} {
		if got := c.l.rate(download, at(c.h, c.m)); got != c.want {
			t.Errorf("%d-%d 在 %02d:%02d 是 %d，应为 %d", c.l.from, c.l.to, c.h, c.m, got, c.want)
		}
	}
	if day.rate(upload, at(12, 0)) != 0 {
		t.Error("没设的那一类不该限")
	}
}

// 出站请求的请求体和响应体都要限；没写来历的请求（列目录、查用量）原样过去。
func TestTransport(t *testing.T) {
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.Write(make([]byte, 300<<10))
	}))
	defer srv.Close()
	var m Meter
	m.SetLimits(Limits{Download: 1 << 20, Upload: 1 << 20})
	c := &http.Client{Transport: m.Transport(http.DefaultTransport, 7)}
	do := func(ctx context.Context) time.Duration {
		start := time.Now()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, srv.URL, bytes.NewReader(make([]byte, 300<<10)))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); len(b) != 300<<10 || len(got) != 300<<10 || resp.Request.ContentLength != 300<<10 {
			t.Fatalf("内容不对：收 %d 发 %d", len(b), len(got))
		}
		return time.Since(start)
	}
	between(t, "带来历的请求", do(tagged(Web)), 300*time.Millisecond, 2*time.Second)
	between(t, "没写来历的请求", do(context.Background()), 0, 200*time.Millisecond)
}
