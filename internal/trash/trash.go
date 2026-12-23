// Package trash 是回收站：没有自带回收站的存储，删除时先移进存储里的回收站目录（见 vfs/trash.go），
// 这里记下每一项原来在哪里、谁在什么时候删的，用来恢复、彻底删除和过期清理。
//
// 移不进回收站时报错、不删除，从不悄悄改成永久删除；要永久删除由调用方明确指定。
// 权限由调用方判定：一项内容能不能看到、能不能恢复，都按它原来的路径算。
package trash

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// ErrNotFound 表示回收站里没有这一项（已经恢复、清理，或者存储已经删掉）。
var ErrNotFound = errors.New("回收站里没有这一项，可能已经恢复或清理掉了")

// MoveError 表示没能移进回收站；原来的文件没有删。
type MoveError struct{ Err error }

func (e *MoveError) Error() string { return "没能移进回收站，没有删除：" + e.Err.Error() }
func (e *MoveError) Unwrap() error { return e.Err }

// Item 是回收站里的一项。
type Item struct {
	ID        int64
	Path      string // 原来的全局路径
	Name      string
	IsDir     bool
	Size      int64
	ModTime   int64
	UserID    int64 // 删除的人，0 是访客或不清楚
	DeletedAt int64
	Lost      bool // 不清楚原来在哪里，只给管理员看

	loc   int64
	token string
}

// Store 是回收站。
type Store struct {
	db  *sql.DB
	fs  *vfs.Manager
	log *slog.Logger
	// Days 返回保留天数，0 表示不自动清理。
	Days func() int
	// Purged 在彻底删除一项之后调用，p 是它原来的路径；为空时不用通知。
	Purged func(ctx context.Context, p string)
	// Placing 在把一项恢复到和原来不同的路径之前调用，让原来路径上的限制在那里也算数；为空时不用管。
	// 返回错误时不恢复。返回的函数在恢复完之后调用一次，placed 为假表示没有放过去。
	Placing func(from, to string) (func(placed bool), error)
}

// New 创建回收站。
func New(db *sql.DB, fs *vfs.Manager, log *slog.Logger) *Store {
	return &Store{db: db, fs: fs, log: log, Days: func() int { return 0 }}
}

const tokenTime = "20060102T150405Z"

// VersionPrefix 是旧版本所在子目录的名字前缀，后面和删除的内容一样（见 internal/versions）。
const VersionPrefix = "v-"

// NewToken 生成回收站子目录名：存储编号-删除时间-随机数。数据库丢了记录时，靠它还能知道是谁的、什么时候删的（见 adopt）。
func NewToken(loc int64) string {
	return fmt.Sprintf("%d-%s-%s", loc, time.Now().UTC().Format(tokenTime), strings.ToLower(rand.Text()[:12]))
}

func parseToken(t string) (loc int64, at time.Time, ok bool) {
	parts := strings.Split(strings.TrimPrefix(t, VersionPrefix), "-")
	if len(parts) != 3 {
		return 0, at, false
	}
	loc, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, at, false
	}
	at, err = time.Parse(tokenTime, parts[1])
	return loc, at, err == nil
}

