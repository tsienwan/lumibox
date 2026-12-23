package vfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/multiget"
)

// ErrLoop 表示组合驱动指向了自己。
var ErrLoop = errors.New("不能指向这个存储自己")

// resolver 实现 driver.Resolver。self 是调用者自己的存储编号，用来防止循环。
type resolver struct {
	m    *Manager
	self int64
}

// Resolver 让组合驱动访问别的挂载点。它的调用都是系统内部的（见 trusted），用户能不能碰那个路径在进来之前已经查过。
func (e *env) Resolver() driver.Resolver { return &resolver{m: e.m, self: e.id} }

func (r *resolver) check(p string) error {
	mt, _ := r.m.resolve(Clean(p))
	if err := r.m.usable(mt); err != nil {
		return err
	}
	if mt.ID == r.self {
		return ErrLoop
	}
	return nil
}

func (r *resolver) List(ctx context.Context, p string) ([]driver.Entry, error) {
	if err := r.check(p); err != nil {
		return nil, err
	}
	mt, inner := r.m.resolve(Clean(p))
	return r.m.listMount(ctx, mt, inner, false)
}

func (r *resolver) Stat(ctx context.Context, p string) (driver.Entry, error) {
	ctx = trusted(ctx)
	if err := r.check(p); err != nil {
		return driver.Entry{}, err
	}
	it, err := r.m.Stat(ctx, p)
	return it.Entry, err
}

func (r *resolver) Open(ctx context.Context, p string, opt driver.OpenOptions) (*driver.Link, error) {
	ctx = trusted(ctx)
	if err := r.check(p); err != nil {
		return nil, err
	}
	op, err := r.m.Open(ctx, p, opt)
	if err != nil {
		return nil, err
	}
	l := op.Link
	if l.Reader == nil && l.URL != "" {
		// 组合驱动在服务器端读数据：直链也转成按范围读取。
		l.Reader = r.m.HTTPRangeReader(p, l.URL, l.Header)
	}
	return l, nil
}

func (r *resolver) Mkdir(ctx context.Context, parent, name string) (driver.Entry, error) {
	ctx = trusted(ctx)
	if err := r.check(parent); err != nil {
		return driver.Entry{}, err
	}
	it, err := r.m.Mkdir(ctx, parent, name)
	return it.Entry, err
}

func (r *resolver) Rename(ctx context.Context, p, name string) (driver.Entry, error) {
	ctx = via(trusted(ctx), r.self)
	if err := r.check(p); err != nil {
		return driver.Entry{}, err
	}
	it, err := r.m.Rename(ctx, p, name)
	return it.Entry, err
}

func (r *resolver) Move(ctx context.Context, p, dst string) (driver.Entry, error) {
	ctx = via(trusted(ctx), r.self)
	if err := r.check(p); err != nil {
		return driver.Entry{}, err
	}
	it, err := r.m.MoveWithin(ctx, p, dst)
	return it.Entry, err
}

func (r *resolver) Copy(ctx context.Context, p, dst string) (driver.Entry, error) {
	ctx = trusted(ctx)
	if err := r.check(p); err != nil {
		return driver.Entry{}, err
	}
	it, err := r.m.CopyWithin(ctx, p, dst)
	return it.Entry, err
}

func (r *resolver) Remove(ctx context.Context, p string) error {
	ctx = trusted(ctx)
	if err := r.check(p); err != nil {
		return err
	}
	return r.m.Remove(ctx, p)
}

func (r *resolver) Put(ctx context.Context, dir string, up driver.Upload) (driver.Entry, error) {
	ctx = trusted(ctx)
	if err := r.check(dir); err != nil {
		return driver.Entry{}, err
	}
	it, err := r.m.Put(ctx, dir, up)
	return it.Entry, err
}

// SameMount 报告两个全局路径是否落在同一个存储里。
func (m *Manager) SameMount(a, b string) bool {
	ma, _ := m.resolve(Clean(a))
	mb, _ := m.resolve(Clean(b))
	return ma != nil && ma == mb
}

// MoveWithin 在同一存储内移动；跨存储或驱动不支持时返回 ErrNotSupported（由任务改成复制再删除）。
func (m *Manager) MoveWithin(ctx context.Context, src, dstDir string) (Item, error) {
	if err := errors.Join(guard(ctx, src), guard(ctx, dstDir)); err != nil {
		return Item{}, err
	}
	if !m.SameMount(src, dstDir) {
		return Item{}, driver.ErrNotSupported
	}
	mt, inner, err := m.writeTarget(src, true)
	if err != nil {
		return Item{}, err
	}
	_, dinner, err := m.writeTarget(dstDir, false)
	if err != nil {
		return Item{}, err
	}
	mv, ok := mt.Driver.(driver.Mover)
	if !ok {
		return Item{}, driver.ErrNotSupported
	}
	to := path.Join(Clean(dstDir), path.Base(Clean(src)))
	settle, err := m.Moving(ctx, src, to, Unsure)
	if err != nil {
		return Item{}, err
	}
	id, from, track := m.tracked(ctx, src)
	e, err := mv.Move(ctx, driver.Ref{Path: inner}, driver.Ref{Path: dinner})
	m.invalidate(mt, path.Dir(inner))
	m.invalidate(mt, dinner)
	if err == nil && track {
		m.moved(id, from, to)
	}
	settle(m.outcome(ctx, src, err))
	return Item{Entry: e}, err
}

