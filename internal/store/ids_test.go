package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// 编号不能重用的表里，新建一行最少要写哪些（不写编号，和直接 INSERT 的代码一样）。? 每次不同。
var newRow = map[string]string{
	"users":         `INSERT INTO users(name, pwd_hash, role, created_at, updated_at) VALUES (?, 'x', 'user', 0, 0)`,
	"groups":        `INSERT INTO groups(name, created_at) VALUES (?, 0)`,
	"rules":         `INSERT INTO rules(subject_kind, path, actions, effect, created_at) VALUES ('everyone', '/' || ?, 'read', 'allow', 0)`,
	"storages":      `INSERT INTO storages(mount_path, driver, config, created_at, updated_at) VALUES ('/' || ?, 'local', '{}', 0, 0)`,
	"tasks":         `INSERT INTO tasks(kind, state, creator_id, title, params, created_at) VALUES ('copy', 'waiting', 1, ?, '{}', 0)`,
	"favorites":     `INSERT INTO favorites(user_id, path, parent, is_dir, shown, pos) VALUES (1, '/' || ?, '/', 1, '/', 0)`,
	"versions":      `INSERT INTO versions(loc_id, path, token, name, size, mtime, at) VALUES (1, '/a', ?, 'a', 0, 0, 0)`,
	"app_passwords": `INSERT INTO app_passwords(user_id, name, prefix, hash, created_at) VALUES (1, 'a', ?, 'h', 0)`,
	"mcp_tokens":    `INSERT INTO mcp_tokens(user_id, name, prefix, hash, created_at) VALUES (1, 'a', ?, 'h', 0)`,
	"trash":         `INSERT INTO trash(storage_id, path, loc_id, token, name, deleted_at) VALUES (1, '/a', 1, ?, 'a', 0)`,
	"events":        `INSERT INTO events(at, via, action, target) VALUES (0, 'web', 'file.upload', ?)`,
	"schedules":     `INSERT INTO schedules(kind, spec, created_by, created_at, updated_at) VALUES (?, '{}', 1, 0, 0)`,
}

// 编号可以重用的表，和为什么。
var reusable = map[string]string{
	"site_logo":    "只有一行",
	"search_nodes": "只在搜索索引里和全文索引对应",
	"share_log":    "只用来排先后，从不交出去",
}

var rowNo int

