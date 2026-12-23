package search

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Exts 是每一类文件的扩展名，和页面上的图标用同一张表（web/src/fileicon.tsx，测试会核对）。
var Exts = map[string][]string{
	"image":   {"jpg", "jpeg", "png", "gif", "webp", "bmp", "svg", "heic", "heif", "avif", "tif", "tiff", "ico"},
	"video":   {"mp4", "mkv", "mov", "avi", "webm", "flv", "m4v", "ts", "m2ts", "wmv", "m3u8", "rmvb"},
	"audio":   {"mp3", "flac", "wav", "aac", "m4a", "ogg", "opus", "ape", "wma"},
	"doc":     {"pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "md", "rtf", "odt", "csv"},
	"book":    {"epub", "cbz", "cbr", "cb7", "cbt", "mobi", "azw3"},
	"archive": {"zip", "rar", "7z", "tar", "gz", "bz2", "xz", "zst", "iso", "tgz"},
}

// 另外两类：文件夹，以及不在上面表里的文件。
const (
	KindDir   = "dir"
	KindOther = "other"
)

// Sorts 是能用的排序；空表示按相关度。时间和大小都是从大到小。
var Sorts = []string{"", "time", "size", "name"}

// Query 是一次搜索的条件。关键词可以不给，但至少要有一个别的条件。
type Query struct {
	Text    string
	Scope   string   // 全局路径，只返回它下面的（不含它自己）
	Kinds   []string // Exts 里的类、KindDir、KindOther；空表示不限
	MinSize int64    // 字节；给了大小条件就不返回文件夹
	MaxSize int64    // 不含；0 表示不限
	After   int64    // 修改时间（秒），含
	Before  int64    // 不含；0 表示不限
	Sort    string
	Limit   int
}

// ErrNoQuery 表示既没有关键词也没有别的条件。
var ErrNoQuery = errors.New("请输入关键词")

// ErrBadQuery 表示条件写错了。
var ErrBadQuery = errors.New("搜索条件不对")

// extSQL 取出小写的扩展名：去掉末尾不是点的字符，剩下的长度就是最后一个点的位置。没有点的是空。
const extSQL = `CASE WHEN instr(n.name, '.') > 0 THEN lower(substr(n.name, length(rtrim(n.name, replace(n.name, '.', ''))) + 1)) ELSE '' END`

func (q Query) build() (string, []any, error) {
	text := strings.TrimSpace(q.Text)
	if text == "" && len(q.Kinds) == 0 && q.MinSize <= 0 && q.MaxSize <= 0 && q.After <= 0 && q.Before <= 0 {
		return "", nil, ErrNoQuery
	}
	if !slices.Contains(Sorts, q.Sort) || q.MinSize < 0 || q.MaxSize < 0 || q.After < 0 || q.Before < 0 {
		return "", nil, ErrBadQuery
	}
	var args []any
	from, where := `search_nodes n`, []string{}
	add := func(cond string, a ...any) { where, args = append(where, cond), append(args, a...) }
	if len([]rune(text)) >= 3 {
		from = `search_fts f JOIN search_nodes n ON n.id = f.rowid`
		add(`search_fts MATCH ?`, `"`+strings.ReplaceAll(text, `"`, `""`)+`"`)
	} else if text != "" {
		add(`n.name LIKE ? ESCAPE '\'`, "%"+likeEscape(text)+"%")
	}
	if scope := path.Clean("/" + q.Scope); scope != "/" {
		lo, hi := below(scope)
		add(`n.path > ? AND n.path < ?`, lo, hi)
	}
	if len(q.Kinds) > 0 {
		var any []string
		for _, k := range q.Kinds {
			if k == KindDir {
				any = append(any, `n.is_dir = 1`)
				continue
			}
			not, list := "", Exts[k]
			if k == KindOther {
				not = "NOT "
				for _, l := range Exts {
					list = append(list, l...)
				}
			}
			if list == nil {
				return "", nil, ErrBadQuery
			}
			any = append(any, `(n.is_dir = 0 AND `+extSQL+` `+not+`IN ('`+strings.Join(list, `','`)+`'))`)
		}
		add(`(` + strings.Join(any, ` OR `) + `)`)
	}
	if q.MinSize > 0 {
		add(`n.is_dir = 0 AND n.size >= ?`, q.MinSize)
	}
	if q.MaxSize > 0 {
		add(`n.is_dir = 0 AND n.size < ?`, q.MaxSize)
	}
	if q.After > 0 {
		add(`n.mtime >= ?`, q.After)
	}
	if q.Before > 0 {
		add(`n.mtime < ? AND n.mtime > 0`, q.Before) // 网盘没给时间的不算“很久以前”
	}
	order := ""
	switch {
	case q.Sort == "size":
		order = `n.is_dir, n.size DESC, n.path`
	case q.Sort == "name":
		order = `n.name COLLATE NOCASE, n.path`
	case q.Sort == "time" || text == "":
		order = `n.mtime DESC, n.path`
	default:
		// 名字以关键词开头的在前，其次是文件夹，再是名字短的。
		order = `n.name LIKE ? ESCAPE '\' DESC, n.is_dir DESC, length(n.name), n.path`
		args = append(args, likeEscape(text)+"%")
	}
	cond := ""
	if len(where) > 0 {
		cond = ` WHERE ` + strings.Join(where, ` AND `)
	}
	return `SELECT n.path, n.name, n.is_dir, n.size, n.mtime FROM ` + from + cond + ` ORDER BY ` + order + ` LIMIT 5000`, args, nil
}

// Find 按条件搜索，只返回 visible 放行的；more 表示还有没列出来的。
func (x *Index) Find(ctx context.Context, q Query, visible func(p string) bool) (hits []Hit, more bool, err error) {
	query, args, err := q.build()
	if err != nil {
		return nil, false, err
	}
	rs, err := x.ro.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rs.Close()
	hits = []Hit{}
	for rs.Next() {
		var h Hit
		if err := rs.Scan(&h.Path, &h.Name, &h.IsDir, &h.Size, &h.MTime); err != nil {
			return nil, false, err
		}
		if !visible(h.Path) {
			continue
		}
		if len(hits) == q.Limit {
			return hits, true, nil
		}
		hits = append(hits, h)
	}
	return hits, false, rs.Err()
}

// Moved 在 from（连同下面的内容）变成 to 之后直接改索引里的路径，不用再去查存储。except 是挂在 from 下面的其他存储，它们没有动。
func (x *Index) Moved(from, to string, except []string) error {
	tx, err := x.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lo, hi := below(from)
	where, args := `path > ? AND path < ?`, []any{lo, hi}
	for _, e := range except {
		elo, ehi := below(e)
		where, args = where+` AND NOT (path = ? OR (path > ? AND path < ?))`, append(args, e, elo, ehi)
	}
	n := utf8.RuneCountInString(from) + 1 // SQLite 的 substr 按字符数，从 1 开始
	now := time.Now().UnixMilli()
	// 目标原来有的（被覆盖的文件），以搬过去的为准。先删掉：用 REPLACE 的话全文索引收不到删除。
	if _, err := tx.Exec(`DELETE FROM search_nodes WHERE EXISTS (SELECT 1 FROM search_nodes WHERE path = ?) AND path = ?`, from, to); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM search_nodes WHERE path IN (SELECT ? || substr(path, ?) FROM search_nodes WHERE `+where+`)`, append([]any{to, n}, args...)...); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE search_nodes SET path = ?, parent = ?, name = ?, indexed_at = ? WHERE path = ?`, to, path.Dir(to), path.Base(to), now, from); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE search_nodes SET path = ? || substr(path, ?), parent = ? || substr(parent, ?), indexed_at = ? WHERE `+where,
		append([]any{to, n, to, n, now}, args...)...); err != nil {
		return err
	}
	return tx.Commit()
}
