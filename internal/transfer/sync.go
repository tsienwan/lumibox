package transfer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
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
	MaxDelete int    `json:"max_delete"` // 一次最多删多少个文件，超过就停下来等人确认
	// Exclude 是排除规则（见 Excludes）：匹配的两边都不动。
	Exclude []string `json:"exclude,omitempty"`
	// Approve 是看过之后同意删的那一份清单的摘要：到时候要删的还是这些，就不管上面的上限。
	Approve string `json:"approve,omitempty"`
}

// Syncer 是同步要用到的外部功能。
type Syncer struct {
	DB *sql.DB
	// Remove 把目标里的一项移到回收站。
	Remove func(ctx context.Context, u *auth.User, p string) error
	// Removed 在删完之后调用，记到操作记录里。
	Removed func(u *auth.User, paths []string)
	// Held 在每次同步结束时调用：n 是停下来等人确认的有多少个文件，0 表示没有。
	Held func(schedule int64, n int)
}

// RegisterSync 注册同步任务。
func (s *Service) RegisterSync(m *task.Manager, sy Syncer) {
	m.Register(KindSync, 1, func(ctx context.Context, h *task.Handle) error { return s.runSync(ctx, h, sy) })
}

type syncRun struct {
	*Service
	u       *auth.User
	p       SyncParams
	exclude Excludes
	fail    func(path string, err error)
	failed  func() int
	looked  func(n int) // 又看过了几项，预演时用来报进度，可以为空

	last map[string]stamp // 上次同步时源文件的样子
	seen map[string]bool  // 源里现在有的文件

	dirs   []string // 要建的目录（先上后下）
	files  []syncFile
	extras []syncExtra // 目标里多出来的
	bytes  int64
	empty  bool // 源目录是空的
	have   int  // 目标里原有几个文件（不算排除的和多出来的目录里面的）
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
	files int // 有几个文件；目录的要等 measure 数过
	bytes int64
}

// foldName 把只差大小写或 Unicode 组合方式的名字算成同一个：有的存储不分，有的会改写。
func foldName(s string) string { return strings.ToLower(norm.NFC.String(s)) }

