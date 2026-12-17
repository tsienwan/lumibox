package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 上游连接卡死（发了一半就不动了）时预取会断开重来，不会一直等下去。
func TestSegAheadStall(t *testing.T) {
	old := segIdle
	segIdle = 200 * time.Millisecond
	defer func() { segIdle = old }()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, "half")
			w.(http.Flusher).Flush()
			<-r.Context().Done() // 卡住，直到对方断开
			return
		}
		io.WriteString(w, "SEGMENT")
	}))
	defer up.Close()
	fetch := func(ctx context.Context, u string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		return up.Client().Do(req)
	}
	var c segAheadCache
	c.remember("f", []string{up.URL + "/0.ts", up.URL + "/1.ts"})
	start := time.Now()
	c.ahead("f", up.URL+"/0.ts", fetch)
	e := c.get("f", up.URL+"/1.ts")
	if e == nil {
		t.Fatal("应该在预取下一个分片")
	}
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("卡死的连接没有断开")
	}
	if !e.ok || string(e.body) != "SEGMENT" || calls.Load() != 2 {
		t.Fatalf("卡死后应该重试成功：%v %q %d", e.ok, e.body, calls.Load())
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("断开卡死的连接太慢：%v", d)
	}
}
