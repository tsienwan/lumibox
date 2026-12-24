// Package transfer 实现复制、移动、批量重命名这几类任务。
// 每一项都按创建者当前的权限重新判定；复制一个目录是一个任务，按稳定顺序遍历并用“已处理项数”做检查点。
// 跨存储移动逐个文件“复制成功后删源”，失败或因同名跳过的文件留在原处，源目录只在全部搬完后才删。
package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 任务类型。
const (
	KindCopy   = "copy"
	KindMove   = "move"
	KindRename = "rename"
)

// 冲突策略。
const (
	ConflictSkip      = "skip"
	ConflictOverwrite = "overwrite"
	ConflictRename    = "rename"
)

// CopyParams 是复制、移动任务的参数（全局路径）。
type CopyParams struct {
	V        int      `json:"v"`
	Src      []string `json:"src"`
	Dst      string   `json:"dst"`
	Conflict string   `json:"conflict"`
}

// RenameParams 是批量重命名任务的参数。
type RenameParams struct {
	V     int      `json:"v"`
	Dir   string   `json:"dir"`
	Pairs []Rename `json:"pairs"`
}

// Rename 是一对改名。Inside 是这个文件夹里面跟着一起改的名字：在对象存储上改名等于复制，合在一起只复制一遍。
type Rename struct {
	From   string      `json:"from"`
	To     string      `json:"to"`
	Inside []vfs.Inner `json:"inside,omitempty"`
}

// Service 提供任务执行器。
type Service struct {
	FS     *vfs.Manager
	Access *access.Engine
	Users  *auth.Service

	making sync.Mutex // 离线下载建目录时拿着：有的网盘允许同名，两个任务一起建会建出两个
	claims claims
}

// Register 把执行器注册到任务管理器。
func (s *Service) Register(m *task.Manager, workers int) {
	m.Register(KindCopy, workers, func(ctx context.Context, h *task.Handle) error { return s.runCopy(ctx, h, false) })
	m.Register(KindMove, workers, func(ctx context.Context, h *task.Handle) error { return s.runCopy(ctx, h, true) })
	m.Register(KindRename, 1, s.runRename)
}

func (s *Service) creator(h *task.Handle) (*auth.User, error) {
	u, err := s.Users.UserByID(h.CreatorID)
	if err != nil || u.Disabled {
		return nil, errors.New("创建任务的用户已经不存在或被停用")
	}
	return u, nil
}

// Numbered 给名字加上编号：名字 (1).扩展名。加上后超过 255 字节的截短前面。
func Numbered(name string, i int) string {
	ext := path.Ext(name)
	base, tail := strings.TrimSuffix(name, ext), fmt.Sprintf(" (%d)%s", i, ext)
	for len(base)+len(tail) > 255 && base != "" {
		_, n := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-n]
	}
	return base + tail
}

// freeName 在目录里找一个不冲突的名字：名字 (1).扩展名。
func (s *Service) freeName(ctx context.Context, dir, name string) string {
	for i := 1; i < 1000; i++ {
		cand := Numbered(name, i)
		if _, err := s.FS.Stat(ctx, path.Join(dir, cand)); errors.Is(err, driver.ErrNotFound) {
			return cand
		}
	}
	return name
}

