package vfs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/store"
)

var flakyInit, flakyList atomic.Bool // 为真时出错

type flaky struct{}

func (flaky) Init(context.Context, driver.Env) error {
	if flakyInit.Load() {
		return errors.New("登录失败")
	}
	return nil
}
func (flaky) Close() error { return nil }
func (flaky) List(context.Context, driver.Ref) ([]driver.Entry, error) {
	if flakyList.Load() {
		return nil, errors.New("连接超时")
	}
	return []driver.Entry{{Name: "a.txt", Size: 1}}, nil
}
func (flaky) Open(context.Context, driver.Ref, driver.OpenOptions) (*driver.Link, error) {
	return nil, errors.New("没有")
}

func TestWatch(t *testing.T) {
	driver.Register(driver.Info{Slug: "flaky-test", Name: "测试", Config: struct{}{}, New: func() driver.Driver { return flaky{} }})
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key, path, auto, _ := secrets.LoadOrCreateKey("", dir)
	sec, err := secrets.New(db, key, path, auto)
	if err != nil {
		t.Fatal(err)
	}
	m := New(db, sec, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	v, err := m.CreateStorage(ctx, StorageInput{MountPath: "/网盘", Driver: "flaky-test", Config: map[string]any{}, CacheTTL: 60})
	if err != nil || v.Status != StatusOK {
		t.Fatalf("%v %+v", err, v)
	}
	seen := map[int64]*watched{}
	now := time.Now()
	step := func(d time.Duration, probe bool, down, up int) {
		t.Helper()
		now = now.Add(d)
		a, b := m.watchOnce(ctx, seen, now, probe)
		if len(a) != down || len(b) != up {
			t.Fatalf("掉线 %v 恢复 %v，应该是 %d %d", a, b, down, up)
		}
	}
	status := func() string {
		l, _ := m.ListStorages()
		return l[0].Status + " " + l[0].Error
	}
	step(0, true, 0, 0)
	flakyList.Store(true)
	step(time.Minute, true, 0, 0) // 还没到下次检查的时间
	if status() != "ok " {
		t.Fatal(status())
	}
	step(probeEvery, true, 0, 0) // 第一次不行先不报
	if status() != "error 连接超时" {
		t.Errorf("存储页也要显示：%s", status())
	}
	step(time.Minute, true, 1, 0)
	step(time.Minute, true, 0, 0) // 不重复报
	flakyList.Store(false)
	step(time.Minute, true, 0, 1)
	if status() != "ok " {
		t.Error(status())
	}

	// 没人要通知时不主动去列。
	flakyList.Store(true)
	step(probeEvery, false, 0, 0)
	step(time.Minute, false, 0, 0)
	if status() != "ok " {
		t.Error(status())
	}
	flakyList.Store(false)

	// 没加载成功的隔一阵自己重试；次数越来越少。
	flakyInit.Store(true)
	m.Reload(ctx)
	step(time.Minute, true, 0, 0)
	step(time.Minute, true, 1, 0)
	if _, err := m.List(ctx, "/网盘", false); err == nil {
		t.Error("没加载成功的不该能列")
	}
	step(2*time.Minute, true, 0, 0)
	if w := seen[v.ID]; w.wait < 4*time.Minute {
		t.Errorf("重试间隔没有拉长：%v", w.wait)
	}
	flakyInit.Store(false)
	step(time.Hour, true, 0, 1)
	if items, err := m.List(ctx, "/网盘", false); err != nil || len(items) != 1 {
		t.Errorf("重新加载后应该能用：%v %v", items, err)
	}

	// 停用的不算掉线。
	flakyList.Store(true)
	step(probeEvery, true, 0, 0)
	if _, err := m.SetStorageDisabled(ctx, v.ID, true); err != nil {
		t.Fatal(err)
	}
	step(time.Minute, true, 0, 0)
	step(time.Minute, true, 0, 0)
}
