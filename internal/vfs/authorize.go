package vfs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/secrets"
)

// 在网盘 App 或网页里点授权（driver.Authorizer）：服务器向网盘发起授权、轮询结果，拿到的令牌只留在服务器内存里，
// 浏览器只拿到一个一次性的编号；保存存储时带上这个编号（StorageInput.Auth），令牌才写进配置和凭据库。

// authTTL 是授权结果等待保存的时间。
const authTTL = 30 * time.Minute

type pendingAuth struct {
	driver  string
	fields  map[string]string
	expires time.Time
}

type authStore struct {
	mu sync.Mutex
	m  map[string]pendingAuth
}

// ErrNoAuthorize 表示这种存储不支持在 App 里授权。
var ErrNoAuthorize = errors.New("这种存储不支持在 App 里授权")

// authConfig 整理授权要用的配置：表单里填了的用表单的值；编辑已有存储时，没填的凭据用已保存的。
func (m *Manager) authConfig(slug string, id int64, in map[string]any) (driver.Info, driver.Authorizer, map[string]string, error) {
	info, ok := driver.Lookup(slug)
	if !ok {
		return info, nil, nil, errors.New("不认识的存储类型")
	}
	if info.Authorize == nil {
		return info, nil, nil, ErrNoAuthorize
	}
	cfg := map[string]string{}
	for k, v := range in {
		switch x := v.(type) {
		case string:
			cfg[k] = x
		case float64:
			cfg[k] = strconv.FormatFloat(x, 'f', -1, 64)
		case bool:
			cfg[k] = strconv.FormatBool(x)
		}
	}
	if id > 0 {
		old, err := m.loadRow(id)
		if err != nil {
			return info, nil, nil, err
		}
		if old.driver != slug {
			return info, nil, nil, errors.New("存储类型不一致")
		}
		var saved map[string]any
		_ = json.Unmarshal([]byte(old.config), &saved)
		for _, f := range driver.Fields(info.Config) {
			if !f.Secret || cfg[f.Name] != "" {
				continue
			}
			ref, _ := saved[f.Name].(string)
			name, ok := secrets.RefName(ref)
			if !ok || name != secretName(id, f.Name) {
				continue
			}
			if plain, err := m.secrets.Get(name); err == nil {
				cfg[f.Name] = string(plain)
			}
		}
	}
	return info, info.Authorize, cfg, nil
}

// AuthBegin 发起授权，返回让用户打开的地址和轮询用的状态。id 为 0 表示新建的存储。
func (m *Manager) AuthBegin(ctx context.Context, slug string, id int64, in map[string]any) (string, string, error) {
	_, a, cfg, err := m.authConfig(slug, id, in)
	if err != nil {
		return "", "", err
	}
	return a.AuthBegin(ctx, m.http, cfg)
}

// AuthPoll 查询授权结果。完成时把令牌留在服务器上，返回一次性的编号。
func (m *Manager) AuthPoll(ctx context.Context, slug string, id int64, in map[string]any, state string) (string, bool, error) {
	_, a, cfg, err := m.authConfig(slug, id, in)
	if err != nil {
		return "", false, err
	}
	fields, done, err := a.AuthPoll(ctx, m.http, cfg, state)
	if err != nil || !done {
		return "", false, err
	}
	handle := rand.Text()
	m.auths.mu.Lock()
	defer m.auths.mu.Unlock()
	if m.auths.m == nil {
		m.auths.m = map[string]pendingAuth{}
	}
	now := time.Now()
	for k, v := range m.auths.m {
		if now.After(v.expires) {
			delete(m.auths.m, k)
		}
	}
	m.auths.m[handle] = pendingAuth{driver: slug, fields: fields, expires: now.Add(authTTL)}
	return handle, true, nil
}

// applyAuth 把授权结果合并进要保存的配置（覆盖表单里的同名字段），用过即删。
func (m *Manager) applyAuth(slug, handle string, cfg map[string]any) (map[string]any, error) {
	if handle == "" {
		return cfg, nil
	}
	m.auths.mu.Lock()
	p, ok := m.auths.m[handle]
	delete(m.auths.m, handle)
	m.auths.mu.Unlock()
	if !ok || p.driver != slug || time.Now().After(p.expires) {
		return nil, errors.New("授权已过期，请重新授权")
	}
	out := map[string]any{}
	for k, v := range cfg {
		out[k] = v
	}
	for k, v := range p.fields {
		out[k] = v
	}
	return out, nil
}
