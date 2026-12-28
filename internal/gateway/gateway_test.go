package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/vfs"
)

func TestContentType(t *testing.T) {
	cases := []struct{ name, disp string }{
		{"a.png", "inline"}, {"a.mp4", "inline"}, {"a.pdf", "inline"}, {"a.txt", "inline"},
		{"a.html", "attachment"}, {"a.svg", "attachment"}, {"a.exe", "attachment"}, {"a", "attachment"},
	}
	for _, c := range cases {
		ct, d := contentType(c.name, false)
		if d != c.disp {
			t.Errorf("%s：打开方式 %s，期望 %s", c.name, d, c.disp)
		}
		if strings.Contains(ct, "html") || strings.Contains(ct, "svg") {
			t.Errorf("%s：不应该以 %s 返回", c.name, ct)
		}
	}
	if _, d := contentType("a.png", true); d != "attachment" {
		t.Error("要求下载时应该是 attachment")
	}
}

func TestClientIP(t *testing.T) {
	s := &Server{cfg: Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}}}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "198.51.100.9:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.5")
	if ip := s.clientIP(r); ip != "198.51.100.9" {
		t.Fatalf("不可信的直连方不应该看转发头：%s", ip)
	}
	r.RemoteAddr = "192.0.2.10:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.66, 203.0.113.5, 192.0.2.11")
	if ip := s.clientIP(r); ip != "203.0.113.5" {
		t.Fatalf("应该取最右边第一个不可信的地址：%s", ip)
	}
	for _, c := range []struct {
		want  string
		lines []string
	}{
		{"203.0.113.9", []string{"198.51.100.1", "203.0.113.9"}}, // 有的代理另起一行写，前一行是对方自己带来的
		{"203.0.113.9", []string{"198.51.100.1, 198.51.100.2", "203.0.113.9, 192.0.2.11"}},
		{"203.0.113.9", []string{"198.51.100.1,203.0.113.9", "192.0.2.11", "192.0.2.12"}},
		{"203.0.113.9", []string{"198.51.100.1, 203.0.113.9:4567"}}, // 有的代理连端口一起写
		{"2001:db8::1", []string{"198.51.100.1, [2001:db8::1]:443"}},
		{"2001:db8::1", []string{"198.51.100.1, [2001:db8::1]"}},
		{"2001:db8::1:443", []string{"2001:db8::1:443"}}, // 没有方括号的就是地址本身，不是端口
		{"203.0.113.9", []string{"203.0.113.9, 192.0.2.11:8080"}},
		{"192.0.2.10", []string{"203.0.113.9, unknown"}}, // 认不出的之前写了什么都不算数
		{"192.0.2.10", []string{"203.0.113.9, 203.0.113.5:"}},
		{"192.0.2.10", nil},
	} {
		if r.Header["X-Forwarded-For"] = c.lines; s.clientIP(r) != c.want {
			t.Errorf("X-Forwarded-For 是 %q 时取到 %s，应为 %s", c.lines, s.clientIP(r), c.want)
		}
	}
}

// 反向代理没登记为可信时，经它来的人都算成同一个来源：要提醒管理员。只提醒本机和内网的地址，公网上的谁都不能提醒去信任。
func TestUntrustedProxyNoticed(t *testing.T) {
	var logs strings.Builder
	s := &Server{cfg: Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("192.168.7.0/24")}}, // hygiene:allow
		Deps: Deps{Log: slog.New(slog.NewTextHandler(&logs, nil))}, mux: http.NewServeMux()}
	hit := func(from string, xff ...string) {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = from
		r.Header["X-Forwarded-For"] = xff
		s.ServeHTTP(httptest.NewRecorder(), r)
	}
	hit("127.0.0.1:1000")                   // 直接连的，没有转发头
	hit("203.0.113.9:1000", "198.51.100.1") // 公网上的人自己带的
	hit("[2001:db8::9]:1000", "198.51.100.1")
	hit("192.168.7.3:1000", "198.51.100.1") // 已经登记了 // hygiene:allow
	if got := s.proxies.list(); len(got) != 0 || logs.Len() != 0 {
		t.Fatalf("这些都不该提醒：%v %s", got, &logs)
	}
	for range 3 {
		hit("127.0.0.1:1000", "198.51.100.1")
		hit("[::ffff:172.18.0.1]:1000", "198.51.100.1") // hygiene:allow
		hit("[fd00::1]:1000", "198.51.100.1")
	}
	want := []string{"127.0.0.1", "172.18.0.1", "fd00::1"} // hygiene:allow
	if got := s.proxies.list(); !slices.Equal(got, want) {
		t.Errorf("应该提醒 %v，实际是 %v", want, got)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != len(want) || !strings.Contains(logs.String(), "LUMIBOX_TRUSTED_PROXIES") {
		t.Errorf("每个地址只在日志里写一次：%s", &logs)
	}
	hit("10.0.0.9:1000", "198.51.100.1") // 内网里的人乱带转发头，记的个数也不会一直涨 // hygiene:allow
	if got := s.proxies.list(); len(got) != len(want) {
		t.Errorf("最多记 %d 个：%v", len(want), got)
	}
}

