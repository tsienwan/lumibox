package activity_test

import (
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/store"
)

func open(t *testing.T) (*activity.Store, func(q string, args ...any)) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return activity.New(db, slog.New(slog.NewTextHandler(io.Discard, nil))), func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func all(t *testing.T, s *activity.Store, q activity.Query) []activity.Event {
	t.Helper()
	if q.Limit == 0 {
		q.Limit = 100
	}
	list, err := s.List(q)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// 往同一个目录连着传的合成一条；换了人、换了目录的另起一条。
func TestMerge(t *testing.T) {
	s, _ := open(t)
	up := func(user int64, p string) int {
		return s.Add(activity.Event{UserID: user, User: "u", Via: activity.ViaWeb, IP: "192.0.2.1", Action: "file.upload", Targets: []string{p}})
	}
	for i := range 60 {
		if n := up(1, fmt.Sprintf("/照片/%02d.jpg", i)); n != i+1 {
			t.Fatalf("第 %d 个上传合计成了 %d", i+1, n)
		}
	}
	up(1, "/照片/00.jpg") // 同一个文件又提交一次，不重复算
	up(1, "/文档/a.txt")
	up(2, "/照片/b.jpg")
	list := all(t, s, activity.Query{})
	if len(list) != 3 || list[2].N != 60 || len(list[2].Targets) != 50 || list[2].Targets[0] != "/照片/00.jpg" {
		t.Fatalf("合并得不对：%d 条，%+v", len(list), list)
	}
	// 登录失败按地址合并，数的是次数。
	for range 4 {
		s.Add(activity.Event{Via: activity.ViaWeb, IP: "192.0.2.9", Action: "auth.fail", Detail: "name"})
	}
	if list := all(t, s, activity.Query{Group: "auth"}); len(list) != 1 || list[0].N != 4 {
		t.Fatalf("登录失败该合成一条：%+v", list)
	}
}

func TestFilterAndPage(t *testing.T) {
	s, exec := open(t)
	for i := range 5 {
		s.Add(activity.Event{UserID: 1, User: "alice", Via: activity.ViaWeb, IP: "192.0.2.1", Action: "file.rename", Targets: []string{fmt.Sprintf("/a/%d_x.txt", i)}, Detail: "新名字.txt"})
	}
	s.Add(activity.Event{UserID: 2, User: "bob", Via: activity.ViaToken, Client: "脚本", IP: "198.51.100.7", Action: "share.create", Targets: []string{"/b\n换行"}})
	bob, nobody := int64(2), int64(0)
	for _, c := range []struct {
		name string
		q    activity.Query
		want int
	}{
		{"全部", activity.Query{}, 6}, {"按人", activity.Query{User: &bob}, 1}, {"没有账号的", activity.Query{User: &nobody}, 0},
		{"按类", activity.Query{Group: "file"}, 5}, {"搜路径", activity.Query{Text: "3_x"}, 1}, {"下划线按字面", activity.Query{Text: "3_t"}, 0},
		{"搜新名字", activity.Query{Text: "新名字"}, 5}, {"搜地址", activity.Query{Text: "198.51"}, 1}, {"搜令牌名", activity.Query{Text: "脚本"}, 1},
		{"合起来", activity.Query{Text: "a", User: &bob, Group: "file"}, 0},
	} {
		if got := all(t, s, c.q); len(got) != c.want {
			t.Errorf("%s：要 %d 条，得到 %d 条", c.name, c.want, len(got))
		}
	}
	if got := all(t, s, activity.Query{User: &bob}); len(got[0].Targets) != 1 {
		t.Errorf("名字里的换行不该拆成两个：%q", got[0].Targets)
	}
	page := all(t, s, activity.Query{Limit: 4})
	rest := all(t, s, activity.Query{Limit: 4, Before: page[3].ID})
	if len(page) != 4 || len(rest) != 2 || rest[0].ID >= page[3].ID {
		t.Fatalf("翻页不对：%d + %d", len(page), len(rest))
	}
	// 过期的清掉；设成 0 不清。
	exec(`UPDATE events SET at = at - 40*86400 WHERE user_id = 1`)
	s.Clean()
	if got := all(t, s, activity.Query{}); len(got) != 6 {
		t.Fatalf("没设保留天数不该清：%d", len(got))
	}
	s.Days = func() int { return 30 }
	var before time.Time
	s.Cleaned = func(b time.Time) { before = b } // 分享的访问记录跟着同一个保留期清理
	s.Clean()
	if d := time.Since(before); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("应该告诉别的记录清到哪天：%v", before)
	}
	if got := all(t, s, activity.Query{}); len(got) != 1 || got[0].User != "bob" {
		t.Fatalf("该只剩没过期的：%+v", got)
	}
}
