package vfs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/follow"
)

// Inner 是文件夹改名时里面跟着改的一处：From 是相对文件夹的路径，To 是新名字（还在原来那一层）。
type Inner struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// CopiesOnRename 报告 p 所在的存储改名时是不是要把内容整个复制一遍（对象存储）。
// 这样的改名可能做到一半：调用方要先记下开始了，再用 RenameTree，下次才能接着做。
func (m *Manager) CopiesOnRename(p string) bool {
	mt, _ := m.resolve(Clean(p))
	if mt == nil {
		return false
	}
	_, ok := mt.Driver.(driver.CopyRenamer)
	return ok
}

// RenameTree 把文件夹 p 改名成 newName，里面的 inside 一起改：要么全改好，要么（尽量）和没动过一样。
// 外层一起改时，对象存储上一次复制做完。外层不动或驱动不支持合并时逐个改，改不成时把改过的改回去。
// 第一次做之前先调用 CheckRename。
//
// resume 表示上次做到一半程序就被结束了：已经改好的跳过，接着做完。只有确实记着自己开始过的才能这样调用，
// 不然会把别人放在新名字上的东西当成自己的。
func (m *Manager) RenameTree(ctx context.Context, p, newName string, inside []Inner, resume bool) error {
	p, newName, inside = tidy(p, newName, inside)
	to := path.Join(path.Dir(p), newName)
	if err := errors.Join(guard(ctx, p), guardName(ctx, newName)); err != nil {
		return err
	}
	mt, inner, err := m.writeTarget(p, true)
	if err != nil {
		return err
	}
	if to != p {
		layers, cr, err := m.copyLayers(ctx, renameLayer{mt, inner, p, to, inside}, resume)
		if err != nil {
			return err
		}
		if cr != nil {
			return m.copyRename(ctx, layers, cr, resume)
		}
	}
	if resume && to != p && m.Settled(ctx, p, to) {
		return nil
	}
	for i, in := range inside {
		if err := m.renameStep(ctx, path.Join(p, in.From), in.To, resume); err != nil {
			return m.renameBack(ctx, p, inside[:i], fmt.Errorf("里面的 %s 没改成：%w", in.From, err))
		}
	}
	if to == p {
		return nil
	}
	if err := m.renameStep(ctx, p, newName, resume); err != nil {
		return m.renameBack(ctx, p, inside, err)
	}
	return nil
}

// CheckRename 在 RenameTree 动手之前核对：新名字没有被占，里面要改的都在。
func (m *Manager) CheckRename(ctx context.Context, p, newName string, inside []Inner) error {
	p, newName, inside = tidy(p, newName, inside)
	if to := path.Join(path.Dir(p), newName); to != p {
		if err := m.vacant(ctx, p, to); err != nil {
			return err
		}
	}
	return m.checkInside(ctx, p, inside)
}

// tidy 把参数整理成统一的写法，去掉没有变化的。深的排在前面：先改里面的，改上面那层时路径还对得上。
func tidy(p, newName string, inside []Inner) (string, string, []Inner) {
	out := make([]Inner, 0, len(inside))
	for _, in := range inside {
		in = Inner{From: strings.TrimPrefix(path.Clean("/"+in.From), "/"), To: strings.TrimSpace(in.To)}
		if in.To != path.Base(in.From) {
			out = append(out, in)
		}
	}
	slices.SortStableFunc(out, func(a, b Inner) int { return cmp.Compare(strings.Count(b.From, "/"), strings.Count(a.From, "/")) })
	return Clean(p), strings.TrimSpace(newName), out
}

func (m *Manager) checkInside(ctx context.Context, p string, inside []Inner) error {
	names := map[string]map[string]bool{} // 目录 → 里面的名字
	for _, in := range inside {
		src := path.Join(p, in.From)
		if err := errors.Join(guard(ctx, src), guardName(ctx, in.To)); err != nil {
			return err
		}
		if !m.SameMount(p, src) {
			return errors.New("里面要改名的有一项在另一个存储里，请单独改")
		}
		dir := path.Dir(src)
		if names[dir] == nil {
			its, err := m.List(ctx, dir, true)
			if err != nil {
				return fmt.Errorf("里面的 %s 没改成：%w", path.Dir(in.From), err)
			}
			names[dir] = map[string]bool{}
			for _, it := range its {
				names[dir][it.Name] = true
			}
		}
		if !names[dir][path.Base(src)] {
			return fmt.Errorf("里面的 %s 没改成：%w", in.From, driver.ErrNotFound)
		}
		if names[dir][in.To] {
			return fmt.Errorf("里面的 %s 没改成：%w", in.From, driver.ErrExists)
		}
		names[dir][in.To] = true // 另一个也想改成这个名字的，算重名
	}
	return nil
}

