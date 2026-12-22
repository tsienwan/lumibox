// Package versions 是历史版本：覆盖文件时，旧的那份移进存储的回收站目录（见 vfs/replace.go），
// 这里记下每一份属于哪个文件、什么时候被换下来的，用来列出、换回和过期清理。
//
// 记录按文件真正所在的存储和存储内路径存（别名已经解开）。能不能看、能不能换回由调用方按文件现在的路径判定。
package versions

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/trash"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// ErrNotFound 表示没有这个版本（已经换回、清理，或者不属于这个文件）。
var ErrNotFound = errors.New("没有这个历史版本，可能已经清理掉了")

// Version 是一个文件的一份旧内容。
type Version struct {
	ID      int64 `json:"id"`
	Size    int64 `json:"size"`
	ModTime int64 `json:"mtime"` // 这份内容自己的修改时间
	At      int64 `json:"at"`    // 什么时候被换下来的

	loc   int64
	path  string
	token string
	name  string // 当时的文件名，文件后来可能改过名
}

// 一条记录的状态。
const (
	pending = 0 // 正在换：旧文件可能在原处，也可能已经移走
	kept    = 1
	dropped = 2 // 不要了，等着从存储里删掉
)

// Store 管理历史版本，实现 vfs.Keeper。
type Store struct {
	db  *sql.DB
	fs  *vfs.Manager
	log *slog.Logger
	// Policy 返回每个文件留几份、留多久。
	Policy func() settings.Versions

	started int64
	kick    chan struct{}
}

// New 创建历史版本。
func New(db *sql.DB, fs *vfs.Manager, log *slog.Logger) *Store {
	return &Store{db: db, fs: fs, log: log, Policy: settings.DefaultVersions, started: time.Now().Unix(), kick: make(chan struct{}, 1)}
}

// Enabled 实现 vfs.Keeper。
func (s *Store) Enabled() bool { return s.Policy().Count > 0 }

// Keep 实现 vfs.Keeper。先记下来再移：中途被杀掉时，靠这条记录把旧文件放回去（见 settle）。
func (s *Store) Keep(id int64, inner string, old vfs.Item) (string, error) {
	token := trash.VersionPrefix + trash.NewToken(id)
	_, err := s.db.Exec(`INSERT INTO versions(loc_id, path, token, name, size, mtime, at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, inner, token, path.Base(inner), old.Size, max(0, old.ModTime.Unix()), time.Now().Unix())
	return token, err
}

// Done 实现 vfs.Keeper。
func (s *Store) Done(token string, ok bool) {
	if !ok {
		s.exec(`DELETE FROM versions WHERE token = ?`, token)
		return
	}
	s.exec(`UPDATE versions SET state = ? WHERE token = ?`, kept, token)
	// 超过份数的，最早的先不要。
	n := s.exec(`UPDATE versions SET state = ? WHERE state = ? AND id IN (
		SELECT o.id FROM versions o JOIN versions n ON n.token = ? AND o.loc_id = n.loc_id AND o.path = n.path
		WHERE o.state = ? ORDER BY o.id DESC LIMIT -1 OFFSET ?)`, dropped, kept, token, kept, max(1, s.Policy().Count))
	if n > 0 {
		s.wake()
	}
}

// under 是“这个路径自己，或者在它下面”的条件，参数是 loc、p、p/、p0（'0' 紧跟在 '/' 后面，区间能用上索引）。
const under = `loc_id = ? AND (path = ? OR (path > ? AND path < ?))`

func underArgs(id int64, p string) []any { return []any{id, p, p + "/", p + "0"} }

// Moved 实现 vfs.Keeper。
func (s *Store) Moved(id int64, from, to string) {
	// substr 按字符数算，不能用 Go 里的字节数。
	s.exec(`UPDATE versions SET path = ? || substr(path, length(?) + 1) WHERE `+under, append([]any{to, from}, underArgs(id, from)...)...)
}

// Gone 实现 vfs.Keeper。
func (s *Store) Gone(id int64, inner string) {
	if s.exec(`UPDATE versions SET state = ? WHERE state = ? AND `+under, append([]any{dropped, kept}, underArgs(id, inner)...)...) > 0 {
		s.wake()
	}
}

// Purged 在回收站里的一项彻底删除之后调用：原处已经没有文件时，它的旧版本也不留了。
func (s *Store) Purged(ctx context.Context, p string) {
	id, inner, err := s.fs.Home(p)
	if err != nil {
		return
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM versions WHERE state = ? AND `+under, append([]any{kept}, underArgs(id, inner)...)...).Scan(&n)
	if n == 0 {
		return
	}
	if _, err := s.fs.Stat(ctx, p); errors.Is(err, driver.ErrNotFound) {
		s.Gone(id, inner)
	}
}

