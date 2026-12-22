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
	pending map[string]bool // 排着队的路径；值表示要不要连同下面的内容一起更新
	order   []string
	running int
}

const (
	changeWorkers  = 4
	changeQueueMax = 10000
)

func (q *changeQueue) push(p string, tree bool, run func(p string, tree bool)) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = map[string]bool{}
	}
	if was, ok := q.pending[p]; ok {
		q.pending[p] = was || tree
		return
	}
	if len(q.order) >= changeQueueMax {
		return
	}
	q.pending[p] = tree
	q.order = append(q.order, p)
	if q.running < changeWorkers {
		q.running++
		go q.work(run)
	}
}

func (q *changeQueue) work(run func(p string, tree bool)) {
	for {
		q.mu.Lock()
		if len(q.order) == 0 {
			q.running--
			q.mu.Unlock()
			return
		}
		p := q.order[0]
		q.order = q.order[1:]
		tree := q.pending[p]
		delete(q.pending, p)
		q.mu.Unlock()
		run(p, tree)
	}
}

// indexOne 查一个路径现在的状态，更新到搜索索引里；tree 为真时连同目录下面的内容。
// 查不到（超时、存储出错）时不动索引，只有确实不存在才删掉。
func (s *Server) indexOne(global string, tree bool) {
	limit := 30 * time.Second
	if tree {
		limit = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(contextBackground(), limit)
	defer cancel()
	if tree {
		s.Search.AddTree(ctx, global)
		return
	}
	if it, err := s.FS.Stat(ctx, global); err == nil {
		s.Search.Upsert(global, it.IsDir, it.Size, it.ModTime)
	} else if errors.Is(err, driver.ErrNotFound) {
		s.Search.Remove(global)
	}
}
