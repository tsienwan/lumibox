// Package vfs 把各个存储挂到同一棵目录树上：路径解析、虚拟目录、目录缓存，以及文件操作的统一入口。
// 上层只认全局路径（/存储/目录/文件），不直接碰驱动。
package vfs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/secrets"
)

// 错误。
var (
	ErrNotFound   = driver.ErrNotFound
	ErrMountPoint = errors.New("这是挂载点，请到“存储”里修改")
	ErrVirtual    = errors.New("这里没有挂载存储，不能写入")
	ErrBroken     = errors.New("存储没有正常加载")
)

// Item 是目录里的一项。
type Item struct {
	driver.Entry
	// Mount 不为空表示这一项是挂载点或通往挂载点的中间层（虚拟目录）。
	Mount   bool   `json:"mount,omitempty"`
	Virtual bool   `json:"virtual,omitempty"`
	Status  string `json:"status,omitempty"` // 挂载点的存储状态
	Driver  string `json:"driver,omitempty"` // 挂载点的存储类型（界面上显示对应的图标）
	// DriverName 是存储类型的显示名（中文原文，界面显示时翻译）；普通用户和访客拿不到存储类型列表，所以随列表带上。
	DriverName string `json:"driver_name,omitempty"`
	Icon       string `json:"icon,omitempty"` // 挂载点的自定义图标，空表示按存储类型
}

// Manager 管理全部存储。
type Manager struct {
	db      *sql.DB
	secrets *secrets.Store
	log     *slog.Logger
	http    *http.Client

	// OnMove 在改名、移动之前调用（可以为空），让按路径存的设置跟着走（见 follow）。返回错误时不动文件；
	// 返回的函数在动完之后调用一次，说明结果。启动时设一次。
	OnMove func(follow.Move) (func(follow.Result), error)

	mu   sync.RWMutex
	tree *tree
	byID map[int64]*Mount

	cache *dirCache
	sf    singleflight.Group

	// Flow 给经过服务器的文件内容限速、计数。
	Flow *flow.Meter
	// Keeper 记下被覆盖的旧文件，为空时覆盖就是直接覆盖（见 replace.go）。启动时设好，之后不变。
	Keeper    Keeper
	replacing keyLocks // 正在替换的文件
}

// New 创建存储管理器（还没加载存储，调用 Reload）。
func New(db *sql.DB, sec *secrets.Store, log *slog.Logger) *Manager {
	return &Manager{db: db, secrets: sec, log: log, http: newHTTPClient(), tree: newTree(), byID: map[int64]*Mount{}, cache: newDirCache(), Flow: &flow.Meter{}}
}

// Reload 从数据库重新加载全部存储。配置没变的存储也会重建（第一版足够简单可靠）。
func (m *Manager) Reload(ctx context.Context) {
	rows, err := m.loadRows()
	if err != nil {
		m.log.Error("加载存储列表失败", "err", err)
		return
	}
	t := newTree()
	byID := map[int64]*Mount{}
	for _, r := range rows {
		mt := &Mount{ID: r.id, Path: r.mountPath, Slug: r.driver, Icon: r.icon, Trash: r.trash, CacheTTL: time.Duration(r.cacheTTL) * time.Second}
		byID[r.id] = mt
		if r.disabled {
			mt.Status = StatusDisabled
			continue
		}
		m.initMount(ctx, mt, r)
		t.insert(mt)
	}
	m.mu.Lock()
	old := m.byID
	m.tree, m.byID = t, byID
	m.mu.Unlock()
	m.cache.clear()
	for _, mt := range old {
		if mt.Driver != nil {
			go closeDriver(mt.Driver)
		}
	}
}

func closeDriver(d driver.Driver) {
	defer func() { recover() }()
	d.Close()
}

// Close 在停止使用存储后关闭全部驱动，返回时本地目录不再被占用。
func (m *Manager) Close() {
	m.mu.Lock()
	old := m.byID
	m.tree, m.byID = newTree(), map[int64]*Mount{}
	m.mu.Unlock()
	m.cache.clear()
	for _, mt := range old {
		if mt.Driver != nil {
			closeDriver(mt.Driver)
		}
	}
}

