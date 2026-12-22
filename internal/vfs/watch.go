package vfs

import (
	"context"
	"errors"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 盯着各个存储：没加载成功的隔一阵重试一次（例如开机时网络还没好），连不上和恢复的报告出去。

// StorageState 是一次掉线或恢复。
type StorageState struct {
	Path  string
	Error string
}

const (
	watchTick   = time.Minute      // 多久看一轮；连着两次不行才算掉线，免得网络抖一下就报
	probeEvery  = 10 * time.Minute // 正常的存储多久列一次根目录
	reviveFirst = 2 * time.Minute  // 没加载成功的第一次重试；之后每次翻倍
	reviveMax   = 6 * time.Hour    // 密码错了的存储不能一直去试，会被网盘锁账号
)

type watched struct {
	mt    *Mount
	fails int
	down  bool
	next  time.Time     // 下次检查
	wait  time.Duration // 下次重试加载隔多久
	retry time.Time     // 下次重试加载
}

// Watch 一直运行到 ctx 结束。probe 报告要不要主动列根目录（会占用网盘的接口次数，没人要通知时不列）；
// report 收到这一轮新掉线的和恢复的。
func (m *Manager) Watch(ctx context.Context, probe func() bool, report func(down, up []StorageState)) {
	seen := map[int64]*watched{}
	t := time.NewTicker(watchTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if down, up := m.watchOnce(ctx, seen, time.Now(), probe()); len(down)+len(up) > 0 {
				report(down, up)
			}
		}
	}
}

func (m *Manager) watchOnce(ctx context.Context, seen map[int64]*watched, now time.Time, probe bool) (down, up []StorageState) {
	m.mu.RLock()
	cur := map[int64]*Mount{}
	for id, mt := range m.byID {
		if mt.Status != StatusDisabled {
			cur[id] = mt
		}
	}
	m.mu.RUnlock()
	for id := range seen {
		if cur[id] == nil {
			delete(seen, id) // 停用或删掉了，不算恢复也不算掉线
		}
	}
	for id, mt := range cur {
		w := seen[id]
		if w == nil {
			w = &watched{}
			seen[id] = w
		}
		if w.mt != mt { // 新的，或者刚改过配置重新加载了
			w.mt, w.next, w.wait, w.retry = mt, now, reviveFirst, now.Add(reviveFirst)
		}
		if mt.Status == StatusError && !now.Before(w.retry) {
			w.wait = min(w.wait*2, reviveMax)
			w.retry = now.Add(w.wait)
			if nm := m.revive(ctx, mt); nm != nil {
				w.mt, mt, w.next = nm, nm, now
			}
		}
		if now.Before(w.next) {
			continue
		}
		err := m.checkMount(ctx, mt, probe)
		if ctx.Err() != nil {
			return nil, nil
		}
		if err == nil {
			if w.down {
				up = append(up, StorageState{Path: mt.Path})
			}
			w.fails, w.down, w.next = 0, false, now.Add(probeEvery)
			continue
		}
		w.next = now // 出错的每一轮都看，恢复了早点知道
		if w.fails++; w.fails >= 2 && !w.down {
			w.down = true
			down = append(down, StorageState{Path: mt.Path, Error: err.Error()})
		}
	}
	return down, up
}

// checkMount 看一个存储现在能不能用；主动检查的结果同时记到挂载点上，存储页跟着显示。
func (m *Manager) checkMount(ctx context.Context, mt *Mount, probe bool) error {
	mt.probe.Store(nil)
	if st, reason := mt.status(); st != StatusOK {
		return errors.New(reason)
	}
	if !probe {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, missing, err := m.ListPartial(ctx, mt.Path, true)
	if err == nil {
		err = missing
	}
	if err != nil {
		s := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			s = "30 秒没有回应"
		}
		mt.probe.Store(&s)
		return errors.New(s)
	}
	return nil
}

// revive 重新加载一个没加载成功的存储，成功时返回新的挂载点。加载期间配置改过的，以改过的为准。
func (m *Manager) revive(ctx context.Context, old *Mount) *Mount {
	r, err := m.loadRow(old.ID)
	if err != nil || r.disabled {
		return nil
	}
	mt := &Mount{ID: r.id, Path: r.mountPath, Slug: r.driver, Icon: r.icon, Trash: r.trash, CacheTTL: time.Duration(r.cacheTTL) * time.Second}
	m.initMount(ctx, mt, r)
	if mt.Status != StatusOK {
		return nil
	}
	m.mu.Lock()
	ok := m.byID[old.ID] == old
	if ok {
		m.byID[old.ID] = mt
		t := newTree()
		for _, x := range m.byID {
			if x.Status != StatusDisabled {
				t.insert(x)
			}
		}
		m.tree = t
	}
	m.mu.Unlock()
	if !ok {
		go func(d driver.Driver) {
			defer func() { recover() }()
			d.Close()
		}(mt.Driver)
		return nil
	}
	m.cache.clear()
	m.log.Info("存储重新加载成功", "storage", mt.ID, "mount", mt.Path)
	return mt
}
