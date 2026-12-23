// Package meta 管理按路径设置的元信息。
//
// 分两类：访问（目录密码、隐藏规则）和展示（readme、header、默认排序、默认视图）。
// 继承是逐字段的：每个字段从当前目录往上找，取最近一个设置了这个字段的祖先。
// 子目录只设了 readme 时，父目录的密码照样生效。每个字段可以单独选“只作用于本目录”。
//
// 有的存储不分大小写，所以目录密码连只差大小写这类写法的路径也管（见 fold）；其余字段只管原样的路径。
//
// 隐藏只影响列表，不是访问控制；要禁止访问请用授权规则。
package meta

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/fold"
)

const version = 1

// Field 是一个可以继承的字段。Self 为真表示只作用于本目录，不往下继承。
type Field[T any] struct {
	Value T    `json:"value"`
	Self  bool `json:"self"`
}

// Meta 是某个路径上的元信息。没设置的字段为空。
type Meta struct {
	Path     string           `json:"path"`
	Password *Field[string]   `json:"password,omitempty"` // 存的是 argon2id 哈希
	Hide     *Field[[]string] `json:"hide,omitempty"`     // 正则，按名字匹配
	Readme   *Field[string]   `json:"readme,omitempty"`   // Markdown
	Header   *Field[string]   `json:"header,omitempty"`   // Markdown，显示在列表上方
	Sort     *Field[string]   `json:"sort,omitempty"`     // name / size / mtime，可加 :desc
	View     *Field[string]   `json:"view,omitempty"`     // list / grid
}

// Effective 是某个路径上实际生效的元信息。
type Effective struct {
	PasswordPath string           `json:"-"` // 密码设在哪个目录上（解锁按它算）
	PasswordHash string           `json:"-"`
	AlsoHash     string           `json:"-"` // 还要的另一个密码，平时为空（见 Resolve）
	Hide         []*regexp.Regexp `json:"-"`
	Readme       string           `json:"readme,omitempty"`
	Header       string           `json:"header,omitempty"`
	Sort         string           `json:"sort,omitempty"`
	View         string           `json:"view,omitempty"`
}

