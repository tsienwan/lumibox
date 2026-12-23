package gateway

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/photo"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// 照片视图：一个目录和它下面所有子目录里的图片和视频，按拍摄时间分月。
//
// 有人看的时候才干活：先把目录走一遍（和占用分析用同一套遍历，结果也存一份，下次先显示旧的再更新），
// 再把还不知道拍摄时间的文件逐个读一小段。页面每隔几秒问一次有没有新的，半分钟没人问就停下，
// 读到的拍摄时间记在数据库里，下次接着读剩下的。

const (
	kindPhotos = "photos"
	photosV    = 1
	photosMax  = 100_000 // 一次最多放多少张
	photosJobs = 3       // 一个人最多同时开着几个目录

	photosFresh  = time.Minute            // 这么近的结果不用重新走一遍目录
	photosIdle   = 30 * time.Second       // 没有人问就停下
	photosFirst  = 800 * time.Millisecond // 第一次问时最多等多久
	photosLocal  = 4                      // 本机磁盘上同时读几个
	photosPace   = 500 * time.Millisecond // 网盘上隔多久读一个，所有人加在一起算
	photosGiveUp = 20                     // 连着这么多个都读不了，这一轮就不再读
)

// photoLib 是一个目录里的照片。保存下来以后不再改动。
type photoLib struct {
	V      int
	Path   string // 全局路径
	At     int64
	Failed int // 有多少个目录列不出来
	More   int // 超过上限没有放进来的
	Dirs   []string
	Items  []photoFile
}

type photoFile struct {
	D int    // 所在目录是 Dirs 里的第几个
	N string // 文件名
	S int64  // 大小
	M int64  // 修改时间，秒
}

func (l *photoLib) path(i int) string { return path.Join(l.Dirs[l.Items[i].D], l.Items[i].N) }

// photoJobs 是正在看的那些目录。
type photoJobs struct {
	mu   sync.Mutex
	open map[string]*photoJob
	gen  atomic.Int64

	paceMu sync.Mutex
	next   time.Time
}

type photoJob struct {
	key, root string
	user      int64
	u         *auth.User
	skip      []string
	used      time.Time // 由 photoJobs.mu 保护
	cancel    context.CancelFunc
	again     chan struct{} // 有人点了刷新
	ready     chan struct{} // 有内容可以给了

	mu      sync.Mutex
	lib     *photoLib // 还没有结果时是 nil
	gen     int64     // lib 每换一次就换一个号，页面据此知道手里的还算不算数
	when    []photo.Time
	known   []bool
	log     []int // 换成现在的 lib 之后，依次读到了哪几张的拍摄时间
	busy    bool  // 正在走目录
	reading int   // 还有几张要读
}

