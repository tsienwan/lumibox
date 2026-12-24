package cnbase

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// ListFunc 列出目录 dir（存储内路径）的全部内容；id 是这个目录在网盘里的 ID。
// 返回的每一项都要带上 ID。
type ListFunc func(ctx context.Context, dir, id string) ([]driver.Entry, error)

// maxCached 是缓存的路径数上限，超过时整个清空重新解析。
const maxCached = 200_000

// Tree 缓存“路径 → 对象”的解析结果，给按 ID 定位的网盘用。上层只传路径，驱动靠它找到 ID。
// 每次列目录都会刷新这个目录下的直接子项；写操作后由驱动调用 Put / Drop 就地更新。
type Tree struct {
	mu   sync.Mutex
	root driver.Entry
	m    map[string]driver.Entry
	list ListFunc
}

// NewTree 以 rootID 为根目录构造缓存。
func NewTree(rootID string, list ListFunc) *Tree {
	return &Tree{root: driver.Entry{IsDir: true, ID: rootID}, m: map[string]driver.Entry{}, list: list}
}

// RootID 返回根目录的 ID。
func (t *Tree) RootID() string { return t.root.ID }

// Lookup 把路径解析成对象。缓存里没有时逐级列出父目录。
func (t *Tree) Lookup(ctx context.Context, p string) (driver.Entry, error) {
	p = Clean(p)
	if p == "/" {
		return t.root, nil
	}
	t.mu.Lock()
	e, ok := t.m[p]
	t.mu.Unlock()
	if ok {
		return e, nil
	}
	dir, name := path.Split(p)
	dir = Clean(dir)
	parent, err := t.Lookup(ctx, dir)
	if err != nil {
		return driver.Entry{}, err
	}
	if !parent.IsDir {
		return driver.Entry{}, driver.ErrNotFound
	}
	if _, err := t.List(ctx, dir, parent.ID); err != nil {
		return driver.Entry{}, err
	}
	t.mu.Lock()
	e, ok = t.m[p]
	t.mu.Unlock()
	if !ok || e.Name != name {
		return driver.Entry{}, driver.ErrNotFound
	}
	return e, nil
}

// LookupDir 解析目录；不是目录时返回 ErrNotFound。
func (t *Tree) LookupDir(ctx context.Context, p string) (driver.Entry, error) {
	e, err := t.Lookup(ctx, p)
	if err != nil {
		return e, err
	}
	if !e.IsDir {
		return driver.Entry{}, driver.ErrNotFound
	}
	return e, nil
}

// List 列出目录并刷新缓存。
func (t *Tree) List(ctx context.Context, dir, id string) ([]driver.Entry, error) {
	entries, err := t.list(ctx, Clean(dir), id)
	if err != nil {
		return nil, err
	}
	t.Fill(dir, entries)
	return entries, nil
}

// Fill 用一次完整的列表刷新目录 dir 的直接子项：新出现的加入，消失的连同后代一起删掉。
func (t *Tree) Fill(dir string, entries []driver.Entry) {
	dir = Clean(dir)
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.m)+len(entries) > maxCached {
		t.m = map[string]driver.Entry{}
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		p := path.Join(dir, e.Name)
		seen[p] = true
		if old, ok := t.m[p]; ok && (old.ID != e.ID || old.IsDir != e.IsDir) {
			t.dropLocked(p)
		}
		t.m[p] = e
	}
	for p := range t.m {
		if path.Dir(p) == dir && !seen[p] {
			t.dropLocked(p)
		}
	}
}

// Put 记下一个新对象（新建、改名、上传之后）。
func (t *Tree) Put(p string, e driver.Entry) {
	p = Clean(p)
	if p == "/" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if old, ok := t.m[p]; ok && (old.ID != e.ID || old.IsDir != e.IsDir) {
		t.dropLocked(p)
	}
	t.m[p] = e
}

// Drop 删掉 p 和它的全部后代。
func (t *Tree) Drop(p string) {
	p = Clean(p)
	t.mu.Lock()
	defer t.mu.Unlock()
	if p == "/" {
		t.m = map[string]driver.Entry{}
		return
	}
	t.dropLocked(p)
}

func (t *Tree) dropLocked(p string) {
	delete(t.m, p)
	pfx := p + "/"
	for k := range t.m {
		if strings.HasPrefix(k, pfx) {
			delete(t.m, k)
		}
	}
}

// Unsure 包住“请求已经交给网盘，但不知道它做完没有”的错误。
type Unsure struct{ Err error }

func (u Unsure) Error() string { return u.Err.Error() }
func (u Unsure) Unwrap() error { return u.Err }

// Swap 用刚传好的文件换下 p 上的旧文件：删掉旧的，再把新的从临时名字 tmp 改成原名。old、fresh 是两份的 ID。
// 新旧两份至少留下一份：旧的确定还在才清理新的；说不准的留着新的，用 driver.LeftAs 写明它叫什么。
func (t *Tree) Swap(ctx context.Context, p, old, fresh, tmp string, remove func(ctx context.Context, id string) error, rename func(ctx context.Context, id, name string) error) error {
	// 取消了也要换完：停在删掉旧文件和改名之间的话，文件就只剩临时名字了。
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer done()
	defer t.Drop(p)
	// now 重新列一次目录，返回 p 上现在是哪一份；没有就是空。
	now := func() (string, error) {
		t.Drop(p)
		e, err := t.Lookup(ctx, p)
		if errors.Is(err, driver.ErrNotFound) {
			return "", nil
		}
		return e.ID, err
	}
	if err := remove(ctx, old); err != nil {
		if id, lerr := now(); lerr != nil || id != "" {
			// 网盘明确说没删的，旧文件还在。没等到回答的，删除可能还在后台做着，列得出来也不算数。
			var u Unsure
			var ae *APIError
			if lerr == nil && !errors.As(err, &u) && errors.As(err, &ae) && !(len(ae.Code) == 3 && ae.Code[0] == '5') {
				_ = remove(ctx, fresh)
				return err
			}
			return driver.LeftAs(tmp, err)
		}
	}
	if err := rename(ctx, fresh, path.Base(p)); err != nil {
		if id, lerr := now(); lerr != nil || id != fresh { // 没等到回答，其实已经改好了的，不算失败
			return driver.LeftAs(tmp, err)
		}
	}
	return nil
}