func (s *Store) exec(q string, args ...any) int64 {
	res, err := s.db.Exec(q, args...)
	if err != nil {
		s.log.Warn("更新历史版本的记录失败", "err", err)
		return 0
	}
	n, _ := res.RowsAffected()
	return n
}

const cols = `id, size, mtime, at, loc_id, path, token, name`

func (s *Store) query(where string, args ...any) ([]Version, error) {
	rs, err := s.db.Query(`SELECT `+cols+` FROM versions WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Version{}
	for rs.Next() {
		var v Version
		if err := rs.Scan(&v.ID, &v.Size, &v.ModTime, &v.At, &v.loc, &v.path, &v.token, &v.name); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rs.Err()
}

// List 从新到旧列出文件 p 的历史版本。
func (s *Store) List(p string) ([]Version, error) {
	id, inner, err := s.fs.Home(p)
	if err != nil {
		return []Version{}, nil // 挂载点、虚拟目录：没有历史版本
	}
	return s.query(`loc_id = ? AND path = ? AND state = ? ORDER BY id DESC`, id, inner, kept)
}

// Get 取文件 p 的一个版本；别的文件的版本当作没有。
func (s *Store) Get(p string, vid int64) (Version, error) {
	id, inner, err := s.fs.Home(p)
	if err != nil {
		return Version{}, ErrNotFound
	}
	vs, err := s.query(`id = ? AND loc_id = ? AND path = ? AND state = ?`, vid, id, inner, kept)
	if err != nil {
		return Version{}, err
	}
	if len(vs) == 0 {
		return Version{}, ErrNotFound
	}
	return vs[0], nil
}

// Open 按范围读取一个版本的内容。用完调用 done。
func (s *Store) Open(ctx context.Context, v Version) (rr driver.RangeReader, done func(), err error) {
	rr, done, err = s.fs.OpenTrash(ctx, v.loc, v.token, v.name)
	if errors.Is(err, driver.ErrNotFound) {
		s.exec(`DELETE FROM versions WHERE id = ?`, v.ID)
		return nil, nil, ErrNotFound
	}
	return rr, done, err
}

// Restore 把 v 换回成文件 p 的当前内容，现在的内容留成新的一个历史版本。
func (s *Store) Restore(ctx context.Context, p string, v Version) error {
	if in, err := s.fs.InTrash(ctx, v.loc, v.token, v.name); err != nil {
		return err
	} else if !in {
		s.exec(`DELETE FROM versions WHERE id = ?`, v.ID)
		return ErrNotFound
	}
	// 换的过程中不算在份数里，免得它正好是最早的一份，被挤掉了。
	if s.exec(`UPDATE versions SET state = ? WHERE id = ? AND state = ?`, pending, v.ID, kept) == 0 {
		return ErrNotFound
	}
	if err := s.fs.SwapFromTrash(ctx, p, v.loc, v.token, v.name); err != nil {
		s.exec(`UPDATE versions SET state = ? WHERE id = ?`, kept, v.ID)
		return err
	}
	s.exec(`DELETE FROM versions WHERE id = ?`, v.ID)
	return nil
}

// Drop 删掉一个版本。
func (s *Store) Drop(ctx context.Context, v Version) error {
	if err := s.fs.DropTrash(ctx, v.loc, v.token); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM versions WHERE id = ?`, v.ID)
	return err
}

// Usage 是一个存储里历史版本占的空间。
type Usage struct {
	Mount string `json:"mount"`
	Count int64  `json:"count"`
	Bytes int64  `json:"bytes"`
}

