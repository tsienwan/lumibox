package store

import (
	"database/sql"
	"errors"
	"os"
)

// idGap 是接着往后发编号时多空出来的个数：真正用到过几号不一定查得到。
const idGap = 1000

// SkipUsedIDs 让 db 新发的编号避开以前用到过的。从旧备份还原之后调用：备份里记的是做备份那时发到了几号，
// 之后建过的用户、存储的编号会再发一遍，而他们没到期的签名地址、浏览器里开着的旧窗口还在。
//
// old 是换下来的那个库，接在它用到过的后面。换一台机器还原时它不是（或者没有）原来那个库，它也可能坏了、读不出来，
// 所以总是再空出 idGap 个。读不出来时返回原因，编号照样空出来了。
func SkipUsedIDs(db *sql.DB, old string) error {
	tables, err := names(db, `SELECT name FROM sqlite_schema WHERE type = 'table' AND sql LIKE '%AUTOINCREMENT%'`)
	if err != nil {
		return err
	}
	used, oldErr := usedIDs(old, tables)
	for t := range tables {
		if _, err := db.Exec(`INSERT INTO sqlite_sequence(name, seq) SELECT ?1, 0 WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = ?1);
			UPDATE sqlite_sequence SET seq = MAX(seq, ?2) + ?3 WHERE name = ?1`, t, used[t], idGap); err != nil {
			return err
		}
	}
	return oldErr
}

// usedIDs 读出 path 这个库里 tables 各用到了几号。没有这个库时是空的。
func usedIDs(path string, tables map[string]bool) (map[string]int64, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	db, err := OpenRead(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	has, err := names(db, `SELECT name FROM sqlite_schema WHERE type = 'table'`)
	if err != nil {
		return nil, err
	}
	used := map[string]int64{}
	for t := range tables {
		if !has[t] {
			continue
		}
		// 现有的最大编号也算上：换下来的库可能还没升级过，没记着用到了几号。
		var last, seq int64
		if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM ` + t).Scan(&last); err != nil {
			return used, err
		}
		if has["sqlite_sequence"] {
			if err := db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM sqlite_sequence WHERE name = ?`, t).Scan(&seq); err != nil {
				return used, err
			}
		}
		used[t] = max(last, seq)
	}
	return used, nil
}

func names(db *sql.DB, q string) (map[string]bool, error) {
	rs, err := db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := map[string]bool{}
	for rs.Next() {
		var n string
		if err := rs.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rs.Err()
}
