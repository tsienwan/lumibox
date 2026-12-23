package personal

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// 最近里的两种记录；“继续看”直接来自播放进度，不另外记。
const (
	Opened = "opened" // 在网页上打开过的文件
	Added  = "added"  // 自己传上去的、收文件链接收到的、离线下载好的
)

// keep 是每个人每种记录最多留多少条，更早的顺手删掉。一次传很多文件会占掉很多条，所以新增的多留一些。
var keep = map[string]int{Opened: 100, Added: 500}

// MaxContinue 是“继续看”最多列出多少项。
const MaxContinue = 30

// Recent 是一条最近的记录。
type Recent struct {
	Path  string // 全局路径
	IsDir bool
	At    int64 // 毫秒
}

// RecentOn 报告这个人有没有关掉“最近”；默认开着。
func (s *Store) RecentOn(uid int64) bool {
	var off bool
	return s.db.QueryRow(`SELECT recent_off FROM users WHERE id = ?`, uid).Scan(&off) == nil && !off
}

// SetRecent 打开或关掉“最近”。关掉后不再记，已经记下的一起清掉；播放进度留着，视频照样接着上次的位置放。
func (s *Store) SetRecent(uid int64, on bool) error {
	if _, err := s.db.Exec(`UPDATE users SET recent_off = ? WHERE id = ?`, !on, uid); err != nil || on {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM recent WHERE user_id = ?`, uid)
	return err
}

// tick 返回现在的毫秒数，每次都比上一次大：同一毫秒里连着记下好几条时，也分得出先后。
func (s *Store) tick() int64 {
	for {
		last, now := s.lastAt.Load(), time.Now().UnixMilli()
		if now <= last {
			now = last + 1
		}
		if s.lastAt.CompareAndSwap(last, now) {
			return now
		}
	}
}

// Record 记一条；同一个文件只留最近的一次。关掉了“最近”的不记。
func (s *Store) Record(uid int64, kind, p string, isDir bool) error {
	res, err := s.db.Exec(`INSERT INTO recent(user_id, kind, path, parent, is_dir, at)
		SELECT id, ?, ?, ?, ?, ? FROM users WHERE id = ? AND recent_off = 0
		ON CONFLICT(user_id, kind, path) DO UPDATE SET at = excluded.at, is_dir = excluded.is_dir, missing = 0`,
		kind, p, path.Dir(p), isDir, s.tick(), uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	_, err = s.db.Exec(`DELETE FROM recent WHERE user_id = ?1 AND kind = ?2
		AND (at, path) < (SELECT at, path FROM recent WHERE user_id = ?1 AND kind = ?2 ORDER BY at DESC, path DESC LIMIT 1 OFFSET ?3)`, uid, kind, keep[kind]-1)
	return err
}

// Recents 返回一种记录，新的在前；已经不在了的不返回。
func (s *Store) Recents(uid int64, kind string) ([]Recent, error) {
	rs, err := s.db.Query(`SELECT path, is_dir, at FROM recent WHERE user_id = ? AND kind = ? AND missing = 0 ORDER BY at DESC, path`, uid, kind)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Recent{}
	for rs.Next() {
		var r Recent
		if err := rs.Scan(&r.Path, &r.IsDir, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

// ForgetRecent 去掉几条记录。
func (s *Store) ForgetRecent(uid int64, kind string, paths []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range paths {
		if _, err := tx.Exec(`DELETE FROM recent WHERE user_id = ? AND kind = ? AND path = ?`, uid, kind, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ForgetAddedIn 去掉在 from 到 to（秒，两头都算）之间直接新增在 dir 里的那些记录。
func (s *Store) ForgetAddedIn(uid int64, dir string, from, to int64) error {
	_, err := s.db.Exec(`DELETE FROM recent WHERE user_id = ? AND kind = ? AND parent = ? AND at >= ? AND at < ?`, uid, Added, dir, from*1000, (to+1)*1000)
	return err
}

// ClearRecent 清掉这个人的全部记录，包括看到哪里了。
func (s *Store) ClearRecent(uid int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"recent", "play_progress"} {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE user_id = ?`, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------- 看到哪里了 ----------

// Progress 是一个文件看到哪里了：视频、音频是秒，分页的文档是页码。
type Progress struct {
	Path  string
	Pos   float64
	Total float64 // 总长；0 表示不知道
	At    int64   // 秒
}

// ErrBadProgress 表示位置或总长不对。
var ErrBadProgress = errors.New("进度不对")

// Progress 返回这个人在某个文件上看到哪里了。
func (s *Store) Progress(uid int64, p string) (float64, bool) {
	var pos float64
	if s.db.QueryRow(`SELECT seconds FROM play_progress WHERE user_id = ? AND path = ?`, uid, p).Scan(&pos) != nil {
		return 0, false
	}
	return pos, true
}

// SetProgress 记下看到哪里了；pos 为 0（看完了）时去掉记录，下次从头开始。
func (s *Store) SetProgress(uid int64, p string, pos, total float64) error {
	if !(pos >= 0 && pos <= 1e7 && total >= 0 && total <= 1e7) {
		return ErrBadProgress
	}
	if pos == 0 {
		return s.ForgetProgress(uid, []string{p})
	}
	_, err := s.db.Exec(`INSERT INTO play_progress(user_id, path, parent, seconds, total, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, path) DO UPDATE SET seconds = excluded.seconds, total = excluded.total, updated_at = excluded.updated_at, missing = 0`,
		uid, p, path.Dir(p), pos, total, time.Now().Unix())
	return err
}

// ForgetProgress 去掉几个文件的位置，下次从头开始。
func (s *Store) ForgetProgress(uid int64, paths []string) error {
	for _, p := range paths {
		if _, err := s.db.Exec(`DELETE FROM play_progress WHERE user_id = ? AND path = ?`, uid, p); err != nil {
			return err
		}
	}
	return nil
}

// Continue 逐个交出看到一半的文件，最近看的在前；yield 返回 false 时停下。
func (s *Store) Continue(uid int64, yield func(Progress) bool) error {
	// 一次读一小批：判定能不能看到要查别的表，不能占着查询（数据库只有一个连接）。
	const batch = 100
	for skip := 0; ; skip += batch {
		rs, err := s.db.Query(`SELECT path, seconds, total, updated_at FROM play_progress WHERE user_id = ? AND missing = 0 AND seconds > 0
			ORDER BY updated_at DESC, path LIMIT ? OFFSET ?`, uid, batch, skip)
		if err != nil {
			return err
		}
		var got []Progress
		for rs.Next() {
			var p Progress
			if err := rs.Scan(&p.Path, &p.Pos, &p.Total, &p.At); err != nil {
				rs.Close()
				return err
			}
			got = append(got, p)
		}
		rs.Close()
		if err := rs.Err(); err != nil {
			return err
		}
		for _, p := range got {
			if !yield(p) {
				return nil
			}
		}
		if len(got) < batch {
			return nil
		}
	}
}

// tables 是跟着文件走的几张表：都有 path、parent 和 missing（上一次看到时已经不在了）。
var tables = []string{"favorites", "recent", "play_progress"}

func each(f func(table string) error) error {
	var errs []error
	for _, t := range tables {
		if err := f(t); err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", t, err))
		}
	}
	return errors.Join(errs...)
}

// touched 是标记“在不在”时一起改的列：只有收藏记着上一次核对的时间。
func touched(table string) string {
	if table == "favorites" {
		return fmt.Sprintf(", checked_at = %d", time.Now().Unix())
	}
	return ""
}

func trimSlash(p string) string { return strings.TrimSuffix(p, "/") }
