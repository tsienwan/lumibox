// Package search 用 SQLite FTS5（trigram 分词，中文按子串匹配）给文件名建索引。
// 来源：管理员手动或定时提交的遍历任务；Lumibox 自己的写操作立即更新；浏览目录时顺带校正这一层。
// 查询结果由调用方用 access 过滤。
package search

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// KindIndex 是重建索引的任务类型。
const KindIndex = "index"

// Hit 是一条搜索结果。
type Hit struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

// IndexParams 是建索引任务的参数。
type IndexParams struct {
	V      int      `json:"v"`
	Paths  []string `json:"paths"`  // 要遍历的全局路径，空表示全部
	Ignore []string `json:"ignore"` // 跳过的路径前缀
	Depth  int      `json:"depth"`  // 最大深度，0 表示不限
}

// Index 是搜索索引。
type Index struct {
	db *sql.DB
	fs *vfs.Manager
}

// New 创建索引。
func New(db *sql.DB, fs *vfs.Manager) *Index { return &Index{db: db, fs: fs} }

// Register 注册建索引任务。
func (x *Index) Register(m *task.Manager) { m.Register(KindIndex, 1, x.run) }

// Count 返回索引里的条目数。
func (x *Index) Count() int64 {
	var n int64
	x.db.QueryRow(`SELECT COUNT(*) FROM search_nodes`).Scan(&n)
	return n
}

// Clear 清空索引。
func (x *Index) Clear() error {
	_, err := x.db.Exec(`DELETE FROM search_nodes`)
	return err
}

const (
	upsertSQL = `INSERT INTO search_nodes(path, parent, name, is_dir, size, mtime, indexed_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET is_dir = excluded.is_dir, size = excluded.size, mtime = excluded.mtime, indexed_at = excluded.indexed_at`
	removeSQL = `DELETE FROM search_nodes WHERE (path = ? OR (path > ? AND path < ?)) AND indexed_at <= ?`
)

// Upsert 记录或更新一项。
func (x *Index) Upsert(p string, isDir bool, size int64, mtime time.Time) {
	if o, ok := put(p, isDir, size, mtime); ok {
		x.db.Exec(upsertSQL, o.args()...)
	}
}

// Remove 删除一项及其下所有条目（删除、改名、移动之后调用）。
func (x *Index) Remove(p string) { x.db.Exec(removeSQL, gone(p, math.MaxInt64).args()...) }

// change 是对索引的一处改动：写入一项，或者删掉一项连同它下面的全部。
type change struct {
	path        string
	dir         int
	size, mtime int64
	remove      bool
	before      int64 // 只删这个时间（毫秒）之前写进索引的
}

func put(p string, isDir bool, size int64, mtime time.Time) (change, bool) {
	p = path.Clean("/" + p)
	return change{path: p, dir: b2i(isDir), size: size, mtime: mtime.Unix()}, p != "/"
}

func gone(p string, before int64) change {
	return change{path: path.Clean("/" + p), remove: true, before: before}
}

func (c change) args() []any {
	if c.remove {
		lo, hi := below(c.path)
		return []any{c.path, lo, hi, c.before}
	}
	return []any{c.path, path.Dir(c.path), path.Base(c.path), c.dir, c.size, c.mtime, time.Now().UnixMilli()}
}

// batchSize 是一个事务里最多写多少处改动：逐条提交时大部分时间花在提交上；一次太多又会长时间占着唯一的数据库连接。
const batchSize = 500

// apply 分批写入改动。
func (x *Index) apply(cs []change) error {
	for len(cs) > 0 {
		n := min(batchSize, len(cs))
		if err := x.applyBatch(cs[:n]); err != nil {
			return err
		}
		cs = cs[n:]
	}
	return nil
}

