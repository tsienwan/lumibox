package access

import (
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/tsienwan/lumibox/internal/follow"
)

// maxCopied 是改名时复制拒绝规则的上限：规则总数超过它就不再复制，也不让改名。
// 规则写的和目录实际的只差大小写时，每次改名都会多一条，不设上限的话，能改名的人可以让规则表一直变长，列目录跟着变慢。
const maxCopied = 1000

// ErrTooMany 表示规则太多，不能再复制。
var ErrTooMany = errors.New("授权规则太多了，请管理员先删掉不用的")

// Carry 让授权规则跟着改名、移动走：先把拒绝规则复制到新位置，两边都有；文件动完之后调用返回的函数。
// 允许规则只在改名时跟着走（见 follow.Move.Renamed），而且要等做完了才改。没有规则要带走时返回的函数为空。
// 路径只差大小写这类写法的拒绝规则也带一份过去，但原来的留着（见 follow.Move.NewFolded）。
func (e *Engine) Carry(mv follow.Move) (func(follow.Result) error, error) {
	type rule struct {
		id       int64
		old, new string
		twin     bool  // 新位置已经有一条一样的
		stay     bool  // 做完了原来的也留着
		copied   int64 // 复制过去的那一条
	}
	var move []rule
	all := e.Rules()
	var still, there []Rule // 做完之后还在原处的；要带到新位置的（路径已经换成新的）
	for _, r := range all {
		if _, ok := mv.New(r.Path); !ok {
			still = append(still, r)
		}
	}
	for _, r := range all {
		np, ok := mv.New(r.Path)
		if !ok || r.Effect == "allow" && !mv.Renamed() {
			continue
		}
		old := r.Path
		r.Path = np
		there = append(there, r)
		move = append(move, rule{id: r.ID, old: old, new: np, twin: slices.ContainsFunc(still, func(x Rule) bool { return same(x, r) })})
	}
	// 新位置上已经有一样的，或者这一次已经带过去一条一样的，就不再复制：不然来回改名一次就多一条。
	// 只看路径写得一模一样的：只差大小写的那一条可能是旁边另一个目录的，它改名时会带着规则走，这里就没有限制了。
	copies := 0
	for _, r := range still {
		np, ok := mv.NewFolded(r.Path)
		if !ok || r.Effect == "allow" {
			continue
		}
		old := r.Path
		r.Path = np
		if slices.ContainsFunc(slices.Concat(still, there), func(x Rule) bool { return same(x, r) }) {
			continue
		}
		if copies++; len(all)+copies > maxCopied {
			return nil, ErrTooMany
		}
		there = append(there, r)
		move = append(move, rule{id: r.ID, old: old, new: np, stay: true})
	}
	if len(move) == 0 {
		return nil, nil
	}
	if err := e.write(func(tx *sql.Tx) error {
		for i, r := range move {
			if r.twin {
				continue
			}
			res, err := tx.Exec(`INSERT INTO rules(subject_kind, subject_id, path, actions, effect, created_at)
				SELECT subject_kind, subject_id, ?, actions, effect, ? FROM rules WHERE id = ? AND effect <> 'allow'`, r.new, time.Now().Unix(), r.id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				move[i].copied, _ = res.LastInsertId()
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return func(res follow.Result) error {
		if res == follow.Partly {
			return nil
		}
		return e.write(func(tx *sql.Tx) error {
			for _, r := range move {
				if res == follow.Done && r.stay {
					continue
				}
				if res == follow.Done {
					var at string
					switch err := tx.QueryRow(`SELECT path FROM rules WHERE id = ?`, r.id).Scan(&at); {
					case errors.Is(err, sql.ErrNoRows):
						continue // 逐个搬文件时已经用复制过去的那一条代替了它
					case err != nil:
						return err
					case at != r.old: // 已经跟着单个文件走了，或者这期间管理员改过
					case r.twin:
						if _, err := tx.Exec(`DELETE FROM rules WHERE id = ?`, r.id); err != nil {
							return err
						}
					default: // 改原来那一条的路径，编号不变
						if _, err := tx.Exec(`UPDATE rules SET path = ? WHERE id = ?`, r.new, r.id); err != nil {
							return err
						}
					}
				}
				if _, err := tx.Exec(`DELETE FROM rules WHERE id = ?`, r.copied); err != nil {
					return err
				}
			}
			return nil
		})
	}, nil
}

// same 报告两条规则是不是写在同一个路径上，内容也一样。
func same(a, b Rule) bool {
	return a.Path == b.Path && a.Effect == b.Effect && a.SubjectKind == b.SubjectKind && a.SubjectID == b.SubjectID && sameActions(a, b)
}

func sameActions(a, b Rule) bool {
	if len(a.Actions) != len(b.Actions) {
		return false
	}
	return !slices.ContainsFunc(a.Actions, func(x Action) bool { return !hasAction(b, x) })
}

func (e *Engine) write(f func(tx *sql.Tx) error) error {
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return e.Reload()
}
