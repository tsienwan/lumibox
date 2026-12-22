package vfs

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 覆盖文件时留下旧的那份。做法和删除一样：旧文件移进存储自己的回收站目录，占一个子目录；
// 所以只有能由 Lumibox 放回收站、并且没关掉回收站的存储才有（见 DeleteMode）。
// 新内容先传到回收站目录里的一个临时子目录，传完整了才把旧的移走、把新的移过来：
// 传到一半断掉时，原来的文件一个字节都没动。

// StagePrefix 是还没传完的新内容所在子目录的名字前缀。
const StagePrefix = "up-"

// Keeper 记下被覆盖的旧文件（由 internal/versions 实现）。id 和 inner 是文件真正所在的存储和存储内路径
// （别名已经解开，见 Home）。
type Keeper interface {
	// Enabled 报告现在要不要留旧版本。
	Enabled() bool
	// Keep 在移走旧文件之前调用：先记一条，返回放它的子目录名。
	Keep(id int64, inner string, old Item) (token string, err error)
	// Done 说明这一条的结果：ok 表示新的已经换上，旧的留在子目录里；否则旧文件还在原处，记录作废。
	Done(token string, ok bool)
	// Moved、Gone 在文件或目录改了路径、被永久删除之后调用，让旧版本跟着走。
	Moved(id int64, from, to string)
	Gone(id int64, inner string)
}

// Home 返回对象真正所在的存储和存储内路径：别名把路径转给别的存储，以那边为准。
func (m *Manager) Home(p string) (id int64, inner string, err error) {
	mt, inner, err := m.home(Clean(p))
	if err != nil {
		return 0, "", err
	}
	return mt.ID, inner, nil
}

// Bottom 返回 p 的内容最后存在哪个存储：别名和加密层一直往下找。找不到时是 0。
func (m *Manager) Bottom(p string) (id int64) {
	for range 5 {
		mt, inner := m.resolve(Clean(p))
		if mt == nil {
			return id
		}
		id = mt.ID
		switch d := mt.Driver.(type) {
		case driver.Forwarder:
			next, err := d.Forward(driver.Ref{Path: inner})
			if err != nil {
				return id
			}
			p = next
		case driver.Layered:
			p = path.Join(d.Under(), "*")
		default:
			return id
		}
	}
	return id
}

// tracked 返回 p 现在真正的位置，给改名、移动、删除之后通知 Keeper 用；不用通知时 ok 为假。
func (m *Manager) tracked(ctx context.Context, p string) (id int64, inner string, ok bool) {
	if m.Keeper == nil || isTrusted(ctx) {
		return 0, "", false
	}
	id, inner, err := m.Home(p)
	return id, inner, err == nil
}

// moved 通知 Keeper 文件换了路径。换到别的存储里的（别名可以做到）算没了。
func (m *Manager) moved(id int64, from, to string) {
	nid, inner, err := m.Home(to)
	switch {
	case err != nil:
	case nid == id:
		m.Keeper.Moved(id, from, inner)
	default:
		m.Keeper.Gone(id, from)
	}
}

// replaces 判断这次上传是不是要覆盖一个该留下来的文件。空文件没有内容可留：
// 有的 WebDAV 客户端总是先写一个空文件占位，再写内容。
func (m *Manager) replaces(ctx context.Context, p string, up driver.Upload) (*Mount, string, bool) {
	if m.Keeper == nil || !up.Overwrite || isTrusted(ctx) || !m.Keeper.Enabled() {
		return nil, "", false
	}
	mt, inner, err := m.home(p)
	if err != nil || m.deleteMode(mt) != DeleteTrash {
		return nil, "", false
	}
	if _, ok := mt.Driver.(driver.Putter); !ok {
		return nil, "", false
	}
	old, err := m.Stat(ctx, p)
	return mt, inner, err == nil && !old.IsDir && old.Size != 0
}

// putKeeping 覆盖 mt 里的 inner，旧的那份留下来。ok 为假表示连临时子目录都建不出来（例如存储的根目录不让写），
// 这时还没有读过上传的内容，调用方照常直接覆盖：留不下旧版本，也不能让人存不了文件。
func (m *Manager) putKeeping(ctx context.Context, mt *Mount, inner string, up driver.Upload) (it Item, ok bool, err error) {
	root := path.Join(mt.Path, trashDir)
	stage := fmt.Sprintf("%s%s-%s", StagePrefix, time.Now().UTC().Format("20060102T150405Z"), strings.ToLower(rand.Text()[:12]))
	tctx := trusted(ctx)
	if err := errors.Join(m.ensureDir(tctx, root), m.ensureDir(tctx, path.Join(root, stage))); err != nil {
		m.log.Warn("覆盖时没能留下旧版本", "storage", mt.ID, "err", err)
		return Item{}, false, nil
	}
	// 从这里开始，客户端断开也要把临时子目录收拾干净、把换到一半的换完。
	bg := context.WithoutCancel(tctx)
	defer m.DropTrash(bg, mt.ID, stage)
	it, err = m.Put(tctx, path.Join(root, stage), up)
	if err != nil {
		return Item{}, true, err
	}
	p := path.Join(mt.Path, inner)
	err = m.swap(bg, mt.ID, inner, func() error {
		_, err := m.MoveWithin(bg, path.Join(root, stage, up.Name), path.Dir(p))
		return err
	})
	return it, true, err
}