// initMount 初始化一个存储。驱动的 panic 会被兜住，存储标记为出错，不影响别的存储。
func (m *Manager) initMount(ctx context.Context, mt *Mount, r storageRow) {
	info, ok := driver.Lookup(r.driver)
	if !ok {
		mt.Status, mt.Error = StatusError, "不认识的存储类型："+r.driver
		return
	}
	mt.Info = info
	if info.NoCache {
		mt.CacheTTL = 0
	}
	mt.HTTP = m.http
	d := info.New()
	e := &env{m: m, id: r.id, info: info, config: r.config, log: m.log.With("storage", r.id, "driver", r.driver)}
	if r.proxy != "" {
		u, err := m.proxyURL(r)
		if err != nil {
			mt.Status, mt.Error = StatusError, err.Error()
			return
		}
		mt.Proxy, mt.HTTP = u, newHTTPClient(u)
	}
	mt.HTTP = &http.Client{Transport: m.Flow.Transport(mt.HTTP.Transport, mt.ID)}
	e.http = mt.HTTP
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				m.log.Error("存储初始化时崩溃", "storage", r.id, "panic", p, "stack", string(debug.Stack()))
				err = fmt.Errorf("驱动崩溃：%v", p)
			}
		}()
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return d.Init(cctx, e)
	}()
	if err != nil {
		mt.Status, mt.Error = StatusError, err.Error()
		m.log.Warn("存储加载失败", "storage", r.id, "mount", r.mountPath, "err", err)
		return
	}
	mt.Driver, mt.Status = d, StatusOK
}

// clientFor 返回路径所在存储的出站客户端。
func (m *Manager) clientFor(p string) *http.Client {
	if mt, _ := m.resolve(Clean(p)); mt != nil && mt.HTTP != nil {
		return mt.HTTP
	}
	return m.http
}

// ProxyFor 返回路径所在存储的出口代理；没设时返回 nil。服务器代取这个存储的视频时也要走它。
func (m *Manager) ProxyFor(p string) *url.URL {
	if mt, _ := m.resolve(Clean(p)); mt != nil {
		return mt.Proxy
	}
	return nil
}

// resolve 找到路径所在的存储和存储内路径。
func (m *Manager) resolve(p string) (*Mount, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.tree.lookup(p)
}

// LockOf 报告路径所在的存储要不要在网页上单独解锁：返回存储编号、挂载路径和空闲多久锁上（0 表示不锁）。
func (m *Manager) LockOf(p string) (int64, string, time.Duration) {
	mt, _ := m.resolve(Clean(p))
	if mt == nil || mt.Driver == nil {
		return 0, "", 0
	}
	if l, ok := mt.Driver.(driver.Locker); ok {
		if d := l.LockAfter(); d > 0 {
			return mt.ID, mt.Path, d
		}
	}
	return 0, "", 0
}

// LocksUnder 返回挂在 p 下面（不含 p 自己）、要在网页上单独解锁的存储的路径。
func (m *Manager) LocksUnder(p string) []string {
	p = strings.TrimSuffix(Clean(p), "/") + "/"
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for _, mt := range m.byID {
		if l, ok := mt.Driver.(driver.Locker); ok && l.LockAfter() > 0 && strings.HasPrefix(mt.Path, p) {
			out = append(out, mt.Path)
		}
	}
	return out
}

// MountsUnder 返回挂在 p 下面（不含 p 自己）的存储的路径。
func (m *Manager) MountsUnder(p string) []string {
	p = strings.TrimSuffix(Clean(p), "/") + "/"
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for _, mt := range m.byID {
		if len(mt.Path) > len(p) && strings.HasPrefix(mt.Path, p) {
			out = append(out, mt.Path)
		}
	}
	return out
}

// backingDirs 返回正常加载的存储报告的、要在列表里隐藏的目录（见 driver.Backed）。
func (m *Manager) backingDirs() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []string
	for _, mt := range m.byID {
		if b, ok := mt.Driver.(driver.Backed); ok && mt.Status == StatusOK {
			if d := b.BackingDir(); d != "" {
				out = append(out, Clean(d))
			}
		}
	}
	return out
}

// IsBacking 报告路径是不是某个加密层的密文目录本身。列目录时用它跳过这一项；直接打开这个目录照常列出里面的内容。
func (m *Manager) IsBacking(p string) bool {
	p = Clean(p)
	for _, d := range m.backingDirs() {
		if p == d {
			return true
		}
	}
	return false
}