// Settled 报告 from 是不是已经变成 to 了。
func (m *Manager) Settled(ctx context.Context, from, to string) bool {
	if _, err := m.Stat(ctx, from); !errors.Is(err, driver.ErrNotFound) {
		return false
	}
	_, err := m.Stat(ctx, to)
	return err == nil
}

// renameStep 改一个名字；resume 时已经改好的算成功。
func (m *Manager) renameStep(ctx context.Context, p, newName string, resume bool) error {
	to := path.Join(path.Dir(p), newName)
	if resume {
		if m.CopiesOnRename(p) {
			return m.RenameTree(ctx, p, newName, nil, true)
		}
		if m.Settled(ctx, p, to) {
			return nil
		}
	}
	_, err := m.Rename(ctx, p, newName)
	return err
}

// renameBack 把已经改了的 done 改回去，返回 err。
func (m *Manager) renameBack(ctx context.Context, p string, done []Inner, err error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	left := 0
	for _, in := range slices.Backward(done) {
		src := path.Join(p, in.From)
		if _, e := m.Rename(ctx, path.Join(path.Dir(src), in.To), path.Base(src)); e != nil {
			left++
			m.log.Warn("没能把改了一半的名字改回去", "path", src, "err", e)
		}
	}
	if left > 0 {
		return fmt.Errorf("没有做完，里面有 %d 个已经改了名字：%w", left, err)
	}
	return err
}

// copyRename 交给驱动一次复制做完。按路径存的设置当成先改文件夹、再改里面的，分两步跟过去：
// 限制在复制之前两步都先过去，其余的等做完了再改。
func (m *Manager) copyRename(ctx context.Context, layers []renameLayer, cr driver.CopyRenamer, resume bool) error {
	l := layers[0]
	mt, inner, p, to, inside := l.mt, l.inner, l.p, l.to, l.inside
	settle, err := m.Moving(ctx, p, to, Empty)
	if err != nil {
		return err
	}
	names := make(map[string]string, len(inside))
	for _, in := range inside {
		names[in.From] = in.To
	}
	// 从上往下一层一层算：先是外面的文件夹改好了，再改里面的。
	type step struct{ old, now string }
	steps := make([]step, 0, len(inside))
	for _, in := range slices.Backward(inside) {
		dir := renamedParent(to, in.From, names)
		steps = append(steps, step{path.Join(dir, path.Base(in.From)), path.Join(dir, in.To)})
	}
	var early []func(follow.Result)
	give := func(r follow.Result) {
		for _, f := range slices.Backward(early) {
			f(r)
		}
	}
	for _, st := range steps {
		f, err := m.Moving(ctx, st.old, st.now, Empty)
		if err != nil {
			give(follow.Undone)
			settle(follow.Undone)
			return err
		}
		early = append(early, f)
	}
	id, from, track := m.tracked(ctx, p)
	if len(layers) > 1 {
		// 和组合驱动的普通改名一样，先让每一层的限制跟过去，底层做完以后各自更新链接和缓存。
		err = m.copyRename(via(trusted(ctx), mt.ID), layers[1:], cr, resume)
	} else {
		_, err = cr.CopyRename(ctx, driver.Ref{Path: inner}, path.Base(to), names, resume)
	}
	m.invalidate(mt, path.Dir(inner))
	if err != nil {
		r := m.outcome(ctx, p, err)
		give(r)
		settle(r)
		return err
	}
	if track {
		m.moved(id, from, to)
	}
	settle(follow.Done)
	give(follow.Partly) // 带到新名字上的限制留着，下面再去掉旧名字上的
	for _, st := range steps {
		id, from, track := m.tracked(ctx, st.old)
		if track {
			m.moved(id, from, st.now)
		}
		f, err := m.Moving(ctx, st.old, st.now, Empty)
		if err != nil { // 文件已经在新名字上，限制也已经过去了，只是旧名字上的没去掉
			m.log.Error("改名之后没能整理目录设置和授权规则", "from", st.old, "to", st.now, "err", err)
			continue
		}
		f(follow.Done)
	}
	return nil
}