func insert(t *testing.T, db *sql.DB, table string) int64 {
	t.Helper()
	rowNo++
	res, err := db.Exec(newRow[table], fmt.Sprint("n", rowNo))
	if err != nil {
		t.Fatalf("%s：%v", table, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// 每张有编号的表都不重用编号：删掉最大的、删光，再直接 INSERT，拿到的都是没用过的。
// 以后新加的表忘了写 AUTOINCREMENT，或者重建表时丢了，在这里过不去。
func TestIDsNeverReused(t *testing.T) {
	db := mustOpen(t, filepath.Join(t.TempDir(), "t.db"))
	defer db.Close()
	if id := insert(t, db, "users"); id != 1 { // 别的表要引用 1 号
		t.Errorf("全新的库应该从 1 开始编号：%d", id)
	}
	rs, err := db.Query(`SELECT s.name, s.sql LIKE '%AUTOINCREMENT%' FROM sqlite_schema s JOIN pragma_table_info(s.name) c
		WHERE s.type = 'table' AND s.name NOT LIKE 'search\_fts%' ESCAPE '\' AND c.name = 'id' AND c.pk = 1 AND c.type = 'INTEGER' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rs.Next() {
		var name string
		var stable bool
		if err := rs.Scan(&name, &stable); err != nil {
			t.Fatal(err)
		}
		if stable == (reusable[name] != "") {
			t.Errorf("%s：编号会交到外面去的要写 AUTOINCREMENT；确实不会的，写进 reusable 并说明为什么", name)
		}
		if stable {
			tables = append(tables, name)
		}
	}
	rs.Close()
	if len(tables) < len(newRow) {
		t.Errorf("只找到 %v", tables)
	}
	for _, table := range tables {
		if newRow[table] == "" {
			t.Errorf("%s 没有测：在 newRow 里补上怎么新建一行", table)
			continue
		}
		last := insert(t, db, table)
		for _, which := range []string{`id = (SELECT MAX(id) FROM ` + table + `)`, `id > 1`, `id > 1`} {
			if _, err := db.Exec(`DELETE FROM ` + table + ` WHERE ` + which); err != nil {
				t.Fatal(err)
			}
			id := insert(t, db, table)
			if id <= last {
				t.Errorf("%s 的编号重用了：%d（用到过 %d）", table, id, last)
			}
			last = id
		}
	}
	// 备份、升级前的快照都是这样存出来的：里面也要记得用到了几号。
	if _, err := db.Exec(`DELETE FROM users WHERE id > 1`); err != nil {
		t.Fatal(err)
	}
	last := insert(t, db, "users")
	db.Exec(`DELETE FROM users WHERE id = ?`, last)
	p := filepath.Join(t.TempDir(), "copy.db")
	if _, err := db.Exec(`VACUUM INTO ?`, p); err != nil {
		t.Fatal(err)
	}
	copied := mustOpen(t, p)
	defer copied.Close()
	if _, err := copied.Exec(`VACUUM`); err != nil {
		t.Fatal(err)
	}
	if id := insert(t, copied, "users"); id <= last {
		t.Errorf("存出来的库里编号重用了：%d（用到过 %d）", id, last)
	}
}

// oldDB 建一个只执行到第 n 条迁移的库。不打开外键检查，好放进用别的工具改过之后剩下的行。
func oldDB(t *testing.T, p string, n int, fill ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%v：%s", err, q)
		}
	}
	run(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)`)
	for i := range n {
		run(migrations[i])
		run(`INSERT INTO schema_migrations(version) VALUES (?)`, i+1)
	}
	for _, q := range fill {
		run(q)
	}
}

// v23 是升级之前的一整套数据，每张表都有：两个管理员、停用的用户、组、规则、按组限定的存储、分享、任务和失败项、
// 定时任务、回收站、收藏、历史版本、流量……用户、组、存储、任务里编号最大的那个，别处都没记着。
var v23 = []string{
	`INSERT INTO users(id, name, pwd_hash, role, root, disabled, created_at, updated_at, recent_off) VALUES
		(1, 'admin', 'h1', 'admin', '/', 0, 10, 11, 0), (2, 'bob', 'h2', 'user', '/家庭', 0, 12, 13, 1), (5, 'Eve', 'h5', 'user', '/', 1, 14, 15, 0), (6, 'root2', 'h6', 'admin', '/甲''乙', 0, 16, 17, 0), (7, 'idle', 'h7', 'user', '/', 0, 18, 19, 0)`,
	`INSERT INTO sessions(id_hash, user_id, created_at, seen_at, expires_at, ip, ua, sid, persistent) VALUES ('s1', 1, 1, 2, 3, '192.0.2.1', 'UA', 'a', 1), ('s2', 6, 1, 2, 3, '192.0.2.2', '', 'b', 0)`,
	`INSERT INTO secrets(name, nonce, sealed, updated_at) VALUES ('auth/totp/1', x'01', x'0203', 1), ('storage/3/password', x'00ff', x'', 2), ('system/sign/1', x'04', x'05', 3)`,
	`INSERT INTO settings(key, version, value, updated_at) VALUES ('site', 1, '{"title":"网盘"}', 1), ('oidc', 1, '{"providers":[{"id":"sso","default_group":2},{"id":"b","default_group":0}]}', 2)`,
	`INSERT INTO storages(id, mount_path, driver, config, remark, sort_order, cache_ttl, disabled, created_at, updated_at, icon, quota, proxy, proxy_user, trash) VALUES
		(1, '/家庭', 'local', '{"root":"/data"}', '备注', 1, 60, 0, 1, 2, 'photo', '{"show":true}', '', '', 'on'), (3, '/云', 's3', '{"password":"ref:storage/3/password"}', '', 0, 0, 1, 3, 4, '', '', 'socks5://192.0.2.10:1080', 'u', ''), (6, '/空', 'local', '{}', '', 2, 0, 0, 5, 6, '', '', '', '', '')`,
	`INSERT INTO groups(id, name, created_at) VALUES (1, '家人', 1), (2, '朋友', 2), (3, '空组', 3)`,
	`INSERT INTO user_groups(user_id, group_id) VALUES (2, 1), (5, 1), (5, 2)`,
	`INSERT INTO storage_groups(storage_id, group_id) VALUES (3, 1), (3, 2)`,
	`INSERT INTO rules(id, subject_kind, subject_id, path, actions, effect, created_at) VALUES (1, 'everyone', 0, '/', 'list', 'allow', 1), (4, 'user', 2, '/家庭', 'list,read', 'allow', 2), (9, 'group', 2, '/云/私', 'read', 'deny', 3)`,
	`INSERT INTO metas(path, version, data, updated_at) VALUES ('/家庭', 1, '{"readme":"你好"}', 1)`,
	`INSERT INTO shares(id, creator_id, pwd_hash, expires_at, max_access, accessed, remark, created_at) VALUES ('abc', 2, 'p', 9, 5, 1, '给奶奶', 1), ('def', 6, '', 0, 0, 0, '', 2)`,
	`INSERT INTO share_paths(share_id, idx, path) VALUES ('abc', 0, '/家庭/照片'), ('abc', 1, '/家庭/视频'), ('def', 0, '/云')`,
	`INSERT INTO share_visits(share_id, ip, at) VALUES ('abc', '192.0.2.9', 5)`,
	`INSERT INTO share_log(id, share_id, at, ip, origin, action, path) VALUES (3, 'abc', 5, '192.0.2.9', 'wan', 'open', '')`,
	`INSERT INTO share_days(share_id, day, visits, downloads) VALUES ('abc', '2026-01-02', 3, 4)`,
	`INSERT INTO receive_links(id, creator_id, path, title, exts, files, bytes, created_at) VALUES ('r1', 2, '/家庭/收', '作业', 'pdf', 2, 99, 1)`,
	`INSERT INTO totp(user_id, last_step, enabled_at) VALUES (1, 77, 1)`,
	`INSERT INTO recovery_codes(user_id, code_hash, used_at) VALUES (1, 'c1', 0), (1, 'c2', 8)`,
	`INSERT INTO passkeys(id, user_id, name, credential, version, created_at, last_used) VALUES (x'aa00', 1, '电脑', '{}', 1, 1, 2)`,
	`INSERT INTO oidc_links(provider, subject, user_id, created_at) VALUES ('sso', 'sub', 5, 1)`,
	`INSERT INTO user_avatars(user_id, data, updated_at) VALUES (2, x'89504e47', 1)`,
	`INSERT INTO site_logo(id, data, updated_at) VALUES (1, x'89', 1)`,
	`INSERT INTO app_passwords(id, user_id, name, prefix, hash, read_only, paths, created_at, last_used) VALUES (4, 2, '电视', 'p4', 'h', 1, '["/家庭"]', 1, 2)`,
	`INSERT INTO mcp_tokens(id, user_id, name, prefix, hash, read_only, paths, allow_settings, expires_at, created_at) VALUES (2, 1, 'ai', 't2', 'h', 0, '["/"]', 1, 9, 1)`,
	`INSERT INTO tasks(id, kind, state, creator_id, title, params, checkpoint, done_items, error, retries, created_at, finished_at) VALUES
		(7, 'copy', 'failed', 2, '复制', '{"v":1,"src":["/家庭/a"],"dst":"/云"}', '3', 3, '1 项失败', 2, 1, 2), (8, 'sync', 'waiting', 1, '同步', '{"v":1,"schedule":2}', '', 0, '', 0, 3, 0), (9, 'copy', 'succeeded', 2, '复制', '{"v":1}', '', 1, '', 0, 4, 5)`,
	`INSERT INTO task_failures(task_id, path, error) VALUES (7, '/家庭/a', '空间不够')`,
	`INSERT INTO schedules(id, kind, spec, params, enabled, created_by, created_at, updated_at, last_at, last_task, last_state, state) VALUES (2, 'sync', '{"every":"day"}', '{"v":1}', 1, 1, 1, 2, 3, 8, 'waiting', '{"held":0}')`,
	`INSERT INTO sync_files(schedule_id, path, size, mtime) VALUES (2, 'a.txt', 5, 6)`,
	`INSERT INTO trash(id, storage_id, path, loc_id, token, name, size, user_id, deleted_at) VALUES (3, 1, '/旧.txt', 1, '1-t-a', '旧.txt', 9, 2, 1), (5, 3, '/x', 1, '1-t-b', 'x', -1, 0, 2)`,
	`INSERT INTO events(id, at, user_id, user_name, via, client, ip, action, target, n, detail) VALUES (11, 1, 2, 'bob', 'web', '', '192.0.2.3', 'file.upload', '/家庭/a' || char(10) || '/家庭/b', 2, ''), (12, 2, 1, 'admin', 'mcp', 'ai', '', 'task.retry', '#7', 1, 'copy')`,
	`INSERT INTO photo_times(key, taken, wall, seen) VALUES (x'0102', 1, 2, 3)`,
	`INSERT INTO versions(id, loc_id, path, token, name, size, mtime, at, state) VALUES (6, 1, '/a', 'v-1-t-c', 'a', 1, 2, 3, 1)`,
	`INSERT INTO traffic(day, loc_id, user_id, source, bytes_in, bytes_out) VALUES ('2026-01-02', 1, 2, 'web', 3, 4), ('2026-01-02', 3, 0, 'share', 0, 9)`,
	`INSERT INTO favorites(id, user_id, path, parent, is_dir, shown, pos) VALUES (2, 2, '/家庭/照片', '/家庭', 1, '/照片', 0), (4, 6, '/云', '/', 1, '/云', 1)`,
	`INSERT INTO recent(user_id, kind, path, parent, is_dir, at) VALUES (2, 'open', '/家庭/a', '/家庭', 0, 1)`,
	`INSERT INTO play_progress(user_id, path, seconds, updated_at, total, parent) VALUES (2, '/家庭/片.mp4', 5.5, 1, 100, '/家庭')`,
	`INSERT INTO search_nodes(id, path, parent, name, is_dir, size, mtime, indexed_at) VALUES (1, '/家庭/海边照片', '/家庭', '海边照片', 0, 1, 2, 3)`,
}

// dump 把整个库读出来：每张表的每一行（逐列，连类型）和每个表、索引、触发器的定义。
func dump(t *testing.T, p string) (rows, schema map[string]string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	list := func(q string, args ...any) (out [][2]string) {
		t.Helper()
		rs, err := db.Query(q, args...)
		if err != nil {
			t.Fatalf("%v：%s", err, q)
		}
		defer rs.Close()
		for rs.Next() {
			var a, b string
			if err := rs.Scan(&a, &b); err != nil {
				t.Fatal(err)
			}
			out = append(out, [2]string{a, b})
		}
		if err := rs.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	rows, schema = map[string]string{}, map[string]string{}
	for _, o := range list(`SELECT type || ' ' || name, COALESCE(sql, '') FROM sqlite_schema`) {
		schema[o[0]] = o[1]
		table, ok := strings.CutPrefix(o[0], "table ")
		if !ok || table == "schema_migrations" || table == "sqlite_sequence" {
			continue
		}
		var cols []string
		for _, c := range list(`SELECT '', name FROM pragma_table_info(?)`, table) {
			cols = append(cols, `quote("`+c[1]+`")`)
		}
		var lines []string
		for _, r := range list(`SELECT '', ` + strings.Join(cols, ` || '|' || `) + ` FROM "` + table + `"`) {
			lines = append(lines, r[1])
		}
		sort.Strings(lines)
		rows[table] = strings.Join(lines, "\n")
	}
	return rows, schema
}

func same(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	for k, w := range want {
		if g, ok := got[k]; !ok {
			t.Errorf("%s：%s 没了", what, k)
		} else if g != w {
			t.Errorf("%s：%s 变了：\n%s\n原来是：\n%s", what, k, g, w)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s：多了 %s", what, k)
		}
	}
}

// 第 24 条迁移：每张表一行不差，定义只多了 AUTOINCREMENT，约束、索引、外键照旧；没启动成功退回旧版本时换回原样，再升级一次也行。
func TestMigrateStableIDs(t *testing.T) {
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:24] // 只看这一条，后面加的不算
	p := filepath.Join(t.TempDir(), "lumibox.db")
	oldDB(t, p, 23, v23...)
	rows, schema := dump(t, p)
	for table, r := range rows {
		if r == "" {
			t.Errorf("%s 没有数据，比不出来", table)
		}
	}
	want := map[string]string{}
	for k, v := range schema {
		want[k] = v
	}
	gap := map[string]int64{} // 这次才改过来的表，编号多空出来一段
	for _, table := range []string{"users", "groups", "rules", "storages", "tasks", "favorites", "versions"} {
		gap[table] = idGap
		k := "table " + table
		if want[k] = strings.Replace(schema[k], "INTEGER PRIMARY KEY", "INTEGER PRIMARY KEY AUTOINCREMENT", 1); want[k] == schema[k] {
			t.Fatalf("%s 原来的定义不对：%s", table, schema[k])
		}
	}
	upgraded := func() *sql.DB {
		t.Helper()
		mustOpen(t, p).Close()
		r, s := dump(t, p)
		same(t, "升级后的数据", r, rows)
		same(t, "升级后的定义", s, want)
		return mustOpen(t, p)
	}
	db := upgraded()
	for q, want := range map[string]string{
		`PRAGMA integrity_check`:                                              "ok",
		`SELECT COUNT(*) FROM pragma_foreign_key_check`:                       "0",
		`PRAGMA foreign_keys`:                                                 "1",
		`PRAGMA writable_schema`:                                              "0",
		`SELECT name FROM search_fts WHERE search_fts MATCH '海边照'`:            "海边照片",
		`SELECT group_concat(seq) FROM sqlite_sequence WHERE name = 'users'`:  "1007",
		`SELECT group_concat(seq) FROM sqlite_sequence WHERE name = 'tasks'`:  "1009",
		`SELECT group_concat(seq) FROM sqlite_sequence WHERE name = 'events'`: "12",
	} {
		var got string
		if err := db.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s：%q %v，期望 %q", q, got, err, want)
		}
	}
	db.Close()
	// 升级之后还没新建过，先删掉最大的（这里直接删光），再新建也不能拿到它的编号。
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	emptied := filepath.Join(t.TempDir(), "t.db")
	os.WriteFile(emptied, raw, 0o600)
	db = mustOpen(t, emptied)
	for table := range newRow {
		var last int64
		if err := db.QueryRow(`SELECT MAX(id) FROM ` + table).Scan(&last); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`PRAGMA foreign_keys = OFF; DELETE FROM ` + table); err != nil {
			t.Fatal(err)
		}
		if id := insert(t, db, table); id != last+gap[table]+1 {
			t.Errorf("升级之后 %s 删光再新建，编号是 %d，应该接着 %d", table, id, last+gap[table])
		}
	}
	db.Close()

	// 旧版本的程序：没启动成功过，自动换回升级前的快照。
	migrations = all[:23]
	mustOpen(t, p).Close()
	r, s := dump(t, p)
	same(t, "退回后的数据", r, rows)
	same(t, "退回后的定义", s, schema)
	migrations = all[:24]
	db = upgraded()
	defer db.Close()

	// 约束照旧：名字不分大小写不能重复；删掉用户，他的东西跟着删，别人的不动。
	if _, err := db.Exec(newRow["users"], "BOB"); err == nil {
		t.Error("用户名应该还是不能重复")
	}
	if _, err := db.Exec(`INSERT INTO user_groups(user_id, group_id) VALUES (99, 1)`); err == nil {
		t.Error("外键应该还管用")
	}
	if _, err := db.Exec(`DELETE FROM users WHERE id IN (2, 5, 6)`); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM favorites`: 0, `SELECT COUNT(*) FROM shares`: 0, `SELECT COUNT(*) FROM share_paths`: 0, `SELECT COUNT(*) FROM user_groups`: 0,
		`SELECT COUNT(*) FROM app_passwords`: 0, `SELECT COUNT(*) FROM sessions`: 1, `SELECT COUNT(*) FROM totp`: 1, `SELECT COUNT(*) FROM mcp_tokens`: 1,
	} {
		var got int
		if err := db.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("删掉用户以后 %s：%d %v，期望 %d", q, got, err, want)
		}
	}
	if id := insert(t, db, "users"); id != 7+idGap+1 {
		t.Errorf("新用户的编号是 %d，应该接着 7 号，再空出 %d 个", id, idGap)
	}
}

// 升级之前就删掉了的：接着别处还记着的最大编号往后发；没留下痕迹的不知道是几号，所以再空出 idGap 个。
func TestMigrateSkipsUsedIDs(t *testing.T) {
	const event = `INSERT INTO events(at, user_id, via, action, target) VALUES `
	const swept = `INSERT INTO trash(storage_id, path, loc_id, token, name, user_id, deleted_at) VALUES `
	cases := []struct {
		table string
		next  int64  // 不算空出来的那一段
		left  string // 别处留下的那一行
	}{
		{"users", 2, ``},
		{"users", 51, `INSERT INTO sessions(id_hash, user_id, created_at, seen_at, expires_at) VALUES ('h', 50, 0, 0, 0)`},
		{"users", 51, `INSERT INTO user_groups VALUES (50, 1)`},
		{"users", 51, `INSERT INTO user_avatars VALUES (50, '', 0)`},
		{"users", 51, `INSERT INTO totp VALUES (50, 0, 0)`},
		{"users", 51, `INSERT INTO recovery_codes VALUES (50, 'c', 0)`},
		{"users", 51, `INSERT INTO passkeys(id, user_id, name, credential, version, created_at) VALUES ('k', 50, '', '', 1, 0)`},
		{"users", 51, `INSERT INTO oidc_links VALUES ('p', 's', 50, 0)`},
		{"users", 51, `INSERT INTO app_passwords(user_id, name, prefix, hash, created_at) VALUES (50, '', 'p', '', 0)`},
		{"users", 51, `INSERT INTO mcp_tokens(user_id, name, prefix, hash, created_at) VALUES (50, '', 'p', '', 0)`},
		{"users", 51, `INSERT INTO play_progress(user_id, path, seconds, updated_at) VALUES (50, '/a', 1, 0)`},
		{"users", 51, `INSERT INTO favorites(user_id, path, parent, is_dir, shown, pos) VALUES (50, '/a', '/', 0, '/a', 0)`},
		{"users", 51, `INSERT INTO recent(user_id, kind, path, parent, is_dir, at) VALUES (50, 'open', '/a', '/', 0, 0)`},
		{"users", 51, swept + `(1, '/a', 1, 't', 'a', 50, 0)`},
		{"users", 51, event + `(0, 50, 'web', 'auth.login', '')`},
		{"users", 51, `INSERT INTO traffic VALUES ('2026-01-01', 0, 50, 'web', 1, 1)`},
		{"users", 51, `INSERT INTO shares(id, creator_id, created_at) VALUES ('s', 50, 0)`},
		{"users", 51, `INSERT INTO receive_links(id, creator_id, path, created_at) VALUES ('r', 50, '/', 0)`},
		{"users", 51, `INSERT INTO tasks(kind, state, creator_id, title, params, created_at) VALUES ('copy', 'failed', 50, '', '{}', 0)`},
		{"users", 51, `INSERT INTO schedules(kind, spec, created_by, created_at, updated_at) VALUES ('sync', '{}', 50, 0, 0)`},
		{"users", 51, `INSERT INTO rules(subject_kind, subject_id, path, actions, effect, created_at) VALUES ('user', 50, '/', 'read', 'allow', 0), ('group', 60, '/', 'read', 'allow', 0)`},
		{"users", 51, `INSERT INTO secrets VALUES ('auth/totp/50', '', '', 0), ('auth/totp/9', '', '', 0)`},
		{"groups", 1, ``},
		{"groups", 51, `INSERT INTO user_groups VALUES (1, 50)`},
		{"groups", 51, `INSERT INTO storage_groups VALUES (1, 50)`},
		{"groups", 51, `INSERT INTO rules(subject_kind, subject_id, path, actions, effect, created_at) VALUES ('group', 50, '/', 'read', 'allow', 0), ('user', 60, '/', 'read', 'allow', 0)`},
		{"groups", 51, `INSERT INTO settings VALUES ('oidc', 1, '{"providers":[{"id":"a","default_group":50},{"id":"b","default_group":3}]}', 0)`},
		{"groups", 1, `INSERT INTO settings VALUES ('oidc', 1, '{坏了', 0)`},
		{"groups", 1, `INSERT INTO settings VALUES ('oidc', 1, '{"providers":null}', 0), ('别的', 1, '{"default_group":50}', 0)`},
		{"storages", 1, ``},
		{"storages", 51, `INSERT INTO storage_groups VALUES (50, 1)`},
		{"storages", 51, swept + `(50, '/a', 1, 't', 'a', 0, 0)`},
		{"storages", 51, swept + `(1, '/a', 50, 't', 'a', 0, 0)`},
		{"storages", 51, `INSERT INTO versions(loc_id, path, token, name, size, mtime, at) VALUES (50, '/a', 't', 'a', 0, 0, 0)`},
		{"storages", 51, `INSERT INTO traffic VALUES ('2026-01-01', 50, 0, 'web', 1, 1)`},
		{"storages", 51, `INSERT INTO secrets VALUES ('storage/50/proxy/password', '', '', 0), ('schedule/60/passphrase', '', '', 0)`},
		{"tasks", 1, ``},
		{"tasks", 51, `INSERT INTO task_failures VALUES (50, '/a', '')`},
		{"tasks", 51, `INSERT INTO schedules(kind, spec, created_by, created_at, updated_at, last_task) VALUES ('sync', '{}', 1, 0, 0, 50)`},
		{"tasks", 51, event + `(0, 1, 'web', 'task.cancel', '#50'), (0, 1, 'web', 'file.upload', '#60')`},
		{"rules", 51, `INSERT INTO rules(id, subject_kind, path, actions, effect, created_at) VALUES (50, 'guest', '/', 'read', 'deny', 0)`},
		// 接口里写什么编号就存什么：离谱的不算，不然编号会大到页面算不准，甚至发不出来。
		{"users", 51, `INSERT INTO rules(subject_kind, subject_id, path, actions, effect, created_at) VALUES ('user', 50, '/', 'read', 'allow', 0), ('user', 9223372036854775807, '/', 'read', 'allow', 0)`},
	}
	base := filepath.Join(t.TempDir(), "base.db")
	oldDB(t, base, 23, `INSERT INTO users(id, name, pwd_hash, role, created_at, updated_at) VALUES (1, 'a', 'x', 'admin', 0, 0)`)
	blank, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for i, c := range cases {
		p := filepath.Join(dir, fmt.Sprint(i), "t.db")
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, blank, 0o600); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", "file:"+p) // 不检查外键
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(c.left); err != nil {
			t.Fatalf("%v：%s", err, c.left)
		}
		db.Close()
		db = mustOpen(t, p)
		if id := insert(t, db, c.table); id != c.next+idGap {
			t.Errorf("%s 的下一个编号是 %d，应该是 %d：%s", c.table, id, c.next+idGap, c.left)
		}
		db.Close()
	}
}

// 还原旧备份之后，备份以后才发出去的编号也不能再发一遍。
func TestSkipUsedIDs(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	now := mustOpen(t, at("now.db"))
	insert(t, now, "users")
	backup := func(n string) {
		if _, err := now.Exec(`VACUUM INTO ?`, at(n)); err != nil {
			t.Fatal(err)
		}
	}
	backup("a.db")
	backup("b.db")
	backup("c.db")
	last := map[string]int64{}
	for table := range newRow {
		for range 3 {
			last[table] = insert(t, now, table)
		}
		now.Exec(`DELETE FROM `+table+` WHERE id = ?`, last[table])
	}
	now.Close()

	restored := mustOpen(t, at("a.db"))
	defer restored.Close()
	if err := SkipUsedIDs(restored, at("now.db")); err != nil {
		t.Fatal(err)
	}
	for table, id := range last {
		if last[table] = insert(t, restored, table); last[table] != id+idGap+1 {
			t.Errorf("还原之后 %s 的下一个编号是 %d，应该接着 %d，再空出 %d 个", table, last[table], id, idGap)
		}
	}

	// 换下来的库用到的编号反而更小（来自另一台机器的备份）：不能往回退。
	if _, err := restored.Exec(`DELETE FROM users WHERE id = ?`, last["users"]); err != nil {
		t.Fatal(err)
	}
	if err := SkipUsedIDs(restored, at("b.db")); err != nil {
		t.Fatal(err)
	}
	if got := insert(t, restored, "users"); got <= last["users"] {
		t.Errorf("编号退回去了：%d，用到过 %d", got, last["users"])
	}

	// 换下来的库还没升级过，没记着用到了几号：按现有的最大编号算。
	oldDB(t, at("old.db"), 5, `INSERT INTO users(id, name, pwd_hash, role, created_at, updated_at) VALUES (70, 'a', 'x', 'admin', 0, 0)`)
	fresh := mustOpen(t, at("c.db"))
	defer fresh.Close()
	if err := SkipUsedIDs(fresh, at("old.db")); err != nil {
		t.Fatal(err)
	}
	if got := insert(t, fresh, "users"); got != 70+idGap+1 {
		t.Errorf("下一个编号是 %d，应该接着 70，再空出 %d 个", got, idGap)
	}

	// 新机器上没有换下来的库，坏了的说得出来：都不知道用到过几号，照样空出一段。
	if err := SkipUsedIDs(fresh, at("没有.db")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(at("没有.db")); err == nil {
		t.Error("不该凭空建一个库")
	}
	os.WriteFile(at("bad.db"), []byte(strings.Repeat("不是数据库", 500)), 0o600)
	if err := SkipUsedIDs(fresh, at("bad.db")); err == nil {
		t.Error("读不出来应该报错")
	}
	if got := insert(t, fresh, "users"); got != 71+3*idGap+1 {
		t.Errorf("下一个编号是 %d，应该又空出两段", got)
	}
}
