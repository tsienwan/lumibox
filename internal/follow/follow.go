// Package follow 说明一次改名、移动把哪个路径变成了哪个。
//
// 目录密码、授权规则、分享这些设置是按路径存的，靠它跟着文件夹走，分两步：
//
//  1. 动文件之前，先把限制（目录密码和其他目录设置、拒绝规则）复制到新位置；复制不过去就不动文件。
//  2. 做完之后去掉旧位置上的；没做成就撤回复制过去的。
//
// 这样中间不管停在哪一步，多出来的只会是限制，不会有一刻内容在新位置上却没有限制。
package follow

import (
	"database/sql"
	"path"
	"strings"

	"github.com/tsienwan/lumibox/internal/fold"
)

// Move 是一次改名或移动：From 连同下面的内容变成 To。
type Move struct {
	From, To string
	// Stay 是挂在 From 下面的其他存储：它们没有动。
	Stay []string
	// Taken 是挂在 To 下面的其他存储：那里看到的是它们的内容，已有的设置要留着。
	Taken []string
	// Merge 表示 To 原来就有内容，是并进去的。
	Merge bool
	// Vacant 确认 To 那里没有东西，有就返回错误；为空时不用确认。往新位置写会盖过那里原有的设置之前要先问它：
	// 不然改名虽然不会成功，那里的密码却会有一会儿是别人的。
	Vacant func() error
}

// Result 是动完文件的结果。
type Result int

const (
	// Undone 表示没有动成：撤回复制过去的限制。
	Undone Result = iota
	// Partly 表示有的过去了、有的还在原处，或者不确定动没动成：两边的限制都留着。
	Partly
	// Done 表示全部过去了。
	Done
)

func trimSlash(p string) string { return strings.TrimSuffix(p, "/") }

// Inside 报告 p 是不是 root 自己或者在它里面。按路径段比较：/a/bc 不在 /a/b 里面。
func Inside(root, p string) bool { return p == root || strings.HasPrefix(p, trimSlash(root)+"/") }

func insideAny(roots []string, p string) bool {
	for _, r := range roots {
		if Inside(r, p) {
			return true
		}
	}
	return false
}

// New 返回原来的路径 p 现在在哪里；它没有跟着动时返回 false。
func (m Move) New(p string) (string, bool) {
	if !Inside(m.From, p) || insideAny(m.Stay, p) {
		return "", false
	}
	return path.Join(m.To, strings.TrimPrefix(p, trimSlash(m.From))), true
}

// NewFolded 和 New 一样，只是 From 和 p 上面那几段只差大小写这类写法时也算（见 fold）。
// 只给限制用：不分大小写的存储上，动的可能就是 p 所在的那个目录，新位置上也要有这条限制。
// 换过去还是同一个写法的不算，原来的限制本来就管着那里。
//
// 分大小写的存储上 p 却是另一个目录的，所以调用方只能复制一份过去，不能把 p 上的去掉。
func (m Move) NewFolded(p string) (string, bool) {
	if np, ok := m.New(p); ok {
		return np, true
	}
	if insideAny(m.Stay, p) || !Inside(fold.Path(m.From), fold.Path(p)) {
		return "", false
	}
	rest := strings.Split(p, "/")[len(strings.Split(m.From, "/")):] // 两边段数一样，去掉上面那几段
	np := path.Join(m.To, path.Join(rest...))
	return np, fold.Path(np) != fold.Path(p)
}

// InTaken 报告新位置 p 是不是在挂在那里的其他存储里：搬过去的内容被它盖住了，看到的是它的。
func (m Move) InTaken(p string) bool { return insideAny(m.Taken, p) }

// Keeps 报告新位置 p 那里是不是本来就有别的内容：是的话，那里已有的设置优先。
func (m Move) Keeps(p string) bool { return m.Merge || m.InTaken(p) }

// Renamed 报告是不是还在原来的目录里、只换了名字。
// 只有这时才带上给别人开的口子（允许规则、分享、收文件链接）：换到别的目录可能就是为了收起来，
// 口子跟过去的话，本来想藏的东西别人还看得到。
func (m Move) Renamed() bool {
	return path.Dir(m.From) == path.Dir(m.To) && !Inside(m.From, m.To) && !Inside(m.To, m.From)
}

// Rows 让 table 的 path 列跟着走。只用在 Renamed 的时候：新旧位置不重叠，逐个改不会改到刚改过的。
func (m Move) Rows(db *sql.DB, table string) error {
	where, args := Under(m.From)
	rs, err := db.Query(`SELECT DISTINCT path FROM `+table+` WHERE `+where, args...)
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
	if err := rs.Err(); err != nil || len(paths) == 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range paths {
		if np, ok := m.New(p); ok {
			if _, err := tx.Exec(`UPDATE `+table+` SET path = ? WHERE path = ?`, np, p); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// Under 是“path 是 p 自己或者在它下面”的 SQL 条件。用区间而不是 LIKE：名字里的 % 和 _ 不用转义。
func Under(p string) (where string, args []any) {
	p = trimSlash(p)
	return `(path = ? OR (path > ? AND path < ?))`, []any{p, p + "/", p + "0"} // '0' 是 '/' 的下一个字符
}