// BrokenUnder 返回挂在 p 下面、停用了或者现在用不了的一个存储的路径；没有时返回空。
// 它们的内容这时列不出来，拿列表去决定删什么的调用方要先看它。
func (m *Manager) BrokenUnder(p string) string {
	p = strings.TrimSuffix(Clean(p), "/") + "/"
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, mt := range m.byID {
		if st, _ := mt.status(); st != StatusOK && strings.HasPrefix(mt.Path+"/", p) {
			return mt.Path
		}
	}
	return ""
}

// InBacking 报告路径是不是密文目录或者在它里面。搜索结果用它去掉密文。
func (m *Manager) InBacking(p string) bool {
	p = Clean(p)
	for _, d := range m.backingDirs() {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// status 返回挂载点的状态和原因：已加载的驱动报告了问题（driver.Health）时也算出错。
// 只影响显示和提醒，不拦操作：驱动恢复后（例如夸克的 Cookie 又能用了）自然变回正常。
func (mt *Mount) status() (string, string) {
	if mt.Status == StatusOK && mt.Driver != nil {
		if h, ok := mt.Driver.(driver.Health); ok {
			if err := h.Health(); err != nil {
				return StatusError, err.Error()
			}
		}
		if p := mt.probe.Load(); p != nil {
			return StatusError, *p
		}
	}
	return mt.Status, mt.Error
}

func (m *Manager) usable(mt *Mount) error {
	if mt == nil {
		return ErrVirtual
	}
	if mt.Status != StatusOK || mt.Driver == nil {
		if mt.Error != "" {
			return fmt.Errorf("%w：%s", ErrBroken, mt.Error)
		}
		return ErrBroken
	}
	return nil
}

// List 列出目录：存储里的内容加上挂载树上的虚拟目录，同名时挂载点优先。
func (m *Manager) List(ctx context.Context, p string, refresh bool) ([]Item, error) {
	items, _, err := m.ListPartial(ctx, p, refresh)
	return items, err
}

// ListPartial 和 List 一样，另外报告结果是不是不完整：这个目录所在的存储列不出来，但下面还挂着别的存储时，
// 目录照样能打开，只是少了存储自己的内容，missing 就是列不出来的原因。
// 拿列表去对账（例如更新搜索索引）的调用方要看它，不能把没列出来的当成已经删掉的。
func (m *Manager) ListPartial(ctx context.Context, p string, refresh bool) (items []Item, missing, err error) {
	p = Clean(p)
	if err := guard(ctx, p); err != nil {
		return nil, nil, err
	}
	m.mu.RLock()
	virt, isNode := m.tree.virtualChildren(p)
	mt, inner := m.tree.lookup(p)
	var virtItems []Item
	for _, name := range virt {
		it := Item{Entry: driver.Entry{Name: name, IsDir: true}, Virtual: true}
		if n := m.tree.child(p, name); n != nil && n.mount != nil {
			st, _ := n.mount.status()
			it.Mount, it.Virtual, it.Status, it.Driver, it.Icon = true, false, st, n.mount.Slug, n.mount.Icon
			if info, ok := driver.Lookup(n.mount.Slug); ok {
				it.DriverName = info.Name
			}
		}
		virtItems = append(virtItems, it)
	}
	m.mu.RUnlock()

	var real []driver.Entry
	if mt != nil {
		if err := m.usable(mt); err != nil {
			if !isNode || len(virtItems) == 0 {
				return nil, nil, err
			}
			missing = err
		} else {
			ents, err := m.listMount(ctx, mt, inner, refresh)
			if err != nil {
				if !isNode {
					return nil, nil, err
				}
				m.log.Warn("列目录失败", "path", p, "err", err)
				missing = err
			}
			real = ents
		}
	} else if !isNode {
		return nil, nil, ErrNotFound
	}
	seen := map[string]bool{}
	out := make([]Item, 0, len(real)+len(virtItems))
	for _, v := range virtItems {
		seen[v.Name] = true
		out = append(out, v)
	}
	for _, e := range real {
		if !seen[e.Name] && (!trashName(e.Name) || isTrusted(ctx)) {
			out = append(out, Item{Entry: e})
		}
	}
	return out, missing, nil
}

func (m *Manager) listMount(ctx context.Context, mt *Mount, inner string, refresh bool) ([]driver.Entry, error) {
	key := fmt.Sprintf("%d:%s", mt.ID, inner)
	if mt.CacheTTL > 0 && !refresh {
		if ents, ok := m.cache.get(key); ok {
			return ents, nil
		}
	}
	v, err, _ := m.sf.Do("list:"+key, func() (any, error) {
		ents, err := mt.Driver.List(ctx, driver.Ref{Path: inner})
		if err != nil {
			return nil, err
		}
		if mt.CacheTTL > 0 {
			m.cache.put(key, ents, mt.CacheTTL)
		}
		return ents, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]driver.Entry), nil
}

// Stat 取单个对象的信息。
func (m *Manager) Stat(ctx context.Context, p string) (Item, error) {
	p = Clean(p)
	if err := guard(ctx, p); err != nil {
		return Item{}, err
	}
	m.mu.RLock()
	_, isNode := m.tree.virtualChildren(p)
	mt, inner := m.tree.lookup(p)
	m.mu.RUnlock()
	name := path.Base(p)
	if p == "/" {
		name = ""
	}
	if mt == nil || (isNode && inner == "/") || m.usable(mt) != nil {
		if isNode {
			return Item{Entry: driver.Entry{Name: name, IsDir: true}, Virtual: mt == nil || inner != "/", Mount: mt != nil && inner == "/"}, nil
		}
		if mt == nil {
			return Item{}, ErrNotFound
		}
		return Item{}, m.usable(mt)
	}
	if st, ok := mt.Driver.(driver.Stater); ok {
		e, err := st.Stat(ctx, driver.Ref{Path: inner})
		if err != nil {
			if isNode && errors.Is(err, driver.ErrNotFound) {
				return Item{Entry: driver.Entry{Name: name, IsDir: true}, Virtual: true}, nil
			}
			return Item{}, err
		}
		e.Name = name
		return Item{Entry: e}, nil
	}
	ents, err := m.listMount(ctx, mt, path.Dir(inner), false)
	if err != nil {
		return Item{}, err
	}
	for _, e := range ents {
		if e.Name == name {
			return Item{Entry: e}, nil
		}
	}
	if isNode {
		return Item{Entry: driver.Entry{Name: name, IsDir: true}, Virtual: true}, nil
	}
	return Item{}, ErrNotFound
}

// Opened 是打开后的文件。
type Opened struct {
	Link      *driver.Link
	ProxyOnly bool
	Name      string
}

// Open 取文件的访问方式。
func (m *Manager) Open(ctx context.Context, p string, opt driver.OpenOptions) (*Opened, error) {
	p = Clean(p)
	if err := guard(ctx, p); err != nil {
		return nil, err
	}
	mt, inner := m.resolve(p)
	if err := m.usable(mt); err != nil {
		return nil, err
	}
	if mt.Info.ProxyOnly {
		opt.Redirect = false
	}
	l, err := mt.Driver.Open(ctx, driver.Ref{Path: inner}, opt)
	if err != nil {
		return nil, err
	}
	if l.URL == "" && l.Reader == nil {
		return nil, errors.New("驱动没有返回可用的链接")
	}
	if l.Reader != nil && mt.Info.Direct {
		l.Reader = m.fromRemote(mt.ID, l.Reader)
	}
	return &Opened{Link: l, ProxyOnly: mt.Info.ProxyOnly || l.URL == "", Name: path.Base(p)}, nil
}

// fromRemote 给自己建连接的存储（driver.Info.Direct）读出来的内容限速、计数；走 HTTP 的在出站客户端里限。
func (m *Manager) fromRemote(loc int64, rr driver.RangeReader) driver.RangeReader {
	return driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
		rc, err := rr.ReadRange(ctx, off, length)
		if err != nil || rc == nil {
			return rc, err
		}
		return struct {
			io.Reader
			io.Closer
		}{m.Flow.FromRemote(flow.At(ctx, loc), rc), rc}, nil
	})
}

