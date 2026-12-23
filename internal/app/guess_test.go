package app

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/share"
)

// from 以某个客户端地址发请求（经可信代理转来的）。
func (c *client) from(ip, method, p string, body any) (int, string) {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.base+p, strings.NewReader(string(b)))
	req.Header.Set("Origin", c.base)
	req.Header.Set("X-Forwarded-For", ip)
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, errCode(out)
}

func behindProxy(c *gateway.Config) {
	c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
}

// 同时发来的一批错误密码，真的去核对的不能超过暂停之前允许的次数；同时发来的正确密码一个都不能误伤。
func TestGuessAtOnce(t *testing.T) {
	g := newGW(t, behindProxy)
	try := func(n int, ip, pwd string) map[int]int {
		var mu sync.Mutex
		var wg sync.WaitGroup
		got := map[int]int{}
		for range n {
			wg.Go(func() {
				code, _ := newClient(t, g.ts.URL).from(ip, "POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": pwd})
				mu.Lock()
				got[code]++
				mu.Unlock()
			})
		}
		wg.Wait()
		return got
	}
	if got := try(20, "192.0.2.10", "wrong-password"); got[401] != auth.MaxFails || got[429] != 20-auth.MaxFails {
		t.Errorf("同时猜 20 次，应该只核对 %d 次，其余被限速：%v", auth.MaxFails, got)
	}
	if got := try(12, "192.0.2.11", "password1"); got[200] != 12 {
		t.Errorf("同时登录 12 次，密码都对，应该都成功：%v", got)
	}
}

// 有的代理把 X-Forwarded-For 另起一行写，对方自己带来的那一行留在前面：每次换一个假来源，猜密码照样要限速。
func TestGuessWithForgedSource(t *testing.T) {
	g := newGW(t, behindProxy)
	got := map[int]int{}
	for i := range 12 {
		req, _ := http.NewRequest("POST", g.ts.URL+"/api/v1/auth/login", strings.NewReader(`{"name":"admin","password":"wrong"}`))
		req.Header.Set("Origin", g.ts.URL)
		req.Header["X-Forwarded-For"] = []string{fmt.Sprintf("198.51.100.%d", i+1), "203.0.113.9"}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		got[resp.StatusCode]++
	}
	if got[401] != auth.MaxFails || got[429] != 12-auth.MaxFails {
		t.Errorf("换着假来源猜 12 次，应该只核对 %d 次，其余被限速：%v", auth.MaxFails, got)
	}
}

// 前面有反向代理却没登记为可信：一个人输错几次，所有人都登录不了。管理员在设置页上看得到该填哪个地址，别人看不到。
func TestProxyNotTrusted(t *testing.T) {
	hint := func(c *client) any {
		t.Helper()
		code, out := c.do("GET", "/api/v1/boot", nil)
		if code != 200 {
			t.Fatal(code, out)
		}
		return out["untrusted_proxies"]
	}
	for _, trusted := range []bool{false, true} {
		var conf []func(*gateway.Config)
		if trusted {
			conf = append(conf, behindProxy)
		}
		g := newGW(t, conf...)
		g.user("bob", "/")
		admin, bob := g.login("admin"), g.login("bob")
		if h := hint(admin); h != nil {
			t.Errorf("没有代理时不该提醒：%v", h)
		}
		for range auth.MaxFails {
			newClient(t, g.ts.URL).from("198.51.100.66", "POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "wrong"})
		}
		code, _ := newClient(t, g.ts.URL).from("203.0.113.5", "POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"})
		if h := fmt.Sprint(hint(admin)); trusted && (code != 200 || h != "<nil>") || !trusted && (code != 429 || h != "[127.0.0.1]") {
			t.Errorf("登记为可信：%v，别人登录：%d，提醒：%v", trusted, code, h)
		}
		if b, a := hint(bob), hint(newClient(t, g.ts.URL)); b != nil || a != nil {
			t.Errorf("只有管理员看得到：%v %v", b, a)
		}
	}
}

// 知道一个分享密码的人，用对的密码从很多地址一直发，次数不受限，也只能把分享这一组的名额占满，别人照常登录。
func TestSharePasswordsLeaveRoomForLogin(t *testing.T) {
	g := newGW(t, behindProxy)
	g.put("/甲", "a.txt", "x")
	pwd := "4321"
	sh, err := g.shares.Create(g.admin.ID, share.Input{Paths: []string{"/甲/a.txt"}, Password: &pwd, AllowDownload: true}, auth.HashPassword)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop, full := make(chan struct{}), make(chan struct{})
	defer wg.Wait()
	defer close(stop)
	var once sync.Once
	for i := range 50 {
		wg.Go(func() {
			c := newClient(t, g.ts.URL)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if code, _ := c.from(fmt.Sprintf("2001:db8:5:%x::1", i%10), "POST", "/api/v1/s/"+sh.ID+"/unlock", map[string]string{"password": "4321"}); code == 429 {
					once.Do(func() { close(full) })
				}
			}
		})
	}
	select {
	case <-full:
	case <-time.After(20 * time.Second):
		t.Fatal("没把名额占满")
	}
	for range 5 {
		if code, msg := newClient(t, g.ts.URL).from("203.0.113.88", "POST", "/api/v1/auth/login", map[string]string{"name": "admin", "password": "password1"}); code != 200 {
			t.Errorf("分享的密码占满了名额，别人就登录不了：%d %s", code, msg)
		}
	}
}

