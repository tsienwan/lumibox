package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// 第 11 条迁移：应用密码和 API 令牌原来的单个目录变成只有一项的目录列表，旧的 path 列删掉。
func TestMigrateScopes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := sql.Open("sqlite", "file:"+p+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`)
	for i := 0; i < 10; i++ {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatalf("第 %d 条：%v", i+1, err)
		}
		db.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, i+1)
	}
	db.Exec(`INSERT INTO users(id, name, pwd_hash, role, created_at, updated_at) VALUES (1, 'a', 'x', 'user', 0, 0)`)
	db.Exec(`INSERT INTO app_passwords(user_id, name, prefix, hash, path, created_at) VALUES (1, '手机', 'p1', 'h', '/照片', 0), (1, '全部', 'p2', 'h', '/', 0)`)
	db.Exec(`INSERT INTO mcp_tokens(user_id, name, prefix, hash, path, created_at) VALUES (1, 'ai', 't1', 'h', '/文档/"引号"', 0)`)
	db.Close()

	db, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	want := map[string]string{"p1": `["/照片"]`, "p2": `["/"]`}
	for prefix, w := range want {
		var got string
		db.QueryRow(`SELECT paths FROM app_passwords WHERE prefix = ?`, prefix).Scan(&got)
		if got != w {
			t.Errorf("应用密码 %s：%s，期望 %s", prefix, got, w)
		}
	}
	var got string
	db.QueryRow(`SELECT paths FROM mcp_tokens WHERE prefix = 't1'`).Scan(&got)
	if got != `["/文档/\"引号\""]` {
		t.Errorf("API 令牌：%s", got)
	}
	if _, err := db.Exec(`SELECT path FROM app_passwords`); err == nil {
		t.Error("旧的 path 列应该删掉")
	}
}

// 第 18 条迁移：播放进度补上所在的目录，看完了的（0）去掉。
func TestMigrateProgress(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := sql.Open("sqlite", "file:"+p+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`)
	for i := range 17 {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatalf("第 %d 条：%v", i+1, err)
		}
		db.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, i+1)
	}
	db.Exec(`INSERT INTO users(id, name, pwd_hash, role, created_at, updated_at) VALUES (1, 'a', 'x', 'user', 0, 0)`)
	db.Exec(`INSERT INTO play_progress(user_id, path, seconds, updated_at) VALUES (1, '/影片/第 1 季/a.b.mp4', 5, 0), (1, '/顶层.mp4', 6, 0), (1, '/影片/看完.mp4', 0, 0)`)
	db.Close()

	if db, err = Open(p); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	want := map[string]string{"/影片/第 1 季/a.b.mp4": "/影片/第 1 季", "/顶层.mp4": "/"}
	for path, w := range want {
		var got string
		if db.QueryRow(`SELECT parent FROM play_progress WHERE path = ?`, path).Scan(&got); got != w {
			t.Errorf("%s：%q，期望 %q", path, got, w)
		}
	}
	var n int
	if db.QueryRow(`SELECT COUNT(*) FROM play_progress`).Scan(&n); n != 2 {
		t.Errorf("看完了的应该去掉：还有 %d 条", n)
	}
}

// 只读的连接：写不进去；另一边有没提交的写入时照样能读，提交之后马上看得到。
func TestOpenRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ro, err := OpenRead(p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Exec(`INSERT INTO groups(name, created_at) VALUES ('甲', 1)`); err == nil {
		t.Fatal("只读的连接不应该能写")
	}
	count := func() (n int) {
		if err := ro.QueryRow(`SELECT COUNT(*) FROM groups`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO groups(name, created_at) VALUES ('乙', 1)`); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("没提交的不该看到：%d", n)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("提交之后应该马上看到：%d", n)
	}
}

// 服务运行时可能还有一个写者（命令行重设密码）。先读后写的事务不能因为中间别处写过就失败，要排队等。
func TestTwoWriters(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lumibox.db")
	var dbs [2]*sql.DB
	for i := range dbs {
		db, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		dbs[i] = db
	}
	if _, err := dbs[0].Exec(`INSERT INTO groups(name, created_at) VALUES ('甲', 0)`); err != nil {
		t.Fatal(err)
	}
	add := func(db *sql.DB) error {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var n int
		if err := tx.QueryRow(`SELECT created_at FROM groups WHERE name = '甲'`).Scan(&n); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE groups SET created_at = ? WHERE name = '甲'`, n+1); err != nil {
			return err
		}
		return tx.Commit()
	}
	const each = 40
	errs := make(chan error, len(dbs))
	for _, db := range dbs {
		go func() {
			for range each {
				if err := add(db); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}()
	}
	for range dbs {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	var n int
	if err := dbs[0].QueryRow(`SELECT created_at FROM groups WHERE name = '甲'`).Scan(&n); err != nil || n != each*len(dbs) {
		t.Fatalf("应该加到 %d：%d %v", each*len(dbs), n, err)
	}
}
