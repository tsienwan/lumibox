package vfs

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 回收站：没有自带回收站的存储，删除时先把文件移到它自己根目录下的 .lumibox-trash 里，一项一个子目录。
// 这个目录对外当作不存在：列表、搜索、下载、WebDAV、MCP、分享都看不到，也不能直接按路径打开，
// 免得别人绕开原来位置上的权限去看删掉的文件。只有本文件里的方法和组合驱动的内部调用能进去（见 trusted）。
// 哪一项原来在哪里、谁删的，由 internal/trash 记在数据库里。
const trashDir = ".lumibox-trash"

// ErrTrashName 表示要用的名字和回收站目录重名。
var ErrTrashName = errors.New("这个名字留给回收站用，请换一个")

// shortTrash 是 Windows 给 .lumibox-trash 起的 8.3 短名：不挡住它的话，换个写法就能进回收站目录。
var shortTrash = regexp.MustCompile(`^(?i)(lumibo|lu[0-9a-f]{4})~[0-9]+$`)

// trashName 报告一段名字是不是回收站目录。各种系统上能指到同一个目录的写法都算：
// 不分大小写，去掉结尾的点和空格、冒号后面的部分（Windows），忽略 ASCII 以外的字符（macOS 会忽略零宽字符）。
func trashName(seg string) bool {
	if len(seg) < 8 {
		return false
	}
	if shortTrash.MatchString(seg) {
		return true
	}
	if len(seg) > 64 {
		seg = seg[:64]
	}
	seg = strings.Map(func(r rune) rune {
		if r > 127 {
			return -1
		}
		return r
	}, seg)
	seg, _, _ = strings.Cut(seg, ":")
	return strings.EqualFold(strings.TrimRight(seg, ". "), trashDir)
}

// inTrash 报告全局路径是不是在回收站目录里（任何一层）。两个存储指到同一棵目录树时，
// 一个存储的回收站会出现在另一个的深处，所以不能只看存储的根目录。
func inTrash(p string) bool {
	for p != "" {
		var seg string
		seg, p, _ = strings.Cut(p, "/")
		if trashName(seg) {
			return true
		}
	}
	return false
}

type trustedKey struct{}

// trusted 标记系统内部的访问：回收站自己的操作，以及组合驱动读写底层存储（加密层不加密目录名时，
// 它的回收站目录在底层存储里就叫这个名字）。外面来的请求不会带上它。
func trusted(ctx context.Context) context.Context { return context.WithValue(ctx, trustedKey{}, true) }

func isTrusted(ctx context.Context) bool { return ctx.Value(trustedKey{}) != nil }

// guard 拦住外面对回收站目录的访问，当作不存在。
func guard(ctx context.Context, p string) error {
	if inTrash(p) && !isTrusted(ctx) {
		return ErrNotFound
	}
	return nil
}

func guardName(ctx context.Context, name string) error {
	if trashName(strings.TrimSpace(name)) && !isTrusted(ctx) {
		return ErrTrashName
	}
	return nil
}

// DeleteMode 说明删除一个文件之后还能不能找回来。
type DeleteMode string

const (
	DeleteTrash   DeleteMode = "trash"     // 移到 Lumibox 的回收站
	DeleteNative  DeleteMode = "native"    // 进存储自带的回收站
	DeleteForever DeleteMode = "permanent" // 不能恢复
)

// 存储的“回收站”设置：默认按存储类型定。
const (
	TrashDefault = ""
	TrashOn      = "on"
	TrashOff     = "off"
)

