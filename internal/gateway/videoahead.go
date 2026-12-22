package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
)

// segIdle 是上游这么久没有新数据就当连接卡死、断开重来；segWait 是播放器要的分片正在预取时最多等多久，
// 等不到就自己去取。测试时改小。
var (
	segIdle = 12 * time.Second
	segWait = 20 * time.Second
)

// 转码分片预取。
//
// 服务器到网盘的单个连接往往很慢（例如境外服务器取国内网盘，一个连接只有几百 KB/s），
// 而播放器一次只取一个分片，下载时间和播放时长差不多，稍有波动就卡住。
// 所以在代取某个分片时，顺带用几个连接并行取它后面的几个分片放在内存里，播放器要到时直接给。
// 分片顺序来自服务器改写过的媒体播放列表；缓存按“文件、清晰度、上游地址”区分，
// 取用前照常校验签名和权限，所以不会把别人没权限看的内容给出去。

const (
	segAhead      = 3               // 每次往后预取几个分片
	segParallel   = 3               // 全部预取同时最多几个连接：连接太多时网盘那边容易卡住
	maxSegBytes   = 32 << 20        // 单个分片超过这么大就不缓存
	segCacheBytes = 128 << 20       // 预取缓存的总大小上限
	segCacheTTL   = 3 * time.Minute // 预取的分片放多久
	segOrderTTL   = 6 * time.Hour   // 记住播放列表里分片顺序多久（和分片地址的有效期一样）
	segFetchLimit = 2 * time.Minute // 预取一个分片最多花多久
)

type segEntry struct {
	done  chan struct{} // 取完（成功或失败）后关闭
	body  []byte
	ctype string
	ok    bool
	at    time.Time
}

type segOrder struct {
	urls []string
	idx  map[string]int
	exp  time.Time
}

type segAheadCache struct {
	mu    sync.Mutex
	order map[string]*segOrder // 文件和清晰度 → 媒体播放列表里的分片顺序
	m     map[string]*segEntry // 文件、清晰度和上游地址 → 预取的分片
	size  int
	sem   chan struct{}
}

func (c *segAheadCache) init() {
	if c.m == nil {
		c.m, c.order, c.sem = map[string]*segEntry{}, map[string]*segOrder{}, make(chan struct{}, segParallel)
	}
}

// remember 记下媒体播放列表里的分片顺序。
func (c *segAheadCache) remember(ck string, urls []string) {
	if len(urls) == 0 {
		return
	}
	o := &segOrder{urls: urls, idx: make(map[string]int, len(urls)), exp: time.Now().Add(segOrderTTL)}
	for i, u := range urls {
		if _, dup := o.idx[u]; !dup {
			o.idx[u] = i
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.init()
	now := time.Now()
	for k, v := range c.order {
		if now.After(v.exp) {
			delete(c.order, k)
		}
	}
	c.order[ck] = o
}

// get 返回已经预取或正在预取的分片；没有时返回 nil。
func (c *segAheadCache) get(ck, up string) *segEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.init()
	e := c.m[ck+"\x00"+up]
	if e != nil && !e.at.IsZero() && time.Since(e.at) > segCacheTTL {
		c.drop(ck + "\x00" + up)
		return nil
	}
	return e
}

func (c *segAheadCache) drop(k string) {
	if e := c.m[k]; e != nil {
		c.size -= len(e.body)
		delete(c.m, k)
	}
}

// ahead 在后台预取 up 后面的几个分片。fetch 负责带上驱动要求的请求头去取。
func (c *segAheadCache) ahead(ck, up string, fetch func(ctx context.Context, u string) (*http.Response, error)) {
	c.mu.Lock()
	c.init()
	o := c.order[ck]
	if o == nil {
		c.mu.Unlock()
		return
	}
	i, ok := o.idx[up]
	if !ok {
		c.mu.Unlock()
		return
	}
	var todo []string
	for j := i + 1; j < len(o.urls) && j <= i+segAhead; j++ {
		k := ck + "\x00" + o.urls[j]
		if c.m[k] == nil {
			c.m[k] = &segEntry{done: make(chan struct{})}
			todo = append(todo, o.urls[j])
		}
	}
	c.mu.Unlock()
	for _, u := range todo {
		go c.fill(ck, u, fetch)
	}
}

func (c *segAheadCache) fill(ck, u string, fetch func(ctx context.Context, u string) (*http.Response, error)) {
	k := ck + "\x00" + u
	c.mu.Lock()
	e := c.m[k]
	c.mu.Unlock()
	var body []byte
	var ctype string
	ok := false
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		e.body, e.ctype, e.ok, e.at = body, ctype, ok, time.Now()
		close(e.done)
		if !ok {
			delete(c.m, k) // 失败的不留，播放器来要时直接去取
			return
		}
		c.size += len(body)
		c.evict()
	}()
	c.sem <- struct{}{}
	defer func() { <-c.sem }()
	ctx, cancel := context.WithTimeout(context.Background(), segFetchLimit)
	defer cancel()
	// 连接卡死时断开再试一次。
	for try := 0; try < 2 && !ok && ctx.Err() == nil; try++ {
		body, ctype, ok = fetchSeg(ctx, u, fetch)
	}
}

