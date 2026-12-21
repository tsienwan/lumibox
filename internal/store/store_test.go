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
