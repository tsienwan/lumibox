// Package cnbase 是国内网盘驱动共用的小工具：名字校验、凭据写回、限速、重试、路径到 ID 的缓存、
// 上传前的落盘与哈希、分片并发。它只依赖 driver 包和标准库，不认识任何具体网盘。
package cnbase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Clean 把存储内路径规范成以 / 开头、不以 / 结尾（根目录是 /）的形式。
func Clean(p string) string { return path.Clean("/" + p) }

// IsRoot 报告 p 是不是存储的根目录。
func IsRoot(p string) bool { return Clean(p) == "/" }

// ErrRoot 是删除、改名、移动根目录时的错误。
var ErrRoot = errors.New("不能修改存储的根目录")

// ValidName 校验文件名：不能为空、不能是 . 或 ..、不能含路径分隔符和控制字符，长度不超过 255 字节。
func ValidName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) || len(n) > 255 {
		return errors.New("名字不合法")
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return errors.New("名字不合法")
		}
	}
	return nil
}

// APIError 是网盘接口返回的业务错误。消息来自远端，只当纯文本使用。
type APIError struct {
	Code string
	Msg  string
}

func (e *APIError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("网盘返回错误（%s）", e.Code)
	}
	return fmt.Sprintf("网盘返回错误（%s）：%s", e.Code, e.Msg)
}

// NetErr 去掉 net/http 错误里的完整地址（地址里可能带着令牌），保留底层原因以便判断取消和超时。
func NetErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if errors.Is(ue.Err, context.Canceled) || errors.Is(ue.Err, context.DeadlineExceeded) {
			return ue.Err
		}
		return fmt.Errorf("连接网盘失败：%w", ue.Err)
	}
	return err
}

// maxBody 是接口响应体的上限（不包括文件内容）。
const maxBody = 32 << 20

// Do 发出请求并读完响应体。网络错误经过 NetErr 处理。
func Do(c *http.Client, req *http.Request) (int, http.Header, []byte, error) {
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, nil, NetErr(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, NetErr(err)
	}
	return resp.StatusCode, resp.Header, b, nil
}

// NoRedirect 返回一个不跟随跳转的客户端副本。
func NoRedirect(c *http.Client) *http.Client {
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cc
}

// permanent 标记不必重试的错误。
type permanent struct{ err error }

func (p permanent) Error() string { return p.err.Error() }
func (p permanent) Unwrap() error { return p.err }

// Permanent 包装一个不需要重试的错误。
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanent{err}
}

// RetryNow 让 Retry 不等待立即重试（例如刚刷新完令牌）。
var RetryNow = errors.New("立即重试")

// Retry 最多执行 attempts 次 fn，间隔按 1s、2s、4s… 退避（上限 30s）。
// fn 返回 Permanent 包装的错误、ErrNotFound、ErrExists 或 ctx 被取消时立即停止。
func Retry(ctx context.Context, attempts int, fn func() error) error {
	var err error
	delay := time.Second
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil {
			return nil
		}
		var p permanent
		if errors.As(err, &p) {
			return p.err
		}
		if errors.Is(err, driver.ErrNotFound) || errors.Is(err, driver.ErrExists) || ctx.Err() != nil {
			return err
		}
		if i == attempts-1 {
			break
		}
		if errors.Is(err, RetryNow) {
			continue
		}
		if e := Sleep(ctx, delay); e != nil {
			return e
		}
		delay = min(delay*2, 30*time.Second)
	}
	return err
}

// Sleep 等待 d，ctx 取消时提前返回。
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// SaveSecret 把刷新后的凭据写回凭据库。很多网盘的旧令牌一换新就失效，所以失败会重试并记日志；
// 日志里只有字段名，没有值。它不看调用方的 ctx：即使请求被取消，新令牌也必须保存下来。
func SaveSecret(env driver.Env, field, value string) error {
	var err error
	delay := 200 * time.Millisecond
	for i := 0; i < 5; i++ {
		if err = env.SaveSecret(field, value); err == nil {
			return nil
		}
		env.Logger().Error("写回刷新后的凭据失败", "field", field, "attempt", i+1, "err", err)
		time.Sleep(delay)
		delay *= 2
	}
	return fmt.Errorf("保存刷新后的凭据失败：%w", err)
}

// Limiter 是一个简单的匀速限流器：两次放行至少间隔 interval。
type Limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

// NewLimiter 按每秒 perSec 次构造限流器；perSec <= 0 表示不限。
func NewLimiter(perSec float64) *Limiter {
	if perSec <= 0 {
		return &Limiter{}
	}
	return &Limiter{interval: time.Duration(float64(time.Second) / perSec)}
}

// Wait 等到可以放行，ctx 取消时返回错误。
func (l *Limiter) Wait(ctx context.Context) error {
	if l == nil || l.interval == 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := time.Now()
	at := l.next
	if at.Before(now) {
		at = now
	}
	l.next = at.Add(l.interval)
	l.mu.Unlock()
	if d := time.Until(at); d > 0 {
		return Sleep(ctx, d)
	}
	return ctx.Err()
}

// Concurrency 把 Limits.UploadConcurrency 规范成至少 1。
func Concurrency(env driver.Env) int {
	if n := env.Limits().UploadConcurrency; n > 0 {
		return n
	}
	return 1
}
