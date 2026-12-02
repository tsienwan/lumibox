// Package cnbasetest 给网盘驱动的测试提供一个假的运行环境：记录写回的凭据，可以模拟写回失败。
package cnbasetest

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Env 实现 driver.Env。
type Env struct {
	Cfg    any
	Client *http.Client
	Conc   int

	mu        sync.Mutex
	saved     map[string]string
	failSaves int
}

// New 构造测试环境。
func New(cfg any, c *http.Client, conc int) *Env {
	return &Env{Cfg: cfg, Client: c, Conc: conc, saved: map[string]string{}}
}

// Config 实现 driver.Env。
func (e *Env) Config(dst any) error {
	b, err := json.Marshal(e.Cfg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// FailSaves 让接下来 n 次写回失败。
func (e *Env) FailSaves(n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.failSaves = n
}

// SaveSecret 实现 driver.Env。
func (e *Env) SaveSecret(field, value string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.failSaves > 0 {
		e.failSaves--
		return errors.New("模拟写回失败")
	}
	e.saved[field] = value
	return nil
}

// Saved 返回最近一次写回的值。
func (e *Env) Saved(field string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.saved[field]
}

// HTTP 实现 driver.Env。
func (e *Env) HTTP() *http.Client { return e.Client }

// Logger 实现 driver.Env。
func (e *Env) Logger() *slog.Logger { return slog.Default() }

// Limits 实现 driver.Env。
func (e *Env) Limits() driver.Limits { return driver.Limits{UploadConcurrency: e.Conc} }