// set 换上一份新的结果，拍摄时间先用已经知道的。
func (s *Server) setPhotos(j *photoJob, lib *photoLib) {
	keys := make([]photo.Key, len(lib.Items))
	for i, it := range lib.Items {
		keys[i] = photo.KeyOf(lib.path(i), it.S, it.M)
	}
	got, err := s.photoTimes().Get(keys)
	if err != nil {
		s.Log.Warn("读取拍摄时间失败", "error", err)
	}
	when, known := make([]photo.Time, len(keys)), make([]bool, len(keys))
	for i, k := range keys {
		when[i], known[i] = got[k]
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.lib == nil {
		close(j.ready)
	}
	j.lib, j.when, j.known, j.log, j.gen = lib, when, known, nil, s.photos.gen.Add(1)
}

func (s *Server) photoTimes() photo.Times { return photo.Times{DB: s.DB} }

// photoJob 找到这个人正在看的这个目录，没有就开始。
func (s *Server) photoJob(r *http.Request, u *auth.User, g string, fresh bool) *photoJob {
	key := reportKey(kindPhotos, u.ID, g)
	c := &s.photos
	c.mu.Lock()
	defer c.mu.Unlock()
	if j := c.open[key]; j != nil {
		j.used = time.Now()
		if fresh {
			select {
			case j.again <- struct{}{}:
				j.mu.Lock()
				j.busy = true
				j.mu.Unlock()
			default:
			}
		}
		return j
	}
	// 一个人开着的目录太多时，停掉最久没问的那个。
	var mine []*photoJob
	for _, j := range c.open {
		if j.user == u.ID {
			mine = append(mine, j)
		}
	}
	if len(mine) >= photosJobs {
		old := slices.MinFunc(mine, func(a, b *photoJob) int { return a.used.Compare(b.used) })
		old.cancel()
		delete(c.open, old.key)
	}
	ctx, cancel := context.WithCancel(contextBackground())
	j := &photoJob{key: key, root: g, user: u.ID, u: u, skip: s.lockedUnder(r, u, g), used: time.Now(), cancel: cancel,
		again: make(chan struct{}, 1), ready: make(chan struct{}), busy: true}
	if c.open == nil {
		c.open = map[string]*photoJob{}
	}
	c.open[key] = j
	go s.runPhotos(ctx, j, fresh)
	go s.watchPhotos(ctx, j)
	return j
}

// watchPhotos 在没有人看之后把 j 停掉。
func (s *Server) watchPhotos(ctx context.Context, j *photoJob) {
	c := &s.photos
	tick := time.NewTicker(photosIdle / 6)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		c.mu.Lock()
		idle := time.Since(j.used) > photosIdle
		if idle && c.open[j.key] == j {
			delete(c.open, j.key)
		}
		c.mu.Unlock()
		if idle {
			j.cancel()
			return
		}
	}
}

func (s *Server) runPhotos(ctx context.Context, j *photoJob, fresh bool) {
	old := loadReport(s, j.key, func(l *photoLib) bool { return l.V == photosV && l.Path == j.root })
	if old != nil {
		s.setPhotos(j, old)
	}
	if fresh || old == nil || time.Since(time.Unix(old.At, 0)) > photosFresh {
		s.scanPhotos(ctx, j, fresh)
	}
	for {
		j.mu.Lock()
		j.busy = len(j.again) > 0
		j.mu.Unlock()
		s.readTimes(ctx, j)
		select {
		case <-ctx.Done():
			return
		case <-j.again:
			s.scanPhotos(ctx, j, true)
		}
	}
}

// scanPhotos 把目录走一遍，内容有变化时换上新的。
func (s *Server) scanPhotos(ctx context.Context, j *photoJob, fresh bool) {
	lib := &photoLib{V: photosV, Path: j.root}
	at := map[string]int{} // 目录 → Dirs 里的第几个
	j.mu.Lock()
	j.busy = true
	j.mu.Unlock()
	sc := &treeScan{u: j.u, skip: j.skip, fresh: fresh, each: func(it treeItem) error {
		if it.IsDir || photo.Kind(it.Name) == "" {
			return nil
		}
		d, ok := at[it.Dir]
		if !ok {
			if d = len(lib.Dirs); sideDir(strings.TrimPrefix(it.Dir, j.root)) {
				d = -1
			} else {
				lib.Dirs = append(lib.Dirs, it.Dir)
			}
			at[it.Dir] = d
		}
		if d < 0 {
			return nil
		}
		if len(lib.Items) >= photosMax {
			lib.More++
			return nil
		}
		lib.Items = append(lib.Items, photoFile{D: d, N: it.Name, S: it.Size, M: it.MTime})
		return nil
	}}
	err := s.scanTree(ctx, sc, j.root)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		s.Log.Warn("看照片时读取目录失败", "error", err)
	}
	lib.At, lib.Failed = time.Now().Unix(), sc.failed
	j.mu.Lock()
	old := j.lib
	j.mu.Unlock()
	if old != nil && old.Failed == lib.Failed && old.More == lib.More && slices.Equal(old.Dirs, lib.Dirs) && slices.Equal(old.Items, lib.Items) {
		c := *old // 内容没变，页面不用重新取
		c.At = lib.At
		lib = &c
		j.mu.Lock()
		j.lib = lib
		j.mu.Unlock()
	} else {
		s.setPhotos(j, lib)
	}
	if err := s.saveReport(j.key, lib); err != nil {
		s.Log.Warn("保存照片列表失败", "error", err)
	}
}