func (x *Index) applyBatch(cs []change) error {
	tx, err := x.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	up, err := tx.Prepare(upsertSQL)
	if err != nil {
		return err
	}
	rm, err := tx.Prepare(removeSQL)
	if err != nil {
		return err
	}
	for _, c := range cs {
		st := up
		if c.remove {
			st = rm
		}
		if _, err := st.Exec(c.args()...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// below 返回 p 下面所有路径所在的区间（不含两端）：以“p/”开头的字符串都排在“p/”和“p0”之间（0 紧跟在 / 后面）。
// 用区间比较能走路径的索引；按前缀截取比较要扫全表，而且 SQLite 按字符截取，含中文的路径长度对不上。
func below(p string) (lo, hi string) {
	p = strings.TrimSuffix(p, "/")
	return p + "/", p + "0"
}

// Has 报告索引里有没有这一项。
func (x *Index) Has(p string) bool {
	var one int
	return x.db.QueryRow(`SELECT 1 FROM search_nodes WHERE path = ?`, path.Clean("/"+p)).Scan(&one) == nil
}

// Under 按路径顺序分批取出 root 下面的所有条目（不含 root 自己）。每批读完才交给 fn，fn 里可以再查数据库。
func (x *Index) Under(ctx context.Context, root string, fn func([]Hit) error) error {
	last, hi := below(path.Clean("/" + root))
	for {
		hits, err := x.page(ctx, last, hi)
		if err != nil || len(hits) == 0 {
			return err
		}
		last = hits[len(hits)-1].Path
		if err := fn(hits); err != nil {
			return err
		}
	}
}

func (x *Index) page(ctx context.Context, lo, hi string) ([]Hit, error) {
	rs, err := x.db.QueryContext(ctx, `SELECT path, name, is_dir, size, mtime FROM search_nodes
		WHERE path > ? AND path < ? ORDER BY path LIMIT 2000`, lo, hi)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var hits []Hit
	for rs.Next() {
		var h Hit
		var d int
		if err := rs.Scan(&h.Path, &h.Name, &d, &h.Size, &h.MTime); err != nil {
			return nil, err
		}
		h.IsDir = d != 0
		hits = append(hits, h)
	}
	return hits, rs.Err()
}

// SyncDir 浏览目录时顺带校正：把这一层的条目替换成刚列出来的结果（只在索引里已有这个目录的记录时才做，避免把整棵树都塞进来）。
// listed 是开始列目录的时间：在那之后才写进索引的（刚传上来的文件）不会因为不在列表里就被删掉。
func (x *Index) SyncDir(dir string, items []vfs.Item, listed time.Time) {
	dir = path.Clean("/" + dir)
	var one int
	q, args := `SELECT 1 FROM search_nodes WHERE path = ?`, []any{dir}
	if dir == "/" {
		q, args = `SELECT 1 FROM search_nodes LIMIT 1`, nil
	}
	if x.db.QueryRow(q, args...).Scan(&one) != nil {
		return
	}
	if cs, err := x.diff(dir, items, true, listed); err == nil {
		x.apply(cs)
	}
}

// diff 比较目录 dir 这一层的列表和索引里的条目，返回要做的改动：新的和变了的写进去；
// complete 表示列表是完整的，这时不在列表里的连同它下面的一起删掉。没变的不写，重复建索引时基本只有读。
func (x *Index) diff(dir string, items []vfs.Item, complete bool, listed time.Time) ([]change, error) {
	rs, err := x.db.Query(`SELECT name, is_dir, size, mtime FROM search_nodes WHERE parent = ?`, dir)
	if err != nil {
		return nil, err
	}
	old := map[string]change{}
	for rs.Next() {
		var n string
		var c change
		if err := rs.Scan(&n, &c.dir, &c.size, &c.mtime); err != nil {
			rs.Close()
			return nil, err
		}
		c.path = path.Join(dir, n)
		old[n] = c
	}
	rs.Close()
	var out []change
	for _, it := range items {
		c, ok := put(path.Join(dir, it.Name), it.IsDir, it.Size, it.ModTime)
		if ok && old[it.Name] != c {
			out = append(out, c)
		}
		delete(old, it.Name)
	}
	if complete {
		for _, c := range old {
			out = append(out, gone(c.path, listed.UnixMilli()))
		}
	}
	return out, rs.Err()
}

// Search 按名字搜索。scope 是全局路径前缀（只返回它下面的结果）；少于 3 个字的关键词退化成 LIKE。
func (x *Index) Search(ctx context.Context, q, scope string, limit int, visible func(p string) bool) ([]Hit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, errors.New("请输入关键词")
	}
	scope = path.Clean("/" + scope)
	lo, hi := below(scope)
	var rs *sql.Rows
	var err error
	if len([]rune(q)) >= 3 {
		rs, err = x.db.QueryContext(ctx, `SELECT n.path, n.name, n.is_dir, n.size, n.mtime FROM search_fts f JOIN search_nodes n ON n.id = f.rowid
			WHERE search_fts MATCH ? AND (n.path = ? OR (n.path > ? AND n.path < ?)) ORDER BY n.is_dir DESC, length(n.name) LIMIT 5000`,
			`"`+strings.ReplaceAll(q, `"`, `""`)+`"`, scope, lo, hi)
	} else {
		rs, err = x.db.QueryContext(ctx, `SELECT path, name, is_dir, size, mtime FROM search_nodes
			WHERE name LIKE ? ESCAPE '\' AND (path = ? OR (path > ? AND path < ?)) ORDER BY is_dir DESC, length(name) LIMIT 5000`,
			"%"+likeEscape(q)+"%", scope, lo, hi)
	}
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Hit{}
	for rs.Next() && len(out) < limit {
		var h Hit
		var d int
		rs.Scan(&h.Path, &h.Name, &d, &h.Size, &h.MTime)
		h.IsDir = d != 0
		if visible(h.Path) {
			out = append(out, h)
		}
	}
	return out, nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// AddTree 把目录 root 连同下面的内容写进索引（整个目录从回收站恢复之后调用）。中途出错就到此为止，靠重建索引补齐。
func (x *Index) AddTree(ctx context.Context, root string) error {
	it, err := x.fs.Stat(ctx, root)
	if err != nil {
		return err
	}
	x.Upsert(root, it.IsDir, it.Size, it.ModTime)
	if !it.IsDir {
		return nil
	}
	start := time.Now()
	return x.fs.WalkDirs(ctx, root, func(dir string, items []vfs.Item, listErr error) ([]vfs.Item, error) {
		cs, err := x.diff(dir, items, listErr == nil, start)
		if err != nil {
			return nil, err
		}
		return items, x.apply(cs)
	})
}

// run 执行建索引任务：逐个目录和索引对账。某个存储或子目录列不出来时记进任务的失败项、接着走别的，
// 它原来的条目留着不动——存储只是暂时连不上，不该让它的文件从搜索里消失。
func (x *Index) run(ctx context.Context, h *task.Handle) error {
	var p IndexParams
	if err := h.Params(&p); err != nil {
		return err
	}
	roots := p.Paths
	if len(roots) == 0 {
		roots = []string{"/"}
	}
	for i, ig := range p.Ignore {
		p.Ignore[i] = path.Clean("/" + ig)
	}
	for _, root := range roots {
		root = path.Clean("/" + root)
		skip := func(cur string) bool {
			for _, ig := range p.Ignore {
				if under(cur, ig) {
					return true
				}
			}
			return p.Depth > 0 && strings.Count(strings.TrimPrefix(cur, root), "/") > p.Depth
		}
		it, err := x.fs.Stat(ctx, root)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			h.Fail(root, err)
			continue
		}
		if skip(root) {
			continue
		}
		x.Upsert(root, it.IsDir, it.Size, it.ModTime)
		h.AddDone(1, 0)
		if !it.IsDir {
			continue
		}
		start := time.Now()
		var failed []string  // 列不出来的目录：它们下面的旧条目不能清
		var pending []change // 攒够一批再写
		err = x.fs.WalkDirs(ctx, root, func(dir string, items []vfs.Item, listErr error) ([]vfs.Item, error) {
			kept := items[:0]
			for _, it := range items {
				if !skip(path.Join(dir, it.Name)) {
					kept = append(kept, it)
				}
			}
			if listErr != nil {
				failed = append(failed, dir)
				h.Fail(dir, listErr)
			}
			cs, err := x.diff(dir, kept, listErr == nil, start)
			if err != nil {
				return nil, err
			}
			if pending = append(pending, cs...); len(pending) >= batchSize {
				if err := x.apply(pending); err != nil {
					return nil, err
				}
				pending = pending[:0]
			}
			h.AddDone(int64(len(kept)), 0)
			return kept, nil
		})
		if err != nil {
			return err
		}
		if err := x.apply(pending); err != nil {
			return err
		}
		x.dropOrphans(root, failed)
	}
	return nil
}

// dropOrphans 清掉 root 下面上级目录不在索引里的条目。单独更新过的文件（上传、改名之后）可能没有上级目录的记录，
// 上级目录后来没了的话，逐层对账碰不到它们。failed 里的目录下面不清。
func (x *Index) dropOrphans(root string, failed []string) {
	lo, hi := below(root)
	rs, err := x.db.Query(`SELECT path FROM search_nodes n WHERE path > ? AND path < ? AND parent <> ? AND parent <> '/'
		AND NOT EXISTS (SELECT 1 FROM search_nodes p WHERE p.path = n.parent)`, lo, hi, root)
	if err != nil {
		return
	}
	var orphans []change
	for rs.Next() {
		var p string
		rs.Scan(&p)
		if !underAny(p, failed) {
			orphans = append(orphans, gone(p, math.MaxInt64))
		}
	}
	rs.Close()
	x.apply(orphans)
}

// under 报告 p 是不是 dir 或者在它里面。
func under(p, dir string) bool {
	return dir == "/" || p == dir || strings.HasPrefix(p, dir+"/")
}

func underAny(p string, dirs []string) bool {
	for _, d := range dirs {
		if under(p, d) {
			return true
		}
	}
	return false
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
