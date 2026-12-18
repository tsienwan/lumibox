// Package multiget 用几个连接同时取一个大文件的不同部分，再按顺序交出去。
//
// 服务器到网盘的单个连接常常很慢：线路一丢包，一个 TCP 连接的吞吐就掉得很厉害（例如境外服务器取国内网盘，
// 一个连接只有几百 KB/s），而网盘一般允许同一个文件同时有几个连接。所以把一次范围请求拆成固定大小的段：
// 第一段边取边交，后面的段用另外几个连接同时取、放在内存里按顺序交出。每个请求同时最多占几段的内存。
//
// 遇到这些情况就照常只用一个连接：不是 GET、请求的范围不是普通的单段范围、范围本身很小、
// 上游不支持 Range、上游没有告诉总长度。并行取某一段反复失败时（例如网盘不允许同时开几个连接），
// 从这一段开始退回单个连接把剩下的取完，不会因为并行把下载弄断。
package multiget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 测试时改小。
var (
	chunkSize   int64 = 2 << 20          // 每段多大
	conns             = 4                // 一个请求同时最多几个连接
	idleTimeout       = 10 * time.Second // 一段这么久没有新数据就断开重取
	tries             = 3                // 一段最多取几次
)

// Do 发出请求 req。它是普通的 GET 范围请求（或者整个文件）并且范围够大时，拆成几段用几个连接同时取；
// 返回的响应和上游直接回答这个请求时一样：请求带 Range 时是 206 和对应的 Content-Range，不带时是 200。
func Do(c *http.Client, req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || conns < 2 {
		return c.Do(req)
	}
	start, end, ranged, ok := parseRange(req.Header.Get("Range"))
	if !ok || (end >= 0 && end-start+1 <= chunkSize) {
		return c.Do(req)
	}
	first := start + chunkSize - 1
	r1 := req.Clone(req.Context())
	r1.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, first))
	resp, err := c.Do(r1)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && !ranged {
		resp.Body.Close() // 空文件：按原样再请求一次
		return c.Do(req)
	}
	if resp.StatusCode != http.StatusPartialContent {
		return resp, nil // 上游不支持 Range（200）或者出错了：原样交回，和直接请求一样
	}
	cs, ce, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
	if !ok || cs != start || ce > first || total <= ce {
		resp.Body.Close() // 看不懂上游的回答：退回单个连接
		return c.Do(req)
	}
	last := total - 1
	if end >= 0 && end < last {
		last = end
	}
	if ce < last {
		resp.Body = newBody(c, req, resp.Body, start, ce, last)
	}
	fix(resp, ranged, start, last, total)
	return resp, nil
}

// fix 把第一段的响应头改成整个请求的。
func fix(resp *http.Response, ranged bool, start, last, total int64) {
	n := last - start + 1
	resp.ContentLength = n
	h := resp.Header
	h.Set("Content-Length", strconv.FormatInt(n, 10))
	h.Set("Accept-Ranges", "bytes")
	if ranged {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, last, total))
		return
	}
	h.Del("Content-Range")
	resp.StatusCode, resp.Status = http.StatusOK, "200 OK"
}

// parseRange 解析单段的 Range 头：没有 Range 时是整个文件（ranged 为 false）；end 是 -1 表示到文件末尾。
func parseRange(v string) (start, end int64, ranged, ok bool) {
	if v == "" {
		return 0, -1, false, true
	}
	spec, found := strings.CutPrefix(v, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, true, false
	}
	a, b, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found || a == "" {
		return 0, 0, true, false // 取末尾若干字节：交给上游
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, true, false
	}
	if b == "" {
		return start, -1, true, true
	}
	end, err = strconv.ParseInt(b, 10, 64)
	if err != nil || end < start {
		return 0, 0, true, false
	}
	return start, end, true, true
}