// sideDir 报告目录 rel 是不是程序放缩略图之类的地方（以点开头的目录，NAS 的 @eaDir），里面的图不是照片。
func sideDir(rel string) bool {
	for _, p := range strings.Split(rel, "/") {
		if strings.HasPrefix(p, ".") || p == "@eaDir" {
			return true
		}
	}
	return false
}

// readTimes 把还不知道拍摄时间的文件逐个读一小段，最近的先读。有人点了刷新时提前结束。
func (s *Server) readTimes(ctx context.Context, j *photoJob) {
	j.mu.Lock()
	lib, gen := j.lib, j.gen
	var local, remote []int
	if lib != nil {
		disk := map[int]bool{}
		for i, it := range lib.Items {
			if j.known[i] || it.S <= 0 || s.Access.Decide(j.u, lib.path(i), access.Read) != nil {
				continue
			}
			on, ok := disk[it.D]
			if !ok {
				on = s.FS.OnDisk(lib.Dirs[it.D])
				disk[it.D] = on
			}
			if on {
				local = append(local, i)
			} else {
				remote = append(remote, i)
			}
		}
		newest := func(a, b int) int { return int(min(1, max(-1, lib.Items[b].M-lib.Items[a].M))) }
		slices.SortStableFunc(local, newest)
		slices.SortStableFunc(remote, newest)
	}
	j.reading = len(local) + len(remote)
	n := j.reading
	j.mu.Unlock()
	if n == 0 {
		return
	}

	var mu sync.Mutex // 保护 pending 和 bad
	pending := map[photo.Key]photo.Time{}
	flush := func() {
		if err := s.photoTimes().Put(pending); err != nil {
			s.Log.Warn("保存拍摄时间失败", "error", err)
		}
		clear(pending)
	}
	one := func(i int, bad *int) {
		it := lib.Items[i]
		in, err := s.readPhoto(ctx, lib.path(i), it.S)
		ok := err == nil || errors.Is(err, photo.ErrFormat)
		var v photo.Time
		if err == nil {
			v.Sec, v.Wall = in.When()
		}
		if ctx.Err() != nil {
			return
		}
		mu.Lock()
		if ok {
			*bad = 0
			if pending[photo.KeyOf(lib.path(i), it.S, it.M)] = v; len(pending) >= 64 {
				flush()
			}
		} else {
			*bad++
		}
		mu.Unlock()
		j.mu.Lock()
		if j.reading--; ok && j.gen == gen {
			j.when[i], j.known[i] = v, true
			if v.Sec != 0 {
				j.log = append(j.log, i)
			}
		}
		j.mu.Unlock()
	}
	run := func(list []int, workers int, wait func() bool) {
		var next atomic.Int64
		bad := 0
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for {
					k := int(next.Add(1)) - 1
					mu.Lock()
					stop := bad >= photosGiveUp
					mu.Unlock()
					if k >= len(list) || stop || ctx.Err() != nil || len(j.again) > 0 || !wait() {
						return
					}
					one(list[k], &bad)
				}
			})
		}
		wg.Wait()
	}
	var wg sync.WaitGroup
	wg.Go(func() { run(local, photosLocal, func() bool { return true }) })
	wg.Go(func() { run(remote, 1, func() bool { return s.photos.pace(ctx) }) })
	wg.Wait()
	flush()
	s.photoTimes().Prune()
	j.mu.Lock()
	j.reading = 0
	j.mu.Unlock()
}

// pace 让去网盘上读的动作之间隔开一点；ctx 结束时返回假。
func (c *photoJobs) pace(ctx context.Context) bool {
	c.paceMu.Lock()
	now := time.Now()
	at := c.next
	if at.Before(now) {
		at = now
	}
	c.next = at.Add(photosPace)
	c.paceMu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-time.After(at.Sub(now)):
		return true
	}
}