// Hidden 报告名字是否被隐藏规则命中。
func (e *Effective) Hidden(name string) bool {
	for _, re := range e.Hide {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// Store 保存全部元信息（数量通常很少，全部放在内存里）。
type Store struct {
	db    *sql.DB
	mu    sync.RWMutex
	m     map[string]*Meta
	re    map[string][]*regexp.Regexp
	locks map[string][]*Meta // 设了密码的，按折叠后的路径（见 fold）查；同一个写法有几个时按路径排
}

// New 加载元信息。
func New(db *sql.DB) (*Store, error) {
	s := &Store{db: db}
	return s, s.reload()
}

func (s *Store) reload() error {
	rs, err := s.db.Query(`SELECT path, data FROM metas ORDER BY path`)
	if err != nil {
		return err
	}
	defer rs.Close()
	m := map[string]*Meta{}
	re := map[string][]*regexp.Regexp{}
	locks := map[string][]*Meta{}
	for rs.Next() {
		var p, raw string
		rs.Scan(&p, &raw)
		var x Meta
		if json.Unmarshal([]byte(raw), &x) != nil {
			continue
		}
		x.Path = p
		m[p] = &x
		if x.Hide != nil {
			re[p] = compileAll(x.Hide.Value)
		}
		if x.Password != nil {
			f := fold.Path(p)
			locks[f] = append(locks[f], &x)
		}
	}
	s.mu.Lock()
	s.m, s.re, s.locks = m, re, locks
	s.mu.Unlock()
	return nil
}

func compileAll(list []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range list {
		if r, err := regexp.Compile(p); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// List 返回全部元信息（密码字段只报告有没有设置）。
func (s *Store) List() []Meta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Meta, 0, len(s.m))
	for _, m := range s.m {
		c := Meta{Path: m.Path, Hide: m.Hide, Readme: m.Readme, Header: m.Header, Sort: m.Sort, View: m.View}
		if m.Password != nil {
			c.Password = &Field[string]{Value: "", Self: m.Password.Self}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Path < out[b].Path })
	return out
}

// Get 返回某个路径上的原始元信息。
func (s *Store) Get(p string) (Meta, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.m[path.Clean("/"+p)]
	if !ok {
		return Meta{}, false
	}
	return *m, true
}

// Save 保存元信息。password 的值为明文；为空字符串表示保留原来的密码（字段本身为空表示去掉密码）。
// hashPwd 把明文变成哈希（由调用方注入，避免这个包依赖认证模块）。
func (s *Store) Save(in Meta, hashPwd func(string) (string, error)) error {
	if strings.Contains(in.Path, "..") {
		return errors.New("路径不合法")
	}
	in.Path = path.Clean("/" + in.Path)
	if in.Hide != nil {
		for _, p := range in.Hide.Value {
			if _, err := regexp.Compile(p); err != nil {
				return errors.New("隐藏规则不是合法的正则表达式：" + p)
			}
		}
	}
	if in.Sort != nil {
		k, _, _ := strings.Cut(in.Sort.Value, ":")
		if k != "name" && k != "size" && k != "mtime" {
			return errors.New("排序只能按名称、大小或修改时间")
		}
	}
	if in.View != nil && in.View.Value != "list" && in.View.Value != "grid" {
		return errors.New("视图只能是列表或网格")
	}
	old, ok := s.Get(in.Path)
	var copies []Meta
	if in.Password != nil {
		if in.Password.Value == "" {
			if !ok || old.Password == nil {
				return errors.New("请填写目录密码")
			}
			in.Password.Value = old.Password.Value
		} else {
			h, err := hashPwd(in.Password.Value)
			if err != nil {
				return err
			}
			in.Password.Value = h
			if ok && old.Password != nil {
				copies = s.copies(old)
			}
		}
	}
	if in.Readme != nil && len(in.Readme.Value) > 64<<10 || in.Header != nil && len(in.Header.Value) > 64<<10 {
		return errors.New("说明最长 64 KB")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, m := range append(copies, in) {
		if i < len(copies) {
			m.Password = &Field[string]{Value: in.Password.Value, Self: m.Password.Self}
		}
		raw, _ := json.Marshal(m)
		if _, err := tx.Exec(`INSERT INTO metas(path, version, data, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(path) DO UPDATE SET version = excluded.version, data = excluded.data, updated_at = excluded.updated_at`,
			m.Path, version, string(raw), time.Now().Unix()); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.reload()
}

// copies 找出改名时从 m 复制出来的（或者 m 就是从它复制来的）：路径只差大小写这类写法，密码也是同一个。
// 换密码时要一起换，不然在不分大小写的存储上，换个写法用旧密码还进得去。哈希带着随机的盐，一样就说明是复制的。
// 去掉密码时不管它们：分大小写的存储上那可能是另一个目录，跟着去掉就没有限制了。
func (s *Store) copies(m Meta) []Meta {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Meta
	for _, x := range s.locks[fold.Path(m.Path)] {
		if x.Path != m.Path && x.Password.Value == m.Password.Value {
			out = append(out, *x)
		}
	}
	return out
}

// Delete 删除某个路径上的元信息。
func (s *Store) Delete(p string) error {
	if _, err := s.db.Exec(`DELETE FROM metas WHERE path = ?`, path.Clean("/"+p)); err != nil {
		return err
	}
	return s.reload()
}

// LockedUnder 返回 p 下面（不含 p 本身）设了目录密码的路径，照设置里的写法。复制、移动、分享整个目录时要逐个核对这些密码。
func (s *Store) LockedUnder(p string) []string {
	p = fold.Path(path.Clean("/" + p))
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for f, ms := range s.locks {
		if f != p && (p == "/" || strings.HasPrefix(f, p+"/")) {
			for _, m := range ms {
				out = append(out, m.Path)
			}
		}
	}
	sort.Strings(out)
	return out
}

// lockOf 找出 p 上生效的密码设在哪里：从 p 往上取最近的一个，只算 only 认可的（为空时都算）。
// 同一层上正好写着这个路径的优先，没有时看只差大小写这类写法的。调用方持有读锁。
func (s *Store) lockOf(p string, only func(*Meta) bool) *Meta {
	for cur, f := p, fold.Path(p); ; cur, f = path.Dir(cur), path.Dir(f) {
		holds := func(m *Meta) bool {
			return m != nil && m.Password != nil && (cur == p || !m.Password.Self) && (only == nil || only(m))
		}
		if m := s.m[cur]; holds(m) {
			return m
		}
		for _, m := range s.locks[f] {
			if holds(m) {
				return m
			}
		}
		if cur == "/" {
			return nil
		}
	}
}

// Resolve 计算全局路径 p 上实际生效的元信息（逐字段继承）。
//
// 密码连只差大小写这类写法的也算，离得最近的生效。分大小写的存储上那是另一个目录的密码，只要它的话，
// 本来该输上级密码的地方，知道旁边那个目录的密码就进得去了，所以这时原样比较得到的那个（AlsoHash）也要。
func (s *Store) Resolve(p string) *Effective {
	p = path.Clean("/" + p)
	s.mu.RLock()
	defer s.mu.RUnlock()
	e := &Effective{}
	var gotPwd, gotHide, gotReadme, gotHeader, gotSort, gotView bool
	for cur := p; ; cur = path.Dir(cur) {
		if m := s.m[cur]; m != nil {
			self := cur == p
			if !gotPwd && m.Password != nil && (self || !m.Password.Self) {
				e.PasswordPath, e.PasswordHash, gotPwd = cur, m.Password.Value, true
			}
			if !gotHide && m.Hide != nil && (self || !m.Hide.Self) {
				e.Hide, gotHide = s.re[cur], true
			}
			if !gotReadme && m.Readme != nil && (self || !m.Readme.Self) {
				e.Readme, gotReadme = m.Readme.Value, true
			}
			if !gotHeader && m.Header != nil && (self || !m.Header.Self) {
				e.Header, gotHeader = m.Header.Value, true
			}
			if !gotSort && m.Sort != nil && (self || !m.Sort.Self) {
				e.Sort, gotSort = m.Sort.Value, true
			}
			if !gotView && m.View != nil && (self || !m.View.Self) {
				e.View, gotView = m.View.Value, true
			}
		}
		if cur == "/" {
			break
		}
	}
	if m := s.lockOf(p, nil); m != nil && m.Password.Value != e.PasswordHash {
		e.PasswordPath, e.PasswordHash, e.AlsoHash = m.Path, m.Password.Value, e.PasswordHash
	}
	return e
}
