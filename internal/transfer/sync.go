package transfer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// KindSync 是单向同步任务。
const KindSync = "sync"

// SyncParams 是单向同步的参数（全局路径）：让 Dst 里有 Src 里的全部内容。
type SyncParams struct {
	V         int    `json:"v"`
	Schedule  int64  `json:"schedule"` // 属于哪个定时任务；上次同步过的文件记在它名下
	Src       string `json:"src"`
	Dst       string `json:"dst"`
	Mirror    bool   `json:"mirror"`     // 源里没有的，从目标里删掉（只进回收站）
	MaxDelete int    `json:"max_delete"` // 一次最多删多少个文件，超过就一个都不删
}

// Syncer 是同步要用到的外部功能。
type Syncer struct {
	DB *sql.DB
	// Remove 把目标里的一项移到回收站。
	Remove func(ctx context.Context, u *auth.User, p string) error
	// Removed 在删完之后调用，记到操作记录里。
	Removed func(u *auth.User, paths []string)
}

// RegisterSync 注册同步任务。
func (s *Service) RegisterSync(m *task.Manager, sy Syncer) {
	m.Register(KindSync, 1, func(ctx context.Context, h *task.Handle) error { return s.runSync(ctx, h, sy) })
}

type syncRun struct {
	*Service
	h    *task.Handle
	u    *auth.User
	p    SyncParams
	last map[string]stamp // 上次同步时源文件的样子
	seen map[string]bool  // 源里现在有的文件

	dirs   []string // 要建的目录（先上后下）
	files  []syncFile
	extras []syncExtra // 目标里多出来的
	bytes  int64
	empty  bool // 源目录是空的
}

type stamp struct{ size, mtime int64 }

type syncFile struct {
	rel    string
	at     stamp
	update bool
}

type syncExtra struct {
	rel   string
	isDir bool
}

// foldName 把只差大小写或 Unicode 组合方式的名字算成同一个：有的存储不分，有的会改写。
func foldName(s string) string { return strings.ToLower(norm.NFC.String(s)) }

func (s *Service) runSync(ctx context.Context, h *task.Handle, sy Syncer) error {
	r := &syncRun{Service: s, h: h, last: map[string]stamp{}, seen: map[string]bool{}}
	var err error
	if err = h.Params(&r.p); err != nil {
		return err
	}
	if r.u, err = s.creator(h); err != nil {
		return err
	}
	if err := s.Access.Decide(r.u, r.p.Dst, access.Write); err != nil {
		return err
	}
	if it, err := s.FS.Stat(ctx, r.p.Dst); err != nil {
		return fmt.Errorf("打不开目标目录：%w", err)
	} else if !it.IsDir {
		return errors.New("目标不是目录")
	}
	if err := r.load(sy.DB); err != nil {
		return err
	}
	// 先比完再动手：总数是准的，删多少也能先算清楚。
	if err := r.compare(ctx, "", true); err != nil {
		return err
	}
	h.SetTotal(int64(len(r.dirs)+len(r.files)), r.bytes)
	for _, rel := range r.dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.mkdirChecked(ctx, r.u, path.Join(r.p.Dst, path.Dir(rel)), path.Base(rel)); err != nil {
			h.Fail(path.Join(r.p.Dst, rel), err)
			continue
		}
		h.AddDone(1, 0)
	}
	added, updated := 0, 0
	for _, f := range r.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		src, dst := path.Join(r.p.Src, f.rel), path.Join(r.p.Dst, f.rel)
		if _, _, err := s.copyFile(ctx, h, r.u, src, path.Dir(dst), path.Base(dst), ConflictOverwrite); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			h.Fail(src, err)
			continue
		}
		h.AddDone(1, 0)
		sy.DB.Exec(`INSERT INTO sync_files(schedule_id, path, size, mtime) VALUES (?, ?, ?, ?)
			ON CONFLICT(schedule_id, path) DO UPDATE SET size = excluded.size, mtime = excluded.mtime`, r.p.Schedule, f.rel, f.at.size, f.at.mtime)
		if f.update {
			updated++
		} else {
			added++
		}
	}
	deleted := r.prune(ctx, sy)
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.Failures() == 0 {
		r.forget(sy.DB)
	}
	h.SetResult(syncResult(added, updated, deleted))
	return nil
}

func syncResult(added, updated, deleted int) string {
	switch {
	case deleted > 0:
		return fmt.Sprintf("新增 %d 个，更新 %d 个，删除 %d 项", added, updated, deleted)
	case added+updated > 0:
		return fmt.Sprintf("新增 %d 个，更新 %d 个", added, updated)
	}
	return "没有变化"
}

func (r *syncRun) load(db *sql.DB) error {
	rs, err := db.Query(`SELECT path, size, mtime FROM sync_files WHERE schedule_id = ?`, r.p.Schedule)
	if err != nil {
		return err
	}
	defer rs.Close()
	for rs.Next() {
		var p string
		var s stamp
		if err := rs.Scan(&p, &s.size, &s.mtime); err != nil {
			return err
		}
		r.last[p] = s
	}
	return rs.Err()
}

// forget 清掉源里已经没有的文件的记录。
func (r *syncRun) forget(db *sql.DB) {
	for p := range r.last {
		if !r.seen[p] {
			db.Exec(`DELETE FROM sync_files WHERE schedule_id = ? AND path = ?`, r.p.Schedule, p)
		}
	}
}

