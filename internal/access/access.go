// Package access 回答唯一的问题：谁能对哪个路径做什么。
// 浏览、下载、上传、WebDAV、分享、搜索结果都只调用 Engine.Decide / CanSee，不允许有第二套规则。
//
// 规则表：主体（用户 / 组 / 访客 / 所有登录用户）× 路径前缀 × 动作集合 × 允许或拒绝。
// 判定：在适用于该主体的规则里，取路径前缀最长、并且包含该动作的规则；同样长时“拒绝”优先；没有规则命中就拒绝。
// 有的存储不分大小写，所以拒绝规则连只差大小写这类写法的路径也管（见 fold）；允许规则只管原样的路径。
// 存储可以限定只给哪些组用：设了以后，不在这些组里的人（包括访客）对这个存储一律拒绝，规则也放不开；没设就只看规则。
// 管理员不受规则和存储限定的限制（仍然限制在自己的根目录里）。
package access

import (
	"database/sql"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/fold"
)

// Action 是一种操作。
type Action string

const (
	List    Action = "list"    // 看到目录和文件名
	Read    Action = "read"    // 下载、预览
	Write   Action = "write"   // 上传、新建
	Rename  Action = "rename"  //
	Move    Action = "move"    //
	Copy    Action = "copy"    //
	Delete  Action = "delete"  //
	Share   Action = "share"   // 创建分享
	Offline Action = "offline" // 添加离线下载
	Archive Action = "archive" // 解压
	WebDAV  Action = "webdav"  // 通过 WebDAV 访问（还要有对应的读写动作）
)

// AllActions 是全部动作，按界面上的显示顺序。
var AllActions = []Action{List, Read, Write, Rename, Move, Copy, Delete, Share, Offline, Archive, WebDAV}

// ValidAction 报告动作名是否合法。
func ValidAction(a Action) bool {
	for _, x := range AllActions {
		if x == a {
			return true
		}
	}
	return false
}

// 主体类型。
const (
	SubjectUser     = "user"
	SubjectGroup    = "group"
	SubjectGuest    = "guest"
	SubjectEveryone = "everyone" // 所有登录用户
)

// ErrDenied 表示没有权限。
var ErrDenied = errors.New("没有权限")

// Rule 是一条授权规则。
type Rule struct {
	ID          int64    `json:"id"`
	SubjectKind string   `json:"subject_kind"`
	SubjectID   int64    `json:"subject_id"`
	Path        string   `json:"path"`
	Actions     []Action `json:"actions"`
	Effect      string   `json:"effect"` // allow / deny

	folded string // 拒绝规则换成只用来比较的写法之后的路径，加载时算好
}

// Engine 保存规则并做判定。规则和组成员关系缓存在内存里，修改后立即重新加载。
type Engine struct {
	db *sql.DB

	mu     sync.RWMutex
	rules  []Rule
	groups map[int64][]int64 // 用户编号 → 组编号
	mounts []mountLimit      // 每个存储的挂载路径和限定的组，挂载路径长的在前
}

// mountLimit 是一个存储的挂载路径和可以访问它的组；groups 为空表示不按组限定。
type mountLimit struct {
	path   string
	groups []int64
}

// New 创建判定引擎并加载规则。
func New(db *sql.DB) (*Engine, error) {
	e := &Engine{db: db}
	return e, e.Reload()
}

// Reload 重新从数据库读取规则和组成员关系。
func (e *Engine) Reload() error {
	rs, err := e.db.Query(`SELECT id, subject_kind, subject_id, path, actions, effect FROM rules ORDER BY id`)
	if err != nil {
		return err
	}
	var rules []Rule
	for rs.Next() {
		var r Rule
		var acts string
		if err := rs.Scan(&r.ID, &r.SubjectKind, &r.SubjectID, &r.Path, &acts, &r.Effect); err != nil {
			rs.Close()
			return err
		}
		for _, a := range strings.Split(acts, ",") {
			if a != "" {
				r.Actions = append(r.Actions, Action(a))
			}
		}
		if r.Effect != "allow" {
			r.folded = fold.Path(r.Path)
		}
		rules = append(rules, r)
	}
	rs.Close()
	gs, err := e.db.Query(`SELECT user_id, group_id FROM user_groups`)
	if err != nil {
		return err
	}
	groups := map[int64][]int64{}
	for gs.Next() {
		var u, g int64
		if err := gs.Scan(&u, &g); err != nil {
			gs.Close()
			return err
		}
		groups[u] = append(groups[u], g)
	}
	gs.Close()
	mounts, err := loadMounts(e.db)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.rules, e.groups, e.mounts = rules, groups, mounts
	e.mu.Unlock()
	return nil
}

