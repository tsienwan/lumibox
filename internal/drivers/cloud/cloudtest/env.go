// Package cloudtest 是网盘驱动测试用的假运行环境。只在测试里使用。
package cloudtest

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Env 实现 driver.Env：配置来自 Cfg，写回的凭据记在 Saved 里。
type Env struct {
	Cfg    any
	Client *http.Client
	// FailSaves 是接下来要失败的写回次数（用来测试重试）。
	FailSaves int

	mu    sync.Mutex
	saved map[string]string
	calls int
}

// Config 实现 driver.Env。
func (e *Env) Config(dst any) error {
	b, err := json.Marshal(e.Cfg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// SaveSecret 实现 driver.Env。
func (e *Env) SaveSecret(field, value string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.FailSaves > 0 {
		e.FailSaves--
		return errors.New("模拟写回失败")
	}
	if e.saved == nil {
		e.saved = map[string]string{}
	}
	e.saved[field] = value
	return nil
}

// Saved 返回写回的凭据。
func (e *Env) Saved(field string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.saved[field]
}

// SaveCalls 返回调用写回的次数。
func (e *Env) SaveCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

// HTTP 实现 driver.Env。
func (e *Env) HTTP() *http.Client {
	if e.Client != nil {
		return e.Client
	}
	return http.DefaultClient
}

// Logger 实现 driver.Env。
func (*Env) Logger() *slog.Logger { return slog.Default() }

// Limits 实现 driver.Env。
func (*Env) Limits() driver.Limits { return driver.Limits{UploadConcurrency: 2} }