// fetchSeg 取一个分片放进内存；上游 segIdle 没有新数据就断开。
func fetchSeg(ctx context.Context, u string, fetch func(ctx context.Context, u string) (*http.Response, error)) ([]byte, string, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := time.AfterFunc(segIdle, cancel)
	defer t.Stop()
	resp, err := fetch(ctx, u)
	if err != nil {
		return nil, "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || isPlaylistResp(resp) {
		return nil, "", false
	}
	var buf bytes.Buffer
	if err := copyWatched(&buf, io.LimitReader(resp.Body, maxSegBytes+1), t); err != nil || buf.Len() > maxSegBytes {
		return nil, "", false
	}
	return buf.Bytes(), resp.Header.Get("Content-Type"), true
}

// copyWatched 像 io.Copy，但每次从上游读之前把 t 重置为 segIdle、写给下游时暂停计时：
// 只有上游卡住才会触发 t（断开连接），下游（播放器）读得慢不算。
func copyWatched(w io.Writer, r io.Reader, t *time.Timer) error {
	buf := make([]byte, 64<<10)
	for {
		t.Reset(segIdle)
		n, err := r.Read(buf)
		t.Stop()
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// evict 超过总大小时先丢最早取完的分片。调用时持有锁。
func (c *segAheadCache) evict() {
	now := time.Now()
	for k, e := range c.m {
		if !e.at.IsZero() && now.Sub(e.at) > segCacheTTL {
			c.drop(k)
		}
	}
	for c.size > segCacheBytes {
		oldest, at := "", time.Time{}
		for k, e := range c.m {
			if !e.at.IsZero() && (oldest == "" || e.at.Before(at)) {
				oldest, at = k, e.at
			}
		}
		if oldest == "" {
			return
		}
		c.drop(oldest)
	}
}

// mediaSegments 返回媒体播放列表里的分片地址（不以 # 开头的行，按 base 解析成绝对地址）；主播放列表返回空。
func mediaSegments(raw []byte, base string) []string {
	if !bytes.Contains(raw, []byte("#EXTINF")) {
		return nil
	}
	b, _ := url.Parse(base)
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ru, err := url.Parse(line)
		if err != nil {
			continue
		}
		if b != nil {
			ru = b.ResolveReference(ru)
		}
		if u := ru.String(); httpURL(u) {
			out = append(out, u)
		}
	}
	return out
}

// videoSegFetcher 返回带着驱动请求头去取上游地址的函数，给预取用。预取不跟着请求结束，from 只用来说明是谁在看。
func (s *Server) videoSegFetcher(from context.Context, g string, src *driver.VideoSource) func(ctx context.Context, u string) (*http.Response, error) {
	client := s.videoClient(g)
	return func(ctx context.Context, u string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		for k, vs := range src.Header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body = s.fromVideo(flow.Copy(ctx, from), resp.Body)
		}
		return resp, err
	}
}