func loadMounts(db *sql.DB) ([]mountLimit, error) {
	rs, err := db.Query(`SELECT s.mount_path, g.group_id FROM storages s LEFT JOIN storage_groups g ON g.storage_id = s.id ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	idx := map[string]int{}
	var out []mountLimit
	for rs.Next() {
		var mp string
		var g sql.NullInt64
		if err := rs.Scan(&mp, &g); err != nil {
			return nil, err
		}
		mp = path.Clean("/" + mp)
		i, ok := idx[mp]
		if !ok {
			i = len(out)
			idx[mp] = i
			out = append(out, mountLimit{path: mp})
		}
		if g.Valid {
			out[i].groups = append(out[i].groups, g.Int64)
		}
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].path) > len(out[j].path) })
	return out, nil
}

// mountAllowed 报告路径所在的存储有没有把这个用户挡在外面。调用方持有读锁。
func (e *Engine) mountAllowed(u *auth.User, p string) bool {
	for _, m := range e.mounts {
		if !covers(m.path, p) {
			continue
		}
		// 路径落在最深的那个存储里，只看它的限定。
		if len(m.groups) == 0 {
			return true
		}
		if u.IsGuest() {
			return false
		}
		for _, g := range e.groups[u.ID] {
			for _, x := range m.groups {
				if g == x {
					return true
				}
			}
		}
		return false
	}
	return true
}

// Rules 返回全部规则。
func (e *Engine) Rules() []Rule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]Rule(nil), e.rules...)
}

// SaveRule 新建（ID 为 0）或修改规则。
func (e *Engine) SaveRule(r Rule) (Rule, error) {
	switch r.SubjectKind {
	case SubjectUser, SubjectGroup:
		if r.SubjectID <= 0 {
			return r, errors.New("请选择用户或组")
		}
		if err := e.checkSubject(r); err != nil {
			return r, err
		}
	case SubjectGuest, SubjectEveryone:
		r.SubjectID = 0
	default:
		return r, errors.New("规则的主体不对")
	}
	if r.Effect != "allow" && r.Effect != "deny" {
		return r, errors.New("规则只能是允许或拒绝")
	}
	if len(r.Actions) == 0 {
		return r, errors.New("至少选择一个动作")
	}
	seen := map[Action]bool{}
	var acts []string
	for _, a := range r.Actions {
		if !ValidAction(a) {
			return r, fmt.Errorf("不认识的动作：%s", a)
		}
		if !seen[a] {
			seen[a] = true
			acts = append(acts, string(a))
		}
	}
	if strings.Contains(r.Path, "..") {
		return r, errors.New("路径不合法")
	}
	r.Path = path.Clean("/" + r.Path)
	var err error
	if r.ID == 0 {
		var res sql.Result
		res, err = e.db.Exec(`INSERT INTO rules(subject_kind, subject_id, path, actions, effect, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			r.SubjectKind, r.SubjectID, r.Path, strings.Join(acts, ","), r.Effect, time.Now().Unix())
		if err == nil {
			r.ID, _ = res.LastInsertId()
		}
	} else {
		var res sql.Result
		res, err = e.db.Exec(`UPDATE rules SET subject_kind = ?, subject_id = ?, path = ?, actions = ?, effect = ? WHERE id = ?`,
			r.SubjectKind, r.SubjectID, r.Path, strings.Join(acts, ","), r.Effect, r.ID)
		if n, _ := res.RowsAffected(); err == nil && n == 0 {
			err = errors.New("规则不存在")
		}
	}
	if err != nil {
		return r, err
	}
	return r, e.Reload()
}

// checkSubject 确认规则说的用户或组还在。页面开着没刷新时可能已经在别处删掉了，存下去对谁都不生效，要说出来。
func (e *Engine) checkSubject(r Rule) error {
	table, gone := "users", "没有这个用户"
	if r.SubjectKind == SubjectGroup {
		table, gone = "groups", "组不存在"
	}
	var one int
	err := e.db.QueryRow(`SELECT 1 FROM `+table+` WHERE id = ?`, r.SubjectID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New(gone)
	}
	return err
}

// DeleteRule 删除规则。
func (e *Engine) DeleteRule(id int64) error {
	if _, err := e.db.Exec(`DELETE FROM rules WHERE id = ?`, id); err != nil {
		return err
	}
	return e.Reload()
}

// applies 报告规则是否适用于这个用户。u 为访客时 u.ID == 0。
func (e *Engine) applies(r Rule, u *auth.User) bool {
	switch r.SubjectKind {
	case SubjectGuest:
		return u.IsGuest()
	case SubjectEveryone:
		return !u.IsGuest()
	case SubjectUser:
		return !u.IsGuest() && r.SubjectID == u.ID
	case SubjectGroup:
		for _, g := range e.groups[u.ID] {
			if g == r.SubjectID {
				return true
			}
		}
	}
	return false
}

func hasAction(r Rule, a Action) bool {
	for _, x := range r.Actions {
		if x == a {
			return true
		}
	}
	return false
}

// covers 报告规则路径是否覆盖 p。
func covers(rule, p string) bool {
	return rule == "/" || p == rule || strings.HasPrefix(p, rule+"/")
}