// CopyWithin 在同一存储内复制；跨存储或驱动不支持时返回 ErrNotSupported。
func (m *Manager) CopyWithin(ctx context.Context, src, dstDir string) (Item, error) {
	if err := errors.Join(guard(ctx, src), guard(ctx, dstDir)); err != nil {
		return Item{}, err
	}
	if !m.SameMount(src, dstDir) {
		return Item{}, driver.ErrNotSupported
	}
	mt, inner, err := m.writeTarget(src, true)
	if err != nil {
		return Item{}, err
	}
	_, dinner, err := m.writeTarget(dstDir, false)
	if err != nil {
		return Item{}, err
	}
	cp, ok := mt.Driver.(driver.Copier)
	if !ok {
		return Item{}, driver.ErrNotSupported
	}
	e, err := cp.Copy(ctx, driver.Ref{Path: inner}, driver.Ref{Path: dinner})
	m.invalidate(mt, dinner)
	return Item{Entry: e}, err
}

// OpenReader 从头读取整个文件（复制、解压等内部用途）。
func (m *Manager) OpenReader(ctx context.Context, p string) (io.ReadCloser, int64, time.Time, error) {
	rr, size, done, err := m.RangeReaderFor(ctx, p)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	rc, err := rr.ReadRange(ctx, 0, -1)
	if err != nil {
		done()
		return nil, 0, time.Time{}, err
	}
	it, _ := m.Stat(ctx, p)
	return withCloser{rc, done}, size, it.ModTime, nil
}

// RangeReaderFor 返回能按范围读取文件的 RangeReader（直链会转成服务器端的 Range 请求）。
func (m *Manager) RangeReaderFor(ctx context.Context, p string) (driver.RangeReader, int64, func(), error) {
	op, err := m.Open(ctx, p, driver.OpenOptions{})
	if err != nil {
		return nil, 0, nil, err
	}
	l := op.Link
	done := func() {
		if l.Closer != nil {
			l.Closer.Close()
		}
	}
	if l.Reader != nil {
		return l.Reader, l.Size, done, nil
	}
	return m.HTTPRangeReader(p, l.URL, l.Header), l.Size, done, nil
}

// HTTPRangeReader 把直链适配成 RangeReader。p 是这个链接所属文件的全局路径：存储设了出口代理时经代理去取。
func (m *Manager) HTTPRangeReader(p, u string, h http.Header) driver.RangeReader {
	client := m.clientFor(p)
	return driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		for k, vs := range h {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		if off > 0 || length >= 0 {
			if length >= 0 {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+length-1))
			} else {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
			}
		}
		// 范围大时用几个连接同时取：服务器到网盘的单个连接常常很慢。
		resp, err := multiget.Do(client, req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			resp.Body.Close()
			return nil, fmt.Errorf("读取文件失败：上游返回 %d", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusOK && off > 0 {
			// 上游不支持 Range：跳过前面的字节。
			if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
				resp.Body.Close()
				return nil, err
			}
		}
		if length >= 0 {
			return struct {
				io.Reader
				io.Closer
			}{io.LimitReader(resp.Body, length), resp.Body}, nil
		}
		return resp.Body, nil
	})
}

type withCloser struct {
	io.ReadCloser
	extra func()
}

func (w withCloser) Close() error {
	err := w.ReadCloser.Close()
	w.extra()
	return err
}

// ErrSkipDir 让 Walk 跳过这个目录的内容。
var ErrSkipDir = errors.New("跳过目录")

// Walk 深度优先遍历（按名字排序，结果稳定，便于用序号做检查点）。fn 返回 ErrSkipDir 跳过子目录。
func (m *Manager) Walk(ctx context.Context, root string, fn func(p string, it Item) error) error {
	it, err := m.Stat(ctx, root)
	if err != nil {
		return err
	}
	return m.walk(ctx, Clean(root), it, fn)
}

func (m *Manager) walk(ctx context.Context, p string, it Item, fn func(string, Item) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := fn(p, it); err != nil {
		if errors.Is(err, ErrSkipDir) {
			return nil
		}
		return err
	}
	if !it.IsDir {
		return nil
	}
	items, err := m.List(ctx, p, false)
	if err != nil {
		return err
	}
	SortItems(items)
	for _, c := range items {
		if err := m.walk(ctx, path.Join(p, c.Name), c, fn); err != nil {
			return err
		}
	}
	return nil
}

// WalkDirs 从目录 root 开始逐个目录往下走，给建索引这类“要尽量走完”的调用方用：某个目录列不出来时，
// 把原因交给 fn，然后接着走别的目录，不会因为一个存储掉线就整个停下。
// items 是这个目录的内容（按名字排序）；listErr 不为空时它是空的或者不完整的（见 ListPartial）。
// fn 返回要继续往下走的子项（文件会跳过）；返回错误时停止遍历。
func (m *Manager) WalkDirs(ctx context.Context, root string, fn func(dir string, items []Item, listErr error) ([]Item, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root = Clean(root)
	items, missing, err := m.ListPartial(ctx, root, false)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err == nil {
		err = missing
	}
	SortItems(items)
	next, err := fn(root, items, err)
	if err != nil {
		return err
	}
	for _, it := range next {
		if !it.IsDir {
			continue
		}
		if err := m.WalkDirs(ctx, path.Join(root, it.Name), fn); err != nil {
			return err
		}
	}
	return nil
}