// parseContentRange 解析“bytes 起-止/总长”；总长未知时 ok 为 false。
func parseContentRange(v string) (start, end, total int64, ok bool) {
	spec, found := strings.CutPrefix(v, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	r, t, found := strings.Cut(spec, "/")
	if !found {
		return 0, 0, 0, false
	}
	a, b, found := strings.Cut(r, "-")
	if !found {
		return 0, 0, 0, false
	}
	var e1, e2, e3 error
	start, e1 = strconv.ParseInt(a, 10, 64)
	end, e2 = strconv.ParseInt(b, 10, 64)
	total, e3 = strconv.ParseInt(t, 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || start < 0 || end < start || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

type seg struct {
	off, end int64
	done     chan struct{}
	data     []byte
	err      error
}

// body 按顺序交出第一段（边取边交）和后面并行取好的各段。
type body struct {
	idle   time.Duration // 创建时读下来的设置：后台连接只读这两份，不碰全局变量
	tries  int
	c      *http.Client
	req    *http.Request
	ctx    context.Context
	cancel context.CancelFunc // 停掉所有连接
	stop   context.CancelFunc // 只停掉并行取段（退回单个连接时用）
	slots  chan struct{}      // 每段从开始取到被读完都占一个名额，限制连接数和内存
	last   int64

	cur    io.Reader
	closer io.Closer
	want   int64 // cur 还应该交出多少字节
	segs   []*seg
	next   int
	err    error
	once   sync.Once
}

func newBody(c *http.Client, req *http.Request, first io.ReadCloser, start, ce, last int64) *body {
	ctx, cancel := context.WithCancel(req.Context())
	wctx, stop := context.WithCancel(ctx)
	b := &body{idle: idleTimeout, tries: tries, c: c, req: req, ctx: ctx, cancel: cancel, stop: stop, last: last,
		want: ce - start + 1, slots: make(chan struct{}, conns)}
	st := &stream{b: b, off: start, end: ce}
	st.attach(first)
	b.cur, b.closer = st, st
	for i := 0; i < conns-1; i++ { // 第一段的连接占一个
		b.slots <- struct{}{}
	}
	for off := ce + 1; off <= last; off += chunkSize {
		b.segs = append(b.segs, &seg{off: off, end: min(off+chunkSize-1, last), done: make(chan struct{})})
	}
	go func() {
		for _, sg := range b.segs {
			select {
			case <-b.slots:
			case <-wctx.Done():
				return
			}
			go b.fetch(wctx, sg)
		}
	}()
	return b
}

// fetch 取一段放进内存，失败时重试几次。
func (b *body) fetch(ctx context.Context, sg *seg) {
	defer close(sg.done)
	for i := 0; i < b.tries; i++ {
		sg.data, sg.err = b.get(ctx, sg.off, sg.end)
		if sg.err == nil || ctx.Err() != nil {
			return
		}
	}
}

func (b *body) get(ctx context.Context, off, end int64) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := time.AfterFunc(b.idle, cancel)
	defer watch.Stop()
	req := b.req.Clone(ctx)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, end))
	resp, err := b.c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("上游返回 %d", resp.StatusCode)
	}
	if s, e, _, ok := parseContentRange(resp.Header.Get("Content-Range")); !ok || s != off || e != end {
		return nil, errors.New("上游返回的范围不对")
	}
	buf := make([]byte, end-off+1)
	r := &watched{r: resp.Body, t: watch, d: b.idle}
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// watched 每读到数据就重新计时，连接一直没有新数据时由计时器断开。
type watched struct {
	r io.Reader
	t *time.Timer
	d time.Duration
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if n > 0 {
		w.t.Reset(w.d)
	}
	return n, err
}

