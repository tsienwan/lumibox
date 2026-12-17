package offline

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

// fwdProxy 是测试用的 HTTP 正向代理：记下经过它的请求数，再替客户端去取。
func fwdProxy(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() {
			http.Error(w, "not a proxy request", http.StatusBadRequest)
			return
		}
		hits.Add(1)
		out := r.Clone(r.Context())
		out.RequestURI = ""
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestSafeProxyClient(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "OK") }))
	defer up.Close()
	px, hits := fwdProxy(t)
	pu, _ := url.Parse(px.URL)

	// 经代理也不能去本机或内网地址：代理在内网是允许的，目标不行。
	if _, err := SafeProxyClient(pu, false).Get(up.URL); !errors.Is(err, errBlockedAddr) {
		t.Fatalf("经代理访问本机地址应该被拦下：%v", err)
	}
	if _, err := SafeProxyClient(pu, false).Get("http://localhost:1/"); !errors.Is(err, errBlockedAddr) {
		t.Fatalf("解析到本机的主机名也要拦下：%v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("被拦下的请求不应该发到代理")
	}
	// 开发模式不拦，请求确实经过代理。
	resp, err := SafeProxyClient(pu, true).Get(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "OK" || hits.Load() != 1 {
		t.Fatalf("应该经代理取到：%q %d", b, hits.Load())
	}
}