// Delete 删除 p。能放回收站的先移进回收站，返回回收站里的编号；存储自带回收站的由存储处理，不能放回收站的直接删除，
// 这两种都返回 0。permanent 表示用户明确要求不进回收站。
func (s *Store) Delete(ctx context.Context, p string, userID int64, permanent bool) (int64, error) {
	p = vfs.Clean(p)
	if permanent || s.fs.DeleteMode(p) != vfs.DeleteTrash {
		return 0, s.fs.Remove(ctx, p)
	}
	it, err := s.fs.Stat(ctx, p)
	if err != nil {
		return 0, err
	}
	loc, err := s.fs.TrashHome(p)
	if err != nil {
		return 0, err
	}
	sid, inner, ok := s.fs.Locate(p)
	if !ok {
		return 0, driver.ErrNotFound
	}
	// 移到一半时客户端断开也要做完，不能留下一半在原处、一半在回收站。
	ctx = context.WithoutCancel(ctx)
	// 先记下来再移：中途被杀掉时，最多是记录里多一条，不会有文件躺在回收站里却没人知道。
	token, name := NewToken(loc), path.Base(p)
	size := it.Size
	if it.IsDir {
		size = -1
	}
	res, err := s.db.Exec(`INSERT INTO trash(storage_id, path, loc_id, token, name, is_dir, size, mtime, user_id, deleted_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sid, inner, loc, token, name, it.IsDir, size, max(0, it.ModTime.Unix()), userID, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := s.fs.MoveToTrash(ctx, p, token); err != nil {
		// 要整份复制的存储可能已经复制过去一部分：留着记录，能看到、能清掉；什么都没移过去才撤掉记录。
		if in, serr := s.fs.InTrash(ctx, loc, token, name); serr == nil && !in {
			s.fs.DropTrash(ctx, loc, token)
			s.db.Exec(`DELETE FROM trash WHERE id = ?`, id)
		}
		return 0, &MoveError{err}
	}
	return id, nil
}

const cols = `id, storage_id, path, loc_id, token, name, is_dir, size, mtime, user_id, deleted_at, lost`

func (s *Store) query(where string, args ...any) ([]Item, error) {
	rs, err := s.db.Query(`SELECT `+cols+` FROM trash `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Item{}
	for rs.Next() {
		var it Item
		var sid int64
		var inner string
		if err := rs.Scan(&it.ID, &sid, &inner, &it.loc, &it.token, &it.Name, &it.IsDir, &it.Size, &it.ModTime, &it.UserID, &it.DeletedAt, &it.Lost); err != nil {
			return nil, err
		}
		mount, ok := s.fs.MountPath(sid)
		if _, here := s.fs.MountPath(it.loc); !ok || !here {
			continue // 存储已经从 Lumibox 里删掉了
		}
		it.Path = path.Join(mount, inner)
		out = append(out, it)
	}
	return out, rs.Err()
}

// List 按删除时间从新到旧列出编号小于 before（0 表示从头）的最多 n 项，name 不为空时只要名字里包含它的。
func (s *Store) List(before int64, name string, n int) ([]Item, error) {
	if before <= 0 {
		before = 1 << 62
	}
	return s.query(`WHERE id < ? AND instr(lower(name), lower(?)) > 0 ORDER BY id DESC LIMIT ?`, before, name, n)
}

// Get 取一项。
func (s *Store) Get(id int64) (Item, error) {
	its, err := s.query(`WHERE id = ?`, id)
	if err != nil {
		return Item{}, err
	}
	if len(its) == 0 {
		return Item{}, ErrNotFound
	}
	return its[0], nil
}

// Moved 让删掉的内容原来的位置跟着改名、移动走：文件夹改了名，从里面删掉的东西就恢复到改名后的文件夹里，
// 能不能看到、要不要密码也按改名后的算。from 和 to 是同一个存储里的路径。
func (s *Store) Moved(storage int64, from, to string) error {
	where, args := follow.Under(from)
	n := utf8.RuneCountInString(strings.TrimSuffix(from, "/")) + 1 // SQLite 的 substr 按字符数，从 1 开始
	_, err := s.db.Exec(`UPDATE trash SET path = ? || substr(path, ?) WHERE storage_id = ? AND lost = 0 AND `+where,
		append([]any{strings.TrimSuffix(to, "/"), n, storage}, args...)...)
	return err
}

// Holds 报告回收站里有没有原来在 p 自己或者它下面的内容。
func (s *Store) Holds(storage int64, p string) (bool, error) {
	where, args := follow.Under(p)
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM trash WHERE storage_id = ? AND `+where, append([]any{storage}, args...)...).Scan(&n)
	return n > 0, err
}

// Restore 把一项放回原来的位置，返回恢复后的全局路径；那里有了同名的就换个名字，上级目录没了就重新建。
// allow 判定能不能写某个路径，重新建的每一级目录和恢复后的位置都要过它。
func (s *Store) Restore(ctx context.Context, it Item, allow func(p string) error) (string, error) {
	if in, err := s.fs.InTrash(ctx, it.loc, it.token, it.Name); err != nil {
		return "", err
	} else if !in {
		s.db.Exec(`DELETE FROM trash WHERE id = ?`, it.ID)
		return "", ErrNotFound
	}
	dir := path.Dir(it.Path)
	if err := s.mkdirs(ctx, dir, allow); err != nil {
		return "", err
	}
	name, err := s.freeName(ctx, dir, it.Name)
	if err != nil {
		return "", err
	}
	dst := path.Join(dir, name)
	if err := allow(dst); err != nil {
		return "", err
	}
	settle := func(bool) {}
	if s.Placing != nil && dst != it.Path {
		if settle, err = s.Placing(it.Path, dst); err != nil {
			return "", err
		}
	}
	err = s.fs.RestoreFromTrash(context.WithoutCancel(ctx), it.loc, it.token, it.Name, name, dir)
	if err != nil {
		// 确实还在回收站里才撤掉：有的网盘是放好了、回话时才断的。
		in, serr := s.fs.InTrash(context.WithoutCancel(ctx), it.loc, it.token, it.Name)
		settle(serr != nil || !in)
		return "", err
	}
	settle(true)
	_, err = s.db.Exec(`DELETE FROM trash WHERE id = ?`, it.ID)
	return dst, err
}

func (s *Store) mkdirs(ctx context.Context, dir string, allow func(string) error) error {
	it, err := s.fs.Stat(ctx, dir)
	if err == nil {
		if !it.IsDir {
			return fmt.Errorf("原来的目录 %s 现在是一个文件", path.Base(dir))
		}
		return nil
	}
	if !errors.Is(err, driver.ErrNotFound) || dir == "/" {
		return err
	}
	if err := s.mkdirs(ctx, path.Dir(dir), allow); err != nil {
		return err
	}
	if err := allow(dir); err != nil {
		return err
	}
	if _, err := s.fs.Mkdir(ctx, path.Dir(dir), path.Base(dir)); err != nil && !errors.Is(err, driver.ErrExists) {
		return err
	}
	return nil
}