// Usage 按存储统计历史版本的份数和大小，占得多的在前面。
func (s *Store) Usage() ([]Usage, error) {
	rs, err := s.db.Query(`SELECT loc_id, COUNT(*), SUM(size) FROM versions WHERE state != ? GROUP BY loc_id ORDER BY 3 DESC`, pending)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Usage{}
	for rs.Next() {
		var id int64
		var u Usage
		if err := rs.Scan(&id, &u.Count, &u.Bytes); err != nil {
			return nil, err
		}
		var ok bool
		if u.Mount, ok = s.fs.MountPath(id); ok {
			out = append(out, u)
		}
	}
	return out, rs.Err()
}

func (s *Store) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Recheck 在留几份、留多久改了之后调用，按新的设置马上清理一遍。
func (s *Store) Recheck() {
	s.expire()
	s.wake()
}

// Run 在后台清理，直到 ctx 结束：启动一分钟后一次，之后每小时一次；有刚挤掉的马上清。
func (s *Store) Run(ctx context.Context) {
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Clean(ctx)
			t.Reset(time.Hour)
		case <-s.kick:
			s.sweep(ctx)
		}
	}
}

// Clean 收拾中途断掉的，清掉过期的和多出来的。存储连不上时跳过，下次再来。
func (s *Store) Clean(ctx context.Context) {
	s.settle(ctx)
	s.expire()
	s.sweep(ctx)
	// 存储已经从 Lumibox 里删掉的，记录没有用了。
	s.exec(`DELETE FROM versions WHERE loc_id NOT IN (SELECT id FROM storages)`)
}

// settle 收拾换到一半就断掉的：原处没有文件了就把旧的放回去，原处有就当作正常的一个版本。
func (s *Store) settle(ctx context.Context) {
	vs, err := s.query(`state = ? AND (at < ? OR at < ?)`, pending, s.started, time.Now().Add(-time.Hour).Unix())
	if err != nil {
		return
	}
	for _, v := range vs {
		in, err := s.fs.InTrash(ctx, v.loc, v.token, v.name)
		if err != nil {
			continue
		}
		if !in {
			s.exec(`DELETE FROM versions WHERE id = ?`, v.ID)
			continue
		}
		back, err := s.fs.PutBack(ctx, v.loc, v.path, v.token, v.name)
		switch {
		case err != nil:
			s.log.Warn("上次覆盖文件时中断了，旧文件没能放回去", "storage", v.loc, "err", err)
		case back:
			s.log.Warn("上次覆盖文件时中断了，已经把旧文件放回去", "storage", v.loc)
			s.exec(`DELETE FROM versions WHERE id = ?`, v.ID)
		default:
			s.exec(`UPDATE versions SET state = ? WHERE id = ?`, kept, v.ID)
		}
	}
}

// expire 标出过期的和超过份数的。
func (s *Store) expire() {
	p := s.Policy()
	if p.Days > 0 {
		s.exec(`UPDATE versions SET state = ? WHERE state = ? AND at < ?`, dropped, kept, time.Now().AddDate(0, 0, -p.Days).Unix())
	}
	s.exec(`UPDATE versions SET state = ? WHERE id IN (SELECT id FROM (
		SELECT id, ROW_NUMBER() OVER (PARTITION BY loc_id, path ORDER BY id DESC) AS n FROM versions WHERE state = ?) WHERE n > ?)`, dropped, kept, p.Count)
}

// sweep 从存储里删掉不要的。
func (s *Store) sweep(ctx context.Context) {
	vs, err := s.query(`state = ? ORDER BY id LIMIT 10000`, dropped)
	if err != nil {
		return
	}
	broken := map[int64]bool{}
	for _, v := range vs {
		if ctx.Err() != nil {
			return
		}
		if broken[v.loc] {
			continue
		}
		if err := s.Drop(ctx, v); err != nil {
			s.log.Warn("清理历史版本失败", "storage", v.loc, "err", err)
			broken[v.loc] = true
		}
	}
}

var _ vfs.Keeper = (*Store)(nil)