func (b *body) Read(p []byte) (int, error) {
	for {
		if b.err != nil {
			return 0, b.err
		}
		if b.cur != nil {
			n, err := b.cur.Read(p)
			b.want -= int64(n)
			if b.want == 0 || err == io.EOF {
				if b.want > 0 {
					b.err = io.ErrUnexpectedEOF
				}
				b.release()
				if n > 0 || b.err != nil {
					return n, nil
				}
				continue
			}
			if err != nil {
				b.err = err
			}
			return n, nil
		}
		if b.next >= len(b.segs) {
			return 0, io.EOF
		}
		sg := b.segs[b.next]
		select {
		case <-sg.done:
		case <-b.ctx.Done():
			b.err = b.ctx.Err()
			continue
		}
		b.next++
		if sg.err != nil {
			b.fallback(sg.off)
			continue
		}
		b.cur, b.want = bytes.NewReader(sg.data), int64(len(sg.data))
		sg.data = nil
	}
}

// release 结束当前这一段，把名额还回去。
func (b *body) release() {
	if b.closer != nil {
		b.closer.Close()
		b.closer = nil
	}
	b.cur = nil
	select {
	case b.slots <- struct{}{}:
	default:
	}
}

// fallback 并行取某一段失败了：停掉并行，从 off 开始用一个连接把剩下的取完。
func (b *body) fallback(off int64) {
	b.stop()
	b.next = len(b.segs)
	st := &stream{b: b, off: off, end: b.last}
	b.cur, b.closer, b.want = st, st, b.last-off+1
}

// stream 边取边交 [off, end] 这一段。连接一直没有新数据或者中途断了，就从断开的位置重新请求接着取，
// 连续失败几次才放弃：网盘的连接偶尔会卡死，不能让下载停在半路。
type stream struct {
	b        *body
	off, end int64
	rc       io.ReadCloser
	watch    *time.Timer
	fails    int
}

// attach 开始读一个已经拿到的响应体，并在它一直没有新数据时关掉它。
func (s *stream) attach(rc io.ReadCloser) {
	s.rc = rc
	s.watch = time.AfterFunc(s.b.idle, func() { rc.Close() })
}

func (s *stream) open() error {
	req := s.b.req.Clone(s.b.ctx)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s.off, s.end))
	resp, err := s.b.c.Do(req)
	if err != nil {
		return err
	}
	if st, _, _, ok := parseContentRange(resp.Header.Get("Content-Range")); resp.StatusCode != http.StatusPartialContent || !ok || st != s.off {
		resp.Body.Close()
		return fmt.Errorf("读取文件失败：上游返回 %d", resp.StatusCode)
	}
	s.attach(resp.Body)
	return nil
}

func (s *stream) drop() {
	if s.rc != nil {
		s.watch.Stop()
		s.rc.Close()
		s.rc = nil
	}
}

func (s *stream) Read(p []byte) (int, error) {
	for {
		if s.off > s.end {
			s.drop()
			return 0, io.EOF
		}
		if err := s.b.ctx.Err(); err != nil {
			return 0, err
		}
		if s.rc == nil {
			if err := s.open(); err != nil {
				if s.fails++; s.fails >= s.b.tries || s.b.ctx.Err() != nil {
					return 0, err
				}
				continue
			}
		}
		if rest := s.end - s.off + 1; int64(len(p)) > rest {
			p = p[:rest]
		}
		n, err := s.rc.Read(p)
		if n > 0 {
			s.off += int64(n)
			s.fails = 0
			s.watch.Reset(s.b.idle)
		}
		if err != nil && s.off <= s.end {
			// 断了或者卡住被关掉：下次从断开的位置重新请求。
			s.drop()
			if s.fails++; s.fails >= s.b.tries || s.b.ctx.Err() != nil {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return n, err
			}
		}
		if n > 0 {
			return n, nil
		}
	}
}

func (s *stream) Close() error {
	s.drop()
	return nil
}

func (b *body) Close() error {
	b.once.Do(func() {
		b.cancel()
		if b.closer != nil {
			b.closer.Close()
		}
		b.err = errors.New("已经关闭")
	})
	return nil
}
