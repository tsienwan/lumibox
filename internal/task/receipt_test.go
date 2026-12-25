package task

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/tsienwan/lumibox/internal/store"
)

// 排队成功、响应发出前重启。另开连接读库，不能依赖内存，也不能凭复用的任务号找错任务。
func TestReceiptRestart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tasks.db")
	open := func() *Manager {
		t.Helper()
		db, err := store.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		m := New(t.Context(), db, slog.Default())
		// 注册任务类型，但不调度，停在刚入队的时刻。
		m.runners["offline"] = nil
		return m
	}
	m := open()
	defer func() { m.db.Close() }()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := m.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(name, pwd_hash, role, created_at, updated_at) VALUES ('test', '', 'user', 0, 0)`)
	var b [16]byte
	rand.Read(b[:])
	key := hex.EncodeToString(b[:])
	params := json.RawMessage(`{"v":1,"dst":"/甲"}`)
	submit := func() (Receipt, error) {
		return m.SubmitOnce("offline", 1, "任务", params, key, nil)
	}
	// 让第二条 INSERT 出错，第一条也不能留下。原编号依然可用。
	exec(`CREATE TRIGGER refuse BEFORE INSERT ON task_receipts BEGIN SELECT RAISE(ABORT, '写不进回执'); END`)
	if _, err := submit(); err == nil {
		t.Fatal("回执未落盘却提交成功")
	}
	if ts, err := m.List(1); err != nil || len(ts) != 0 {
		t.Fatalf("不该留下任务：%d %v", len(ts), err)
	}
	exec(`DROP TRIGGER refuse`)
	first, err := submit()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.db.Close(); err != nil {
		t.Fatal(err)
	}
	m = open()
	check := func(r Receipt, err error) {
		t.Helper()
		if err != nil || first.Task != r.Task || first.CreatedAt != r.CreatedAt {
			t.Fatalf("回执没有恢复：%+v %v", r, err)
		}
	}
	check(m.Receipt("offline", 1, key))
	check(submit())
	if ts, err := m.List(1); err != nil || len(ts) != 1 {
		t.Fatalf("重启后任务数不对：%d %v", len(ts), err)
	}
	// 连编号、类型、用户、时间和参数都一模一样，也不能把新任务认作原任务。
	exec(`DELETE FROM tasks`)
	exec(`INSERT INTO tasks(id,kind,state,creator_id,title,params,created_at) VALUES (?, 'offline', 'waiting', 1, '另一个任务', ?, ?)`, first.Task, string(params), first.CreatedAt)
	if _, err := m.Receipt("offline", 1, key); !errors.Is(err, ErrReceiptGone) {
		t.Fatalf("查到了后来创建的任务：%v", err)
	}
	if _, err := submit(); !errors.Is(err, ErrReceiptGone) {
		t.Fatalf("已清理的请求不能重建：%v", err)
	}
}
