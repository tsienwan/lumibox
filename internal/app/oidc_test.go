package app

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/gateway"
)

// idp 是一个最小的模拟身份提供方：点了授权链接就当场同意，身份由 who 决定。
type idp struct {
	ts  *httptest.Server
	key *rsa.PrivateKey

	mu    sync.Mutex
	who   string
	codes map[string]url.Values // 授权码 → 授权请求的参数
	subs  map[string]string     // 授权码 → 同意的人
}

func newIDP(t *testing.T) *idp {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{key: key, codes: map[string]url.Values{}, subs: map[string]string{}}
	b64 := base64.RawURLEncoding.EncodeToString
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"issuer": p.ts.URL, "authorization_endpoint": p.ts.URL + "/authorize", "token_endpoint": p.ts.URL + "/token",
			"jwks_uri": p.ts.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		code := rand.Text()
		p.mu.Lock()
		p.codes[code], p.subs[code] = q, p.who
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"state": {q.Get("state")}, "code": {code}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		q, sub := p.codes[r.FormValue("code")], p.subs[r.FormValue("code")]
		delete(p.codes, r.FormValue("code"))
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if q == nil || b64(sum[:]) != q.Get("code_challenge") {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		head, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k"})
		body, _ := json.Marshal(map[string]any{"iss": p.ts.URL, "aud": q.Get("client_id"), "sub": sub, "nonce": q.Get("nonce"),
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "preferred_username": sub})
		signed := b64(head) + "." + b64(body)
		h := sha256.Sum256([]byte(signed))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
		reply(w, map[string]any{"access_token": "x", "token_type": "Bearer", "expires_in": 60, "id_token": signed + "." + b64(sig)})
	})
	p.ts = httptest.NewServer(mux)
	t.Cleanup(p.ts.Close)
	return p
}

// open 打开一个地址，不跟着跳转，返回要跳去哪里和这次写下的 cookie。
func (c *client) open(u string) (string, []*http.Cookie) {
	c.t.Helper()
	resp, err := c.c.Get(u)
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	return resp.Header.Get("Location"), resp.Cookies()
}

const (
	oidcLogin = "/api/v1/auth/oidc/test/start"
	oidcLink  = "/api/v1/me/oidc/test/link"
)

// begin 从 c 的浏览器发起登录或绑定，再以 who 的身份在提供方那里同意，返回回调地址（还没打开）。
func (p *idp) begin(c *client, start, who string) string {
	c.t.Helper()
	p.mu.Lock()
	p.who = who
	p.mu.Unlock()
	to, _ := c.open(c.base + start)
	if !strings.HasPrefix(to, p.ts.URL+"/authorize?") {
		c.t.Fatalf("应该跳到身份提供方：%q", to)
	}
	back, _ := c.open(to)
	return back
}

func oidcEnv(t *testing.T, conf ...func(*gateway.Config)) (*gwEnv, *idp, *client) {
	g, p := newGW(t, conf...), newIDP(t)
	admin := g.login("admin")
	if code, out := admin.do("PUT", "/api/v1/admin/oidc", []map[string]any{{"id": "test", "name": "测试", "issuer": p.ts.URL, "client_id": "lb", "client_secret": "s3cret"}}); code != 200 {
		t.Fatal(code, out)
	}
	return g, p, admin
}

func name(c *client) string {
	_, out := c.do("GET", "/api/v1/me", nil)
	u, _ := out["user"].(map[string]any)
	s, _ := u["name"].(string)
	return s
}