// handlePhotos 返回照片视图的内容。带着上次的 gen 和 seq 来问时，只给这之后新读到的拍摄时间。
func (s *Server) handlePhotos(w http.ResponseWriter, r *http.Request, u *auth.User) error {
	q := r.URL.Query()
	g, err := s.scanRoot(r, u, q.Get("path"))
	if err != nil {
		return err
	}
	j := s.photoJob(r, u, g, q.Get("refresh") == "1")
	select {
	case <-j.ready:
	case <-time.After(photosFirst):
	case <-r.Context().Done():
		return nil
	}
	j.mu.Lock()
	lib, gen, seq := j.lib, j.gen, len(j.log)
	out := map[string]any{"gen": gen, "seq": seq, "scanning": j.busy, "reading": j.reading}
	same := lib != nil && q.Get("gen") == strconv.FormatInt(gen, 10)
	var when []photo.Time
	var news []int
	if same {
		from, _ := strconv.Atoi(q.Get("seq"))
		news = slices.Clone(j.log[min(max(0, from), seq):])
		when = make([]photo.Time, len(news))
		for k, i := range news {
			when[k] = j.when[i]
		}
	} else {
		when = slices.Clone(j.when)
	}
	j.mu.Unlock()
	if lib == nil {
		return writeJSONz(w, r, out)
	}
	out["at"], out["failed"], out["more"] = lib.At, lib.Failed, lib.More
	wall := func(v photo.Time) int {
		if v.Wall {
			return 1
		}
		return 0
	}
	if same {
		taken := make([][3]int64, len(news))
		for k, i := range news {
			taken[k] = [3]int64{int64(i), when[k].Sec, int64(wall(when[k]))}
		}
		out["taken"] = taken
		return writeJSONz(w, r, out)
	}
	// 每次给出去之前都按现在的权限、隐藏规则和目录密码再过一遍；看不到的留一个空位，下标才对得上。
	shows := s.shows(r, u)
	dirs, items := make([]string, len(lib.Dirs)), make([]any, len(lib.Items))
	del, asked := make([]vfs.DeleteMode, len(lib.Dirs)), make([]bool, len(lib.Dirs))
	for i, it := range lib.Items {
		p := lib.path(i)
		if !shows(p) {
			items[i] = 0
			continue
		}
		dirs[it.D] = strings.TrimPrefix(strings.TrimPrefix(lib.Dirs[it.D], g), "/")
		if !asked[it.D] { // 一个目录里的文件一般一样，问一次就够；真正删除时还会逐个判定
			del[it.D], asked[it.D] = s.canDelete(u, p), true
		}
		v := when[i]
		if v.Sec != 0 && s.Access.Decide(u, p, access.Read) != nil {
			v = photo.Time{}
		}
		items[i] = []any{it.D, it.N, it.S, it.M, v.Sec, wall(v)}
	}
	out["dirs"], out["items"], out["delete"] = dirs, items, del
	return writeJSONz(w, r, out)
}

// photosDeleted 把刚删掉的文件从正在看的照片里去掉。
func (s *Server) photosDeleted(paths []string) {
	for key, old := range openReports[photoLib](s, kindPhotos) {
		n := *old
		n.Items = slices.Clone(old.Items)
		for _, p := range paths {
			if !inside(p, old.Path) {
				continue
			}
			n.Items = slices.DeleteFunc(n.Items, func(it photoFile) bool { return inside(path.Join(old.Dirs[it.D], it.N), p) })
		}
		if len(n.Items) == len(old.Items) {
			continue
		}
		s.photos.mu.Lock()
		j := s.photos.open[key]
		s.photos.mu.Unlock()
		if j != nil {
			s.setPhotos(j, &n)
		}
		if err := s.saveReport(key, &n); err != nil {
			s.Log.Warn("保存照片列表失败", "error", err)
		}
	}
}
