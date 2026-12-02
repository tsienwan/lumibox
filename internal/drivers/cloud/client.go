package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Client 是网盘接口的客户端：自动带上访问令牌，429 和 5xx 按退避重试（尊重 Retry-After），401 时刷新令牌再试一次。
type Client struct {
	HTTP    *http.Client
	Token   *TokenSource // 为空表示不带认证
	Service string       // 错误信息里的服务名
	Log     *slog.Logger
	// ParseError 从错误响应里取出错误码和说明，并判断它是不是“不存在”“已存在”；为空时只按状态码判断 404。
	ParseError func(status int, body []byte) (code, msg string, kind error)
	// ShouldRetry 让驱动把某些不是 429/5xx 的错误也当作暂时的（例如用 403 表示限流的接口）；可以为空。
	ShouldRetry func(status int, code string) bool
	// Authorize 把令牌放进请求；为空时用 Authorization: Bearer。
	Authorize func(req *http.Request, token string)

	MaxRetries int           // 默认 5
	BaseDelay  time.Duration // 默认 1 秒
	MaxDelay   time.Duration // 默认 1 分钟
}

// NewClient 基于运行环境的出站客户端创建接口客户端。只有 GET 跟随跳转：别的方法跟随跳转会丢掉请求体，
// 而且分片上传的 308 不是跳转。
func NewClient(base *http.Client, ts *TokenSource, service string, log *slog.Logger) *Client {
	hc := &http.Client{Transport: base.Transport, Jar: base.Jar, Timeout: base.Timeout}
	prev := base.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return errors.New("跳转次数太多")
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	if log == nil {
		log = slog.Default()
	}
	return &Client{HTTP: hc, Token: ts, Service: service, Log: log}
}

// Request 是一次接口请求。
type Request struct {
	Method string
	URL    string
	Header http.Header
	// Body 是能重放的请求体：失败时可以重试。JSON 不为空时由它序列化得到。
	Body []byte
	JSON any
	// Stream 是不能重放的请求体（例如直接转发上传的数据）：失败不重试。
	Stream     io.Reader
	StreamSize int64 // Stream 的长度；小于等于 0 表示未知
	NoAuth     bool  // 不带令牌（例如预先授权过的上传地址）
}

// HTTPError 是接口返回的、没有映射成通用错误的失败。
type HTTPError struct {
	Service string
	Status  int
	Code    string
	Message string
}

func (e *HTTPError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s 接口返回 %d", e.Service, e.Status)
	}
	return fmt.Sprintf("%s 接口返回 %d：%s", e.Service, e.Status, e.Message)
}

// StatusOf 返回错误里的 HTTP 状态码，不是接口错误时返回 0。
func StatusOf(err error) int {
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

// Retryable 判断错误是不是暂时的（限流、服务端错误、网络错误）。
func Retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return retryableStatus(he.Status)
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func retryableStatus(s int) bool {
	return s == http.StatusTooManyRequests || s == http.StatusRequestTimeout ||
		s == http.StatusInternalServerError || s == http.StatusBadGateway ||
		s == http.StatusServiceUnavailable || s == http.StatusGatewayTimeout
}

// Do 发出请求，返回状态码小于 400 的响应（调用方负责关闭）；其余情况返回错误。
func (c *Client) Do(ctx context.Context, r *Request) (*http.Response, error) {
	if r.JSON != nil && r.Body == nil {
		b, err := json.Marshal(r.JSON)
		if err != nil {
			return nil, err
		}
		r.Body = b
		if r.Header == nil {
			r.Header = http.Header{}
		}
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
	}
	maxRetries := c.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 5
	}
	replayable := r.Stream == nil
	reauthed := false
	for attempt := 0; ; attempt++ {
		resp, tok, err := c.once(ctx, r)
		if err == nil && resp.StatusCode < 400 {
			return resp, nil
		}
		if ctx.Err() != nil {
			if resp != nil {
				resp.Body.Close()
			}
			return nil, ctx.Err()
		}
		var wait time.Duration
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized && tok != "" && replayable && !reauthed {
				// 令牌可能刚被服务端作废：刷新一次再试，不算重试次数。
				c.Token.Invalidate(tok)
				reauthed = true
				attempt--
				continue
			}
			var code string
			err, code = c.mkErr(resp.StatusCode, body)
			if !retryableStatus(resp.StatusCode) && (c.ShouldRetry == nil || !c.ShouldRetry(resp.StatusCode, code)) {
				return nil, err
			}
			wait = retryAfter(resp.Header.Get("Retry-After"))
		} else if !Retryable(err) {
			return nil, err
		}
		if !replayable || attempt >= maxRetries {
			return nil, err
		}
		if wait <= 0 {
			wait = c.backoff(attempt)
		}
		if max := c.maxDelay(); wait > max {
			wait = max
		}
		c.Log.Debug("接口请求暂时失败，稍后重试", "service", c.Service, "attempt", attempt+1, "wait", wait, "err", err)
		if err := Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *Client) once(ctx context.Context, r *Request) (*http.Response, string, error) {
	var body io.Reader
	switch {
	case r.Stream != nil:
		body = ContextReader(ctx, r.Stream)
	case r.Body != nil:
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, r.URL, body)
	if err != nil {
		return nil, "", err
	}
	for k, vs := range r.Header {
		req.Header[k] = append([]string(nil), vs...)
	}
	if r.Stream != nil {
		if r.StreamSize > 0 {
			req.ContentLength = r.StreamSize
		} else {
			req.ContentLength = -1
		}
	}
	var tok string
	if c.Token != nil && !r.NoAuth {
		tok, err = c.Token.Token(ctx)
		if err != nil {
			return nil, "", err
		}
		if c.Authorize != nil {
			c.Authorize(req, tok)
		} else {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	resp, err := c.HTTP.Do(req)
	return resp, tok, err
}

func (c *Client) mkErr(status int, body []byte) (error, string) {
	var code, msg string
	var kind error
	if c.ParseError != nil {
		code, msg, kind = c.ParseError(status, body)
	}
	if kind != nil {
		return kind, code
	}
	if status == http.StatusNotFound {
		return driver.ErrNotFound, code
	}
	return &HTTPError{Service: c.Service, Status: status, Code: code, Message: Truncate(msg, 300)}, code
}

func (c *Client) backoff(attempt int) time.Duration {
	base := c.BaseDelay
	if base <= 0 {
		base = time.Second
	}
	d := base << min(attempt, 10)
	// 加一点抖动，避免很多请求同时重试。
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1))
}

func (c *Client) maxDelay() time.Duration {
	if c.MaxDelay > 0 {
		return c.MaxDelay
	}
	return time.Minute
}

// retryAfter 解析 Retry-After：秒数或者 HTTP 日期。
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return 0
		}
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

// JSON 发出请求并把响应解析到 out（out 为空时丢弃响应体）。
func (c *Client) JSON(ctx context.Context, r *Request, out any) error {
	resp, err := c.Do(ctx, r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return DecodeJSON(resp, out, c.Service)
}

// DecodeJSON 读取响应体并解析到 out。
func DecodeJSON(resp *http.Response, out any, service string) error {
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%s 接口的响应格式不对：%v", service, err)
	}
	return nil
}

// Sleep 等待 d，ctx 取消时提前返回。
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Truncate 截断过长的远端信息。
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
