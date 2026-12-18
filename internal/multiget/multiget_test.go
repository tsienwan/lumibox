package multiget

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func small(t *testing.T) {
	old := chunkSize
	chunkSize = 1000
	t.Cleanup(func() { chunkSize = old })
}

type counter struct {
	cur, max, total atomic.Int32
}

func (c *counter) enter() {
	n := c.cur.Add(1)
	c.total.Add(1)
	for {
		m := c.max.Load()
		if n <= m || c.max.CompareAndSwap(m, n) {
			return
		}
	}
}

// server 用 http.ServeContent 提供 data；filter 返回 false 时回答 403。
func server(t *testing.T, data []byte, c *counter, filter func(rg string) bool) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.enter()
		defer c.cur.Add(-1)
		if filter != nil && !filter(r.Header.Get("Range")) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		time.Sleep(5 * time.Millisecond) // 让几个连接有机会同时在取
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func get(t *testing.T, u, rg string) (*http.Response, []byte) {
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	if rg != "" {
		req.Header.Set("Range", rg)
	}
	resp, err := Do(http.DefaultClient, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func TestWholeFile(t *testing.T) {
	small(t)
	data := payload(10500)
	var c counter
	srv := server(t, data, &c, nil)
	resp, b := get(t, srv.URL, "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Length") != "10500" || resp.Header.Get("Content-Range") != "" {
		t.Fatalf("响应头不对：%d %v", resp.StatusCode, resp.Header)
	}
	if !bytes.Equal(b, data) {
		t.Fatal("内容不一致")
	}
	if c.total.Load() != 11 || c.max.Load() < 2 || c.max.Load() > int32(conns) {
		t.Fatalf("应该分 11 段、同时 2 到 %d 个连接：共 %d，最多同时 %d", conns, c.total.Load(), c.max.Load())
	}
}

func TestRanges(t *testing.T) {
	small(t)
	data := payload(10500)
	var c counter
	srv := server(t, data, &c, nil)
	for _, tc := range []struct {
		rg, cr string
		a, b   int
	}{
		{"bytes=1234-", "bytes 1234-10499/10500", 1234, 10500},
		{"bytes=100-5099", "bytes 100-5099/10500", 100, 5100},
		{"bytes=100-99999", "bytes 100-10499/10500", 100, 10500},
		{"bytes=10-20", "bytes 10-20/10500", 10, 21},
		{"bytes=-300", "bytes 10200-10499/10500", 10200, 10500},
	} {
		resp, b := get(t, srv.URL, tc.rg)
		if resp.StatusCode != 206 || resp.Header.Get("Content-Range") != tc.cr {
			t.Fatalf("%s：%d %s", tc.rg, resp.StatusCode, resp.Header.Get("Content-Range"))
		}
		if !bytes.Equal(b, data[tc.a:tc.b]) {
			t.Fatalf("%s：内容不一致", tc.rg)
		}
	}
}

func TestNoRangeSupport(t *testing.T) {
	small(t)
	data := payload(5000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(data)
	}))
	defer srv.Close()
	resp, b := get(t, srv.URL, "")
	if resp.StatusCode != 200 || !bytes.Equal(b, data) {
		t.Fatal("上游不支持 Range 时应该原样交回")
	}
}

func TestEmptyFile(t *testing.T) {
	small(t)
	var c counter
	srv := server(t, nil, &c, nil)
	resp, b := get(t, srv.URL, "")
	if resp.StatusCode != 200 || len(b) != 0 {
		t.Fatalf("空文件：%d %d", resp.StatusCode, len(b))
	}
}

// 网盘不允许并行（后面的段都被拒绝）时，退回单个连接把剩下的取完。
func TestFallback(t *testing.T) {
	small(t)
	data := payload(10500)
	var c counter
	srv := server(t, data, &c, func(rg string) bool {
		return rg == "" || strings.HasPrefix(rg, "bytes=0-") || strings.HasSuffix(rg, "-10499")
	})
	resp, b := get(t, srv.URL, "")
	if resp.StatusCode != 200 || !bytes.Equal(b, data) {
		t.Fatalf("退回单个连接后内容应该完整：%d %d", resp.StatusCode, len(b))
	}
}

// 读到一半关掉：后台的连接都要停下。
func TestCloseEarly(t *testing.T) {
	small(t)
	data := payload(100000)
	var c counter
	srv := server(t, data, &c, nil)
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := Do(http.DefaultClient, req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || !bytes.Equal(buf, data[:1500]) {
		t.Fatal("开头内容不对", err)
	}
	resp.Body.Close()
	time.Sleep(200 * time.Millisecond)
	if n := c.total.Load(); n > int32(conns)+2 {
		t.Fatalf("关掉以后不该继续取：已经发了 %d 个请求", n)
	}
}

// 上游发了一半就不动了：过一会儿断开，从断开的位置接着取，内容完整。
func TestStallResume(t *testing.T) {
	small(t)
	oldIdle := idleTimeout
	idleTimeout = 150 * time.Millisecond
	t.Cleanup(func() { idleTimeout = oldIdle })
	data := payload(10500)
	var stalled atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 第一段和每个并行段的第一次请求都只发一半就卡住。
		if stalled.Add(1) <= 3 {
			s, e, _, _ := parseContentRange("bytes " + strings.TrimPrefix(r.Header.Get("Range"), "bytes=") + "/10500")
			w.Header().Set("Content-Range", "bytes "+strings.TrimPrefix(r.Header.Get("Range"), "bytes=")+"/10500")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[s : s+(e-s+1)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	resp, b := get(t, srv.URL, "")
	if resp.StatusCode != 200 || !bytes.Equal(b, data) {
		t.Fatalf("卡住后应该接着取完：%d %d", resp.StatusCode, len(b))
	}
}