// trashKind 返回存储的删除方式。加密层看底层存储：底层自带回收站时，里面只有一堆密文名字、没法找，
// 所以由 Lumibox 在加密层里放回收站（移动仍然便宜）。
func (m *Manager) trashKind(mt *Mount, depth int) driver.TrashKind {
	if mt == nil || mt.Driver == nil || depth > 5 {
		return driver.TrashNone
	}
	kind := mt.Info.Trash
	if l, ok := mt.Driver.(driver.Layered); ok {
		under, _ := m.resolve(Clean(l.Under()))
		if under == mt {
			return driver.TrashNone
		}
		if kind = m.trashKind(under, depth+1); kind == driver.TrashNative {
			kind = driver.TrashMove
		}
	} else if r, ok := mt.Driver.(driver.TrashReporter); ok {
		kind = r.TrashKind()
	}
	if kind == driver.TrashMove || kind == driver.TrashCopy {
		_, mv := mt.Driver.(driver.Mover)
		_, mk := mt.Driver.(driver.Mkdirer)
		if !mv || !mk {
			return driver.TrashNone
		}
	}
	return kind
}

func (m *Manager) deleteMode(mt *Mount) DeleteMode {
	switch m.trashKind(mt, 0) {
	case driver.TrashNative:
		return DeleteNative
	case driver.TrashMove:
		if mt.Trash != TrashOff {
			return DeleteTrash
		}
	case driver.TrashCopy:
		if mt.Trash == TrashOn {
			return DeleteTrash
		}
	}
	return DeleteForever
}

// home 找到要修改的对象真正所在的存储：别名把路径转给别的存储，回收站放在那边。
func (m *Manager) home(p string) (*Mount, string, error) {
	for range 5 {
		mt, inner, err := m.writeTarget(p, true)
		if err != nil {
			return nil, "", err
		}
		f, ok := mt.Driver.(driver.Forwarder)
		if !ok {
			return mt, inner, nil
		}
		if p, err = f.Forward(driver.Ref{Path: inner}); err != nil {
			return nil, "", err
		}
	}
	return nil, "", ErrLoop
}

// DeleteMode 报告删除 p 会怎样。
func (m *Manager) DeleteMode(p string) DeleteMode {
	mt, _, err := m.home(Clean(p))
	if err != nil {
		return DeleteForever
	}
	return m.deleteMode(mt)
}

// ChildDeleteMode 报告删除目录 dir 里的文件会怎样（给文件列表用）。
func (m *Manager) ChildDeleteMode(dir string) DeleteMode { return m.DeleteMode(path.Join(dir, "*")) }

// Locate 把全局路径拆成存储编号和存储内路径。
func (m *Manager) Locate(p string) (id int64, inner string, ok bool) {
	mt, inner := m.resolve(Clean(p))
	if mt == nil {
		return 0, "", false
	}
	return mt.ID, inner, true
}

// MountPath 返回存储的挂载路径。
func (m *Manager) MountPath(id int64) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if mt := m.byID[id]; mt != nil {
		return mt.Path, true
	}
	return "", false
}

// TrashHome 返回删除 p 时它会进哪个存储的回收站（存储编号）。
func (m *Manager) TrashHome(p string) (int64, error) {
	mt, _, err := m.home(Clean(p))
	if err != nil {
		return 0, err
	}
	return mt.ID, nil
}

// TrashStores 列出可能有回收站目录的存储（正常加载、由 Lumibox 放回收站的）。
func (m *Manager) TrashStores() []int64 {
	m.mu.RLock()
	all := make([]*Mount, 0, len(m.byID))
	for _, mt := range m.byID {
		all = append(all, mt)
	}
	m.mu.RUnlock()
	var out []int64
	for _, mt := range all {
		if k := m.trashKind(mt, 0); mt.Status == StatusOK && (k == driver.TrashMove || k == driver.TrashCopy) {
			out = append(out, mt.ID)
		}
	}
	return out
}

func (m *Manager) trashRoot(id int64) (string, error) {
	m.mu.RLock()
	mt := m.byID[id]
	m.mu.RUnlock()
	if mt == nil {
		return "", errors.New("存储不存在")
	}
	if err := m.usable(mt); err != nil {
		return "", err
	}
	return path.Join(mt.Path, trashDir), nil
}

