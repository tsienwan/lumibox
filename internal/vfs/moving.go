package vfs

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/follow"
)

// Target 说明要搬去的位置现在有没有东西。
type Target int

const (
	// Empty 表示那里没有东西，或者有也会被换掉。
	Empty Target = iota
	// Occupied 表示那里有内容，是并进去的。
	Occupied
	// Unsure 表示不知道：驱动发现有东西时会拒绝。有设置要带过去时才去确认，平时不多问一次存储。
	Unsure
)

// Moving 在 from 变成 to 之前调用，让目录密码、授权规则这些按路径存的设置先过去（见 follow）。
// 返回错误时不能动文件；返回的函数在动完之后一定要调用一次。
//
// 改名、同一存储内的移动、换挂载路径自己会调用；跨存储的移动是逐个复制再删除，由任务来调用。
// 移进、移出回收站不算。
func (m *Manager) Moving(ctx context.Context, from, to string, at Target) (func(follow.Result), error) {
	from, to = Clean(from), Clean(to)
	if m.OnMove == nil || from == to || inTrash(from) || inTrash(to) {
		return func(follow.Result) {}, nil
	}
	var done []func(follow.Result)
	settle := func(r follow.Result) {
		for _, f := range slices.Backward(done) {
			f(r)
		}
	}
	for _, mv := range m.sides(ctx, from, to) {
		mv.Merge = at == Occupied
		if at == Unsure {
			mv.Vacant = func() error { return m.vacant(ctx, from, to) }
		}
		f, err := m.OnMove(mv)
		if err != nil {
			settle(follow.Undone)
			return nil, err
		}
		done = append(done, f)
	}
	return settle, nil
}

// vacant 确认 to 那里没有东西。
func (m *Manager) vacant(ctx context.Context, from, to string) error {
	if same, err := m.SameButCase(ctx, from, to); err != nil || same {
		return err
	}
	_, err := m.Stat(ctx, to)
	switch {
	case err == nil:
		return driver.ErrExists
	case errors.Is(err, driver.ErrNotFound):
		return nil
	}
	return err
}

// SameButCase 报告 a 和 b 是不是同一个东西的两种大小写写法。有的存储不分大小写，存着 a.txt 时问 A.txt 也有，就是它自己；
// 分大小写的存储上那是另一个文件。看不一样的那几段在目录列表里是不是真有。
func (m *Manager) SameButCase(ctx context.Context, a, b string) (bool, error) {
	a, b = Clean(a), Clean(b)
	if a == b || !strings.EqualFold(a, b) {
		return false, nil
	}
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i, seg := range bs {
		if seg == as[i] {
			continue
		}
		its, err := m.List(ctx, strings.Join(bs[:i], "/"), true)
		if err == nil && slices.ContainsFunc(its, func(it Item) bool { return it.Name == seg }) {
			continue
		}
		if err == nil {
			_, err = m.Stat(ctx, b) // 列表里没有，却问得到：就是 a
		}
		if errors.Is(err, driver.ErrNotFound) {
			return false, nil
		}
		return err == nil, err
	}
	return false, nil
}

// outcome 判断动文件的结果。出错时看看原处的还在不在：有的网盘是做成了、回话时才断的，
// 这时撤回新位置上的限制，内容就露出来了。对象存储可能两边都有，由驱动说明（见 driver.Partial）。
func (m *Manager) outcome(ctx context.Context, from string, err error) follow.Result {
	if err == nil {
		return follow.Done
	}
	if errors.Is(err, driver.ErrNotSupported) || errors.Is(err, driver.ErrExists) {
		return follow.Undone
	}
	if errors.Is(err, driver.ErrPartial) {
		return follow.Partly
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := m.Stat(ctx, from); err == nil {
		return follow.Undone
	}
	return follow.Partly
}

type viaKey struct{}

// via 记下这次操作是从组合驱动 id 转过来的：从那边看的路径已经在外面那一层处理过了。
func via(ctx context.Context, id int64) context.Context {
	from, _ := ctx.Value(viaKey{}).([]int64)
	return context.WithValue(ctx, viaKey{}, append(slices.Clone(from), id))
}

// sides 列出这次改动从各处看过去是什么：它自己，加上引用了这个目录的别名里看到的。
func (m *Manager) sides(ctx context.Context, from, to string) []follow.Move {
	skip, _ := ctx.Value(viaKey{}).([]int64)
	skip = slices.Clone(skip)
	out := []follow.Move{{From: from, To: to}}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for i := 0; i < len(out); i++ { // 别名可以再引用别名，接着往外找；一个别名只算一次，不会绕圈
		for _, mt := range m.byID {
			al, ok := mt.Driver.(driver.Mirrored)
			if !ok || mt.Status != StatusOK || slices.Contains(skip, mt.ID) {
				continue
			}
			pairs := al.Mirror(out[i].From, out[i].To)
			if len(pairs) > 0 {
				skip = append(skip, mt.ID)
			}
			for _, p := range pairs {
				out = append(out, follow.Move{From: path.Join(mt.Path, p[0]), To: path.Join(mt.Path, p[1])})
			}
		}
	}
	for i := range out {
		mv := &out[i]
		for _, mt := range m.byID {
			if mt.Path != mv.From && mt.Path != mv.To {
				if follow.Inside(mv.From, mt.Path) {
					mv.Stay = append(mv.Stay, mt.Path)
				}
				if follow.Inside(mv.To, mt.Path) {
					mv.Taken = append(mv.Taken, mt.Path)
				}
			}
		}
	}
	return out
}
