// Package cloud 是网盘驱动共用的框架：OAuth2 刷新令牌、带退避的重试、分片上传、名字和路径的校验。
//
// 凭据只在用户自己注册的应用和网盘官方的接口之间流转，不经过任何第三方中转服务。
package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/tsienwan/lumibox/internal/driver"
)

// ErrReauthorize 表示刷新令牌已经失效，只能让用户重新授权。
var ErrReauthorize = errors.New("刷新令牌已失效，请重新授权后更新刷新令牌")

// OAuth 是 OAuth2 刷新令牌流程的参数。
type OAuth struct {
	TokenURL     string
	ClientID     string
	ClientSecret string // 公共客户端可以为空
	RefreshToken string
	// Field 是刷新令牌在配置结构体里的 json 字段名，刷新后用它写回凭据库。默认 refresh_token。
	Field string
	// Extra 是刷新时额外带的表单参数（例如 scope）。
	Extra url.Values
	// Service 是错误信息里的服务名，例如 OneDrive。
	Service string
}

// TokenSource 管理访问令牌：刷新令牌是凭据（存凭据库），访问令牌只放在内存里，过期前自动刷新；
// 并发的请求共用同一次刷新。
type TokenSource struct {
	o    OAuth
	env  driver.Env
	http *http.Client
	sf   singleflight.Group
	now  func() time.Time

	mu       sync.Mutex
	refresh  string
	access   string
	expiry   time.Time
	unsaved  bool      // 新的刷新令牌还没写进凭据库
	lastSave time.Time // 上次尝试补写的时间
}

// expiryMargin 是提前刷新的余量。
const expiryMargin = 2 * time.Minute

// NewTokenSource 创建令牌源。hc 是出站客户端（通常是 env.HTTP()）。
func NewTokenSource(env driver.Env, hc *http.Client, o OAuth) *TokenSource {
	if o.Field == "" {
		o.Field = "refresh_token"
	}
	return &TokenSource{o: o, env: env, http: hc, now: time.Now, refresh: strings.TrimSpace(o.RefreshToken)}
}

// Token 返回有效的访问令牌，快过期时先刷新。
func (t *TokenSource) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	if t.access != "" && t.now().Add(expiryMargin).Before(t.expiry) {
		a := t.access
		retry := t.unsaved && t.now().Sub(t.lastSave) > time.Minute
		t.mu.Unlock()
		if retry {
			t.saveRefresh()
		}
		return a, nil
	}
	t.mu.Unlock()
	// 刷新与发起它的请求解耦：一个请求被取消，不影响同时在等这次刷新的其他请求。
	ch := t.sf.DoChan("refresh", func() (any, error) { return t.doRefresh() })
	select {
	case r := <-ch:
		if r.Err != nil {
			return "", r.Err
		}
		return r.Val.(string), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Expiry 返回当前访问令牌的过期时间（还没取过令牌时是零值）。
func (t *TokenSource) Expiry() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.expiry
}

// Invalidate 作废一个访问令牌（服务端返回 401 时调用），下次取令牌会重新刷新。
func (t *TokenSource) Invalidate(token string) {
	t.mu.Lock()
	if t.access == token {
		t.access = ""
	}
	t.mu.Unlock()
}

type tokenResp struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
	Error        string          `json:"error"`
	Description  string          `json:"error_description"`
}

func (t *TokenSource) doRefresh() (any, error) {
	t.mu.Lock()
	if t.access != "" && t.now().Add(expiryMargin).Before(t.expiry) {
		a := t.access
		t.mu.Unlock()
		return a, nil
	}
	refresh := t.refresh
	t.mu.Unlock()
	if refresh == "" {
		return nil, errors.New("没有填写刷新令牌")
	}

	form := url.Values{}
	for k, v := range t.o.Extra {
		form[k] = v
	}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refresh)
	form.Set("client_id", t.o.ClientID)
	if t.o.ClientSecret != "" {
		form.Set("client_secret", t.o.ClientSecret)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var tr tokenResp
	var status int
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := Sleep(ctx, time.Duration(attempt)*time.Second); err != nil {
				return nil, err
			}
		}
		status, err = t.post(ctx, form, &tr)
		if err == nil && status != http.StatusTooManyRequests && status < 500 {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("刷新访问令牌失败：%w", err)
	}
	if tr.Error == "invalid_grant" {
		return nil, ErrReauthorize
	}
	if status >= 400 || tr.AccessToken == "" {
		msg := tr.Error
		if tr.Description != "" {
			msg = Truncate(tr.Description, 300)
		}
		if msg == "" {
			msg = http.StatusText(status)
		}
		return nil, fmt.Errorf("刷新访问令牌失败：%s", msg)
	}

	t.mu.Lock()
	t.access = tr.AccessToken
	t.expiry = t.now().Add(parseExpiresIn(tr.ExpiresIn))
	rotated := tr.RefreshToken != "" && tr.RefreshToken != t.refresh
	if rotated {
		t.refresh = tr.RefreshToken
		t.unsaved = true
	}
	t.mu.Unlock()
	if rotated {
		// 很多网盘换了新令牌后旧的立即失效，必须写回成功；失败了重试，仍失败就记错误日志并在之后继续补写。
		t.saveRefresh()
	}
	return tr.AccessToken, nil
}

func (t *TokenSource) post(ctx context.Context, form url.Values, out *tokenResp) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.o.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	*out = tokenResp{}
	if err := json.Unmarshal(b, out); err != nil && resp.StatusCode < 400 {
		return resp.StatusCode, errors.New("授权服务器的响应格式不对")
	}
	return resp.StatusCode, nil
}

// saveRefresh 把内存里的新刷新令牌写回凭据库，失败时重试几次。
func (t *TokenSource) saveRefresh() {
	t.mu.Lock()
	if !t.unsaved {
		t.mu.Unlock()
		return
	}
	v := t.refresh
	t.lastSave = t.now()
	t.mu.Unlock()

	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*attempt) * 200 * time.Millisecond)
		}
		if err = t.env.SaveSecret(t.o.Field, v); err == nil {
			break
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		// 不能吞掉：内存里的令牌还能用，但重启后会失效。之后每次取令牌时继续补写。
		t.env.Logger().Error("新的刷新令牌写回凭据库失败，重启前请处理，否则需要重新授权",
			"service", t.o.Service, "field", t.o.Field, "err", err)
		return
	}
	if t.refresh == v {
		t.unsaved = false
	}
}

func parseExpiresIn(raw json.RawMessage) time.Duration {
	s := strings.Trim(string(raw), `"`)
	var n int64
	if _, err := fmt.Sscan(s, &n); err != nil || n <= 0 {
		return time.Hour
	}
	return time.Duration(n) * time.Second
}
