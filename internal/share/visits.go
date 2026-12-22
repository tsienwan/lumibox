package share

import (
	"maps"
	"net/netip"
	"time"
)

// 访问记录里的三种动作。
const (
	Opened     = "open"     // 打开了分享
	Viewed     = "view"     // 在线看了一个文件
	Downloaded = "download" // 下载了一个文件
)

const (
	keepLog   = 500              // 每个分享最多留多少条，更早的顺手删掉
	mergeSpan = 30 * time.Minute // 同一个地址这么久之内反复取同一个文件只算一次：看视频、断点续传会发来很多次请求
)

// LogEntry 是一条访问记录。
type LogEntry struct {
	At     int64  `json:"at"`
	IP     string `json:"ip"`   // IPv6 只记到 /64：同一台手机的后半段地址经常换
	From   string `json:"from"` // self（本机）、lan（局域网）、wan（外网）
	Action string `json:"action"`
	Path   string `json:"path,omitempty"` // 分享里的路径；打开分享时没有
}

// Day 是某一天的合计。
type Day struct {
	Day       string `json:"day"` // 2026-01-02，按服务器的时区
	Visits    int    `json:"visits"`
	Downloads int    `json:"downloads"`
}

// visitor 把访问者的地址归到一处，并说明从哪来。
func visitor(ip string) (addr, from string) {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip, "wan"
	}
	a = a.Unmap().WithZone("")
	switch {
	case a.IsLoopback():
		return a.String(), "self"
	case a.IsPrivate(), a.IsLinkLocalUnicast(), cgnat.Contains(a):
		from = "lan"
	default:
		from = "wan"
	}
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String(), from
	}
	return a.String(), from
}

// cgnat 是运营商内网和组网工具（Tailscale 等）用的地址段。
var cgnat = netip.MustParsePrefix("100.64.0.0/10") // hygiene:allow（标准规定的地址段）

type logKey struct{ id, ip, action, path string }

// Log 记一条访问。同一个地址反复取同一个文件时只记第一次；一直没停（隔不到半小时又来）就一直算同一次。
// 打开分享由 Visit 记，它自己已经合并过了。
func (s *Store) Log(id, ip, action, p string) error {
	addr, from := visitor(ip)
	now := time.Now()
	if action != Opened && s.again(logKey{id, addr, action, p}, now) {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO share_log(share_id, at, ip, origin, action, path) VALUES (?, ?, ?, ?, ?, ?)`, id, now.Unix(), addr, from, action, p); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM share_log WHERE share_id = ?1 AND id <= (SELECT id FROM share_log WHERE share_id = ?1 ORDER BY id DESC LIMIT 1 OFFSET ?2)`, id, keepLog); err != nil {
		return err
	}
	if action != Viewed {
		if _, err := tx.Exec(`INSERT INTO share_days(share_id, day, visits, downloads) VALUES (?, ?, ?, ?)
			ON CONFLICT(share_id, day) DO UPDATE SET visits = visits + excluded.visits, downloads = downloads + excluded.downloads`,
			id, now.Format(time.DateOnly), b2i(action == Opened), b2i(action == Downloaded)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// again 报告这是不是还在接着取刚才的文件，并记下这一次的时间。只记在内存里，重启后最多多记一条。
func (s *Store) again(k logKey, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, ok := s.seen[k]
	if len(s.seen) >= 4096 { // 忘掉早就停了的；还是太多就全忘掉
		maps.DeleteFunc(s.seen, func(_ logKey, at time.Time) bool { return now.Sub(at) >= mergeSpan })
		if len(s.seen) >= 4096 {
			clear(s.seen)
		}
	}
	s.seen[k] = now
	return ok && now.Sub(last) < mergeSpan
}

// Visits 返回一个分享的访问记录（新的在前）和有人来过的每一天的合计（早的在前）。
func (s *Store) Visits(id string) ([]LogEntry, []Day, error) {
	list, days := []LogEntry{}, []Day{}
	rs, err := s.db.Query(`SELECT at, ip, origin, action, path FROM share_log WHERE share_id = ? ORDER BY id DESC`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var e LogEntry
		if err := rs.Scan(&e.At, &e.IP, &e.From, &e.Action, &e.Path); err != nil {
			return nil, nil, err
		}
		list = append(list, e)
	}
	if err := rs.Err(); err != nil {
		return nil, nil, err
	}
	rs.Close()
	ds, err := s.db.Query(`SELECT day, visits, downloads FROM share_days WHERE share_id = ? ORDER BY day`, id)
	if err != nil {
		return nil, nil, err
	}
	defer ds.Close()
	for ds.Next() {
		var d Day
		if err := ds.Scan(&d.Day, &d.Visits, &d.Downloads); err != nil {
			return nil, nil, err
		}
		days = append(days, d)
	}
	return list, days, ds.Err()
}

// CleanLog 清掉 before 之前的访问记录和每天的合计。分享本身的访问次数不受影响。
func (s *Store) CleanLog(before time.Time) error {
	if _, err := s.db.Exec(`DELETE FROM share_log WHERE at < ?`, before.Unix()); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM share_days WHERE day < ?`, before.Format(time.DateOnly))
	return err
}