func (s *Service) runCopy(ctx context.Context, h *task.Handle, move bool) error {
	var p CopyParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.creator(h)
	if err != nil {
		return err
	}
	if err := s.Access.Decide(u, p.Dst, access.Write); err != nil {
		return err
	}
	// 检查点：复制记“已处理项数”（源不变，重启后按稳定顺序跳过）；
	// 移动记“已完成的顶层项数”（移走的文件已经不在源里，重启后从剩下的接着走）。
	skip, _ := strconv.ParseInt(h.Checkpoint(), 10, 64)
	// 先统计总数，进度条才有意义（大目录时会多遍历一次，换来可预期的进度）。
	if h.Checkpoint() == "" {
		var items, bytes int64
		for _, src := range p.Src {
			s.FS.Walk(ctx, src, func(_ string, it vfs.Item) error {
				items++
				if !it.IsDir {
					bytes += it.Size
				}
				return nil
			})
		}
		h.SetTotal(items, bytes)
	}
	var n int64
	for i, src := range p.Src {
		if err := ctx.Err(); err != nil {
			return err
		}
		if move && int64(i) < skip {
			continue
		}
		srcAct := access.Copy
		if move {
			srcAct = access.Move
		}
		if err := s.Access.Decide(u, src, srcAct); err != nil {
			h.Fail(src, err)
			continue
		}
		if p.Dst == src || strings.HasPrefix(p.Dst+"/", src+"/") {
			h.Fail(src, errors.New("不能复制或移动到它自己里面"))
			continue
		}
		if move {
			s.moveOne(ctx, h, u, src, p.Dst, p.Conflict)
			h.SaveCheckpoint(strconv.Itoa(i + 1))
			continue
		}
		root := path.Dir(src)
		err := s.FS.Walk(ctx, src, func(cur string, it vfs.Item) error {
			n++
			if n <= skip {
				return nil
			}
			dstDir, name := dstOf(root, cur, p.Dst)
			if err := s.checkSource(u, cur, srcAct); err != nil {
				h.Fail(cur, err)
				return vfs.ErrSkipDir
			}
			if it.IsDir {
				if err := s.mkdirChecked(ctx, u, dstDir, name); err != nil {
					h.Fail(cur, err)
					return vfs.ErrSkipDir
				}
				h.AddDone(1, 0)
			} else if _, _, err := s.copyFile(ctx, h, u, cur, dstDir, name, p.Conflict); err != nil {
				h.Fail(cur, err)
			} else {
				h.AddDone(1, 0)
			}
			if n%20 == 0 {
				h.SaveCheckpoint(strconv.FormatInt(n, 10))
			}
			return nil
		})
		if err != nil {
			return err
		}
		h.SaveCheckpoint(strconv.FormatInt(n, 10))
	}
	return nil
}

// dstOf 算出源里的 cur 在目标目录下对应的父目录和名字。
func dstOf(root, cur, dst string) (string, string) {
	dstPath := path.Join(dst, strings.TrimPrefix(cur, root))
	return path.Dir(dstPath), path.Base(dstPath)
}

// moveOne 移动一个顶层项。同一存储内交给驱动；跨存储时逐个文件“复制成功后删源”，
// 这样中途失败或取消时，已经搬过去的不会重复，没搬的还在原处。
// 因为同名而跳过的文件保留在源里，源目录也就不删，并在任务里说明。
func (s *Service) moveOne(ctx context.Context, h *task.Handle, u *auth.User, src, dst, conflict string) {
	// 整个搬走也要能读取：“禁止读取”设在上级目录时，换个地方就不归那条规则管了，等于把内容给了他。
	if err := s.checkSource(u, src, access.Move); err != nil {
		h.Fail(src, err)
		return
	}
	// 交给驱动整个搬走的前提：源和目标的子树里都没有会改变判定的规则，并且目标那里可以写。
	// 否则逐项搬，每一项都重新判定，免得把禁止读、禁止移动的子目录一起带走，或者写进禁止写入的地方。
	target := path.Join(dst, path.Base(src))
	if s.Access.Uniform(u, src) && s.Access.Uniform(u, target) && s.Access.Decide(u, target, access.Write) == nil {
		if _, err := s.FS.MoveWithin(ctx, src, dst); err == nil {
			h.AddDone(1, 0)
			return
		} else if !errors.Is(err, driver.ErrNotSupported) {
			h.Fail(src, err)
			return
		}
	}
	// 逐个搬要一段时间：先把目录密码、拒绝规则带到目标，搬的过程中也一直有。没搬完时两边都留着。
	at := vfs.Occupied
	if _, err := s.FS.Stat(ctx, target); errors.Is(err, driver.ErrNotFound) {
		at = vfs.Empty
	}
	settle, err := s.FS.Moving(ctx, src, target, at)
	if err != nil {
		h.Fail(src, err)
		return
	}
	result := follow.Undone
	defer func() { settle(result) }()
	failedBefore := h.Failures()
	kept := 0
	landed := "" // 搬的是单个文件时，它最后叫什么（同名时可能改过）
	root := path.Dir(src)
	err = s.FS.Walk(ctx, src, func(cur string, it vfs.Item) error {
		dstDir, name := dstOf(root, cur, dst)
		if err := s.checkSource(u, cur, access.Move); err != nil {
			h.Fail(cur, err)
			return vfs.ErrSkipDir
		}
		if it.IsDir {
			if err := s.mkdirChecked(ctx, u, dstDir, name); err != nil {
				h.Fail(cur, err)
				return vfs.ErrSkipDir
			}
			result = follow.Partly
			h.AddDone(1, 0)
			return nil
		}
		name, skipped, err := s.copyFile(ctx, h, u, cur, dstDir, name, conflict)
		switch {
		case err != nil:
			h.Fail(cur, err)
		case skipped:
			kept++
			h.AddDone(1, 0)
		default:
			result = follow.Partly
			as := path.Join(dstDir, name)
			settle, err := s.FS.Moving(ctx, cur, as, vfs.Empty)
			if err != nil {
				h.Fail(cur, fmt.Errorf("已经复制过去，但没有删除源文件：%w", err))
				return nil
			}
			if err := s.FS.Remove(ctx, cur); err != nil {
				settle(follow.Partly)
				h.Fail(cur, fmt.Errorf("已经复制过去，但删除源文件失败：%w", err))
				return nil
			}
			settle(follow.Done)
			if cur == src {
				landed = as
			}
			h.AddDone(1, 0)
		}
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			h.Fail(src, err)
		}
		return
	}
	if h.Failures() != failedBefore {
		return
	}
	if kept > 0 {
		h.Fail(src, fmt.Errorf("目标里已经有 %d 个同名文件，按“跳过”处理，它们留在了原处", kept))
		return
	}
	switch landed {
	case "":
	case target:
		result = follow.Done
		return
	default:
		result = follow.Undone // 换了名字才放进去：先带过去的那份在别的文件上，撤掉；搬它的时候已经带到新名字上了
		return
	}
	// 文件都搬走了，剩下的是空目录。
	if it, err := s.FS.Stat(ctx, src); err == nil && it.IsDir {
		if err := s.FS.Remove(ctx, src); err != nil {
			h.Fail(src, fmt.Errorf("文件都已移走，但删除源目录失败：%w", err))
		} else {
			result = follow.Done
		}
	}
}

