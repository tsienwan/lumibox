// Package search 用 SQLite FTS5（trigram 分词，中文按子串匹配）给文件名建索引。
// 来源：后台定时或手动遍历；Lumibox 自己的写操作立即更新；浏览目录时顺带校正这一层。
// 查询结果由调用方用 access 过滤。
package search

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strconv"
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

func (x *Index) run(ctx context.Context, h *task.Handle) error {
	var p IndexParams
	if err := h.Params(&p); err != nil {
		return err
	}
	roots := p.Paths
	if len(roots) == 0 {
		roots = []string{"/"}
	}
	start := time.Now().Unix()
	var n int64
	for _, root := range roots {
		root = path.Clean("/" + root)
		err := x.fs.Walk(ctx, root, func(cur string, it vfs.Item) error {
			for _, ig := range p.Ignore {
				ig = path.Clean("/" + ig)
				if cur == ig || strings.HasPrefix(cur, ig+"/") {
					return vfs.ErrSkipDir
				}
			}
			if p.Depth > 0 && strings.Count(strings.TrimPrefix(cur, root), "/") > p.Depth {
				return vfs.ErrSkipDir
			}
			x.Upsert(cur, it.IsDir, it.Size, it.ModTime)
			n++
			h.AddDone(1, 0)
			if n%500 == 0 {
				h.SaveCheckpoint(strconv.FormatInt(n, 10))
			}
			return nil
		})
		if err != nil && ctx.Err() != nil {
			return err
		}
		if err != nil {
			h.Fail(root, err)
			continue
		}
		// 这次遍历没碰到的旧条目说明已经不存在了。
		x.db.Exec(`DELETE FROM search_nodes WHERE (path = ? OR substr(path, 1, ?) = ?) AND indexed_at < ?`, root, len(root)+1, strings.TrimSuffix(root, "/")+"/", start)
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
