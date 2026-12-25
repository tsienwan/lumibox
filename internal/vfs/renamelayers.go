package vfs

import (
	"cmp"
	"context"
	"errors"
	"path"
	"strings"

	"github.com/tsienwan/lumibox/internal/driver"
)

// renameLayer 是同一次改名在一层存储上看到的名字。p、to 是全局路径，inner 是 p 在这一层的存储内路径。
type renameLayer struct {
	mt           *Mount
	inner, p, to string
	inside       []Inner
}

// copyLayers 只合并外层目录连同里面一起改、底层能一次复制完成的操作。普通存储仍走逐项改名。
func (m *Manager) copyLayers(ctx context.Context, l renameLayer, resume bool) ([]renameLayer, driver.CopyRenamer, error) {
	var layers []renameLayer
	for {
		for _, prev := range layers {
			if prev.mt.ID == l.mt.ID {
				return nil, nil, ErrLoop
			}
		}
		layers = append(layers, l)
		if cr, ok := l.mt.Driver.(driver.CopyRenamer); ok {
			// 重启期间新名字上可能添了挂载。每一层都要核对，不能把内容搬到挂载下面藏起来。
			for _, layer := range layers {
				dst, _, err := m.writeTarget(layer.to, true)
				if err != nil {
					return nil, nil, err
				}
				if dst != layer.mt {
					return nil, nil, driver.ErrNotSupported
				}
			}
			if len(layers) > 1 {
				if err := m.mapInside(ctx, layers, resume); err != nil {
					return nil, nil, err
				}
			}
			return layers, cr, nil
		}
		mapper, ok := l.mt.Driver.(driver.RenameMapper)
		if !ok || len(layers[0].inside) == 0 {
			return nil, nil, nil
		}
		src, name, err := mapper.MapRename(driver.Ref{Path: l.inner}, path.Base(l.to), true)
		if err != nil {
			return nil, nil, err
		}
		if !path.IsAbs(src) || path.Clean(src) != src || !mappedName(name) {
			return nil, nil, driver.ErrNotSupported
		}
		mt, inner, err := m.writeTarget(src, true)
		if err != nil {
			return nil, nil, err
		}
		l = renameLayer{mt: mt, inner: inner, p: src, to: path.Join(path.Dir(src), name)}
	}
}

func mappedName(name string) bool {
	return name != "" && name != "." && name != ".." && name != "/" && path.Base(name) == name
}

// renamedParent 从原来的相对路径算出最终的父目录，改名跟随和中断恢复用同一个算法。
func renamedParent(to, rel string, names map[string]string) string {
	dir, was := to, ""
	if d := path.Dir(rel); d != "." {
		for _, n := range strings.Split(d, "/") {
			was = path.Join(was, n)
			dir = path.Join(dir, cmp.Or(names[was], n))
		}
	}
	return dir
}

// mapInside 一次算完所有名字。加密层对文件、目录的命名规则不一定相同。
// 只在最外层按目录读一次类型，重启后原位置已删掉的从最终位置确认。
func (m *Manager) mapInside(ctx context.Context, layers []renameLayer, resume bool) error {
	root := layers[0]
	names := make(map[string]string, len(root.inside))
	for _, in := range root.inside {
		names[in.From] = in.To
	}
	types := map[string]map[string]bool{}
	for _, in := range root.inside {
		src := path.Join(root.p, in.From)
		if err := errors.Join(guard(ctx, src), guardName(ctx, in.To)); err != nil {
			return err
		}
		if !m.SameMount(root.p, src) {
			return driver.ErrNotSupported
		}
		dir := path.Dir(src)
		if types[dir] == nil {
			list, err := m.List(ctx, dir, false)
			if err != nil && !(resume && errors.Is(err, driver.ErrNotFound)) {
				return err
			}
			types[dir] = map[string]bool{}
			for _, e := range list {
				types[dir][e.Name] = e.IsDir
			}
		}
		isDir, found := types[dir][path.Base(src)]
		if !found {
			if !resume {
				return driver.ErrNotFound
			}
			it, err := m.Stat(ctx, path.Join(renamedParent(root.to, in.From, names), in.To))
			if err != nil {
				return err
			}
			isDir = it.IsDir
		}
		for i := 1; i < len(layers); i++ {
			prev, next := layers[i-1], &layers[i]
			mapper := prev.mt.Driver.(driver.RenameMapper)
			p, name, err := mapper.MapRename(driver.Ref{Path: path.Join(prev.inner, in.From)}, in.To, isDir)
			if err != nil {
				return err
			}
			rel, ok := strings.CutPrefix(p, next.p+"/")
			if !ok || rel == "" || path.Clean(p) != p || !m.SameMount(next.p, p) || !mappedName(name) {
				return driver.ErrNotSupported
			}
			in = Inner{From: rel, To: name}
			next.inside = append(next.inside, in)
		}
	}
	// 例如明名加密给文件加后缀，目录名不动。两个明文名字不同，底层可能是同一个名字。
	for _, l := range layers[1:] {
		from, to := map[string]bool{}, map[string]bool{}
		for _, in := range l.inside {
			target := path.Join(path.Dir(in.From), in.To)
			if from[in.From] || to[target] {
				return driver.ErrExists
			}
			from[in.From], to[target] = true, true
		}
	}
	return nil
}
