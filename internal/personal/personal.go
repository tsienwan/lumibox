// Package personal 存每个人自己的东西：收藏、最近、看到哪里了，这类只给本人看、不影响别人的记录。
//
// 这里存的都是全局路径，不判定权限：能不能看到由网关用 access 现算（见 gateway 的 look）。
// 文件在 Lumibox 里改名、移动之后，记录由 Moved 跟着改。
package personal

import (
	"database/sql"
	"errors"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tsienwan/lumibox/internal/vfs"
)

// MaxFavorites 是每个人最多收藏多少项。
const MaxFavorites = 200

// ErrTooMany 表示收藏满了。
var ErrTooMany = errors.New("最多收藏 200 项，先去掉一些不用的")

// Store 读写个人记录。
type Store struct {
	db       *sql.DB
	mu       sync.Mutex
	checking bool         // 正在核对收藏还在不在（见 Check）
	lastAt   atomic.Int64 // 最近一条记录的时间（见 tick）
}

// New 创建个人记录。
func New(db *sql.DB) *Store { return &Store{db: db} }

// Favorite 是一项收藏。
type Favorite struct {
	ID        int64
	Path      string // 全局路径
	Shown     string // 上一次给本人看时的路径（本人看到的样子）；现在没权限看了，就只显示这个
	IsDir     bool
	Missing   bool  // 上一次核对时已经不在了
	CheckedAt int64 // 上一次核对的时间
}