// compare 比较一层目录，再往下走。列不全的目录记成失败，它下面的既不复制也不算多出来的。
func (r *syncRun) compare(ctx context.Context, rel string, inDst bool) error {
	srcDir, dstDir := path.Join(r.p.Src, rel), path.Join(r.p.Dst, rel)
	items, ok := r.list(ctx, srcDir)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	var have []vfs.Item
	if inDst {
		if have, ok = r.list(ctx, dstDir); !ok {
			return ctx.Err()
		}
	}
	if rel == "" {
		r.empty = len(items) == 0
	}
	byName, names := map[string]vfs.Item{}, map[string]bool{}
	for _, it := range have {
		byName[it.Name] = it
	}
	vfs.SortItems(items)
	for _, it := range items {
		names[foldName(it.Name)] = true
		sub := path.Join(rel, it.Name)
		old, there := byName[it.Name]
		if err := r.checkSource(r.u, path.Join(r.p.Src, sub), access.Copy); err != nil {
			r.h.Fail(path.Join(r.p.Src, sub), err)
			continue
		}
		if there && old.IsDir != it.IsDir {
			r.h.Fail(path.Join(r.p.Dst, sub), errors.New("目标里同名的一项，一边是文件，一边是目录"))
			continue
		}
		if it.IsDir {
			if !there {
				r.dirs = append(r.dirs, sub)
			}
			if err := r.compare(ctx, sub, there); err != nil {
				return err
			}
			continue
		}
		r.seen[sub] = true
		at := stamp{it.Size, it.ModTime.Unix()}
		if there && r.same(sub, at, it, old) {
			continue
		}
		r.files = append(r.files, syncFile{rel: sub, at: at, update: there})
		r.bytes += it.Size
	}
	for _, it := range have {
		if !names[foldName(it.Name)] && !it.Mount && !it.Virtual { // 挂在目标里的别的存储不算多出来的
			r.extras = append(r.extras, syncExtra{path.Join(rel, it.Name), it.IsDir})
		}
	}
	return nil
}

func (r *syncRun) list(ctx context.Context, dir string) ([]vfs.Item, bool) {
	items, missing, err := r.FS.ListPartial(ctx, dir, true)
	if err == nil {
		err = missing
	}
	if err != nil && ctx.Err() == nil {
		r.h.Fail(dir, err)
	}
	return items, err == nil
}

// same 判断目标里的文件是不是已经同步过、源也没变。以上次同步时记下的源文件为准：
// 很多网盘存的是上传时间，有的时间还带着时区偏差，不能只靠两边的修改时间。
func (r *syncRun) same(rel string, at stamp, src, dst vfs.Item) bool {
	if src.Size != dst.Size {
		return false
	}
	if last, ok := r.last[rel]; ok {
		return last == at
	}
	return src.ModTime.IsZero() || dst.ModTime.IsZero() || !src.ModTime.After(dst.ModTime.Add(2*time.Second))
}

// prune 把目标里多出来的移到回收站，返回移了几项。只要有一点说不准，就一个都不删。
func (r *syncRun) prune(ctx context.Context, sy Syncer) int {
	if !r.p.Mirror || len(r.extras) == 0 || ctx.Err() != nil {
		return 0
	}
	refuse := func(format string, a ...any) int {
		r.h.Fail(r.p.Dst, fmt.Errorf(format, a...))
		return 0
	}
	if r.h.Failures() > 0 {
		return refuse("有内容没有同步成功，这次没有删目标里多出来的")
	}
	if r.empty {
		return refuse("源目录是空的，这次没有删目标里多出来的")
	}
	if p := r.FS.BrokenUnder(r.p.Src); p != "" {
		return refuse("源里的存储 %s 停用了或者连不上，这次没有删目标里多出来的", p)
	}
	n := 0
	for _, x := range r.extras {
		if !x.isDir {
			n++
			continue
		}
		files := 0
		err := r.FS.WalkDirs(ctx, path.Join(r.p.Dst, x.rel), func(_ string, items []vfs.Item, err error) ([]vfs.Item, error) {
			for _, it := range items {
				if it.Mount || it.Virtual {
					return nil, errors.New("里面挂着别的存储")
				}
				if !it.IsDir {
					files++
				}
			}
			return items, err
		})
		if err != nil {
			return refuse("数不清要删多少（%w），这次没有删目标里多出来的", err)
		}
		n += max(1, files)
	}
	if n > r.p.MaxDelete {
		return refuse("目标里多出来 %d 个文件，超过一次最多删 %d 个的上限，这次一个都没删", n, r.p.MaxDelete)
	}
	done := []string{}
	for _, x := range r.extras {
		if ctx.Err() != nil {
			break
		}
		p := path.Join(r.p.Dst, x.rel)
		err := r.Access.Decide(r.u, p, access.Delete)
		switch {
		case err != nil:
		case !r.Access.Uniform(r.u, p):
			err = errors.New("这个目录下面有单独限制的子目录，不能整个删除")
		case r.FS.DeleteMode(p) == vfs.DeleteForever:
			err = errors.New("目标存储没有开回收站，不删")
		default:
			err = sy.Remove(ctx, r.u, p)
		}
		if err != nil && !errors.Is(err, driver.ErrNotFound) {
			r.h.Fail(p, err)
			continue
		}
		done = append(done, p)
	}
	if len(done) > 0 && sy.Removed != nil {
		sy.Removed(r.u, done)
	}
	return len(done)
}