// writeTarget 找到可写的存储；挂载点本身和虚拟目录不能作为被修改的对象。
func (m *Manager) writeTarget(p string, self bool) (*Mount, string, error) {
	p = Clean(p)
	m.mu.RLock()
	_, isNode := m.tree.virtualChildren(p)
	mt, inner := m.tree.lookup(p)
	m.mu.RUnlock()
	if self && (isNode || p == "/") {
		if mt != nil && inner == "/" {
			return nil, "", ErrMountPoint
		}
		return nil, "", ErrVirtual
	}
	if err := m.usable(mt); err != nil {
		return nil, "", err
	}
	return mt, inner, nil
}

func (m *Manager) invalidate(mt *Mount, innerDir string) {
	m.cache.dropPrefix(fmt.Sprintf("%d:%s", mt.ID, innerDir))
}

// Writable 报告目录 p 能不能写入（落在一个正常加载的存储里）。虚拟目录不能写。
func (m *Manager) Writable(p string) bool {
	_, _, err := m.writeTarget(p, false)
	return err == nil
}

// Mkdir 新建目录。
func (m *Manager) Mkdir(ctx context.Context, parent, name string) (Item, error) {
	if err := errors.Join(guard(ctx, parent), guardName(ctx, name)); err != nil {
		return Item{}, err
	}
	mt, inner, err := m.writeTarget(parent, false)
	if err != nil {
		return Item{}, err
	}
	mk, ok := mt.Driver.(driver.Mkdirer)
	if !ok {
		return Item{}, driver.ErrNotSupported
	}
	e, err := mk.Mkdir(ctx, driver.Ref{Path: inner}, strings.TrimSpace(name))
	m.invalidate(mt, inner)
	return Item{Entry: e}, err
}