// Favorites 按本人排的顺序返回收藏。
func (s *Store) Favorites(uid int64) ([]Favorite, error) {
	rs, err := s.db.Query(`SELECT id, path, shown, is_dir, missing, checked_at FROM favorites WHERE user_id = ? ORDER BY pos, id`, uid)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Favorite{}
	for rs.Next() {
		var f Favorite
		if err := rs.Scan(&f.ID, &f.Path, &f.Shown, &f.IsDir, &f.Missing, &f.CheckedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rs.Err()
}

// AddFavorites 把几项加到最后面；已经收藏的不动。
func (s *Store) AddFavorites(uid int64, fs []Favorite) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, f := range fs {
		if _, err := tx.Exec(`INSERT INTO favorites(user_id, path, parent, is_dir, shown, pos, checked_at)
			VALUES (?, ?, ?, ?, ?, (SELECT COALESCE(MAX(pos), 0) + 1 FROM favorites WHERE user_id = ?), ?)
			ON CONFLICT(user_id, path) DO UPDATE SET is_dir = excluded.is_dir, missing = 0, checked_at = excluded.checked_at`,
			uid, f.Path, path.Dir(f.Path), f.IsDir, f.Shown, uid, now); err != nil {
			return err
		}
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM favorites WHERE user_id = ?`, uid).Scan(&n); err != nil {
		return err
	}
	if n > MaxFavorites {
		return ErrTooMany
	}
	return tx.Commit()
}

// RemoveFavorites 去掉几项收藏；不是本人的、已经没有的不算错。
func (s *Store) RemoveFavorites(uid int64, ids []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec(`DELETE FROM favorites WHERE id = ? AND user_id = ?`, id, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// OrderFavorites 按 ids 的顺序重排；没提到的（别的页面刚加的）排在后面，先后不变。
func (s *Store) OrderFavorites(uid int64, ids []int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE favorites SET pos = pos + ? WHERE user_id = ?`, len(ids), uid); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE favorites SET pos = ? WHERE id = ? AND user_id = ?`, i, id, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetShown 记下给本人看到的路径。
func (s *Store) SetShown(id int64, shown string) error {
	_, err := s.db.Exec(`UPDATE favorites SET shown = ? WHERE id = ?`, shown, id)
	return err
}

// under 是“p 自己和它下面的内容”的条件；用区间而不是 LIKE，能走索引，名字里的 % 和 _ 也不用转义。
const under = `(path = ? OR (path > ? AND path < ?))`

func underArgs(p string) []any {
	p = trimSlash(p)
	return []any{p, p + "/", p + "0"} // '0' 是 '/' 的下一个字符
}

func inside(root, p string) bool {
	return p == root || strings.HasPrefix(p, trimSlash(root)+"/")
}

// Moved 在 from（连同下面的内容）变成 to 之后，让记录跟着改。except 是挂在 from 下面的其他存储，它们没有动。
func (s *Store) Moved(from, to string, except []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := each(func(table string) error { return move(tx, table, from, to, except) }); err != nil {
		return err
	}
	return tx.Commit()
}

func move(tx *sql.Tx, table, from, to string, except []string) error {
	rs, err := tx.Query(`SELECT DISTINCT path FROM `+table+` WHERE `+under, underArgs(from)...)
	if err != nil {
		return err
	}
	var paths []string
	for rs.Next() {
		var p string
		if err := rs.Scan(&p); err != nil {
			rs.Close()
			return err
		}
		paths = append(paths, p)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return err
	}
next:
	for _, p := range paths {
		for _, x := range except {
			if inside(x, p) {
				continue next
			}
		}
		np := path.Join(to, strings.TrimPrefix(p, trimSlash(from)))
		// 目标原来有记录的（覆盖掉的文件），以搬过去的为准。
		if _, err := tx.Exec(`UPDATE OR REPLACE `+table+` SET path = ?, parent = ?, missing = 0 WHERE path = ?`, np, path.Dir(np), p); err != nil {
			return err
		}
	}
	return nil
}

// Gone 记下 p（连同下面的内容）不在了，Back 记下它又回来了（从回收站恢复；收藏下次再核对一遍）。
func (s *Store) Gone(p string) error {
	return each(func(table string) error {
		_, err := s.db.Exec(`UPDATE `+table+` SET missing = 1`+touched(table)+` WHERE `+under, underArgs(p)...)
		return err
	})
}

// Back 见 Gone。
func (s *Store) Back(p string) error {
	return each(func(table string) error {
		also := ""
		if table == "favorites" {
			also = ", checked_at = 0"
		}
		_, err := s.db.Exec(`UPDATE `+table+` SET missing = 0`+also+` WHERE missing = 1 AND `+under, underArgs(p)...)
		return err
	})
}

// Listed 在列出目录 dir 的完整内容之后，顺便更新它自己和里面那些有记录的还在不在。
func (s *Store) Listed(dir string, items []vfs.Item) error {
	return each(func(table string) error { return s.listed(table, dir, items) })
}

func (s *Store) listed(table, dir string, items []vfs.Item) error {
	rs, err := s.db.Query(`SELECT DISTINCT path, missing FROM `+table+` WHERE parent = ? OR (path = ? AND missing = 1)`, dir, dir)
	if err != nil {
		return err
	}
	have := map[string]bool{} // 路径 → 记着的“不在了”
	for rs.Next() {
		var p string
		var missing bool
		if err := rs.Scan(&p, &missing); err != nil {
			rs.Close()
			return err
		}
		have[p] = missing
	}
	rs.Close()
	if err := rs.Err(); err != nil || len(have) == 0 {
		return err
	}
	names := make(map[string]bool, len(have))
	for _, it := range items {
		if _, ok := have[path.Join(dir, it.Name)]; ok {
			names[it.Name] = true
		}
	}
	for p, was := range have {
		if gone := p != dir && !names[path.Base(p)]; gone != was {
			if err := s.setMissing(table, p, gone); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) setMissing(table, p string, gone bool) error {
	_, err := s.db.Exec(`UPDATE `+table+` SET missing = ?`+touched(table)+` WHERE path = ?`, gone, p)
	return err
}

// 多久核对一次收藏还在不在：平时一天一次，已经不在的一小时一次（可能又挂回来了）。
const (
	checkEvery     = 24 * time.Hour
	checkGoneEvery = time.Hour
	checkGap       = 500 * time.Millisecond // 两项之间歇一下，网盘接口有频率限制
)

// Check 在后台核对很久没核对过的收藏。只在有人打开页面、读收藏时才调用；同一时间只跑一个。
// stat 返回这个路径还在不在；ok 为 false 表示查不出来（存储掉线等），保持原样，下次再查。
func (s *Store) Check(fs []Favorite, stat func(p string) (exists, ok bool)) {
	now := time.Now()
	var due []string
	for _, f := range fs {
		every := checkEvery
		if f.Missing {
			every = checkGoneEvery
		}
		if now.Sub(time.Unix(f.CheckedAt, 0)) > every {
			due = append(due, f.Path)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(due) == 0 || s.checking {
		return
	}
	s.checking = true
	go func() {
		defer func() {
			s.mu.Lock()
			s.checking = false
			s.mu.Unlock()
		}()
		for i, p := range due {
			if i > 0 {
				time.Sleep(checkGap)
			}
			if exists, ok := stat(p); ok {
				s.setMissing("favorites", p, !exists)
			} else {
				// 查不出来也记下时间，免得存储掉线时每次打开页面都去试。
				s.db.Exec(`UPDATE favorites SET checked_at = ? WHERE path = ?`, time.Now().Unix(), p)
			}
		}
	}()
}