// swap 把 inner 现在的文件留成旧版本，再调用 place 把新的放上去；放不上去时把旧的移回来。
// 同一个文件的替换一个一个来。inner 上已经没有文件时直接放。
func (m *Manager) swap(ctx context.Context, id int64, inner string, place func() error) error {
	mount, ok := m.MountPath(id)
	if !ok {
		return ErrNotFound
	}
	p := path.Join(mount, inner)
	defer m.replacing.lock(p)()
	old, err := m.Stat(ctx, p)
	if errors.Is(err, driver.ErrNotFound) {
		return place()
	}
	if err != nil {
		return err
	}
	if old.IsDir {
		return driver.ErrExists
	}
	token, err := m.Keeper.Keep(id, inner, old)
	if err != nil {
		return err
	}
	if err := m.MoveToTrash(ctx, p, token); err != nil {
		m.DropTrash(ctx, id, token)
		m.Keeper.Done(token, false)
		return fmt.Errorf("没能留下旧版本，没有覆盖：%w", err)
	}
	if err := place(); err != nil {
		if back := m.RestoreFromTrash(ctx, id, token, path.Base(p), path.Base(p), path.Dir(p)); back != nil {
			// 旧文件没能移回去：留着记录，之后还能找回来（见 versions 的恢复）。
			m.log.Error("覆盖失败，旧文件也没能放回原处", "storage", id, "err", back)
			return err
		}
		m.Keeper.Done(token, false)
		return err
	}
	m.Keeper.Done(token, true)
	return nil
}

// SwapFromTrash 用回收站目录里的一份换下 p 现在的文件，换下来的那份照样留成旧版本。
func (m *Manager) SwapFromTrash(ctx context.Context, p string, id int64, token, name string) error {
	hid, inner, err := m.Home(p)
	if err != nil {
		return err
	}
	if hid != id {
		return errors.New("原来的位置现在是另一个存储，不能直接恢复")
	}
	ctx = context.WithoutCancel(ctx)
	mount, _ := m.MountPath(id)
	at := path.Join(mount, inner)
	err = m.swap(trusted(ctx), id, inner, func() error {
		return m.RestoreFromTrash(ctx, id, token, name, path.Base(at), path.Dir(at))
	})
	if mt, in := m.resolve(Clean(p)); mt != nil {
		m.invalidate(mt, path.Dir(in)) // 经别名来的，别名那边的缓存也要清
	}
	return err
}

// OpenTrash 按范围读取回收站目录里的一份文件。用完调用 done。
func (m *Manager) OpenTrash(ctx context.Context, id int64, token, name string) (rr driver.RangeReader, done func(), err error) {
	root, err := m.trashRoot(id)
	if err != nil {
		return nil, nil, err
	}
	rr, _, done, err = m.RangeReaderFor(trusted(ctx), path.Join(root, token, name))
	return rr, done, err
}

// PutBack 把回收站目录里的一份放回 inner；那里已经有文件时不动它，返回 false。给中途断掉的覆盖收尾用。
func (m *Manager) PutBack(ctx context.Context, id int64, inner, token, name string) (bool, error) {
	mount, ok := m.MountPath(id)
	if !ok {
		return false, ErrNotFound
	}
	p := path.Join(mount, inner)
	defer m.replacing.lock(p)()
	if _, err := m.Stat(trusted(ctx), p); !errors.Is(err, driver.ErrNotFound) {
		return false, err
	}
	return true, m.RestoreFromTrash(ctx, id, token, name, path.Base(p), path.Dir(p))
}

// keyLocks 是按名字分开的锁，没人用的不留在内存里。
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	mu sync.Mutex
	n  int
}

func (l *keyLocks) lock(key string) (unlock func()) {
	key = strings.ToLower(key)
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*keyLock{}
	}
	k := l.m[key]
	if k == nil {
		k = &keyLock{}
		l.m[key] = k
	}
	k.n++
	l.mu.Unlock()
	k.mu.Lock()
	return func() {
		k.mu.Unlock()
		l.mu.Lock()
		if k.n--; k.n == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}
}
