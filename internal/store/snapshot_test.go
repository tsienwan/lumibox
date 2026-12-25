package store

import (
	"database/sql"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// withMigrations 临时换成“新版本”的迁移列表。
func withMigrations(t *testing.T, extra ...string) (restore func()) {
	t.Helper()
	old := migrations
	migrations = append(append([]string{}, old...), extra...)
	restore = func() { migrations = old }
	t.Cleanup(restore)
	return restore
}

func mustOpen(t *testing.T, p string) *sql.DB {
	t.Helper()
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func setting(db *sql.DB, key string) (v string) {
	db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	return
}

func snaps(p string) []string {
	m, _ := filepath.Glob(filepath.Join(snapshotsOf(p), "schema-*.db"))
	return m
}

const addTable = `CREATE TABLE zz_new (id INTEGER PRIMARY KEY); UPDATE settings SET value = '新版本改过' WHERE key = 'k';`

// 新版本升级了结构、没启动成功，退回旧版本：自动换回快照，坏掉的库改名留着。
func TestSnapshotRecover(t *testing.T) {
	const name = "snapshot-recover-test.db"
	const crash = "snapshot-crash"
	if flag.Arg(0) == crash {
		// 子进程只用父进程准备好的测试库，不从参数或环境变量读取路径。
		if _, ok := readPending(name); !ok {
			t.Fatal("没有待恢复的测试快照")
		}
		withMigrations(t, addTable)
		db := mustOpen(t, name)
		if setting(db, "k") != "新版本改过" {
			t.Fatal("迁移没有执行")
		}
		if _, err := db.Exec(`UPDATE settings SET value = '没启动成功时写的' WHERE key = 'k'`); err != nil {
			t.Fatal(err)
		}
		os.Exit(0) // 模拟进程突然退出：不让 SQLite 合并日志，由系统释放文件句柄。
	}

	p := filepath.Join(t.TempDir(), name)
	db := mustOpen(t, p)
	db.Exec(`INSERT INTO settings(key, version, value, updated_at) VALUES ('k', 1, '原来的', 0)`)
	db.Close()
	mustOpen(t, p).Close()
	if len(snaps(p)) != 0 {
		t.Fatal("新建的库、结构没变的库都不该留快照")
	}

	downgrade := withMigrations(t, addTable)
	for range 2 { // 前两次正常关闭，最后一次在子进程里中断。
		db = mustOpen(t, p)
		got := setting(db, "k")
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if got != "新版本改过" {
			t.Fatal("迁移没有执行")
		}
		if len(snaps(p)) != 1 {
			t.Fatalf("应该只有一份快照：%v", snaps(p))
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestSnapshotRecover$", "--", crash)
	cmd.Dir = filepath.Dir(p)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("模拟新版本中断失败：%v\n%s", err, output)
	}
	if wal, err := os.Stat(p + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("中断后没有留下非空的数据库日志：%v", err)
	}

	downgrade()
	old := mustOpen(t, p)
	defer old.Close()
	if got := setting(old, "k"); got != "原来的" {
		t.Fatalf("应该恢复到升级前：%q", got)
	}
	if _, err := old.Exec(`INSERT INTO settings(key, version, value, updated_at) VALUES ('k2', 1, 'v', 0)`); err != nil {
		t.Fatal(err)
	}
	failed, _ := filepath.Glob(p + ".failed-*")
	if len(failed) == 0 {
		t.Fatal("原来的库应该改名留着")
	}
	if _, ok := readPending(p); ok {
		t.Fatal("恢复之后不该还记着没启动成功")
	}
	if len(snaps(p)) != 1 {
		t.Fatal("快照要留着")
	}
}

// 新版本启动成功过，再退回旧版本：快照里没有之后写进去的东西，不能自动恢复，只说明快照在哪里。
func TestSnapshotNotUsedAfterHealthyStart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lumibox.db")
	mustOpen(t, p).Close()
	downgrade := withMigrations(t, addTable)
	db := mustOpen(t, p)
	ClearPending(p)
	db.Exec(`INSERT INTO settings(key, version, value, updated_at) VALUES ('k', 1, '用了一个月', 0)`)
	db.Close()
	downgrade()
	before, _ := os.ReadFile(p)
	if _, err := Open(p); err == nil || !strings.Contains(err.Error(), "请升级程序") || !strings.Contains(err.Error(), snapshotDir) {
		t.Fatalf("应该拒绝启动并说明快照在哪里：%v", err)
	}
	if after, _ := os.ReadFile(p); string(after) != string(before) {
		t.Fatal("不能动数据库")
	}
}

// 几条迁移里后面的一条失败：前面的已经生效，旧版本同样要能恢复。
func TestSnapshotRecoverAfterFailedMigration(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lumibox.db")
	mustOpen(t, p).Close()
	downgrade := withMigrations(t, addTable, `这不是 SQL`)
	for range 2 {
		if _, err := Open(p); err == nil {
			t.Fatal("迁移应该失败")
		}
	}
	downgrade()
	db := mustOpen(t, p)
	defer db.Close()
	if _, err := db.Exec(`SELECT * FROM zz_new`); err == nil {
		t.Fatal("应该恢复到升级前，没有新表")
	}
}

// 快照只留最近三份；数据库所在的目录写不进快照时不升级，也不动数据库。
func TestSnapshotPruneAndFailure(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lumibox.db")
	mustOpen(t, p).Close()
	os.MkdirAll(snapshotsOf(p), 0o700)
	for _, n := range []string{"schema-9-20260101-000000.db", "schema-10-20260301-000000.db", "schema-3-20250101-000000.db", "schema-11-20260201-000000.db", "别的文件.db"} {
		os.WriteFile(filepath.Join(snapshotsOf(p), n), []byte("x"), 0o600)
	}
	restore := withMigrations(t, addTable)
	mustOpen(t, p).Close()
	names := strings.Join(snaps(p), "\n")
	if len(snaps(p)) != 3 || !strings.Contains(names, "20260301") || !strings.Contains(names, "20260201") {
		t.Fatalf("应该留最近三份：%v", names)
	}
	if _, err := os.Stat(filepath.Join(snapshotsOf(p), "别的文件.db")); err != nil {
		t.Fatal("不是快照的文件不能删")
	}
	restore()

	p2 := filepath.Join(t.TempDir(), "lumibox.db")
	mustOpen(t, p2).Close()
	os.WriteFile(snapshotsOf(p2), nil, 0o600) // 占住目录名，让快照写不进去
	restore = withMigrations(t, addTable)
	if _, err := Open(p2); err == nil || !strings.Contains(err.Error(), "没有改动数据库") {
		t.Fatalf("留不下快照就不该升级：%v", err)
	}
	restore()
	mustOpen(t, p2).Close()
}
