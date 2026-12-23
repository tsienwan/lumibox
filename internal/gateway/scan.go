package gateway

import (
	"context"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/fold"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 把一棵目录树从头到尾看一遍：占用分析、查重、照片视图共用。
//
// 优先用搜索索引，索引里没有的目录才去存储里列。看得见哪些内容和浏览时一样，由 access.Decide、隐藏规则决定；
// 提交时没有解锁的目录（目录密码、加密库）整个跳过，所以任务里不需要会话。

// treeItem 是看到的一项。
type treeItem struct {
	Dir    string // 所在目录的全局路径
	Name   string
	IsDir  bool
	Size   int64 // 不知道大小时是 0
	MTime  int64 // 秒
	Live   bool  // 是刚从存储里列出来的，不是索引里的；下面两项这时才有
	ID     string
	Hashes map[string]string
}

func (it treeItem) path() string { return path.Join(it.Dir, it.Name) }

// treeScan 是一次遍历。
type treeScan struct {
	u     *auth.User
	skip  []string // 整个跳过的目录（全局路径，照设置里的写法，大小写可能和存储里的不一样）
	fresh bool     // 不用索引，全部重新列
	each  func(treeItem) error

	indexed bool // 有内容来自索引
	listed  int  // 去存储里列了多少个目录
	failed  int  // 有多少个目录列不出来

	dir string // eff 是哪个目录的
	eff *meta.Effective

	skipped map[string]bool // skip 换成只用来比较的写法（见 fold）
}

// skips 报告目录 p 要不要整个跳过。
func (sc *treeScan) skips(p string) bool {
	if len(sc.skip) == 0 {
		return false
	}
	if sc.skipped == nil {
		sc.skipped = map[string]bool{}
		for _, x := range sc.skip {
			sc.skipped[fold.Path(x)] = true
		}
	}
	return sc.skipped[fold.Path(p)]
}

// lockedUnder 返回 g 下面这个请求还没有解锁的目录：设了密码的，和锁着的加密库。
func (s *Server) lockedUnder(r *http.Request, u *auth.User, g string) []string {
	out := []string{}
	for _, p := range s.FS.LocksUnder(g) {
		if s.checkVault(r, p, false) != nil {
			out = append(out, p)
		}
	}
	if !u.IsAdmin() {
		for _, p := range s.Meta.LockedUnder(g) {
			if s.checkPassword(r, u, p) != nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// shows 返回一个判定：全局路径 p 现在能不能出现在给这个请求的结果里。统计过后权限可能变了、目录可能又锁上了，
// 所以保存下来的结果每次给出去之前都要再过一遍。
func (s *Server) shows(r *http.Request, u *auth.User) func(p string) bool {
	dirs := map[string]*meta.Effective{} // 所在目录的隐藏规则；目录没有解锁时是 nil
	return func(p string) bool {
		if !s.Access.CanSee(u, p) || s.FS.InBacking(p) {
			return false
		}
		d := path.Dir(p)
		eff, ok := dirs[d]
		if !ok {
			if eff = s.Meta.Resolve(d); s.checkVault(r, d, false) != nil || !u.IsAdmin() && eff.PasswordHash != "" && !s.unlocked(r, eff) {
				eff = nil
			}
			dirs[d] = eff
		}
		return eff != nil && (u.IsAdmin() || !eff.Hidden(path.Base(p))) && s.checkVault(r, p, false) == nil
	}
}

// sees 报告遍历时目录 dir 里的一项要不要算进去。
func (s *Server) sees(sc *treeScan, dir, name string) bool {
	child := path.Join(dir, name)
	if s.FS.IsBacking(child) || sc.skips(child) || !s.Access.CanSee(sc.u, child) {
		return false
	}
	if sc.u.IsAdmin() {
		return true
	}
	if sc.eff == nil || sc.dir != dir {
		sc.dir, sc.eff = dir, s.Meta.Resolve(dir)
	}
	return !sc.eff.Hidden(name)
}

// scanTree 把目录 d 下面的内容逐项交给 sc.each；目录总在它里面的内容之前。d 自己由调用方判定过。
func (s *Server) scanTree(ctx context.Context, sc *treeScan, d string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !sc.fresh && d != "/" && s.Search.Has(d) {
		return s.scanIndex(ctx, sc, d)
	}
	return s.scanLevel(ctx, sc, d)
}

// scanLevel 去存储里列一层，再逐个进入子目录。列不出来的目录只计数，接着走别的。
func (s *Server) scanLevel(ctx context.Context, sc *treeScan, d string) error {
	items, missing, err := s.FS.ListPartial(ctx, d, sc.fresh)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || missing != nil {
		sc.failed++
	}
	sc.listed++
	vfs.SortItems(items)
	var dirs []string
	for _, it := range items {
		if !s.sees(sc, d, it.Name) {
			continue
		}
		if err := sc.each(treeItem{Dir: d, Name: it.Name, IsDir: it.IsDir, Size: max(0, it.Size), MTime: unixOf(it.ModTime), Live: true, ID: it.ID, Hashes: it.Hashes}); err != nil {
			return err
		}
		if it.IsDir {
			dirs = append(dirs, path.Join(d, it.Name))
		}
	}
	for _, c := range dirs {
		if err := s.scanTree(ctx, sc, c); err != nil {
			return err
		}
	}
	return nil
}

func unixOf(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// scanIndex 从索引里取 d 下面的内容。索引里没有下级内容的目录（空的，或者建索引时没走到那么深）和
// 后来才挂上去的存储，去存储里列。
func (s *Server) scanIndex(ctx context.Context, sc *treeScan, d string) error {
	sc.indexed = true
	seen := map[string]bool{d: true}  // 目录 → 看不看得见
	kids := map[string]bool{d: false} // 看得见的目录 → 索引里有没有它下面的内容
	var visible func(dir string) bool
	visible = func(dir string) bool {
		v, ok := seen[dir]
		if !ok {
			up := path.Dir(dir)
			v = visible(up) && s.sees(sc, up, path.Base(dir))
			seen[dir] = v
		}
		return v
	}
	err := s.Search.Under(ctx, d, func(hits []search.Hit) error {
		for _, h := range hits {
			dir := path.Dir(h.Path)
			if !visible(dir) {
				continue
			}
			kids[dir] = true
			if h.IsDir {
				if !visible(h.Path) {
					continue
				}
				if _, ok := kids[h.Path]; !ok {
					kids[h.Path] = false
				}
			} else if !s.sees(sc, dir, h.Name) {
				continue
			}
			if err := sc.each(treeItem{Dir: dir, Name: h.Name, IsDir: h.IsDir, Size: max(0, h.Size), MTime: h.MTime}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var rest []string
	for dir, has := range kids {
		if !has {
			rest = append(rest, dir)
		}
	}
	for _, mp := range s.FS.MountsUnder(d) {
		// 找到最上面的那个索引里没有的上级目录，从它开始列。
		top := ""
		for p := mp; p != d && len(p) > 1 && !s.Search.Has(p); p = path.Dir(p) {
			top = p
		}
		if top == "" || slices.Contains(rest, top) || !visible(path.Dir(top)) || !s.sees(sc, path.Dir(top), path.Base(top)) {
			continue
		}
		if err := sc.each(treeItem{Dir: path.Dir(top), Name: path.Base(top), IsDir: true}); err != nil {
			return err
		}
		rest = append(rest, top)
	}
	slices.Sort(rest)
	for _, dir := range rest {
		if err := s.scanLevel(ctx, sc, dir); err != nil {
			return err
		}
	}
	return nil
}

// scanRoot 核对要遍历的目录：看得见、已经解锁、确实是目录。返回全局路径。
func (s *Server) scanRoot(r *http.Request, u *auth.User, p string) (string, error) {
	g, err := s.userPath(u, p, access.List)
	if err != nil {
		return "", err
	}
	if g != "/" {
		if !u.IsAdmin() && s.Meta.Resolve(path.Dir(g)).Hidden(path.Base(g)) {
			return "", access.ErrDenied
		}
		it, err := s.FS.Stat(r.Context(), g)
		if err != nil {
			return "", err
		}
		if !it.IsDir {
			return "", badRequest("请选择一个目录")
		}
	}
	return g, s.checkPassword(r, u, g)
}

// inside 报告 p 是不是 dir 或者在它里面。
func inside(p, dir string) bool {
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}
