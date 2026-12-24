package cloud

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cloud/cloudtest"
)

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// tokenServer 每次刷新都换发新的刷新令牌（模仿微软）。
type tokenServer struct {
	mu      sync.Mutex
	refresh string
	calls   int32
}

func (s *tokenServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	atomic.AddInt32(&s.calls, 1)
	r.ParseForm()
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != s.refresh || r.Form.Get("client_id") != "cid" {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
		return
	}
	time.Sleep(20 * time.Millisecond) // 让并发请求叠在一起
	s.refresh = randHex(8)
	json.NewEncoder(w).Encode(map[string]any{"access_token": "at-" + randHex(4), "refresh_token": s.refresh, "expires_in": 3600})
}

func TestTokenRefreshSharedAndSaved(t *testing.T) {
	first := randHex(8)
	ts := &tokenServer{refresh: first}
	srv := httptest.NewServer(ts)
	defer srv.Close()
	env := &cloudtest.Env{FailSaves: 2}
	src := NewTokenSource(env, srv.Client(), OAuth{TokenURL: srv.URL, ClientID: "cid", RefreshToken: first, Service: "测试"})

	var wg sync.WaitGroup
	toks := make([]string, 8)
	for i := range toks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, err := src.Token(context.Background())
			if err != nil {
				t.Error(err)
			}
			toks[i] = tok
		}(i)
	}
	wg.Wait()
	if n := atomic.LoadInt32(&ts.calls); n != 1 {
		t.Fatalf("并发请求应该只刷新一次，实际 %d 次", n)
	}
	for _, tk := range toks {
		if tk != toks[0] {
			t.Fatal("并发请求拿到的令牌不一样")
		}
	}
	// 前两次写回失败，第三次成功。
	if got := env.Saved("refresh_token"); got != ts.refresh {
		t.Fatalf("新的刷新令牌没有写回：%q", got)
	}
	if env.SaveCalls() != 3 {
		t.Fatalf("写回应该重试到成功：%d 次", env.SaveCalls())
	}

	// 作废后再取，用的是新的刷新令牌。
	src.Invalidate(toks[0])
	if _, err := src.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&ts.calls) != 2 || env.Saved("refresh_token") != ts.refresh {
		t.Fatal("第二次刷新没有用新的刷新令牌，或者没有写回")
	}
}

func TestTokenInvalidGrant(t *testing.T) {
	srv := httptest.NewServer(&tokenServer{refresh: "x"})
	defer srv.Close()
	src := NewTokenSource(&cloudtest.Env{}, srv.Client(), OAuth{TokenURL: srv.URL, ClientID: "cid", RefreshToken: "wrong"})
	if _, err := src.Token(context.Background()); !errors.Is(err, ErrReauthorize) {
		t.Fatalf("应该提示重新授权：%v", err)
	}
}

func TestClientRetryAndReauth(t *testing.T) {
	first := randHex(8)
	ts := &tokenServer{refresh: first}
	var n int32
	var lastAuth atomic.Value
	mux := http.NewServeMux()
	mux.Handle("/token", ts)
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"a":1}` {
			t.Errorf("重试时请求体不对：%s", b)
		}
		switch atomic.AddInt32(&n, 1) {
		case 1:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		case 3:
			lastAuth.Store(r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
		default:
			if r.Header.Get("Authorization") == lastAuth.Load() {
				t.Error("401 之后应该换新的令牌")
			}
			w.Write([]byte(`{"ok":true}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	src := NewTokenSource(&cloudtest.Env{}, srv.Client(), OAuth{TokenURL: srv.URL + "/token", ClientID: "cid", RefreshToken: first})
	c := NewClient(srv.Client(), src, "测试", nil)
	c.BaseDelay = time.Millisecond
	start := time.Now()
	var out struct{ OK bool }
	if err := c.JSON(context.Background(), &Request{Method: http.MethodPost, URL: srv.URL + "/api", JSON: map[string]int{"a": 1}}, &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || n != 4 {
		t.Fatalf("结果不对：%v，请求 %d 次", out, n)
	}
	if time.Since(start) < time.Second {
		t.Fatal("没有遵守 Retry-After")
	}
	if atomic.LoadInt32(&ts.calls) != 2 {
		t.Fatalf("401 之后应该刷新令牌：%d", ts.calls)
	}
}

func TestClientErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		case "/bad":
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte("nope"))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.Client(), nil, "测试", nil)
	c.BaseDelay = time.Millisecond
	c.MaxRetries = 2
	if _, err := c.Do(context.Background(), &Request{Method: "GET", URL: srv.URL + "/missing"}); !errors.Is(err, driver.ErrNotFound) {
		t.Fatalf("404 应该映射成 ErrNotFound：%v", err)
	}
	c.ParseError = func(status int, body []byte) (string, string, error) { return "", string(body), nil }
	_, err := c.Do(context.Background(), &Request{Method: "GET", URL: srv.URL + "/bad"})
	if StatusOf(err) != 400 || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("错误信息不对：%v", err)
	}
	if _, err := c.Do(context.Background(), &Request{Method: "GET", URL: srv.URL + "/down"}); StatusOf(err) != 503 {
		t.Fatalf("重试用完后应该返回最后的错误：%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Do(ctx, &Request{Method: "GET", URL: srv.URL + "/down"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应该立即返回：%v", err)
	}
}

func TestUploadChunks(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 25) // 250 字节
	for _, size := range []int64{250, -1} {
		var got []byte
		var chunks []Chunk
		var progress int64
		n, err := UploadChunks(context.Background(), bytes.NewReader(data), ChunkOptions{
			ChunkSize: 100, Size: size,
			Send: func(_ context.Context, c Chunk) error {
				got = append(got, c.Data...)
				chunks = append(chunks, Chunk{Offset: c.Offset, Total: c.Total, Last: c.Last})
				return nil
			},
			Progress: func(d int64) { progress = d },
		})
		if err != nil || n != 250 || progress != 250 || !bytes.Equal(got, data) {
			t.Fatalf("大小 %d：n=%d err=%v", size, n, err)
		}
		if len(chunks) != 3 || !chunks[2].Last || chunks[2].Total != 250 || chunks[1].Last || chunks[2].Offset != 200 {
			t.Fatalf("大小 %d：分片不对 %+v", size, chunks)
		}
		if size < 0 && chunks[0].Total != -1 {
			t.Fatal("大小未知时前面的块不应该有总大小")
		}
	}
	// 正好整块的未知大小：最后一块要靠多看一个字节判断。
	var last []bool
	UploadChunks(context.Background(), bytes.NewReader(data[:200]), ChunkOptions{ChunkSize: 100, Size: -1,
		Send: func(_ context.Context, c Chunk) error { last = append(last, c.Last); return nil }})
	if len(last) != 2 || !last[1] || last[0] {
		t.Fatalf("整块时最后一块判断不对：%v", last)
	}
	// 数据比声明的短。
	_, err := UploadChunks(context.Background(), bytes.NewReader(data[:50]), ChunkOptions{ChunkSize: 100, Size: 80,
		Send: func(context.Context, Chunk) error { return nil }})
	if !errors.Is(err, ErrShortUpload) {
		t.Fatalf("应该报数据不够：%v", err)
	}
}

func TestReadSmall(t *testing.T) {
	data := []byte("hello world")
	if b, ok, err := ReadSmall(context.Background(), bytes.NewReader(data), -1, 20); err != nil || !ok || string(b) != "hello world" {
		t.Fatal("小文件应该整个读出来")
	}
	b, ok, err := ReadSmall(context.Background(), bytes.NewReader(data), -1, 5)
	if err != nil || ok || len(b) != 6 {
		t.Fatalf("超过上限时应该返回前缀：%q %v", b, ok)
	}
	if _, ok, _ := ReadSmall(context.Background(), bytes.NewReader(data), 11, 5); ok {
		t.Fatal("已知大小超过上限时不应该读")
	}
}

func TestNames(t *testing.T) {
	for _, n := range []string{"", ".", "..", "a/b", `a\b`, "a\x00"} {
		if ValidName(n) == nil {
			t.Errorf("%q 应该不合法", n)
		}
	}
	if ValidName("报告 (1).txt") != nil {
		t.Error("正常的名字被拒绝了")
	}
	if Join("/root", "../../etc") != "/root/etc" || Join("", "/a") != "/a" {
		t.Error("路径拼接逃出了根目录")
	}
}

// atEOF 读完 r 之后调用 then，再报告读完：像取消和读到结尾赶在了一起。
type atEOF struct {
	r    io.Reader
	then func()
}

func (a atEOF) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if err == io.EOF {
		a.then()
	}
	return n, err
}

// 边读边传、一个请求就传完的，读到的结尾要是在取消之后，不能当成传完了。
func TestContextReaderCancelAtEOF(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if b, err := io.ReadAll(ContextReader(ctx, atEOF{strings.NewReader("half"), cancel})); !errors.Is(err, context.Canceled) {
		t.Errorf("应该报告取消：%q %v", b, err)
	}
	if b, err := io.ReadAll(ContextReader(context.Background(), strings.NewReader("whole"))); string(b) != "whole" || err != nil {
		t.Errorf("没取消的应该照常读完：%q %v", b, err)
	}
}
