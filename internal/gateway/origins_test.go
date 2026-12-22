package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAltOrigins(t *testing.T) {
	const pub = "https://files.example.com"
	got, err := AltOrigins(pub, "https://cn.files.example.com, https://Edge.Files.example.com:8443/\nhttps://cn.files.example.com https://files.example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	// 去重、规整，对外地址本身不算备用地址。
	if want := "https://cn.files.example.com https://edge.files.example.com:8443"; strings.Join(got, " ") != want {
		t.Fatalf("得到 %v，应为 %s", got, want)
	}
	if got, err := AltOrigins(pub, "  "); err != nil || got != nil {
		t.Fatalf("空的备用地址：%v %v", got, err)
	}
	if got, err := AltOrigins("", ""); err != nil || got != nil {
		t.Fatalf("都没设：%v %v", got, err)
	}
	// 本机回环地址可以用 http（开发、测试用）。
	if _, err := AltOrigins("http://localhost:8650", "http://a.localhost:8650"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"https://evil.example.net",           // 不是子域名
		"https://files.example.com.evil.net", // 后缀拼接
		"https://xfiles.example.com",         // 不是以 .files.example.com 结尾
		"https://example.com",                // 上级域名
		"http://cn.files.example.com",        // 公网地址不能用 http
		"https://cn.files.example.com/path",  // 带路径
		"https://cn.files.example.com/?a=1",  // 带参数
		"https://user@cn.files.example.com",  // 带账号
		"ftp://cn.files.example.com",         // 不认识的协议
		"cn.files.example.com",               // 没写协议
	} {
		if _, err := AltOrigins(pub, bad); err == nil {
			t.Errorf("%s 应该被拒绝", bad)
		}
	}
	if _, err := AltOrigins("", "https://cn.files.example.com"); err == nil {
		t.Error("没有对外地址时应该拒绝")
	}
	if _, err := AltOrigins("https://192.0.2.10", "https://cn.example.com"); err == nil {
		t.Error("对外地址是 IP 时应该拒绝")
	}
	many := ""
	for i := 0; i <= MaxAltOrigins; i++ {
		many += " https://a" + string(rune('a'+i)) + ".files.example.com"
	}
	if _, err := AltOrigins(pub, many); err == nil {
		t.Errorf("超过 %d 个应该被拒绝", MaxAltOrigins)
	}
}

func altServer() *Server {
	return &Server{cfg: Config{PublicURL: "https://files.example.com"}, alt: map[string]bool{"https://cn.files.example.com": true}}
}

// 写请求的来源校验：对外地址和登记过的备用地址算本站，别的都不算。
// 这里的 Host 固定是对外地址（模拟改写了 Host 的反向代理），所以通过与否只取决于登记的地址。
func TestSameOriginWithAltOrigins(t *testing.T) {
	s := altServer()
	check := func(origin string) bool {
		r := httptest.NewRequest("POST", "http://files.example.com/api/v1/fs/mkdir", nil)
		r.Header.Set("Origin", origin)
		return s.sameOrigin(r)
	}
	for _, ok := range []string{"https://files.example.com", "https://cn.files.example.com", "https://CN.files.example.com:443"} {
		if !check(ok) {
			t.Errorf("%s 应该通过来源校验", ok)
		}
	}
	for _, bad := range []string{"https://evil.example.net", "https://edge.files.example.com", "http://cn.files.example.com", "https://cn.files.example.com:8443"} {
		if check(bad) {
			t.Errorf("%s 应该被来源校验拒绝", bad)
		}
	}
}

// 从备用地址来的请求：访问地址是备用地址，Passkey 的 RP ID 仍然是对外地址的域名。
func TestOriginWithAltOrigins(t *testing.T) {
	s := altServer()
	for _, c := range []struct{ host, origin, want string }{
		{"cn.files.example.com", "https://cn.files.example.com", "https://cn.files.example.com"}, // 写请求带 Origin
		{"cn.files.example.com", "", "https://cn.files.example.com"},                             // 页面跳转没有 Origin，看 Host
		{"files.example.com", "", "https://files.example.com"},
		{"files.example.com", "https://files.example.com", "https://files.example.com"},
		{"other.example.net", "", "https://files.example.com"},                            // 没登记的 Host 不算
		{"cn.files.example.com", "https://evil.example.net", "https://files.example.com"}, // 有 Origin 时以它为准
		{"cn.files.example.com:8443", "", "https://files.example.com"},                    // 端口不同就不是登记的地址
	} {
		r := httptest.NewRequest("GET", "http://"+c.host+"/api/v1/boot", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		origin, host := s.origin(r)
		if origin != c.want || host != "files.example.com" {
			t.Errorf("Host=%s Origin=%s：得到 %s / %s，应为 %s / files.example.com", c.host, c.origin, origin, host, c.want)
		}
	}
	// 没设备用地址时行为不变。
	plain := &Server{cfg: Config{PublicURL: "https://files.example.com"}}
	r := httptest.NewRequest("GET", "http://cn.files.example.com/", nil)
	if origin, _ := plain.origin(r); origin != "https://files.example.com" {
		t.Errorf("没设备用地址时应返回对外地址：%s", origin)
	}
}
