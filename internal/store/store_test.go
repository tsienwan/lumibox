package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// 第 27 条迁移不改旧任务，不根据标题或参数猜测原来的请求编号。
func TestMigrateTaskReceipts(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	oldDB(t, p, 26, `INSERT INTO tasks(kind, state, creator_id, title, params, created_at, checkpoint, layout, kept)
		VALUES ('offline', 'failed', 1, '旧下载', '{"v":1}', 1, '进度', '清单', 50)`)
	db := mustOpen(t, p)
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM tasks WHERE kind='offline' AND checkpoint='进度' AND layout='清单' AND kept=50`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("旧下载应该保持原样：%d %v", n, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM task_receipts`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("旧下载不应有回执：%d %v", n, err)
	}
}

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

// 第 23 条迁移：应用密码和 API 令牌的编号不再重用。旧数据一项不差，约束还在；删掉最后一个再新建，编号不会是原来那个。
// 用户已经不在了的那些（用别的工具删过用户）不搬，也不让升级失败。
func TestMigrateCredentialIDs(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := sql.Open("sqlite", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`)
	for i := range 22 {
		if _, err := db.Exec(migrations[i]); err != nil {
			t.Fatalf("第 %d 条：%v", i+1, err)
		}
		db.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, i+1)
	}
	tables := map[string]string{ // 表 → 全部的列
		"app_passwords": "id, user_id, name, prefix, hash, read_only, paths, created_at, last_used",
		"mcp_tokens":    "id, user_id, name, prefix, hash, read_only, paths, allow_settings, expires_at, created_at, last_used",
	}
	for _, q := range []string{
		`INSERT INTO users(id, name, pwd_hash, role, created_at, updated_at) VALUES (1, 'a', 'x', 'user', 0, 0), (2, 'b', 'x', 'user', 0, 0)`,
		`INSERT INTO app_passwords(id, user_id, name, prefix, hash, read_only, paths, created_at, last_used) VALUES
			(2, 1, '手机', 'p2', 'h2', 1, '["/照片","/文档"]', 11, 12), (7, 2, '电视 ''旧''', 'p7', 'h7', 0, '["/"]', 13, 0)`,
		`INSERT INTO mcp_tokens(id, user_id, name, prefix, hash, read_only, paths, allow_settings, expires_at, created_at, last_used) VALUES
			(3, 2, 'ai', 't3', 'h3', 1, '["/文档/\"引号\""]', 0, 99, 21, 22), (5, 1, '脚本', 't5', 'h5', 0, '["/"]', 1, 0, 23, 24)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	dump := func(db *sql.DB, table string) (out string) {
		rs, err := db.Query(`SELECT json_array(` + tables[table] + `) FROM ` + table + ` ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		for rs.Next() {
			var s string
			rs.Scan(&s)
			out += s + "\n"
		}
		return out
	}
	before := map[string]string{}
	for table, cols := range tables {
		before[table] = dump(db, table)
		if _, err := db.Exec(`INSERT INTO ` + table + `(id, user_id, name, prefix, hash, created_at) VALUES (4, 9, '用户没了', 'p4', 'h4', 0)`); err != nil {
			t.Fatal(err)
		}
		var have int
		db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?)`, table).Scan(&have)
		if want := strings.Count(cols, ",") + 1; have != want {
			t.Fatalf("%s 有 %d 列，这里只核对 %d 列", table, have, want)
		}
	}
	db.Close()

	if db, err = Open(p); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	add := func(table, prefix string, uid int) (int64, error) {
		res, err := db.Exec(`INSERT INTO `+table+`(user_id, name, prefix, hash, created_at) VALUES (?, '新', ?, 'h', 0)`, uid, prefix)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	for table, last := range map[string]int64{"app_passwords": 7, "mcp_tokens": 5} {
		if got := dump(db, table); got != before[table] {
			t.Errorf("%s 的旧数据变了：\n%s原来是：\n%s", table, got, before[table])
		}
		var have int
		db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?)`, table).Scan(&have)
		if want := strings.Count(tables[table], ",") + 1; have != want {
			t.Errorf("%s 应该还是 %d 列：%d", table, want, have)
		}
		// 编号最大的那个、连同全部都删掉，再新建的都是没用过的编号。
		for _, del := range []string{` WHERE id = (SELECT MAX(id) FROM ` + table + `)`, ``} {
			if _, err := db.Exec(`DELETE FROM ` + table + del); err != nil {
				t.Fatal(err)
			}
			id, err := add(table, "n1", 1)
			if err != nil || id <= last {
				t.Errorf("%s 的编号重用了：%d（用到过 %d）%v", table, id, last, err)
			}
			last = id
		}
		if _, err := add(table, "n1", 1); err == nil {
			t.Errorf("%s 的 prefix 应该还是不能重复", table)
		}
		if _, err := add(table, "n2", 9); err == nil {
			t.Errorf("%s 应该还是只能属于有的用户", table)
		}
		var id string
		if err := db.QueryRow(`SELECT id FROM ` + table + ` WHERE read_only = 0 AND paths = '["/"]' AND last_used = 0`).Scan(&id); err != nil {
			t.Errorf("%s 的默认值不对：%v", table, err)
		}
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if s := dump(db, "app_passwords") + dump(db, "mcp_tokens"); s != "" {
		t.Errorf("用户删掉以后，他的应用密码和令牌应该一起删掉：%s", s)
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
