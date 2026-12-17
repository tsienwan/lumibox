package vfs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Quota 是管理员给存储设的额度，用来在存储页对照用量。全部可选，0 表示不设。
type Quota struct {
	Show     bool  `json:"show"`     // 在存储页显示用量
	Capacity int64 `json:"capacity"` // 容量上限（字节）；0 表示用存储自己报告的总容量
	ClassA   int64 `json:"class_a"`  // 每月 A 类操作上限（对象存储）
	ClassB   int64 `json:"class_b"`  // 每月 B 类操作上限（对象存储）
}

func (q Quota) clean() Quota {
	for _, p := range []*int64{&q.Capacity, &q.ClassA, &q.ClassB} {
		if *p < 0 {
			*p = 0
		}
	}
	return q
}

func parseQuota(s string) Quota {
	var q Quota
	json.Unmarshal([]byte(s), &q)
	return q.clean()
}

func quotaJSON(q Quota) string {
	b, _ := json.Marshal(q.clean())
	return string(b)
}

// UsageReport 是一个存储的用量，带上查询时间；查不到时 Error 说明原因。
type UsageReport struct {
	driver.Usage
	Supported bool      `json:"supported"` // 这个存储能不能报告用量
	Error     string    `json:"error,omitempty"`
	At        time.Time `json:"at"`
}

// 用量查询有成本（要调用服务商的接口），结果缓存 10 分钟。
const usageTTL = 10 * time.Minute

var usageCache struct {
	sync.Mutex
	m map[*Mount]UsageReport
}

// StorageUsage 查询存储的用量：优先用驱动的详细用量（例如 R2 的操作次数），其次用容量。
// refresh 为真时不用缓存。
func (m *Manager) StorageUsage(ctx context.Context, id int64, refresh bool) UsageReport {
	m.mu.RLock()
	mt := m.byID[id]
	m.mu.RUnlock()
	if mt == nil || mt.Driver == nil || mt.Status != StatusOK {
		return UsageReport{Error: "存储没有加载成功", At: time.Now()}
	}
	usageCache.Lock()
	if usageCache.m == nil {
		usageCache.m = map[*Mount]UsageReport{}
	}
	if r, ok := usageCache.m[mt]; ok && !refresh && time.Since(r.At) < usageTTL {
		usageCache.Unlock()
		return r
	}
	usageCache.Unlock()

	r := m.queryUsage(ctx, mt)
	usageCache.Lock()
	// 存储重新加载后旧的 Mount 不会再被查询，顺手清掉。
	m.mu.RLock()
	for k := range usageCache.m {
		if m.byID[k.ID] != k {
			delete(usageCache.m, k)
		}
	}
	m.mu.RUnlock()
	usageCache.m[mt] = r
	usageCache.Unlock()
	return r
}

func (m *Manager) queryUsage(ctx context.Context, mt *Mount) UsageReport {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r := UsageReport{Usage: driver.Usage{Used: -1, Total: -1, Objects: -1, ClassA: -1, ClassB: -1}, At: time.Now()}
	if u, ok := mt.Driver.(driver.UsageReporter); ok {
		got, err := u.Usage(ctx)
		if err == nil {
			r.Usage, r.Supported = got, true
			return r
		}
		if !errors.Is(err, driver.ErrNotSupported) {
			r.Supported, r.Error = true, err.Error()
			return r
		}
	}
	if sp, ok := mt.Driver.(driver.Spacer); ok {
		r.Supported = true
		used, total, err := sp.Space(ctx)
		if err != nil {
			r.Error = err.Error()
			return r
		}
		r.Used, r.Total = used, total
		if r.Total <= 0 {
			r.Total = -1
		}
	}
	return r
}
