// Package traffic 按天累计经过服务器的文件内容有多少字节：哪个存储、谁、从哪个入口。
//
// 数字由 internal/flow 在内容进出时报上来，先攒在内存里，有新的才每分钟写一次库，退出时把剩下的写完。
package traffic

import (
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/flow"
)

const (
	flushEvery = time.Minute
	keepDays   = 400 // 够看去年同一个月
	dayFormat  = time.DateOnly
)

type key struct {
	day  string
	loc  int64
	user int64
	src  flow.Source
}

// Bytes 是收进来和发出去的字节数。
type Bytes struct {
	In  int64 `json:"in"`
	Out int64 `json:"out"`
}

func (b *Bytes) add(o Bytes) { b.In += o.In; b.Out += o.Out }

// Store 是流量统计。
type Store struct {
	db  *sql.DB
	log *slog.Logger
	// Zone 返回按哪个时区算“一天”。
	Zone func() *time.Location
	// Flushed 在写完一批之后调用（看看是不是到了提醒线），可以为空。
	Flushed func()

	mu      sync.Mutex
	pending map[key]*Bytes
	timer   *time.Timer
	cleaned string // 今天清理过了没有

	writing sync.Mutex // 一批一批地写，免得读到写了一半的
}

// New 创建流量统计。
func New(db *sql.DB, log *slog.Logger) *Store {
	return &Store{db: db, log: log, Zone: func() *time.Location { return time.Local }, pending: map[key]*Bytes{}}
}

// Today 返回现在是哪一天。
func (s *Store) Today() time.Time {
	t := time.Now().In(s.Zone())
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Add 记下传了多少字节。每读写一小段就调用一次，只碰内存。
func (s *Store) Add(t flow.Tag, in, out int64) {
	k := key{time.Now().In(s.Zone()).Format(dayFormat), t.Loc, t.User, t.Source}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.pending[k]
	if b == nil {
		b = &Bytes{}
		s.pending[k] = b
	}
	b.add(Bytes{in, out})
	if s.timer == nil { // 没人传东西时没有定时器
		s.timer = time.AfterFunc(flushEvery, func() {
			s.Flush()
			if s.Flushed != nil {
				s.Flushed()
			}
		})
	}
}

// Flush 把攒着的写进库里。写失败的放回去，下次再写。
func (s *Store) Flush() {
	s.writing.Lock()
	defer s.writing.Unlock()
	s.mu.Lock()
	batch := s.pending
	s.pending = map[key]*Bytes{}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	if err := s.write(batch); err != nil {
		s.log.Warn("写入流量统计失败", "err", err)
		s.mu.Lock()
		for k, b := range batch {
			if now := s.pending[k]; now != nil {
				now.add(*b)
			} else {
				s.pending[k] = b
			}
		}
		s.mu.Unlock()
	}
}

func (s *Store) write(batch map[key]*Bytes) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, b := range batch {
		if _, err := tx.Exec(`INSERT INTO traffic(day, loc_id, user_id, source, bytes_in, bytes_out) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET bytes_in = bytes_in + excluded.bytes_in, bytes_out = bytes_out + excluded.bytes_out`,
			k.day, k.loc, k.user, string(k.src), b.In, b.Out); err != nil {
			return err
		}
	}
	today := s.Today()
	if d := today.Format(dayFormat); s.cleaned != d {
		if _, err := tx.Exec(`DELETE FROM traffic WHERE day < ?`, today.AddDate(0, 0, -keepDays).Format(dayFormat)); err != nil {
			return err
		}
		s.cleaned = d
	}
	return tx.Commit()
}

// Day 是一天的合计。
type Day struct {
	Day string `json:"day"`
	Bytes
}

// Days 返回到今天为止最近 n 天每天的合计，没有流量的日子是 0。
func (s *Store) Days(n int) ([]Day, error) {
	s.Flush()
	today := s.Today()
	from := today.AddDate(0, 0, 1-n)
	rs, err := s.db.Query(`SELECT day, SUM(bytes_in), SUM(bytes_out) FROM traffic WHERE day >= ? GROUP BY day`, from.Format(dayFormat))
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	got := map[string]Bytes{}
	for rs.Next() {
		var d Day
		if err := rs.Scan(&d.Day, &d.In, &d.Out); err != nil {
			return nil, err
		}
		got[d.Day] = d.Bytes
	}
	out := make([]Day, 0, n)
	for i := range n {
		d := from.AddDate(0, 0, i).Format(dayFormat)
		out = append(out, Day{d, got[d]})
	}
	return out, rs.Err()
}

// Total 是某个存储、某个用户、某个入口的合计。
type Total struct {
	Loc    int64
	User   int64
	Source flow.Source
	Bytes
}

// Totals 返回从 from 这一天起，按存储、用户、入口分开的合计。
func (s *Store) Totals(from time.Time) ([]Total, error) {
	s.Flush()
	rs, err := s.db.Query(`SELECT loc_id, user_id, source, SUM(bytes_in), SUM(bytes_out) FROM traffic WHERE day >= ? GROUP BY loc_id, user_id, source`, from.Format(dayFormat))
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []Total
	for rs.Next() {
		var t Total
		if err := rs.Scan(&t.Loc, &t.User, &t.Source, &t.In, &t.Out); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rs.Err()
}

// Month 返回这个自然月到现在的合计，和月份（“2030-01”）。
func (s *Store) Month() (month string, b Bytes, err error) {
	t := s.Today()
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	err = s.db.QueryRow(`SELECT COALESCE(SUM(bytes_in), 0), COALESCE(SUM(bytes_out), 0) FROM traffic WHERE day >= ?`, first.Format(dayFormat)).Scan(&b.In, &b.Out)
	return first.Format("2006-01"), b, err
}
