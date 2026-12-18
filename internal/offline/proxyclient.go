package offline

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

// SafeProxyClient 和 SafeClient 一样拦截本机、内网和保留地址，但所有请求都经 proxy 发出（存储设的出口代理）。
// 经代理时连接建立在代理上，看不到真正的目标地址，所以改为发请求前先在本机解析目标主机，
// 解析出任何一个不该连的地址就拒绝。代理自己在内网还是公网都可以（检查的是目标，不是代理）；
// proxy 里可以带用户名和密码，HTTP 代理放进 Proxy-Authorization，SOCKS5 用用户名密码认证。
// allowPrivate 为真（开发模式）时不拦。
func SafeProxyClient(proxy *url.URL, allowPrivate bool) *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(proxy),
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          16,
	}
	var rt http.RoundTripper = tr
	if !allowPrivate {
		rt = publicOnly{tr}
	}
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errTooManyRedirects
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errRedirectScheme
			}
			return nil
		},
	}
}

// publicOnly 在发请求前检查目标主机解析出来的地址（每次跳转都会再经过这里）。
type publicOnly struct{ next http.RoundTripper }

func (p publicOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	if a, err := netip.ParseAddr(host); err == nil {
		if blockedAddr(a) {
			return nil, errBlockedAddr
		}
		return p.next.RoundTrip(req)
	}
	addrs, err := net.DefaultResolver.LookupNetIP(req.Context(), "ip", host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errBlockedAddr
	}
	for _, a := range addrs {
		if blockedAddr(a) {
			return nil, errBlockedAddr
		}
	}
	return p.next.RoundTrip(req)
}
