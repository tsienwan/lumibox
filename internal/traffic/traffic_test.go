package traffic

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/store"
)

func open(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func (s *Store) rows(t *testing.T) (n int) {
	t.Helper()
	s.db.QueryRow(`SELECT COUNT(*) FROM traffic`).Scan(&n)
	return n
}

func TestTraffic(t *testing.T) {
	s := open(t)
	web := flow.Tag{User: 1, Source: flow.Web, Loc: 5}
	for range 100 {
		s.Add(web, 0, 10)
	}
	s.Add(web, 7, 0)
	s.Add(flow.Tag{User: 2, Source: flow.Task, Loc: 6}, 100, 200)
	if n := s.rows(t); n != 0 {
		t.Fatalf("应该攒着，不该马上写库：%d 行", n)
	}
	s.Flush()
	s.Add(web, 1, 1) // 同一天的加到同一行上
	days, err := s.Days(30)
	if err != nil || len(days) != 30 || s.rows(t) != 2 {
		t.Fatalf("30 天：%d %v，库里 %d 行", len(days), err, s.rows(t))
	}
	if last := days[29]; last.Day != s.Today().Format(time.DateOnly) || last.In != 108 || last.Out != 1201 || days[0].Out != 0 {
		t.Errorf("今天的合计不对：%+v", last)
	}
	list, err := s.Totals(s.Today())
	if err != nil || len(list) != 2 || list[0].Loc != 5 || list[0].Out != 1001 || list[0].In != 8 || list[1].Source != flow.Task {
		t.Errorf("分开的合计不对：%+v %v", list, err)
	}
	if month, b, err := s.Month(); err != nil || month != s.Today().Format("2006-01") || b.Out != 1201 {
		t.Errorf("本月合计不对：%s %+v %v", month, b, err)
	}
}

// 一天从哪里算起跟着时区走；很久以前的会清掉。
func TestTrafficDays(t *testing.T) {
	s := open(t)
	east, west := time.FixedZone("东", 14*3600), time.FixedZone("西", -12*3600)
	s.Zone = func() *time.Location { return east }
	a := s.Today()
	s.Add(flow.Tag{Source: flow.Web}, 0, 1)
	s.Zone = func() *time.Location { return west }
	b := s.Today()
	s.Add(flow.Tag{Source: flow.Web}, 0, 1)
	if a.Sub(b) < 24*time.Hour {
		t.Fatalf("相差 26 小时的两个时区不会是同一天：%v %v", a, b)
	}
	s.db.Exec(`INSERT INTO traffic VALUES ('2001-01-01', 1, 1, 'web', 1, 1)`)
	s.Flush()
	if n := s.rows(t); n != 2 {
		t.Fatalf("应该是两天各一行，2001 年的清掉：%d 行", n)
	}
}

// 写库失败时数字不能丢。
func TestTrafficRetry(t *testing.T) {
	s := open(t)
	s.Add(flow.Tag{Source: flow.Web}, 0, 5)
	s.db.Exec(`ALTER TABLE traffic RENAME TO away`)
	s.Flush()
	s.Add(flow.Tag{Source: flow.Web}, 0, 5)
	s.db.Exec(`ALTER TABLE away RENAME TO traffic`)
	if days, err := s.Days(1); err != nil || days[0].Out != 10 {
		t.Fatalf("写失败的应该留到下次：%+v %v", days, err)
	}
}