// Rename 改名。
func (m *Manager) Rename(ctx context.Context, p, newName string) (Item, error) {
	if err := errors.Join(guard(ctx, p), guardName(ctx, newName)); err != nil {
		return Item{}, err
	}
	mt, inner, err := m.writeTarget(p, true)
	if err != nil {
		return Item{}, err
	}
	rn, ok := mt.Driver.(driver.Renamer)
	if !ok {
		return Item{}, driver.ErrNotSupported
	}
	to := path.Join(path.Dir(Clean(p)), strings.TrimSpace(newName))
	settle, err := m.Moving(ctx, p, to, Unsure)
	if err != nil {
		return Item{}, err
	}
	id, from, track := m.tracked(ctx, p)
	e, err := rn.Rename(ctx, driver.Ref{Path: inner}, strings.TrimSpace(newName))
	m.invalidate(mt, path.Dir(inner))
	if err == nil && track {
		m.moved(id, from, to)
	}
	settle(m.outcome(ctx, p, err))
	return Item{Entry: e}, err
}

// Remove 直接删除文件或目录，不经过 Lumibox 的回收站（存储自带回收站的，由存储放进去）。
// 用户的删除走 internal/trash，它按 DeleteMode 决定先移进回收站还是调用这里。
func (m *Manager) Remove(ctx context.Context, p string) error {
	if err := guard(ctx, p); err != nil {
		return err
	}
	mt, inner, err := m.writeTarget(p, true)
	if err != nil {
		return err
	}
	rm, ok := mt.Driver.(driver.Remover)
	if !ok {
		return driver.ErrNotSupported
	}
	id, home, track := m.tracked(ctx, p)
	err = rm.Remove(ctx, driver.Ref{Path: inner})
	m.invalidate(mt, path.Dir(inner))
	if err == nil && track {
		m.Keeper.Gone(id, home)
	}
	return err
}