// WebDAV 客户端会同时发来很多请求，每个都带着应用密码。密码是对的就不能因为“同时在核对的太多”而失败，
// 哪怕这个地址刚输错过几次。
func TestManyWebDAVRequestsAtOnce(t *testing.T) {
	g := newGW(t)
	plain, _, err := g.auth.CreateAppPassword(g.admin, "同步", []string{"/"}, false)
	if err != nil {
		t.Fatal(err)
	}
	dav := func(pwd string) int {
		req, _ := http.NewRequest("PROPFIND", g.ts.URL+"/dav/"+url.PathEscape("甲")+"/", nil)
		req.SetBasicAuth("admin", pwd)
		req.Header.Set("Depth", "0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for range auth.MaxFails - 1 {
		if code := dav("not-the-password"); code != 401 {
			t.Fatal(code)
		}
	}
	var wg sync.WaitGroup
	for range 60 {
		wg.Go(func() {
			if code := dav(plain); code != 207 {
				t.Errorf("密码是对的，应该成功：%d", code)
			}
		})
	}
	wg.Wait()
	if code := dav("not-the-password"); code != 401 {
		t.Fatal(code)
	}
	if code := dav(plain); code != 429 {
		t.Fatalf("连着 %d 次不对之后应该暂停：%d", auth.MaxFails, code)
	}
}

// 一条普通的 IPv6 线路就有一整个 /64：换着里面的地址猜，要算在一起。
func TestGuessFromOneIPv6Network(t *testing.T) {
	g := newGW(t, behindProxy)
	admin := g.login("admin")
	g.put("/甲", "a.txt", "x")
	code, out := admin.do("POST", "/api/v1/shares", map[string]any{"paths": []string{"/甲/a.txt"}, "password": "4321", "allow_download": true, "allow_preview": true})
	if code != 200 {
		t.Fatal(code, out)
	}
	p := "/api/v1/s/" + out["id"].(string) + "/unlock"
	anon := newClient(t, g.ts.URL)
	for i := range 7 {
		code, _ := anon.from(fmt.Sprintf("2001:db8:1:2::%x", i+1), "POST", p, map[string]string{"password": "0000"})
		if want := map[bool]int{true: 403, false: 429}[i < auth.MaxFails]; code != want {
			t.Errorf("同一个 /64 里第 %d 次猜错：%d，应该是 %d", i+1, code, want)
		}
	}
	if code, _ := anon.from("2001:db8:1:3::1", "POST", p, map[string]string{"password": "4321"}); code != 200 {
		t.Errorf("别的 /64 不受影响：%d", code)
	}
}

// 改密码要输原密码，它也是在核对登录密码：猜错同样限速，并记进操作记录。
func TestGuessOldPassword(t *testing.T) {
	g := newGW(t)
	c := g.login("admin")
	change := func(old string) (int, string) {
		code, out := c.do("POST", "/api/v1/me/password", map[string]string{"old": old, "new": "password2"})
		return code, errCode(out)
	}
	for i := range auth.MaxFails {
		if code, _ := change(fmt.Sprint("wrong-", i)); code != 400 {
			t.Fatalf("第 %d 次：%d", i+1, code)
		}
	}
	if code, e := change("password1"); code != 429 || e != "rate_limited" {
		t.Errorf("连着猜错 %d 次之后应该限速：%d %s", auth.MaxFails, code, e)
	}
	rows := g.activity(c, "?group=auth")
	found := false
	for _, r := range rows {
		found = found || r.action == "auth.fail"
	}
	if !found {
		t.Errorf("操作记录里没有：%+v", rows)
	}
	// 只限改密码：登录、WebDAV 不跟着停。
	g.login("admin")
}

// 再验证身份、解除两步验证时核对到一半崩溃了，占着的名额也要还回去。
func TestVerifyPanicReturnsSlot(t *testing.T) {
	g := newGW(t)
	g.ts.Config.ErrorLog = log.New(io.Discard, "", 0) // 崩溃的堆栈不用打出来
	c := g.login("admin")
	c.c.Timeout = 5 * time.Second
	// 参数不对的哈希：核对它会让算哈希的库直接崩溃，连接断开。
	if _, err := g.db.Exec(`UPDATE users SET pwd_hash = '$argon2id$v=19$m=64,t=0,p=1$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5'`); err != nil {
		t.Fatal(err)
	}
	for _, at := range []struct{ method, p string }{{"POST", "/api/v1/auth/reauth"}, {"POST", "/api/v1/me/totp/disable"}} {
		for i := range auth.MaxFails + 1 {
			req, _ := http.NewRequest(at.method, g.ts.URL+at.p, strings.NewReader(`{"password":"password1"}`))
			req.Header.Set("Origin", g.ts.URL)
			resp, err := c.c.Do(req)
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				t.Fatalf("%s 没有走到核对那一步：%d %s", at.p, resp.StatusCode, b)
			}
			if os.IsTimeout(err) {
				t.Fatalf("%s 第 %d 次一直等着，名额没还回来", at.p, i+1)
			}
		}
	}
}
