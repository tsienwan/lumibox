package gateway

import (
	"net/http/httptest"
	"testing"
)

// 本站页面里嵌入的请求改走代理（跳到外站会被内容安全策略拦下），直接打开和下载照旧跳转。
func TestEmbedded(t *testing.T) {
	cases := []struct {
		site, dest string
		want       bool
	}{
		{"same-origin", "image", true},
		{"same-origin", "video", true},
		{"same-origin", "audio", true},
		{"same-origin", "empty", true}, // 预览器用 fetch 取内容
		{"same-origin", "iframe", true},
		{"same-origin", "document", false}, // 新标签打开
		{"none", "document", false},        // 地址栏直接打开
		{"cross-site", "image", false},     // 别的网站嵌入签名链接
		{"", "", false},                    // 不带这些头的旧浏览器和下载工具
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/d/a.jpg", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.dest != "" {
			r.Header.Set("Sec-Fetch-Dest", c.dest)
		}
		if got := embedded(r); got != c.want {
			t.Errorf("site=%q dest=%q: got %v, want %v", c.site, c.dest, got, c.want)
		}
	}
}