func (s *Store) freeName(ctx context.Context, dir, name string) (string, error) {
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		base, ext = name, ""
	}
	cand := name
	for i := 1; i < 1000; i++ {
		if _, err := s.fs.Stat(ctx, path.Join(dir, cand)); errors.Is(err, driver.ErrNotFound) {
			return cand, nil
		} else if err != nil {
			return "", err
		}
		cand = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	return "", driver.ErrExists
}

// Purge 彻底删除一项。
func (s *Store) Purge(ctx context.Context, it Item) error {
	if err := s.fs.DropTrash(ctx, it.loc, it.token); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM trash WHERE id = ?`, it.ID)
	if err == nil && s.Purged != nil {
		s.Purged(ctx, it.Path)
	}
	return err
}

// Run 定时清理，直到 ctx 结束：启动一分钟后一次，之后每小时一次。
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
		}
	}
}

// Clean 清掉过期的，并把回收站目录里没有记录的补记进来。存储连不上时跳过，下次再来。
func (s *Store) Clean(ctx context.Context) {
	days := s.Days()
	s.adopt(ctx, days)
	if days <= 0 {
		return
	}
	its, err := s.query(`WHERE deleted_at < ? ORDER BY id LIMIT 10000`, time.Now().AddDate(0, 0, -days).Unix())
	if err != nil {
		s.log.Warn("读取过期的回收站内容失败", "err", err)
		return
	}
	broken := map[int64]bool{}
	for _, it := range its {
		if ctx.Err() != nil {
			return
		}
		if broken[it.loc] {
			continue
		}
		if err := s.Purge(ctx, it); err != nil {
			s.log.Warn("清理过期的回收站内容失败", "storage", it.loc, "err", err)
			broken[it.loc] = true
		}
	}
}

// stale 报告是不是没传完就断掉的覆盖留下的临时子目录（进程被杀掉时才会剩下，见 vfs/replace.go）。
func stale(d vfs.Item) bool {
	ts, _, _ := strings.Cut(strings.TrimPrefix(d.Name, vfs.StagePrefix), "-")
	at, err := time.Parse(tokenTime, ts)
	return strings.HasPrefix(d.Name, vfs.StagePrefix) && err == nil && time.Since(at) > 7*24*time.Hour
}

// adopt 找出回收站目录里有、数据库里没有的内容，补一条记录，不然它们会一直占着空间、谁也看不见。
// 会出现这种情况：把数据库还原成旧备份；删掉存储之后又重新添加（编号变了）。没人认领的旧版本也一样补成回收站里的一项。
// 名字里的编号是另一个还在的存储时不动：加密层不加密目录名时，它的回收站和底层存储的在同一个目录里。
func (s *Store) adopt(ctx context.Context, days int) {
	for _, loc := range s.fs.TrashStores() {
		dirs, err := s.fs.ListTrash(ctx, loc, "")
		if err != nil || len(dirs) == 0 {
			continue
		}
		known := map[string]bool{}
		rs, err := s.db.Query(`SELECT token FROM trash UNION ALL SELECT token FROM versions`)
		if err != nil {
			return
		}
		for rs.Next() {
			var t string
			rs.Scan(&t)
			known[t] = true
		}
		rs.Close()
		for _, d := range dirs {
			if stale(d) {
				s.fs.DropTrash(ctx, loc, d.Name)
				continue
			}
			owner, at, ok := parseToken(d.Name)
			if !ok || !d.IsDir || known[d.Name] || time.Since(at) < 10*time.Minute {
				continue
			}
			if _, live := s.fs.MountPath(owner); live && owner != loc {
				continue
			}
			its, err := s.fs.ListTrash(ctx, loc, d.Name)
			if err != nil {
				continue
			}
			if len(its) == 0 {
				// 可能是恢复之后剩下的空目录，也可能里面是列不出来的隐藏文件：分不清，过了保留期再清。
				if days > 0 && time.Since(at) > time.Duration(days)*24*time.Hour {
					s.fs.DropTrash(ctx, loc, d.Name)
				}
				continue
			}
			it := its[0]
			size := it.Size
			if it.IsDir {
				size = -1
			}
			s.db.Exec(`INSERT INTO trash(storage_id, path, loc_id, token, name, is_dir, size, mtime, user_id, deleted_at, lost) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, 1)`,
				loc, "/"+it.Name, loc, d.Name, it.Name, it.IsDir, size, max(0, it.ModTime.Unix()), at.Unix())
		}
	}
	// 存储已经不在了的记录没有用了；文件还在那个存储里，重新添加后会被补回来。
	s.db.Exec(`DELETE FROM trash WHERE loc_id NOT IN (SELECT id FROM storages) OR storage_id NOT IN (SELECT id FROM storages)`)
}
