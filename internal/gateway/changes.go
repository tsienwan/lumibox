package gateway

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// changeQueue 是“写操作之后更新搜索索引”的队列：同一个路径排着队时只处理一次，
// 最多 changeWorkers 个协程同时查存储；排队的太多（超过 changeQueueMax）时丢掉新来的，靠重建索引补回来。
type changeQueue struct {
	mu      sync.Mutex
	pending map[string]bool
	order   []string
	running int
}

const (
	changeWorkers  = 4
	changeQueueMax = 10000
)

func (q *changeQueue) push(p string, run func(string)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = map[string]bool{}
	}
	if q.pending[p] || len(q.order) >= changeQueueMax {
		return
	}
	q.pending[p] = true
	q.order = append(q.order, p)
	if q.running < changeWorkers {
		q.running++
		go q.work(run)
	}
}

func (q *changeQueue) work(run func(string)) {
	for {
		q.mu.Lock()
		if len(q.order) == 0 {
			q.running--
			q.mu.Unlock()
			return
		}
		p := q.order[0]
		q.order = q.order[1:]
		delete(q.pending, p)
		q.mu.Unlock()
		run(p)
	}
}

// indexOne 查一个路径现在的状态，更新到搜索索引里。查不到（超时、存储出错）时不动索引，只有确实不存在才删掉。
func (s *Server) indexOne(global string) {
	ctx, cancel := context.WithTimeout(contextBackground(), 30*time.Second)
	defer cancel()
	if it, err := s.FS.Stat(ctx, global); err == nil {
		s.Search.Upsert(global, it.IsDir, it.Size, it.ModTime)
	} else if errors.Is(err, driver.ErrNotFound) {
		s.Search.Remove(global)
	}
}
