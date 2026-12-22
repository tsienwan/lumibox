// Package search 用 SQLite FTS5（trigram 分词，中文按子串匹配）给文件名建索引。
// 来源：管理员手动提交的遍历任务；Lumibox 自己的写操作立即更新；浏览目录时顺带校正这一层。
// 查询结果由调用方用 access 过滤。
package search

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
	"sync"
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
	mu sync.Mutex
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

// Upsert 记录或更新一项。
func (x *Index) Upsert(p string, isDir bool, size int64, mtime time.Time) {
	p = path.Clean("/" + p)
	if p == "/" {
		return
	}
	x.db.Exec(`INSERT INTO search_nodes(path, parent, name, is_dir, size, mtime, indexed_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET is_dir = excluded.is_dir, size = excluded.size, mtime = excluded.mtime, indexed_at = excluded.indexed_at`,
		p, path.Dir(p), path.Base(p), b2i(isDir), size, mtime.Unix(), time.Now().Unix())
}

// Remove 删除一项及其下所有条目（删除、改名、移动之后调用）。
func (x *Index) Remove(p string) {
	p = path.Clean("/" + p)
	lo, hi := below(p)
	x.db.Exec(`DELETE FROM search_nodes WHERE path = ? OR (path > ? AND path < ?)`, p, lo, hi)
}

// below 返回 p 下面所有路径所在的区间（不含两端）：以“p/”开头的字符串都排在“p/”和“p0”之间（0 紧跟在 / 后面）。
// 用区间比较能走路径的索引；按前缀截取比较要扫全表，而且 SQLite 按字符截取，含中文的路径长度对不上。
func below(p string) (lo, hi string) {
	p = strings.TrimSuffix(p, "/")
	return p + "/", p + "0"
}

// SyncDir 浏览目录时顺带校正：把这一层的条目替换成刚列出来的结果（只在索引里已有这个目录的记录时才做，避免把整棵树都塞进来）。
func (x *Index) SyncDir(dir string, items []vfs.Item) {
	dir = path.Clean("/" + dir)
	var one int
	if dir != "/" && x.db.QueryRow(`SELECT 1 FROM search_nodes WHERE path = ?`, dir).Scan(&one) != nil {
		return
	}
	if dir == "/" && x.Count() == 0 {
		return
	}
	x.replaceDir(dir, items)
}

// replaceDir 把目录 dir 这一层的条目换成 items：新的加上，变了的更新，不在里面的连同它下面的一起删掉。
func (x *Index) replaceDir(dir string, items []vfs.Item) {
	x.mu.Lock()
	defer x.mu.Unlock()
	names := map[string]bool{}
	for _, it := range items {
		names[it.Name] = true
		x.Upsert(path.Join(dir, it.Name), it.IsDir, it.Size, it.ModTime)
	}
	rs, err := x.db.Query(`SELECT name FROM search_nodes WHERE parent = ?`, dir)
	if err != nil {
		return
	}
	var gone []string
	for rs.Next() {
		var n string
		rs.Scan(&n)
		if !names[n] {
			gone = append(gone, n)
		}
	}
	rs.Close()
	for _, n := range gone {
		x.Remove(path.Join(dir, n))
	}
}

// Search 按名字搜索。scope 是全局路径前缀（只返回它下面的结果）；少于 3 个字的关键词退化成 LIKE。
func (x *Index) Search(ctx context.Context, q, scope string, limit int, visible func(p string) bool) ([]Hit, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, errors.New("请输入关键词")
	}
	scope = path.Clean("/" + scope)
	var rs *sql.Rows
	var err error
	if len([]rune(q)) >= 3 {
		rs, err = x.db.QueryContext(ctx, `SELECT n.path, n.name, n.is_dir, n.size, n.mtime FROM search_fts f JOIN search_nodes n ON n.id = f.rowid
			WHERE search_fts MATCH ? ORDER BY n.is_dir DESC, length(n.name) LIMIT 5000`, `"`+strings.ReplaceAll(q, `"`, `""`)+`"`)
	} else {
		rs, err = x.db.QueryContext(ctx, `SELECT path, name, is_dir, size, mtime FROM search_nodes WHERE name LIKE ? ESCAPE '\' ORDER BY is_dir DESC, length(name) LIMIT 5000`,
			"%"+likeEscape(q)+"%")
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
		if scope != "/" && h.Path != scope && !strings.HasPrefix(h.Path, scope+"/") {
			continue
		}
		if visible(h.Path) {
			out = append(out, h)
		}
	}
	return out, nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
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
		var failed []string // 列不出来的目录：它们下面的旧条目不能清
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
				for _, it := range kept {
					x.Upsert(path.Join(dir, it.Name), it.IsDir, it.Size, it.ModTime)
				}
			} else {
				x.replaceDir(dir, kept)
			}
			h.AddDone(int64(len(kept)), 0)
			return kept, nil
		})
		if err != nil {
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
	var gone []string
	for rs.Next() {
		var p string
		rs.Scan(&p)
		if !underAny(p, failed) {
			gone = append(gone, p)
		}
	}
	rs.Close()
	for _, p := range gone {
		x.Remove(p)
	}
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