// checkSource 判定源里的一项能不能读、能不能复制或移动。
func (s *Service) checkSource(u *auth.User, p string, act access.Action) error {
	if err := s.Access.Decide(u, p, access.Read); err != nil {
		return err
	}
	return s.Access.Decide(u, p, act)
}

// checkTarget 判定能不能写到 target；覆盖已有文件还要有删除权限（和上传覆盖一样）。
func (s *Service) checkTarget(u *auth.User, target string, overwrite bool) error {
	if err := s.Access.Decide(u, target, access.Write); err != nil {
		return err
	}
	if overwrite {
		return s.Access.Decide(u, target, access.Delete)
	}
	return nil
}

// mkdirChecked 在 dir 下建子目录 name（已经有了也算成功），先判定能不能写到那里。
func (s *Service) mkdirChecked(ctx context.Context, u *auth.User, dir, name string) error {
	if err := s.checkTarget(u, path.Join(dir, name), false); err != nil {
		return err
	}
	if _, err := s.FS.Mkdir(ctx, dir, name); err != nil && !errors.Is(err, driver.ErrExists) {
		return err
	}
	return nil
}

// copyFile 复制一个文件，返回它在目标里的名字（同名时可能改过）；skipped 表示目标已有同名文件、按“跳过”没有复制。
func (s *Service) copyFile(ctx context.Context, h *task.Handle, u *auth.User, src, dstDir, name, conflict string) (as string, skipped bool, err error) {
	overwrite := false
	if _, err := s.FS.Stat(ctx, path.Join(dstDir, name)); err == nil {
		switch conflict {
		case ConflictOverwrite:
			overwrite = true
		case ConflictRename:
			name = s.freeName(ctx, dstDir, name)
		default:
			return name, true, nil
		}
	}
	if err := s.checkTarget(u, path.Join(dstDir, name), overwrite); err != nil {
		return name, false, err
	}
	// 同一存储内先试驱动自己的复制（不经过服务器）。
	if !overwrite && path.Base(src) == name {
		if _, err := s.FS.CopyWithin(ctx, src, dstDir); err == nil {
			return name, false, nil
		} else if !errors.Is(err, driver.ErrNotSupported) {
			return name, false, err
		}
	}
	rc, size, mtime, err := s.FS.OpenReader(ctx, src)
	if err != nil {
		return name, false, err
	}
	defer rc.Close()
	_, err = s.FS.Put(ctx, dstDir, driver.Upload{Name: name, Size: size, ModTime: mtime, Overwrite: overwrite,
		Reader: &counter{r: rc, add: h.Bytes()}})
	return name, false, err
}

