// Package activity 是操作记录：谁在什么时候从哪里做了什么，给管理员查。
// 只记动作和涉及的路径、名字，不记密码、令牌、签名链接、分享链接和下载地址。
package activity

import (
	"context"
	"database/sql"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 操作从哪里来。
const (
	ViaWeb    = "web"    // 网页
	ViaToken  = "token"  // API 令牌
	ViaMCP    = "mcp"    // AI 客户端
	ViaWebDAV = "webdav" // WebDAV 客户端
	ViaShare  = "share"  // 没有账号、打开链接的人
	ViaSystem = "system" // 程序自己（定时任务等）
)

// Groups 是动作的分类，也是动作名里点号前面的部分。
var Groups = []string{"auth", "file", "share", "user", "storage", "setting", "task"}

// Event 是一条记录。
type Event struct {
	ID     int64  `json:"id"`
	At     int64  `json:"at"`
	UserID int64  `json:"user_id"` // 0 表示没有账号（访客、登录失败的人、程序自己）
	User   string `json:"user"`    // 当时的用户名
	Via    string `json:"via"`
	Client string `json:"client"` // API 令牌或应用密码的名字
	IP     string `json:"ip"`
	Action string `json:"action"`
	// Targets 是涉及的路径或名字，最多记 maxTargets 个；N 是实际的个数。
	Targets []string `json:"targets"`
	N       int      `json:"n"`
	Detail  string   `json:"detail"` // 新名字、目标目录、失败的原因等，按动作解释
	// Skip 由处理函数设置：这次不用记（例如只完成了登录的第一步）。
	Skip bool `json:"-"`
}

const maxTargets = 50

// mergeWithin：同一个人连着往同一个目录上传、删除，或者同一个地址连着登录失败时，隔这么久以内的合成一条。
const mergeWithin = 10 * time.Minute

// Store 读写操作记录。
type Store struct {
	Days func() int // 保留天数，0 表示不清理
	// Cleaned 在清理之后调用，让跟着同一个保留期的别的记录（分享的访问记录）也清掉 before 之前的。
	Cleaned func(before time.Time)

	db  *sql.DB
	log *slog.Logger

	mu     sync.Mutex
	recent map[string]*recent
}

type recent struct {
	id    int64
	last  time.Time
	n     int
	paths []string
}

// New 创建操作记录。
func New(db *sql.DB, log *slog.Logger) *Store {
	return &Store{Days: func() int { return 0 }, db: db, log: log, recent: map[string]*recent{}}
}

// mergeKey 返回可以合并的一类操作的键，空表示这条单独记。
func mergeKey(e Event) string {
	dir := ""
	switch e.Action {
	case "file.upload", "file.receive", "file.mkdir", "file.trash", "file.delete":
		if len(e.Targets) != 1 {
			return ""
		}
		dir = path.Dir(e.Targets[0])
	case "auth.fail":
	default:
		return ""
	}
	return strings.Join([]string{e.Action, strconv.FormatInt(e.UserID, 10), e.Via, e.Client, e.IP, e.Detail, dir}, "\x00")
}

// Add 记一条，返回这一条现在合计的次数。写不进去只记日志，不影响操作本身。
// 会用到数据库连接，不能在开着事务或没读完查询结果时调用。
func (s *Store) Add(e Event) int {
	now := time.Now()
	for i, t := range e.Targets {
		e.Targets[i] = strings.ReplaceAll(t, "\n", " ")
	}
	e.N = max(e.N, len(e.Targets), 1)
	if len(e.Targets) > maxTargets {
		e.Targets = e.Targets[:maxTargets]
	}
	key := mergeKey(e)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.recent[key]; key != "" && r != nil && now.Sub(r.last) < mergeWithin {
		r.last = now
		again := false // 有的 WebDAV 客户端写一个文件要提交两次
		if len(e.Targets) == 1 {
			for _, p := range r.paths {
				again = again || p == e.Targets[0]
			}
		}
		if again && e.Action != "auth.fail" {
			return r.n
		}
		r.n += e.N
		if len(e.Targets) == 1 && len(r.paths) < maxTargets && !again {
			r.paths = append(r.paths, e.Targets[0])
		}
		res, err := s.db.Exec(`UPDATE events SET n = ?, target = ? WHERE id = ?`, r.n, strings.Join(r.paths, "\n"), r.id)
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				return r.n
			}
		}
	}
	res, err := s.db.Exec(`INSERT INTO events(at, user_id, user_name, via, client, ip, action, target, n, detail) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		now.Unix(), e.UserID, e.User, e.Via, e.Client, e.IP, e.Action, strings.Join(e.Targets, "\n"), e.N, e.Detail)
	if err != nil {
		s.log.Error("写操作记录失败", "action", e.Action, "err", err)
		return e.N
	}
	if key != "" {
		if len(s.recent) > 1000 {
			for k, r := range s.recent {
				if now.Sub(r.last) >= mergeWithin {
					delete(s.recent, k)
				}
			}
		}
		id, _ := res.LastInsertId()
		s.recent[key] = &recent{id: id, last: now, n: e.N, paths: append([]string(nil), e.Targets...)}
	}
	return e.N
}

// Query 是查询条件。
type Query struct {
	Before int64  // 只要编号比它小的（翻页），0 表示从最新的开始
	User   *int64 // 只看某个用户，0 是没有账号的
	Group  string // 只看某一类动作，空表示全部
	Text   string // 路径、名字、地址里包含的文字
	Limit  int
}

// List 按时间从新到旧列出记录。
func (s *Store) List(q Query) ([]Event, error) {
	where, args := []string{"1"}, []any{}
	add := func(cond string, v ...any) { where, args = append(where, cond), append(args, v...) }
	if q.Before > 0 {
		add("id < ?", q.Before)
	}
	if q.User != nil {
		add("user_id = ?", *q.User)
	}
	if q.Group != "" {
		add("action >= ? AND action < ?", q.Group+".", q.Group+"/") // “/”紧跟在“.”后面
	}
	if q.Text != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q.Text) + "%"
		add(`(target LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\' OR ip LIKE ? ESCAPE '\' OR user_name LIKE ? ESCAPE '\' OR client LIKE ? ESCAPE '\')`, like, like, like, like, like)
	}
	rs, err := s.db.Query(`SELECT id, at, user_id, user_name, via, client, ip, action, target, n, detail FROM events WHERE `+
		strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Event{}
	for rs.Next() {
		var e Event
		var target string
		if err := rs.Scan(&e.ID, &e.At, &e.UserID, &e.User, &e.Via, &e.Client, &e.IP, &e.Action, &target, &e.N, &e.Detail); err != nil {
			return nil, err
		}
		e.Targets = []string{}
		if target != "" {
			e.Targets = strings.Split(target, "\n")
		}
		out = append(out, e)
	}
	return out, rs.Err()
}

// Run 定期清掉过期的记录，直到 ctx 结束。
func (s *Store) Run(ctx context.Context) {
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Clean()
			t.Reset(time.Hour)
		}
	}
}

// Clean 清掉过期的记录。
func (s *Store) Clean() {
	days := s.Days()
	if days <= 0 {
		return
	}
	before := time.Now().AddDate(0, 0, -days)
	if _, err := s.db.Exec(`DELETE FROM events WHERE at < ?`, before.Unix()); err != nil {
		s.log.Warn("清理过期的操作记录失败", "err", err)
	}
	if s.Cleaned != nil {
		s.Cleaned(before)
	}
}