func TestOIDCSameBrowser(t *testing.T) {
	g, p, admin := oidcEnv(t)
	bob, _ := g.auth.CreateUser("bob", "password1", auth.RoleUser, "/")
	bobWeb := g.login("bob")

	// 绑定，再绑一次还是成功。
	for range 2 {
		if to, _ := bobWeb.open(p.begin(bobWeb, oidcLink, "sub-bob")); to != "/@settings?s=security" {
			t.Fatalf("绑定应该成功：%q", to)
		}
	}
	if !slices.Equal(g.auth.OIDCLinks(bob.ID), []string{"test"}) {
		t.Fatal(g.auth.OIDCLinks(bob.ID))
	}

	// 正常登录；两个标签页各自发起，都能走完。
	c := newClient(t, g.ts.URL)
	one, two := p.begin(c, oidcLogin+"?redirect=/a", "sub-bob"), p.begin(c, oidcLogin+"?redirect=/b", "sub-bob")
	if to, _ := c.open(one); to != "/a" || name(c) != "bob" {
		t.Fatalf("应该登录成功：%q %q", to, name(c))
	}
	if to, _ := c.open(two); to != "/b" {
		t.Fatalf("另一个标签页也应该成功：%q", to)
	}
	if to, _ := c.open(one); !strings.Contains(to, "login_error=expired") {
		t.Fatalf("回调地址只能用一次：%q", to)
	}

	// 别人把自己的回调地址发过来：不能登录进他的账号。
	victim := newClient(t, g.ts.URL)
	to, cookies := victim.open(p.begin(newClient(t, g.ts.URL), oidcLogin, "sub-bob"))
	if to != "/@login?login_error=expired" || len(cookies) != 0 || name(victim) != "" {
		t.Errorf("换了浏览器应该拒绝：%q %v %q", to, cookies, name(victim))
	}

	// bob 发起绑定，把链接发给管理员：管理员的身份不能绑到 bob 的账号上。
	if to, _ := admin.open(p.begin(bobWeb, oidcLink, "sub-admin")); !strings.Contains(to, "login_error=expired") {
		t.Errorf("换了浏览器应该拒绝：%q", to)
	}
	// 同一个浏览器，中途换了账号也不行。
	back := p.begin(bobWeb, oidcLink, "sub-other")
	bobWeb.do("POST", "/api/v1/auth/logout", nil)
	g.auth.CreateUser("carol", "password1", auth.RoleUser, "/")
	bobWeb.do("POST", "/api/v1/auth/login", map[string]string{"name": "carol", "password": "password1"})
	if to, _ := bobWeb.open(back); !strings.Contains(to, "login_error=expired") {
		t.Errorf("换了账号应该拒绝：%q", to)
	}
	for _, sub := range []string{"sub-admin", "sub-other"} {
		x := newClient(t, g.ts.URL)
		if to, _ := x.open(p.begin(x, oidcLogin, sub)); to != "/@login?login_error=not_bound" {
			t.Errorf("%s 不该绑到任何账号上：%q %q", sub, to, name(x))
		}
	}

	// 已经绑在 bob 上的身份，不能被别的账号抢走。
	if to, _ := admin.open(p.begin(admin, oidcLink, "sub-bob")); to != "/@settings?s=security&login_error=taken" {
		t.Errorf("应该说明已经绑了别的账号：%q", to)
	}
	x := newClient(t, g.ts.URL)
	if x.open(p.begin(x, oidcLogin, "sub-bob")); name(x) != "bob" {
		t.Errorf("原来的绑定应该还在：%q", name(x))
	}
}

func TestOIDCCookie(t *testing.T) {
	g, _, _ := oidcEnv(t, func(c *gateway.Config) { c.PublicURL = "https://files.example.com" })
	// 从别的地址（比如局域网地址）打开时，回调落在对外地址上：先转过去再开始，不然 cookie 写错了地方。只转一次。
	c := newClient(t, g.ts.URL)
	to, cookies := c.open(g.ts.URL + oidcLogin + "?redirect=/a&remember=1")
	if want := "https://files.example.com" + oidcLogin + "?here=1&redirect=%2Fa&remember=1"; to != want || len(cookies) != 0 {
		t.Fatalf("%q %v", to, cookies)
	}
	to, cookies = c.open(g.ts.URL + oidcLogin + "?here=1&redirect=%2Fa&remember=1")
	if strings.HasPrefix(to, "https://files.example.com") || len(cookies) != 1 {
		t.Fatalf("%q %v", to, cookies)
	}
	k := cookies[0]
	if !k.HttpOnly || !k.Secure || k.SameSite != http.SameSiteLaxMode || k.MaxAge <= 0 || k.MaxAge > 600 || k.Path != "/api/v1/auth/oidc/callback" || k.Value == "" {
		t.Errorf("cookie 的属性不对：%+v", k)
	}
	if u, _ := url.Parse(to); strings.Contains(to, k.Value) || u.Query().Get("state") == "" {
		t.Error("cookie 的内容不能出现在跳转地址里")
	}
}

// 从对外地址以外的地址绑定：回调落在对外地址上，那里没有登录，也没有核对用的 cookie，一定绑不成。
// 不去身份提供方，直接说明要从哪里打开；反向代理改写了 Host 的，页面带上 here 放行，照样绑得成。
func TestOIDCLinkElsewhere(t *testing.T) {
	const public = "http://localhost:1"
	g, p, admin := oidcEnv(t, func(c *gateway.Config) { c.PublicURL = public })
	at := func(c *client) any {
		t.Helper()
		_, out := c.do("GET", "/api/v1/me", nil)
		return out["oidc_at"]
	}
	if got := at(admin); got != public {
		t.Errorf("应该告诉页面要从哪里打开：%v", got)
	}
	to, cookies := admin.open(g.ts.URL + oidcLink)
	if to != "/@settings?s=security&login_error=other_address" || len(cookies) != 0 {
		t.Errorf("应该直接说明：%q %v", to, cookies)
	}

	back := p.begin(admin, oidcLink+"?here=1", "sub-admin")
	if !strings.HasPrefix(back, public+"/") {
		t.Fatalf("应该回到对外地址：%q", back)
	}
	u, _ := url.Parse(back) // 浏览器里看到的是对外地址，反向代理转过来时把 Host 换掉了
	if to, _ := admin.open(g.ts.URL + u.RequestURI()); to != "/@settings?s=security" || !slices.Equal(g.auth.OIDCLinks(g.admin.ID), []string{"test"}) {
		t.Errorf("经改写 Host 的反向代理应该绑得成：%q %v", to, g.auth.OIDCLinks(g.admin.ID))
	}

	// 就是从对外地址打开的，什么都不用说明。
	_, _, admin = oidcEnv(t)
	if got := at(admin); got != nil {
		t.Errorf("不该提醒：%v", got)
	}
}