// depth 是路径有几段。按段数比规则的长短：换个写法，字节数就不一定一样了。
func depth(p string) int {
	if p == "/" {
		return 0
	}
	return strings.Count(p, "/")
}

// Decide 判定用户能否对全局路径 p 执行 act。p 必须已经按用户根目录拼接过（见 Join）。
func (e *Engine) Decide(u *auth.User, p string, act Action) error {
	if u == nil || u.Disabled {
		return ErrDenied
	}
	p = path.Clean("/" + p)
	if !covers(path.Clean("/"+u.Root), p) {
		return ErrDenied
	}
	// API 令牌的限制在管理员放行之前检查：管理员的令牌也出不了它限定的目录。
	if l := u.Limit; l != nil {
		if !auth.InScopes(l.Paths, p) {
			return ErrDenied
		}
		if l.ReadOnly && act != List && act != Read {
			return ErrDenied
		}
	}
	if u.IsAdmin() {
		return nil
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.mountAllowed(u, p) {
		return ErrDenied
	}
	best, allow := -1, false
	folded := "" // p 换成只用来比较的写法，有拒绝规则要比时才算
	for _, r := range e.rules {
		if !e.applies(r, u) || !hasAction(r, act) {
			continue
		}
		if r.Effect == "allow" {
			if !covers(r.Path, p) {
				continue
			}
		} else {
			if folded == "" {
				folded = fold.Path(p)
			}
			if !covers(r.folded, folded) {
				continue
			}
		}
		switch d := depth(r.Path); {
		case d > best:
			best, allow = d, r.Effect == "allow"
		case d == best && r.Effect != "allow":
			allow = false
		}
	}
	if allow {
		return nil
	}
	return ErrDenied
}

// Uniform 报告 p 下面（不含 p 本身）有没有比 p 更严的限制：适用于这个用户的禁止规则、按组限定的存储、
// 或者用户根目录、令牌限定的某个目录在更深处。没有时，对 p 的判定就代表了整棵子树，可以整个改名、移动、删除；
// 有时要逐项判定，或者拒绝整个操作——规则按路径生效，把目录整个挪走，下面禁止读取的子目录就跟着脱离了规则。
// 更深处的允许规则不算：p 上已经允许了，再允许不会让人多拿到什么。
func (e *Engine) Uniform(u *auth.User, p string) bool {
	if u == nil {
		return false
	}
	p = path.Clean("/" + p)
	under := func(x string) bool { x = path.Clean("/" + x); return x != p && covers(p, x) }
	if l := u.Limit; l != nil && len(auth.LeadsTo(l.Paths, p)) > 0 {
		return false
	}
	if under(u.Root) {
		return false
	}
	if u.IsAdmin() {
		return true
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, m := range e.mounts {
		if len(m.groups) > 0 && under(m.path) {
			return false
		}
	}
	folded := fold.Path(p)
	for _, r := range e.rules {
		if r.Effect != "allow" && r.folded != folded && covers(folded, r.folded) && e.applies(r, u) {
			return false
		}
	}
	return true
}

// CanSee 报告用户能不能在列表里看到路径 p：能 list 它，或者它下面有能 list 的路径（用来走到深处被授权的目录）。
func (e *Engine) CanSee(u *auth.User, p string) bool {
	if e.Decide(u, p, List) == nil {
		return true
	}
	if u == nil || u.Disabled {
		return false
	}
	p = path.Clean("/" + p)
	root := path.Clean("/" + u.Root)
	if !covers(root, p) && !covers(p, root) {
		return false
	}
	// 带令牌限制时，范围外只能看见通往某个限定目录的上级目录（并且那个限定目录本身看得见）。
	if l := u.Limit; l != nil && !auth.InScopes(l.Paths, p) {
		for _, s := range auth.LeadsTo(l.Paths, p) {
			if e.CanSee(u, s) {
				return true
			}
		}
		return false
	}
	e.mu.RLock()
	var candidates []string
	for _, r := range e.rules {
		if r.Effect == "allow" && e.applies(r, u) && hasAction(r, List) && r.Path != p && covers(p, r.Path) {
			candidates = append(candidates, r.Path)
		}
	}
	e.mu.RUnlock()
	sort.Strings(candidates)
	for _, c := range candidates {
		if e.Decide(u, c, List) == nil {
			return true
		}
	}
	return false
}

// Join 把用户看到的路径拼到用户根目录下。.. 一律拒绝。
func Join(u *auth.User, userPath string) (string, error) {
	root := path.Clean("/" + u.Root)
	raw := strings.ReplaceAll(userPath, `\`, "/")
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", ErrDenied
		}
	}
	return path.Join(root, path.Clean("/"+raw)), nil
}

// Strip 把全局路径换回用户看到的路径。不在用户根目录里的原样返回：根目录是 /甲 时，/甲乙 不是里面的“乙”。
func Strip(u *auth.User, global string) string {
	root := path.Clean("/" + u.Root)
	switch {
	case root == "/" || !covers(root, global):
		return global
	case global == root:
		return "/"
	}
	return global[len(root):]
}