// Put 上传文件到目录 dir。
func (m *Manager) Put(ctx context.Context, dir string, up driver.Upload) (Item, error) {
	if err := errors.Join(guard(ctx, dir), guardName(ctx, up.Name)); err != nil {
		return Item{}, err
	}
	mt, inner, err := m.writeTarget(dir, false)
	if err != nil {
		return Item{}, err
	}
	pt, ok := mt.Driver.(driver.Putter)
	if !ok {
		return Item{}, driver.ErrNotSupported
	}
	if up.Size < 0 && mt.Info.SizeFirst {
		tmp, err := driver.NewTemp()
		if err != nil {
			return Item{}, err
		}
		defer tmp.Close()
		if up.Size, err = io.Copy(tmp, readerFunc(func(p []byte) (int, error) {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			return up.Reader.Read(p)
		})); err != nil {
			return Item{}, err
		}
		up.Reader = io.NewSectionReader(tmp, 0, up.Size)
	}
	if hm, hin, keep := m.replaces(ctx, path.Join(Clean(dir), up.Name), up); keep {
		it, ok, err := m.putKeeping(ctx, hm, hin, up)
		if ok {
			m.invalidate(mt, inner)
			return it, err
		}
	}
	if mt.Info.Direct {
		up.Reader = m.Flow.ToRemote(flow.At(ctx, mt.ID), up.Reader)
	}
	e, err := pt.Put(ctx, driver.Ref{Path: inner}, up)
	m.invalidate(mt, inner)
	return Item{Entry: e}, err
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// Drivers 列出可用的驱动和它们的配置表单。
type DriverView struct {
	Slug     string         `json:"slug"`
	Name     string         `json:"name"`
	Category string         `json:"category"`
	Fields   []driver.Field `json:"fields"`
	// Trash 说明这类存储能不能由 Lumibox 放回收站（见 StorageView.TrashKind）。
	Trash string `json:"trash"`
}

// Drivers 返回全部驱动。
func Drivers() []DriverView {
	var out []DriverView
	for _, i := range driver.All() {
		out = append(out, DriverView{Slug: i.Slug, Name: i.Name, Category: string(i.Category), Fields: driver.Fields(i.Config), Trash: trashKindName(i.Trash)})
	}
	return out
}

// ---- 目录缓存 ----

type dirCache struct {
	mu    sync.Mutex
	m     map[string]cacheEntry
	swept time.Time // 上次清掉过期目录的时间
}

type cacheEntry struct {
	ents []driver.Entry
	exp  time.Time
}

// sweepEvery 是最多隔多久清一次过期的目录。
const sweepEvery = time.Minute

func newDirCache() *dirCache { return &dirCache{m: map[string]cacheEntry{}} }

// sweep 清掉全部过期的目录，调用时已经拿着锁。没人再看的目录不会自己走掉：
// 建一次索引会把每个目录都放进来，不清的话这些列表一直占着内存。
func (c *dirCache) sweep(now time.Time) {
	if now.Sub(c.swept) < sweepEvery {
		return
	}
	c.swept = now
	for k, e := range c.m {
		if now.After(e.exp) {
			delete(c.m, k)
		}
	}
}

func (c *dirCache) get(k string) ([]driver.Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.sweep(now)
	e, ok := c.m[k]
	if !ok || now.After(e.exp) {
		delete(c.m, k)
		return nil, false
	}
	return e.ents, true
}

func (c *dirCache) put(k string, ents []driver.Entry, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.sweep(now)
	c.m[k] = cacheEntry{ents: ents, exp: now.Add(ttl)}
}

// dropPrefix 让某个目录及其下所有子目录的缓存失效。
func (c *dirCache) dropPrefix(k string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sub := strings.TrimSuffix(k, "/") + "/"
	for key := range c.m {
		if key == k || strings.HasPrefix(key, sub) {
			delete(c.m, key)
		}
	}
}

func (c *dirCache) clear() {
	c.mu.Lock()
	c.m = map[string]cacheEntry{}
	c.mu.Unlock()
}

// SortItems 按名字排序（目录在前），给需要稳定顺序的调用方用；界面上的排序在前端做。
// 小写的名字先给每项算好一次：上万项时比较的次数是项数的十几倍，边比边转大部分时间都花在转换上。
func SortItems(items []Item) {
	type keyed struct {
		Item
		lower string
	}
	ks := make([]keyed, len(items))
	for i, it := range items {
		ks[i] = keyed{it, strings.ToLower(it.Name)}
	}
	slices.SortStableFunc(ks, func(a, b keyed) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(a.lower, b.lower)
	})
	for i := range ks {
		items[i] = ks[i].Item
	}
}

// VideoStreams 列出网盘转码好的清晰度；存储不支持时返回 nil。
func (m *Manager) VideoStreams(ctx context.Context, p string) ([]driver.VideoStream, error) {
	p = Clean(p)
	if err := guard(ctx, p); err != nil {
		return nil, err
	}
	mt, inner := m.resolve(p)
	if err := m.usable(mt); err != nil {
		return nil, err
	}
	vs, ok := mt.Driver.(driver.VideoStreamer)
	if !ok {
		return nil, nil
	}
	return vs.VideoStreams(ctx, driver.Ref{Path: inner})
}

// VideoSource 取某个清晰度的播放来源。
func (m *Manager) VideoSource(ctx context.Context, p, key string) (*driver.VideoSource, error) {
	p = Clean(p)
	if err := guard(ctx, p); err != nil {
		return nil, err
	}
	mt, inner := m.resolve(p)
	if err := m.usable(mt); err != nil {
		return nil, err
	}
	vs, ok := mt.Driver.(driver.VideoStreamer)
	if !ok {
		return nil, driver.ErrNotSupported
	}
	return vs.VideoSource(ctx, driver.Ref{Path: inner}, key)
}