func (s *Service) runSync(ctx context.Context, h *task.Handle, sy Syncer) error {
	r := &syncRun{Service: s, fail: h.Fail, failed: h.Failures}
	var err error
	if err = h.Params(&r.p); err != nil {
		return err
	}
	held := 0
	defer func() {
		if sy.Held != nil && ctx.Err() == nil {
			sy.Held(r.p.Schedule, held)
		}
	}()
	if r.u, err = s.creator(h); err != nil {
		return err
	}
	// 先比完再动手：总数是准的，删多少也能先算清楚。
	if err := r.plan(ctx, sy.DB); err != nil {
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
	deleted, n := r.prune(ctx, sy)
	if err := ctx.Err(); err != nil {
		return err
	}
	held = n
	if h.Failures() == 0 {
		r.forget(sy.DB)
	}
	h.SetResult(syncResult(added, updated, deleted))
	return nil
}

// plan 比较两边，算出要建哪些目录、复制哪些文件、目标里多出来哪些。不动任何文件。
func (r *syncRun) plan(ctx context.Context, db *sql.DB) (err error) {
	r.last, r.seen = map[string]stamp{}, map[string]bool{}
	if r.exclude, err = ParseExcludes(r.p.Exclude); err != nil {
		return err
	}
	if err := r.Access.Decide(r.u, r.p.Dst, access.Write); err != nil {
		return err
	}
	if it, err := r.FS.Stat(ctx, r.p.Dst); err != nil {
		return fmt.Errorf("打不开目标目录：%w", err)
	} else if !it.IsDir {
		return errors.New("目标不是目录")
	}
	if err := r.load(db); err != nil {
		return err
	}
	return r.compare(ctx, "", true)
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
	byName, names := map[string]vfs.Item{}, map[string]bool{}
	for _, it := range have {
		byName[it.Name] = it
	}
	vfs.SortItems(items)
	for _, it := range items {
		sub := path.Join(rel, it.Name)
		if r.exclude.Match(sub, it.IsDir) {
			continue
		}
		names[foldName(it.Name)] = true
		old, there := byName[it.Name]
		if err := r.checkSource(r.u, path.Join(r.p.Src, sub), access.Copy); err != nil {
			r.fail(path.Join(r.p.Src, sub), err)
			continue
		}
		if there && old.IsDir != it.IsDir {
			r.fail(path.Join(r.p.Dst, sub), errors.New("目标里同名的一项，一边是文件，一边是目录"))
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
	if rel == "" {
		r.empty = len(names) == 0
	}
	vfs.SortItems(have)
	for _, it := range have {
		sub := path.Join(rel, it.Name)
		if it.Mount || it.Virtual || r.exclude.Match(sub, it.IsDir) { // 挂在目标里的别的存储不算多出来的
			continue
		}
		if !it.IsDir {
			r.have++
		}
		if !names[foldName(it.Name)] {
			r.extras = append(r.extras, extraOf(sub, it))
		}
	}
	return nil
}

func extraOf(rel string, it vfs.Item) syncExtra {
	if it.IsDir {
		return syncExtra{rel: rel, isDir: true}
	}
	return syncExtra{rel: rel, files: 1, bytes: it.Size}
}

func (r *syncRun) list(ctx context.Context, dir string) ([]vfs.Item, bool) {
	items, missing, err := r.FS.ListPartial(ctx, dir, true)
	if err == nil {
		err = missing
	}
	if err != nil && ctx.Err() == nil {
		r.fail(dir, err)
	}
	if r.looked != nil {
		r.looked(len(items))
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

// judge 数清楚要删多少，返回这次为什么不能删（空表示可以删）。只要有一点说不准，就一个都不删。
// held 大于 0 表示只是太多了，看过之后同意就能删；n 是要删几个文件。
func (r *syncRun) judge(ctx context.Context) (n, held int, why error) {
	if r.failed() > 0 {
		return 0, 0, errors.New("有内容没有同步成功，这次没有删目标里多出来的")
	}
	if r.empty {
		return 0, 0, errors.New("源目录是空的，这次没有删目标里多出来的")
	}
	if p := r.FS.BrokenUnder(r.p.Src); p != "" {
		return 0, 0, fmt.Errorf("源里的存储 %s 停用了或者连不上，这次没有删目标里多出来的", p)
	}
	total, list := r.have, []syncExtra{}
	for _, x := range r.extras {
		l, _, err := r.measure(ctx, x)
		if err != nil {
			return 0, 0, fmt.Errorf("数不清要删多少（%w），这次没有删目标里多出来的", err)
		}
		list = append(list, l...)
		for _, y := range l {
			n += max(1, y.files)
			if x.isDir {
				total += y.files
			}
		}
	}
	r.extras = list
	switch {
	case r.p.Approve != "" && r.p.Approve == r.digest():
	case n > r.p.MaxDelete:
		return n, n, fmt.Errorf("目标里多出来 %d 个文件，超过一次最多删 %d 个的上限，一个都没删，等你确认", n, r.p.MaxDelete)
	case n > smallDelete && n*2 > total:
		return n, n, fmt.Errorf("要删目标里的 %d 个文件，超过一半，一个都没删，等你确认", n)
	}
	return n, 0, nil
}

// smallDelete 以内的不按比例拦：几个文件的小目录，删两三个就过半了。
const smallDelete = 5

// measure 数一个多出来的目录里有多少。里面有排除的东西时，那些要留下，就改成一项一项地删旁边的；
// whole 报告它是不是可以整个删掉。
func (r *syncRun) measure(ctx context.Context, x syncExtra) (list []syncExtra, whole bool, err error) {
	if !x.isDir {
		return []syncExtra{x}, true, nil
	}
	items, missing, err := r.FS.ListPartial(ctx, path.Join(r.p.Dst, x.rel), true)
	if err == nil {
		err = missing
	}
	if err != nil {
		return nil, false, err
	}
	if r.looked != nil {
		r.looked(len(items))
	}
	whole = true
	vfs.SortItems(items)
	for _, it := range items {
		if it.Mount || it.Virtual {
			return nil, false, errors.New("里面挂着别的存储")
		}
		sub := path.Join(x.rel, it.Name)
		if r.exclude.Match(sub, it.IsDir) {
			whole = false
			continue
		}
		l, ok, err := r.measure(ctx, extraOf(sub, it))
		if err != nil {
			return nil, false, err
		}
		whole = whole && ok
		list = append(list, l...)
		for _, y := range l {
			x.files, x.bytes = x.files+y.files, x.bytes+y.bytes
		}
	}
	if whole {
		return []syncExtra{x}, true, nil
	}
	return list, false, nil
}

// digest 是要删的这一份清单的摘要：看过之后同意的是哪些，到时候就只能是哪些。
func (r *syncRun) digest() string {
	lines := make([]string, 0, len(r.extras))
	for _, x := range r.extras {
		lines = append(lines, fmt.Sprintf("%q %v %d %d", x.rel, x.isDir, x.files, x.bytes))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(r.p.Src + "\n" + r.p.Dst + "\n" + strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// deletable 报告目标里的 p 能不能删。
func (r *syncRun) deletable(p string) error {
	if err := r.Access.Decide(r.u, p, access.Delete); err != nil {
		return err
	}
	if !r.Access.Uniform(r.u, p) {
		return errors.New("这个目录下面有单独限制的子目录，不能整个删除")
	}
	if r.FS.DeleteMode(p) == vfs.DeleteForever {
		return errors.New("目标存储没有开回收站，不删")
	}
	return nil
}

// prune 把目标里多出来的移到回收站，返回移了几项，和停下来等人确认的有几个文件。
func (r *syncRun) prune(ctx context.Context, sy Syncer) (deleted, held int) {
	if !r.p.Mirror || len(r.extras) == 0 || ctx.Err() != nil {
		return 0, 0
	}
	_, held, why := r.judge(ctx)
	if ctx.Err() != nil {
		return 0, 0
	}
	if why != nil {
		r.fail(r.p.Dst, why)
		return 0, held
	}
	done := []string{}
	for _, x := range r.extras {
		if ctx.Err() != nil {
			break
		}
		p := path.Join(r.p.Dst, x.rel)
		err := r.deletable(p)
		if err == nil {
			err = sy.Remove(ctx, r.u, p)
		}
		if err != nil && !errors.Is(err, driver.ErrNotFound) {
			r.fail(p, err)
			continue
		}
		done = append(done, p)
	}
	if len(done) > 0 && sy.Removed != nil {
		sy.Removed(r.u, done)
	}
	return len(done), 0
}

// ---- 预演 ----

// previewItems 是预演时每一类最多列出多少条。
const previewItems = 200

// SyncPreview 是预演的结果：照现在的样子同步一次会做什么。
type SyncPreview struct {
	Add    SyncPart      `json:"add"`
	Update SyncPart      `json:"update"`
	Delete SyncPart      `json:"delete"`
	Dirs   int           `json:"dirs"`   // 要新建几个目录
	Failed int           `json:"failed"` // 有几项读不到或者不能写
	Errors []SyncProblem `json:"errors"`
	// Why 是这次不会删多出来的原因；Held 表示看过之后同意就能删，同意时交回 Digest。
	Why    string `json:"why"`
	Held   bool   `json:"held"`
	Digest string `json:"digest"`
}

// SyncPart 是一类改动。Items 只列前面一些，路径从同步的目录算起。
type SyncPart struct {
	Files int        `json:"files"`
	Bytes int64      `json:"bytes"`
	Items []SyncItem `json:"items"`
	More  int        `json:"more"` // 还有几条没有列出来
}

// SyncItem 是一条改动。
type SyncItem struct {
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Files int    `json:"files"`
	Size  int64  `json:"size"`
}

// SyncProblem 是读不到或者不能写的一项。
type SyncProblem struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

func (p *SyncPart) add(it SyncItem, visible func(string) bool, g string) {
	p.Files, p.Bytes = p.Files+it.Files, p.Bytes+it.Size
	if len(p.Items) < previewItems && visible(g) {
		p.Items = append(p.Items, it)
	} else {
		p.More++
	}
}

// PreviewSync 算出照 p 同步一次会做什么，不动任何文件。visible 报告能不能让看的人看到这个路径；
// looked 在每看过一批之后报告看了几项。
func (s *Service) PreviewSync(ctx context.Context, u *auth.User, p SyncParams, db *sql.DB, visible func(string) bool, looked func(int)) (SyncPreview, error) {
	out := SyncPreview{Errors: []SyncProblem{}}
	for _, part := range []*SyncPart{&out.Add, &out.Update, &out.Delete} {
		part.Items = []SyncItem{}
	}
	r := &syncRun{Service: s, u: u, p: p, looked: looked, failed: func() int { return out.Failed }}
	r.fail = func(p string, err error) {
		out.Failed++
		if len(out.Errors) < previewItems && visible(p) {
			out.Errors = append(out.Errors, SyncProblem{p, err.Error()})
		}
	}
	if err := r.plan(ctx, db); err != nil {
		return out, err
	}
	for _, rel := range r.dirs {
		if err := s.checkTarget(u, path.Join(p.Dst, rel), false); err != nil {
			r.fail(path.Join(p.Dst, rel), err)
			continue
		}
		out.Dirs++
	}
	for _, f := range r.files {
		if err := s.checkTarget(u, path.Join(p.Dst, f.rel), f.update); err != nil {
			r.fail(path.Join(p.Dst, f.rel), err)
			continue
		}
		part := &out.Add
		if f.update {
			part = &out.Update
		}
		part.add(SyncItem{Path: f.rel, Files: 1, Size: f.at.size}, visible, path.Join(p.Src, f.rel))
	}
	if p.Mirror && len(r.extras) > 0 {
		_, held, why := r.judge(ctx)
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if why != nil {
			out.Why = why.Error()
		}
		if out.Held = held > 0; out.Held || why == nil {
			out.Digest = r.digest()
			for _, x := range r.extras {
				g := path.Join(p.Dst, x.rel)
				if err := r.deletable(g); err != nil {
					r.fail(g, err)
					continue
				}
				out.Delete.add(SyncItem{x.rel, x.isDir, x.files, x.bytes}, visible, g)
			}
		}
	}
	return out, ctx.Err()
}
