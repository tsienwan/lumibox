package store

import (
	"database/sql"
	"errors"
	"os"
)

// SkipUsedIDs 让 db 新发的编号接在另一个库 old 用到过的后面。从旧备份还原之后调用：备份里记的是做备份那时发到了几号，
// 之后建过的用户、存储的编号会再发一遍，而他们没到期的签名地址、浏览器里开着的旧窗口还在。old 不存在时什么也不做。
func SkipUsedIDs(db *sql.DB, old string) error {
	if _, err := os.Stat(old); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	src, err := OpenRead(old)
	if err != nil {
		return err
	}
	defer src.Close()
	has, err := names(src, `SELECT name FROM sqlite_schema WHERE type = 'table'`)
	if err != nil {
		return err
	}
	tables, err := names(db, `SELECT name FROM sqlite_schema WHERE type = 'table' AND sql LIKE '%AUTOINCREMENT%'`)
	if err != nil {
		return err
	}
	for t := range tables {
		if !has[t] {
			continue
		}
		// 现有的最大编号也算上：换下来的库可能还没升级过，没记着用到了几号。
		var last, used int64
		if err := src.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM ` + t).Scan(&last); err != nil {
			return err
		}
		if has["sqlite_sequence"] {
			if err := src.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM sqlite_sequence WHERE name = ?`, t).Scan(&used); err != nil {
				return err
			}
		}
		if _, err := db.Exec(`INSERT INTO sqlite_sequence(name, seq) SELECT ?1, 0 WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = ?1);
			UPDATE sqlite_sequence SET seq = MAX(seq, ?2) WHERE name = ?1`, t, max(last, used)); err != nil {
			return err
		}
	}
	return nil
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
