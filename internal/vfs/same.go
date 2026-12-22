package vfs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"

	"github.com/tsienwan/lumibox/internal/driver"
)

// 查重要用的两个问题：读这个文件要不要走网络；两个路径看到的是不是同一个文件。

// origin 找到 p 的内容真正在哪个存储的哪个路径：别名转给它引用的那个。
func (m *Manager) origin(p string) (*Mount, string) {
	mt, inner := m.resolve(Clean(p))
	for range 5 {
		if mt == nil || mt.Driver == nil {
			return mt, inner
		}
		l, ok := mt.Driver.(driver.Pointer)
		if !ok {
			return mt, inner
		}
		to := l.Target(driver.Ref{Path: inner})
		if to == "" {
			return mt, inner
		}
		mt, inner = m.resolve(Clean(to))
	}
	return mt, inner
}

// Borrowed 报告 p 是不是别名里的路径（内容在它引用的存储里）。
func (m *Manager) Borrowed(p string) bool {
	a, _ := m.resolve(Clean(p))
	b, _ := m.origin(p)
	return a != b
}

// OnDisk 报告 p 的内容是不是就在这台服务器的磁盘上（加密层看底层），读它不花流量。
func (m *Manager) OnDisk(p string) bool {
	for range 5 {
		mt, _ := m.origin(p)
		if mt == nil || mt.Driver == nil {
			return false
		}
		l, ok := mt.Driver.(driver.Layered)
		if !ok {
			return mt.Info.Category == driver.CategoryLocal
		}
		p = l.Under()
	}
	return false
}

// StillThere 重新核对一个对象还在不在（不用缓存）。只有明确说没有才算不在。
func (m *Manager) StillThere(ctx context.Context, p string) bool {
	if mt, inner := m.origin(p); mt != nil {
		m.invalidate(mt, path.Dir(inner))
	}
	_, err := m.Stat(ctx, p)
	return !errors.Is(err, ErrNotFound)
}

// SameFiles 认出从不同路径看到的同一个文件：别名、根目录重叠的本地存储、符号链接和硬链接，
// 还有同一个网盘账号挂了两次。别的情况（比如本机目录又通过 SMB 挂了一次）认不出来。
type SameFiles struct {
	m     *Manager
	keys  map[string]bool
	infos []fs.FileInfo
}

// SameFiles 开始一次辨认。
func (m *Manager) SameFiles() *SameFiles { return &SameFiles{m: m, keys: map[string]bool{}} }

// Seen 报告 p 和之前问过的某个路径是不是同一个文件；不是就记下来。id 是驱动给的编号，没有时传空串。
func (s *SameFiles) Seen(p, id string) bool {
	mt, inner := s.m.origin(p)
	if mt == nil || mt.Driver == nil {
		return false
	}
	keys := []string{fmt.Sprintf("%d:%s", mt.ID, inner)}
	if id != "" && mt.Info.IDBased {
		keys = append(keys, mt.Slug+"#"+id)
	}
	for _, k := range keys {
		if s.keys[k] {
			return true
		}
	}
	if d, ok := mt.Driver.(driver.OSFile); ok {
		if fi, err := d.OSInfo(driver.Ref{Path: inner}); err == nil {
			for _, x := range s.infos {
				if os.SameFile(x, fi) {
					return true
				}
			}
			s.infos = append(s.infos, fi)
		}
	}
	for _, k := range keys {
		s.keys[k] = true
	}
	return false
}
