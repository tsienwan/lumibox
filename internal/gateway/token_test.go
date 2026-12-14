package gateway

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"
)

func TestTokenTransportOK(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		tls    bool
		hdr    map[string]string
		ok     bool
	}{
		{"直接 TLS", "203.0.113.5:1234", true, nil, true},
		{"本机直连", "127.0.0.1:5000", false, nil, true},
		{"本机 IPv6 直连", "[::1]:5000", false, nil, true},
		{"远端明文直连", "203.0.113.5:1234", false, nil, false},
		{"局域网明文直连", "192.0.2.20:1234", false, nil, false},
		{"代理说是 https", "192.0.2.10:1234", false, map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "203.0.113.5"}, true},
		{"代理说是 HTTPS（大写、多值）", "192.0.2.10:1234", false, map[string]string{"X-Forwarded-Proto": "HTTPS, http"}, true},
		{"代理说是 http", "127.0.0.1:1234", false, map[string]string{"X-Forwarded-Proto": "http"}, false},
		{"标准 Forwarded 头", "192.0.2.10:1234", false, map[string]string{"Forwarded": `for=203.0.113.5;proto=https;host=files.example.com`}, true},
		{"Forwarded 说是 http", "192.0.2.10:1234", false, map[string]string{"Forwarded": `for=203.0.113.5;proto=http`}, false},
		{"本机代理没说明协议", "127.0.0.1:1234", false, map[string]string{"X-Forwarded-For": "203.0.113.5"}, false},
		{"本机代理只带 X-Real-IP", "127.0.0.1:1234", false, map[string]string{"X-Real-IP": "203.0.113.5"}, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/api/v1/token", nil)
		r.RemoteAddr = c.remote
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		if got := tokenTransportOK(r); got != c.ok {
			t.Errorf("%s：得到 %v，期望 %v", c.name, got, c.ok)
		}
	}
}
