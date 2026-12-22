package schedule

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/store"
	"github.com/tsienwan/lumibox/internal/task"
)

func TestNext(t *testing.T) {
	sh, ny := "Asia/Shanghai", "America/New_York"
	for _, c := range []struct {
		w           When
		after, want string // 都用 UTC 写
	}{
		{When{Every: Daily, At: "03:00", TZ: sh}, "2026-12-22T18:59:59Z", "2026-12-22T19:00:00Z"},
		{When{Every: Daily, At: "03:00", TZ: sh}, "2026-12-22T19:00:00Z", "2026-12-23T19:00:00Z"},
		{When{Every: Hourly, Hours: 6, TZ: sh}, "2026-12-22T16:00:00Z", "2026-12-22T22:00:00Z"},
		{When{Every: Hourly, Hours: 1, TZ: "Asia/Kolkata"}, "2026-12-22T16:10:00Z", "2026-12-22T16:30:00Z"},
		{When{Every: Weekly, At: "08:30", Weekday: 0, TZ: sh}, "2026-12-23T00:00:00Z", "2026-12-27T00:30:00Z"},
		{When{Every: Weekly, At: "08:30", Weekday: 3, TZ: sh}, "2026-12-23T00:30:00Z", "2026-12-30T00:30:00Z"},
		{When{Every: Monthly, At: "00:00", Day: 31, TZ: "UTC"}, "2027-01-31T00:00:00Z", "2027-02-28T00:00:00Z"},
		{When{Every: Monthly, At: "00:00", Day: 5, TZ: "UTC"}, "2026-12-05T00:00:00Z", "2027-01-05T00:00:00Z"},
		// 夏令时：3 月 8 日 2 点到 3 点不存在，挪一小时；11 月 1 日 1 点有两次，只跑第一次。
		{When{Every: Daily, At: "02:30", TZ: ny}, "2026-03-07T12:00:00Z", "2026-03-08T06:30:00Z"},
		{When{Every: Daily, At: "01:30", TZ: ny}, "2026-11-01T04:00:00Z", "2026-11-01T05:30:00Z"},
		{When{Every: Daily, At: "01:30", TZ: ny}, "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
	} {
		if err := c.w.Check(); err != nil {
			t.Errorf("%+v：%v", c.w, err)
		}
		after, _ := time.Parse(time.RFC3339, c.after)
		if got := c.w.Next(after).UTC().Format(time.RFC3339); got != c.want {
			t.Errorf("%+v 在 %s 之后：%s，应该是 %s", c.w, c.after, got, c.want)
		}
	}
	for _, w := range []When{{}, {Every: Daily, At: "3:00", TZ: sh}, {Every: Daily, At: "24:00", TZ: sh}, {Every: Daily, At: "03:00"}, {Every: Daily, At: "03:00", TZ: "Mars/One"}, {Every: Daily, At: "03:00", TZ: "Local"},
		{Every: Hourly, Hours: 5, TZ: sh}, {Every: Hourly, TZ: sh}, {Every: Weekly, At: "03:00", Weekday: 7, TZ: sh}, {Every: Monthly, At: "03:00", TZ: sh}, {Every: "minute", At: "03:00", TZ: sh}} {
		if w.Check() == nil {
			t.Errorf("%+v 应该不行", w)
		}
	}
}

func TestRun(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := New(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	started, failed := 0, 0
	var startErr error
	s.Start = func(sc Schedule) (int64, error) {
		if startErr != nil {
			return 0, startErr
		}
		started++
		res, err := db.Exec(`INSERT INTO tasks(kind, state, creator_id, title, params, created_at) VALUES ('x', 'waiting', 1, '', '{}', 0)`)
		if err != nil {
			t.Fatal(err)
		}
		return res.LastInsertId()
	}
	s.OnError = func(Schedule, error) { failed++ }
	id, err := s.Save(Schedule{Kind: "x", When: When{Every: Daily, At: "03:00", TZ: "UTC"}, Params: json.RawMessage(`{}`), Enabled: true, CreatedBy: 1})
	if err != nil {
		t.Fatal(err)
	}
	get := func() Schedule {
		t.Helper()
		sc, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return sc
	}
	at := func(v string) time.Time {
		x, err := time.Parse("01-02 15:04:05", v)
		if err != nil {
			t.Fatal(err)
		}
		return x.AddDate(2026, 0, 0)
	}
	plans := map[int64]plan{}
	expect := func(when string, n int) {
		t.Helper()
		s.once(plans, at(when))
		if started != n {
			t.Fatalf("%s：跑了 %d 次，应该是 %d 次", when, started, n)
		}
	}
	expect("12-01 03:00:10", 0) // 刚启动时已经过点的不补跑
	expect("12-02 02:59:50", 0)
	expect("12-02 03:00:05", 1)
	expect("12-02 03:00:20", 1)
	expect("12-03 03:00:05", 1) // 上一次还没结束
	if sc := get(); sc.LastState != task.Waiting || sc.SkippedAt != at("12-03 03:00:00").Unix() {
		t.Errorf("要记下跳过了：%+v", sc)
	}
	if _, err := s.RunNow(id, nil); !errors.Is(err, ErrBusy) {
		t.Errorf("手动也不能同时跑两个：%v", err)
	}
	sc := get()
	db.Exec(`UPDATE tasks SET state = 'succeeded' WHERE id = ?`, sc.LastTask)
	s.Finish(task.Done{ID: sc.LastTask, State: task.Succeeded, Result: "没有变化"})
	db.Exec(`DELETE FROM tasks`) // 清掉任务列表后结果还在
	if sc := get(); sc.LastState != task.Succeeded || sc.LastResult != "没有变化" {
		t.Errorf("%+v", sc)
	}
	expect("12-04 09:00:00", 1) // 电脑睡过去了，错过的不补
	expect("12-05 03:00:01", 2)
	if sc := get(); sc.SkippedAt != 0 {
		t.Errorf("又跑过了，跳过的说明要去掉：%+v", sc)
	}
	// 没轮到就被取消、又从列表里清掉的。
	db.Exec(`DELETE FROM tasks`)
	if sc := get(); sc.LastState != task.Canceled {
		t.Errorf("%+v", sc)
	}
	startErr = errors.New("不行")
	expect("12-06 03:00:01", 2)
	if sc := get(); failed != 1 || sc.LastState != task.Failed || sc.LastError != "不行" {
		t.Errorf("%d %+v", failed, sc)
	}
	startErr = nil

	// 改了时间从现在起算；停用后不跑，再启用也不补。
	sc = get()
	sc.When.At = "04:00"
	s.Save(sc)
	expect("12-07 03:59:59", 2)
	expect("12-07 04:00:01", 3)
	db.Exec(`DELETE FROM tasks`)
	sc.Enabled = false
	s.Save(sc)
	expect("12-08 04:00:01", 3)
	if sc := get(); sc.Next != 0 {
		t.Errorf("停用的没有下一次：%+v", sc)
	}
	sc.Enabled = true
	s.Save(sc)
	expect("12-08 04:00:30", 3)
	expect("12-09 04:00:00", 4)
	if s.Delete(id) != nil || s.Delete(id) != ErrNotFound {
		t.Error("删除不对")
	}
	expect("12-10 04:00:00", 4)
}
