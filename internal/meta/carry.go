package meta

import (
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/tsienwan/lumibox/internal/fold"
	"github.com/tsienwan/lumibox/internal/follow"
)

// carried 是一个新位置上的变化。空串表示那里没有设置。
type carried struct {
	path  string
	old   string // 动之前那里的设置
	now   string // 动的过程中：原来的和带过来的都算数
	final string // 做完之后
}

// ErrPasswords 表示要并进去的目录和原来就在那里的目录，密码不一样。
var ErrPasswords = errors.New("目标里已经有同名的目录，两边要的密码不一样，合到一起就分不清该用哪个了。请先给其中一个改个名字")

// Carry 让目录设置（密码、隐藏、说明、排序、视图）跟着改名、移动走：先复制到新位置，两边都有；
// 文件动完之后调用返回的函数。没有设置要带走时返回的函数为空。
func (s *Store) Carry(mv follow.Move) (func(follow.Result) error, error) {
	if !s.touches(mv) {
		return nil, nil
	}
	if mv.Vacant != nil {
		if err := mv.Vacant(); err != nil {
			return nil, err
		}
	}
	s.mu.RLock()
	if mv.Merge && s.clash(mv) {
		s.mu.RUnlock()
		return nil, ErrPasswords
	}
	src := map[string]*Meta{}  // 旧路径 → 设置
	take := map[string]*Meta{} // 新位置 → 带过去的设置
	for p, m := range s.m {
		if np, ok := mv.New(p); ok {
			src[p], take[np] = m, m
		}
	}
	// 只差大小写这类写法的路径上的密码也管着要动的目录：复制一份过去，原来的留着（见 follow.Move.NewFolded）。
	for _, p := range slices.Sorted(maps.Keys(s.m)) {
		if np, ok := mv.NewFolded(p); ok && src[p] == nil && s.m[p].Password != nil {
			x := Meta{Path: np}
			if take[np] != nil {
				x = *take[np]
			}
			x.Password = first(x.Password, s.m[p].Password)
			take[np] = &x
		}
	}
	var to []carried
	for np, m := range take {
		if s.already(np, m.Password, mv) {
			x := *m
			x.Password = nil
			m = &x
		}
		c := carried{path: np}
		if there := s.m[np]; there != nil {
			c.old = encode(*there)
		}
		switch {
		case mv.Keeps(np):
			c.now = encode(s.into(np, m))
			c.final = c.now
		case src[np] != nil: // 那里的设置自己也要搬走（挂载路径换到了自己下面时才会这样）
			c.now = encode(s.into(np, m))
			c.final = encode(over(np, m, nil))
		default:
			c.now = encode(over(np, m, s.m[np]))
			c.final = c.now
		}
		to = append(to, c)
	}
	s.mu.RUnlock()
	if len(to) == 0 {
		return nil, nil
	}
	if err := s.write(func(put func(p, was, now string) error) error {
		for _, c := range to {
			if err := put(c.path, c.old, c.now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return func(r follow.Result) error {
		if r == follow.Partly {
			return nil
		}
		return s.write(func(put func(p, was, now string) error) error {
			var errs []error
			for _, c := range to {
				if r == follow.Undone {
					errs = append(errs, put(c.path, c.now, c.old))
				} else {
					errs = append(errs, put(c.path, c.now, c.final))
				}
			}
			for p, m := range src {
				if r == follow.Done && !slices.ContainsFunc(to, func(c carried) bool { return c.path == p }) {
					errs = append(errs, put(p, encode(*m), ""))
				}
			}
			for _, err := range errs {
				if err != nil && !errors.Is(err, errChanged) { // 这期间管理员改过的，以改过的为准
					return err
				}
			}
			return nil
		})
	}, nil
}

// already 报告新位置 p 上是不是已经要同一个密码，只是设在只差大小写这类写法的路径上，而且做完之后还在那里。
// 是的话不用再带一份过去：不然来回改名一次就多一份，管理员在原来那一份上换了新密码，这里要的还是旧的。
// 哈希带着随机的盐，一样就说明本来就是从那里复制来的。
func (s *Store) already(p string, pwd *Field[string], mv follow.Move) bool {
	if m := s.m[p]; pwd == nil || m != nil && m.Password != nil { // 正好写着 p 的有自己的密码时，要换成带过去的
		return false
	}
	for _, m := range s.locks[fold.Path(p)] {
		if _, moves := mv.New(m.Path); !moves {
			return *m.Password == *pwd // 几个写法都有时生效的是第一个，见 lockOf
		}
	}
	return false
}

// touches 报告有没有设置要跟着走。
func (s *Store) touches(mv follow.Move) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for p, m := range s.m {
		if _, ok := mv.New(p); ok {
			return true
		}
		if _, ok := mv.NewFolded(p); ok && m.Password != nil {
			return true
		}
	}
	return false
}

// clash 报告并到一起之后，有没有哪个地方两边原来要的密码不一样：留哪个都会让只知道它的人看到另一边的内容。
func (s *Store) clash(mv follow.Move) bool {
	there := follow.Move{From: mv.From, To: mv.To}
	back := follow.Move{From: mv.To, To: mv.From, Stay: mv.Taken}
	differ := func(from, to string) bool {
		a := s.lockOf(from, func(m *Meta) bool { // 只算跟着走的，从上级继承来的不跟着走
			_, ok := mv.NewFolded(m.Path)
			return ok
		})
		b := s.lockOf(to, nil)
		return a != nil && b != nil && a.Password.Value != b.Password.Value
	}
	for p := range s.m { // 两边都换成原样写在 From、To 下面的路径再比
		if np, ok := mv.NewFolded(p); ok && !mv.InTaken(np) {
			if op, _ := back.New(np); differ(op, np) {
				return true
			}
		}
		if op, ok := back.NewFolded(p); ok {
			if np, _ := there.New(op); differ(op, np) {
				return true
			}
		}
	}
	return false
}

func (s *Store) at(p string) *Meta { return s.m[p] }

func hidden(m *Meta) *Field[[]string] { return m.Hide }

// nearest 找出 p 上生效的字段：从 p 往上，取最近一个设置了它的。密码不一样，见 lockOf。
func nearest[T any](p string, at func(string) *Meta, field func(*Meta) *Field[T]) *Field[T] {
	for cur := p; ; cur = path.Dir(cur) {
		if m := at(cur); m != nil {
			if f := field(m); f != nil && (cur == p || !f.Self) {
				return f
			}
		}
		if cur == "/" {
			return nil
		}
	}
}

// over 是整个换到 p 之后的设置：以带过来的 mine 为准，它没设的字段才用那里遗留的（there 可以为空）。
func over(p string, mine, there *Meta) Meta {
	m := *mine
	m.Path = p
	if there != nil {
		m = Meta{Path: p, Password: first(mine.Password, there.Password), Hide: first(mine.Hide, there.Hide), Readme: first(mine.Readme, there.Readme),
			Header: first(mine.Header, there.Header), Sort: first(mine.Sort, there.Sort), View: first(mine.View, there.View)}
	}
	return m
}

// into 是并进 p 之后的设置：那里原来有内容，已有的字段不动，没设的才补上；隐藏规则两边的都算。
// 那里本来就要密码（包括从上级继承的）时不带密码过去，免得换成别的。
func (s *Store) into(p string, mine *Meta) Meta {
	there := s.m[p]
	if there == nil {
		there = &Meta{}
	}
	m := over(p, there, mine)
	if s.lockOf(p, nil) != nil {
		m.Password = there.Password
	}
	if h := nearest(p, s.at, hidden); h != nil && mine.Hide != nil {
		all := slices.Clone(h.Value)
		for _, re := range mine.Hide.Value {
			if !slices.Contains(all, re) {
				all = append(all, re)
			}
		}
		m.Hide = &Field[[]string]{Value: all, Self: mine.Hide.Self && (there.Hide == nil || there.Hide.Self)}
	}
	return m
}

func first[T any](a, b *Field[T]) *Field[T] {
	if a != nil {
		return a
	}
	return b
}

// encode 返回空串表示什么都没设。
func encode(m Meta) string {
	if m == (Meta{Path: m.Path}) {
		return ""
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

var errChanged = errors.New("目录设置刚刚被改过，请再试一次")

// write 在一个事务里改几个路径上的设置，然后重新加载。put 把 p 上的 was 换成 now（空串表示没有）；
// 那里已经不是 was 了（管理员刚改过）就不动，返回 errChanged。
func (s *Store) write(f func(put func(p, was, now string) error) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	put := func(p, was, now string) error {
		if was == now {
			return nil
		}
		var raw string
		var cur Meta
		if err := tx.QueryRow(`SELECT data FROM metas WHERE path = ?`, p).Scan(&raw); err == nil && json.Unmarshal([]byte(raw), &cur) == nil {
			cur.Path = p
			raw = encode(cur)
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if raw != was {
			return errChanged
		}
		if now == "" {
			_, err := tx.Exec(`DELETE FROM metas WHERE path = ?`, p)
			return err
		}
		_, err := tx.Exec(`INSERT INTO metas(path, version, data, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT(path) DO UPDATE SET version = excluded.version, data = excluded.data, updated_at = excluded.updated_at`, p, version, now, time.Now().Unix())
		return err
	}
	if err := f(put); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.reload()
}