type counter struct {
	r   io.Reader
	add func(int64)
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.add(int64(n))
	}
	return n, err
}

// renamePoint 是批量重命名的检查点：下一个要改的是第几对，加上几个标记。
type renamePoint struct {
	next  int
	began bool // “+”：这一对已经开始改了，程序中途被结束时接着做
	again bool // “r”：在重试，之前改好的跳过
}

func parsePoint(s string) renamePoint {
	n, _ := strconv.Atoi(strings.TrimRight(s, "r+"))
	return renamePoint{next: n, began: strings.Contains(s, "+"), again: strings.Contains(s, "r")}
}

func (p renamePoint) String() string {
	s := strconv.Itoa(p.next)
	if p.again {
		s += "r"
	}
	if p.began {
		s += "+"
	}
	return s
}

func (s *Service) runRename(ctx context.Context, h *task.Handle) error {
	var p RenameParams
	if err := h.Params(&p); err != nil {
		return err
	}
	u, err := s.creator(h)
	if err != nil {
		return err
	}
	at := parsePoint(h.Checkpoint())
	if at.next >= len(p.Pairs) && h.Failures() == 0 {
		// 每一对都试过了又重试（失败记录已经清掉）：从头再来，没改成的才会再改。
		at = renamePoint{again: true}
		h.Restart()
	}
	h.SetTotal(int64(len(p.Pairs)), -1)
	for ; at.next < len(p.Pairs); at.next, at.began = at.next+1, false {
		if err := ctx.Err(); err != nil {
			return err
		}
		r := p.Pairs[at.next]
		if err := s.renameOne(ctx, h, u, p.Dir, r, &at); err != nil {
			if ctx.Err() != nil {
				// 被取消，或者程序在退出：这一对没做完，不算失败，下次还从它开始。
				if !h.Quitting() {
					at.began = false // 取消时已经收拾过了，不能把别人之后放在那里的当成自己的
					h.SaveCheckpoint(at.String())
				}
				return ctx.Err()
			}
			h.Fail(path.Join(p.Dir, r.From), err)
		}
		h.AddDone(1, 0)
		h.SaveCheckpoint(renamePoint{next: at.next + 1, again: at.again}.String())
	}
	return nil
}

// renamed 报告一对名字是不是之前就改好了。
func (s *Service) renamed(ctx context.Context, src, dst string, inside []vfs.Inner) bool {
	if src != dst {
		return s.FS.Settled(ctx, src, dst)
	}
	for _, in := range inside {
		p := path.Join(src, in.From)
		if to := path.Join(path.Dir(p), in.To); to != p && !s.FS.Settled(ctx, p, to) {
			return false
		}
	}
	return true
}

// renameOne 改一对。会做到一半的（对象存储，或者连里面的一起改）先在检查点里记下开始了。
func (s *Service) renameOne(ctx context.Context, h *task.Handle, u *auth.User, dir string, r Rename, at *renamePoint) error {
	src, dst := path.Join(dir, r.From), path.Join(dir, r.To)
	if strings.ContainsAny(r.To, "/\\") || r.To == "" || r.To == "." || r.To == ".." {
		return errors.New("名字不合法")
	}
	if err := s.Access.Decide(u, src, access.Rename); err != nil {
		return err
	}
	for _, in := range r.Inside {
		if err := s.Access.Decide(u, path.Join(src, in.From), access.Rename); err != nil {
			return fmt.Errorf("里面的 %s 没改成：%w", in.From, err)
		}
	}
	if r.From == r.To && len(r.Inside) == 0 {
		return nil
	}
	if at.again && !at.began && s.renamed(ctx, src, dst, r.Inside) {
		return nil
	}
	if len(r.Inside) == 0 && !s.FS.CopiesOnRename(src) {
		_, err := s.FS.Rename(ctx, src, r.To)
		return err
	}
	resume := at.began
	if !resume {
		if err := s.FS.CheckRename(ctx, src, r.To, r.Inside); err != nil {
			return err
		}
		at.began = true
		h.SaveCheckpoint(at.String())
	}
	return s.FS.RenameTree(ctx, src, r.To, r.Inside, resume)
}