func TestSameOrigin(t *testing.T) {
	s := &Server{cfg: Config{}}
	r := httptest.NewRequest("POST", "http://files.example.com/api/v1/fs/mkdir", nil)
	r.Header.Set("Origin", "http://files.example.com")
	if !s.sameOrigin(r) {
		t.Fatal("同源请求应该通过")
	}
	r.Header.Set("Origin", "https://evil.example.com")
	if s.sameOrigin(r) {
		t.Fatal("跨站请求应该被拒绝")
	}
	r.Header.Del("Origin")
	if s.sameOrigin(r) {
		t.Fatal("没有来源信息的写请求应该被拒绝")
	}
}

func TestRangeSeekerServeContent(t *testing.T) {
	data := "0123456789abcdef"
	rr := driver.RangeReaderFunc(func(_ context.Context, off, length int64) (io.ReadCloser, error) {
		s := data[off:]
		if length >= 0 {
			s = s[:length]
		}
		return io.NopCloser(strings.NewReader(s)), nil
	})
	r := httptest.NewRequest("GET", "/d/x", nil)
	r.Header.Set("Range", "bytes=4-7")
	w := httptest.NewRecorder()
	rs := &rangeSeeker{ctx: context.Background(), rr: rr, size: int64(len(data)), meter: &flow.Meter{}}
	http.ServeContent(w, r, "", time.Time{}, rs)
	if w.Code != http.StatusPartialContent || w.Body.String() != "4567" {
		t.Fatalf("Range 响应不对：%d %q", w.Code, w.Body.String())
	}
}

func TestServeRangeUpstreamBounds(t *testing.T) {
	const data = "0123456789abcdef"
	s := &Server{Deps: Deps{FS: vfs.New(nil, nil, slog.Default())}}
	defer s.FS.Close()
	for _, tt := range []struct {
		name, span, ifRange, upstream string
		code                          int
		want                          string
	}{
		{"播放器探测", "bytes=0-1", "", "bytes=0-1", 206, "01"},
		{"跳转", "bytes=4-7", "", "bytes=4-7", 206, "4567"},
		{"截到结尾", "bytes=14-30", "", "bytes=14-15", 206, "ef"},
		{"后缀", "bytes=-2", "", "bytes=14-15", 206, "ef"},
		{"条件不匹配", "bytes=0-1", `"old"`, "", 200, data},
		{"整段", "", "", "", 200, data},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Range"); tt.upstream != "" && got != tt.upstream {
					t.Errorf("上游范围 %q，期望 %q", got, tt.upstream)
				}
				http.ServeContent(w, r, "x.mp4", time.Time{}, strings.NewReader(data))
			}))
			defer cloud.Close()
			rr := s.FS.HTTPRangeReader("/x.mp4", cloud.URL, nil)
			r := httptest.NewRequest(http.MethodGet, "/d/x.mp4", nil)
			r.Header.Set("Range", tt.span)
			r.Header.Set("If-Range", tt.ifRange)
			w := httptest.NewRecorder()
			s.serveRange(w, r, "x.mp4", time.Time{}, int64(len(data)), rr, false)
			if w.Code != tt.code || w.Body.String() != tt.want {
				t.Fatalf("响应 %d %q，期望 %d %q", w.Code, w.Body.String(), tt.code, tt.want)
			}
		})
	}
}