// ensureDir 建好目录；已经有了也算成功。先看再建：有的网盘允许同名目录，直接建会多出一个。
func (m *Manager) ensureDir(ctx context.Context, p string) error {
	if _, err := m.Stat(ctx, p); err == nil {
		return nil
	} else if !errors.Is(err, driver.ErrNotFound) {
		return err
	}
	if _, err := m.Mkdir(ctx, path.Dir(p), path.Base(p)); err != nil && !errors.Is(err, driver.ErrExists) {
		return err
	}
	return nil
}

// MoveToTrash 把 p 移进它所在存储的回收站，放在 token 这个子目录里，名字不变。
func (m *Manager) MoveToTrash(ctx context.Context, p, token string) error {
	mt, inner, err := m.home(Clean(p))
	if err != nil {
		return err
	}
	root, err := m.trashRoot(mt.ID)
	if err != nil {
		return err
	}
	ctx = trusted(ctx)
	if err := m.ensureDir(ctx, root); err != nil {
		return err
	}
	dir := path.Join(root, token)
	if err := m.ensureDir(ctx, dir); err != nil {
		return err
	}
	_, err = m.MoveWithin(ctx, path.Join(mt.Path, inner), dir)
	return err
}

// InTrash 报告回收站里有没有这一项。
func (m *Manager) InTrash(ctx context.Context, id int64, token, name string) (bool, error) {
	root, err := m.trashRoot(id)
	if err != nil {
		return false, err
	}
	_, err = m.Stat(trusted(ctx), path.Join(root, token, name))
	if errors.Is(err, driver.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// RestoreFromTrash 把回收站里的一项放回目录 dstDir（必须已经存在，并且和回收站在同一个存储里），名字改成 newName。
func (m *Manager) RestoreFromTrash(ctx context.Context, id int64, token, name, newName, dstDir string) error {
	root, err := m.trashRoot(id)
	if err != nil {
		return err
	}
	mt, inner, err := m.home(path.Join(Clean(dstDir), newName))
	if err != nil {
		return err
	}
	if mt.ID != id {
		return errors.New("原来的位置现在是另一个存储，不能直接恢复")
	}
	tctx := trusted(ctx)
	if newName != name {
		if _, err := m.Rename(tctx, path.Join(root, token, name), newName); err != nil {
			return err
		}
	}
	if _, err := m.MoveWithin(tctx, path.Join(root, token, newName), path.Join(mt.Path, path.Dir(inner))); err != nil {
		if newName != name {
			m.Rename(tctx, path.Join(root, token, newName), name) // 改回去，记录里的名字还对得上
		}
		return err
	}
	m.Remove(tctx, path.Join(root, token)) // 剩下的空目录；删不掉也不影响结果，清理时会再试
	return nil
}

// DropTrash 彻底删除回收站里的一项。已经不在了也算成功。
func (m *Manager) DropTrash(ctx context.Context, id int64, token string) error {
	root, err := m.trashRoot(id)
	if err != nil {
		return err
	}
	if token == "" || strings.ContainsAny(token, `/\`) {
		return fmt.Errorf("回收站编号不对：%q", token)
	}
	if err := m.Remove(trusted(ctx), path.Join(root, token)); err != nil && !errors.Is(err, driver.ErrNotFound) {
		return err
	}
	return nil
}

// ListTrash 列出存储的回收站目录里有哪些子目录；token 不为空时列出这个子目录里的内容。
func (m *Manager) ListTrash(ctx context.Context, id int64, token string) ([]Item, error) {
	root, err := m.trashRoot(id)
	if err != nil {
		return nil, err
	}
	ctx = trusted(ctx)
	if _, err := m.Stat(ctx, root); errors.Is(err, driver.ErrNotFound) {
		return nil, nil
	}
	return m.List(ctx, path.Join(root, token), true)
}
