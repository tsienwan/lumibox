// Package flow 管经过服务器的文件内容：限速，和报告传了多少。
//
// 文件内容进出服务器只有两道门：和客户端之间（网关、WebDAV），和远程之间（驱动的出站请求、离线下载）。
// 两道门都从这里过；302 直连的下载不经过服务器，自然不算。是谁传的、从哪个入口传的写在 context 里，
// 没有写的（列目录、网页和接口本身）不限速，也不计数。
package flow

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
)

// Source 是传输从哪个入口来。
type Source string

const (
	Web    Source = "web"    // 网页，和网页给出的下载地址
	API    Source = "api"    // API 令牌和 MCP
	WebDAV Source = "webdav" // WebDAV 客户端
	Share  Source = "share"  // 分享和收文件链接，算在创建链接的人头上
	Task   Source = "task"   // 后台任务：复制、同步、离线下载、备份……
)

// Tag 说明一次传输是谁的、从哪来。
type Tag struct {
	User   int64 // 0 是访客或系统
	Source Source
	Loc    int64 // 内容在哪个存储，0 是不知道
}

type ctxKey struct{}

// With 给 ctx 写上传输的来历。
func With(ctx context.Context, t Tag) context.Context { return context.WithValue(ctx, ctxKey{}, t) }

// At 写上内容在哪个存储；没有来历的不写。
func At(ctx context.Context, loc int64) context.Context {
	t, ok := from(ctx)
	if !ok || t.Loc == loc {
		return ctx
	}
	t.Loc = loc
	return With(ctx, t)
}

// Copy 把 from 里的来历抄给 ctx：在后台接着传、不跟着原来的请求结束的用。
func Copy(ctx, src context.Context) context.Context {
	if t, ok := from(src); ok {
		return With(ctx, t)
	}
	return ctx
}

func from(ctx context.Context) (Tag, bool) {
	t, ok := ctx.Value(ctxKey{}).(Tag)
	return t, ok
}

// Meter 是全程序共用的一份。零值可以直接用（不限速、不计数）。
type Meter struct {
	// Count 在每传完一小段时调用，报告收进来或发出去多少字节。启动时设好，之后不变。
	Count func(t Tag, in, out int64)

	limits  atomic.Pointer[limits]
	buckets [classes * 2]bucket
}

// 进和出是网线的两个方向，各限各的：代理下载时，从网盘取和发给客户端不抢同一份额度。
const (
	in  = 0
	out = 1
)

// ToClient 包住要发给客户端的内容。
func (m *Meter) ToClient(ctx context.Context, r io.Reader) io.Reader {
	return m.reader(ctx, r, download, out)
}

// FromClient 包住从客户端收的内容。
func (m *Meter) FromClient(ctx context.Context, r io.Reader) io.Reader {
	return m.reader(ctx, r, upload, in)
}

// FromRemote 包住从网盘、对象存储、离线下载的来源取的内容。
func (m *Meter) FromRemote(ctx context.Context, r io.Reader) io.Reader {
	return m.reader(ctx, r, download, in)
}

// ToRemote 包住要传给网盘、对象存储的内容。
func (m *Meter) ToRemote(ctx context.Context, r io.Reader) io.Reader {
	return m.reader(ctx, r, upload, out)
}

// Writer 包住客户端的响应，给边算边写的内容（打包下载）用。
func (m *Meter) Writer(ctx context.Context, w io.Writer) *Writer {
	l, _ := m.lane(ctx, download, out)
	return &Writer{l, w}
}

// lane 是一次传输的一个方向。
type lane struct {
	m     *Meter
	ctx   context.Context
	tag   Tag
	class int
	dir   int
}

func (m *Meter) lane(ctx context.Context, class, dir int) (lane, bool) {
	t, ok := from(ctx)
	if t.Source == Task {
		class = task
	}
	return lane{m, ctx, t, class, dir}, ok
}

func (l lane) count(n int) {
	if l.m.Count == nil || n <= 0 || l.tag.Source == "" {
		return
	}
	if l.dir == in {
		l.m.Count(l.tag, int64(n), 0)
	} else {
		l.m.Count(l.tag, 0, int64(n))
	}
}

func (m *Meter) reader(ctx context.Context, r io.Reader, class, dir int) io.Reader {
	l, ok := m.lane(ctx, class, dir)
	if !ok {
		return r
	}
	return &reader{l, r}
}

type reader struct {
	lane
	r io.Reader
}

func (r *reader) Read(p []byte) (int, error) {
	rate := r.rate()
	if rate > 0 {
		p = p[:min(len(p), slice(rate))]
	}
	n, err := r.r.Read(p)
	r.count(n)
	if rate > 0 && n > 0 {
		if werr := r.wait(n, rate); err == nil {
			err = werr
		}
	}
	return n, err
}

// Writer 是包住的响应。
type Writer struct {
	lane
	w io.Writer
}

// At 说明接下来写的内容来自哪个存储。
func (w *Writer) At(loc int64) { w.tag.Loc = loc }

func (w *Writer) Write(p []byte) (done int, err error) {
	for {
		part := p[done:]
		if rate := w.rate(); rate > 0 {
			part = part[:min(len(part), slice(rate))]
			if err := w.wait(len(part), rate); err != nil {
				return done, err
			}
		}
		n, err := w.w.Write(part)
		w.count(n)
		done += n
		if err != nil || done == len(p) {
			return done, err
		}
	}
}

type body struct {
	io.Reader
	io.Closer
}

// Transport 包住存储 loc 的出站请求：带着来历的请求，请求体和响应体都从 m 过。
func (m *Meter) Transport(base http.RoundTripper, loc int64) http.RoundTripper {
	return &transport{m, base, loc}
}

type transport struct {
	m    *Meter
	base http.RoundTripper
	loc  int64
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if _, ok := from(ctx); !ok {
		return t.base.RoundTrip(req)
	}
	ctx = At(ctx, t.loc)
	if req.Body != nil && req.Body != http.NoBody {
		// 不能改调用方的请求；连接断了重发时，新取的请求体也要包住。
		orig := req
		req = req.WithContext(req.Context())
		req.Body = body{t.m.ToRemote(ctx, orig.Body), orig.Body}
		if orig.GetBody != nil {
			req.GetBody = func() (io.ReadCloser, error) {
				b, err := orig.GetBody()
				if err != nil {
					return nil, err
				}
				return body{t.m.ToRemote(ctx, b), b}, nil
			}
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil && resp.Body != nil && resp.Body != http.NoBody {
		resp.Body = body{t.m.FromRemote(ctx, resp.Body), resp.Body}
	}
	return resp, err
}

// Unwrap 返回里面真正的传输，给要改 TLS 设置的驱动用（见 driver.CloneTransport）。
func (t *transport) Unwrap() http.RoundTripper { return t.base }

// Rewrap 用同样的方式包住另一个传输。
func (t *transport) Rewrap(base http.RoundTripper) http.RoundTripper {
	return t.m.Transport(base, t.loc)
}

// CloseIdleConnections 让 http.Client.CloseIdleConnections 照常起作用。
func (t *transport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
