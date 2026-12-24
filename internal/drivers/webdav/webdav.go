// Package webdav 是 WebDAV 服务的驱动（Nextcloud、ownCloud、群晖、Apache mod_dav、rclone serve 等）。
// 只用标准库实现协议：PROPFIND 列目录，GET 带 Range 读取，PUT/MKCOL/MOVE/COPY/DELETE 写入。
// 下载只能由服务器代理：直链需要带认证头，不能交给浏览器。
package webdav

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是 WebDAV 存储的配置。
type Config struct {
	Address     string `json:"address" label:"服务地址" help:"WebDAV 的完整地址，例如 https://dav.example.com/remote.php/dav/files/用户名" required:"true"`
	Username    string `json:"username" label:"用户名"`
	Password    string `json:"password" label:"密码" secret:"true"`
	Root        string `json:"root" label:"根路径" help:"只显示这个路径下的内容，留空表示服务地址本身"`
	InsecureTLS bool   `json:"insecure_tls" label:"跳过 TLS 证书校验" help:"只在使用自签名证书的内网服务上打开；打开后连接可能被中间人窃听"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "webdav", Name: "WebDAV", Category: driver.CategoryProtocol, Config: Config{}, Trash: driver.TrashMove,
		ProxyOnly: true,
		New:       func() driver.Driver { return &WebDAV{} },
	})
}

// WebDAV 是 WebDAV 驱动。
type WebDAV struct {
	cfg    Config
	client *http.Client
	base   *url.URL // 服务地址，Path 不以 / 结尾
	root   string   // 规范化后的根路径：以 / 开头，根是 "/"
	auth   authState
}

// Init 建立客户端，探测认证方式，并确认根路径是一个目录。
func (w *WebDAV) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&w.cfg); err != nil {
		return err
	}
	u, err := parseBase(w.cfg.Address)
	if err != nil {
		return err
	}
	w.base = u
	w.root = cleanPath(w.cfg.Root)
	tr := env.HTTP().Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	if w.cfg.InsecureTLS {
		ct, ok := driver.CloneTransport(tr, func(ht *http.Transport) {
			if ht.TLSClientConfig == nil {
				ht.TLSClientConfig = &tls.Config{}
			}
			ht.TLSClientConfig.InsecureSkipVerify = true
		})
		if !ok {
			return errors.New("当前的出站连接不支持跳过证书校验")
		}
		tr = ct
	}
	w.client = &http.Client{
		Transport: tr,
		// 只有 GET 跟随跳转；PROPFIND、PUT 等跟随跳转会被改成 GET 并丢掉请求体。
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.Method != http.MethodGet || len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	w.auth.user, w.auth.pass = w.cfg.Username, w.cfg.Password

	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	e, err := w.Stat(cctx, driver.Ref{Path: "/"})
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return errors.New("根路径不存在")
		}
		return fmt.Errorf("连接 WebDAV 失败：%w", err)
	}
	if !e.IsDir {
		return errors.New("根路径不是一个目录")
	}
	return nil
}

// Close 释放空闲连接。
func (w *WebDAV) Close() error {
	if w.client != nil {
		w.client.CloseIdleConnections()
	}
	return nil
}

// parseBase 校验服务地址：只接受 http/https，去掉查询串和结尾的 /。
func parseBase(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("服务地址要写成 https://主机名/路径 的形式")
	}
	if u.User != nil {
		return nil, errors.New("用户名和密码请填在单独的字段里，不要写进服务地址")
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// cleanPath 把任意路径规范成以 / 开头、不含 .. 的形式；.. 最多回到 /，逃不出根。
func cleanPath(p string) string {
	return path.Clean("/" + strings.ReplaceAll(p, `\`, "/"))
}

// full 把存储内路径拼到根路径下，结果是服务器上的路径（相对于服务地址）。
func (w *WebDAV) full(p string) string {
	return path.Join(w.root, cleanPath(p))
}

// href 把服务器上的路径变成完整 URL，每一段单独转义；dir 为真时以 / 结尾。
func (w *WebDAV) href(serverPath string, dir bool) string {
	return buildURL(w.base, serverPath, dir)
}

func buildURL(base *url.URL, serverPath string, dir bool) string {
	var b strings.Builder
	b.WriteString(base.Scheme + "://" + base.Host + base.EscapedPath())
	for _, seg := range strings.Split(strings.Trim(serverPath, "/"), "/") {
		if seg == "" {
			continue
		}
		b.WriteString("/" + url.PathEscape(seg))
	}
	if dir || strings.Trim(serverPath, "/") == "" {
		b.WriteString("/")
	}
	return b.String()
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) {
		return errors.New("名字不合法")
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return errors.New("名字不合法")
		}
	}
	return nil
}

// ---- 请求 ----

// do 发出一个请求并处理认证。body 为 nil 或者能重放（getBody 不为空）时，遇到 401 会按服务器的要求重新认证再发一次。
func (w *WebDAV) do(ctx context.Context, method, target string, hdr http.Header, body io.Reader, size int64, getBody func() io.Reader) (*http.Response, error) {
	send := func(b io.Reader) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, target, b)
		if err != nil {
			return nil, err
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		if b != nil {
			if size == 0 {
				req.Body, req.ContentLength = http.NoBody, 0
			} else {
				req.ContentLength = size
			}
		}
		if h := w.auth.header(method, req.URL.RequestURI()); h != "" {
			req.Header.Set("Authorization", h)
		}
		return w.client.Do(req)
	}
	resp, err := send(body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized || w.auth.user == "" {
		return resp, nil
	}
	changed := w.auth.learn(resp.Header.Values("WWW-Authenticate"))
	if !changed || (body != nil && getBody == nil) {
		return resp, nil
	}
	drain(resp)
	if getBody != nil {
		body = getBody()
	}
	return send(body)
}

// drain 读掉并关闭响应体，让连接可以复用。
func drain(resp *http.Response) {
	io.CopyN(io.Discard, resp.Body, 64<<10)
	resp.Body.Close()
}

// statusErr 把失败的响应变成错误。404 和 410 是不存在，412 是目标已存在（Overwrite: F）。
func statusErr(code int, status string) error {
	switch code {
	case http.StatusNotFound, http.StatusGone:
		return driver.ErrNotFound
	case http.StatusPreconditionFailed:
		return driver.ErrExists
	case http.StatusUnauthorized:
		return errors.New("用户名或密码不对")
	case http.StatusForbidden:
		return errors.New("WebDAV 服务器拒绝了这个操作")
	case http.StatusInsufficientStorage:
		return errors.New("WebDAV 服务器的空间不够")
	}
	return fmt.Errorf("WebDAV 服务器返回 %s", status)
}

func respErr(resp *http.Response) error {
	drain(resp)
	return statusErr(resp.StatusCode, resp.Status)
}

// ---- 读取 ----

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>
<D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getlastmodified/></D:prop></D:propfind>`

// propfind 取一个路径（depth 0）或它和直接子项（depth 1）的属性。
func (w *WebDAV) propfind(ctx context.Context, serverPath string, depth int, dir bool) ([]davEntry, error) {
	hdr := http.Header{}
	hdr.Set("Depth", strconv.Itoa(depth))
	hdr.Set("Content-Type", `application/xml; charset="utf-8"`)
	target := w.href(serverPath, dir)
	for range 2 {
		resp, err := w.do(ctx, "PROPFIND", target, hdr, strings.NewReader(propfindBody), int64(len(propfindBody)),
			func() io.Reader { return strings.NewReader(propfindBody) })
		if err != nil {
			return nil, err
		}
		switch {
		case resp.StatusCode == http.StatusMultiStatus:
			defer resp.Body.Close()
			return parseMultistatus(io.LimitReader(resp.Body, 64<<20))
		case resp.StatusCode >= 300 && resp.StatusCode < 400 && !strings.HasSuffix(target, "/"):
			// 目录不带 / 时有的服务器会跳转到带 / 的地址，补上再试一次。
			drain(resp)
			target += "/"
			continue
		}
		return nil, respErr(resp)
	}
	return nil, errors.New("WebDAV 服务器跳转次数太多")
}

// List 列出目录。
func (w *WebDAV) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	sp := w.full(dir.Path)
	ents, err := w.propfind(ctx, sp, 1, true)
	if err != nil {
		return nil, err
	}
	self, children := splitSelf(ents, w.base.Path+sp)
	if self != nil && !self.IsDir {
		return nil, errors.New("这不是一个目录")
	}
	out := make([]driver.Entry, 0, len(children))
	for _, e := range children {
		if e.Name == "" {
			continue
		}
		out = append(out, e.Entry)
	}
	return out, nil
}

// Stat 取单个对象。
func (w *WebDAV) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	p := cleanPath(obj.Path)
	ents, err := w.propfind(ctx, w.full(p), 0, false)
	if err != nil {
		return driver.Entry{}, err
	}
	if len(ents) == 0 {
		return driver.Entry{}, driver.ErrNotFound
	}
	e := ents[0].Entry
	e.Name = ""
	if p != "/" {
		e.Name = path.Base(p)
	}
	return e, nil
}

// Open 返回一个按范围读取的 Reader（请求要带认证头，只能代理）。
func (w *WebDAV) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := w.Stat(ctx, file)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("这是一个目录")
	}
	target := w.href(w.full(file.Path), false)
	return &driver.Link{
		Size: e.Size, ModTime: e.ModTime,
		Reader: driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
			return w.get(ctx, target, off, length)
		}),
	}, nil
}

// get 发出带 Range 的 GET。服务器忽略 Range 返回 200 时，自己跳过前面的字节。
func (w *WebDAV) get(ctx context.Context, target string, off, length int64) (io.ReadCloser, error) {
	if off < 0 {
		return nil, errors.New("位置不能是负数")
	}
	if length == 0 {
		return io.NopCloser(strings.NewReader("")), nil
	}
	hdr := http.Header{}
	if r := rangeHeader(off, length); r != "" {
		hdr.Set("Range", r)
	}
	resp, err := w.do(ctx, http.MethodGet, target, hdr, nil, 0, nil)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		if off > 0 {
			if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
				resp.Body.Close()
				return nil, err
			}
		}
	default:
		return nil, respErr(resp)
	}
	if length < 0 {
		return resp.Body, nil
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, length), resp.Body}, nil
}

// rangeHeader 生成 Range 头；从头读到尾时不需要。
func rangeHeader(off, length int64) string {
	switch {
	case off == 0 && length < 0:
		return ""
	case length < 0:
		return fmt.Sprintf("bytes=%d-", off)
	}
	return fmt.Sprintf("bytes=%d-%d", off, off+length-1)
}

// ---- 写入 ----

// Mkdir 新建目录。
func (w *WebDAV) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := validName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cleanPath(parent.Path), name)
	resp, err := w.do(ctx, "MKCOL", w.href(w.full(p), true), nil, nil, 0, nil)
	if err != nil {
		return driver.Entry{}, err
	}
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusOK, http.StatusNoContent:
		drain(resp)
	case http.StatusMethodNotAllowed: // 已经存在
		drain(resp)
		return driver.Entry{}, driver.ErrExists
	case http.StatusConflict: // 父目录不存在
		drain(resp)
		return driver.Entry{}, driver.ErrNotFound
	default:
		return driver.Entry{}, respErr(resp)
	}
	return w.Stat(ctx, driver.Ref{Path: p})
}

// transfer 发出 MOVE 或 COPY。目录的地址以 / 结尾。
func (w *WebDAV) transfer(ctx context.Context, method, src, dst string, overwrite bool) (driver.Entry, error) {
	src, dst = cleanPath(src), cleanPath(dst)
	if src == "/" {
		return driver.Entry{}, errors.New("不能移动存储的根目录")
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return driver.Entry{}, errors.New("不能移动到自己里面")
	}
	e, err := w.Stat(ctx, driver.Ref{Path: src})
	if err != nil {
		return driver.Entry{}, err
	}
	hdr := http.Header{}
	hdr.Set("Destination", w.href(w.full(dst), e.IsDir))
	hdr.Set("Overwrite", "F")
	if overwrite {
		hdr.Set("Overwrite", "T")
	}
	if method == "COPY" {
		hdr.Set("Depth", "infinity")
	}
	resp, err := w.do(ctx, method, w.href(w.full(src), e.IsDir), hdr, nil, 0, nil)
	if err != nil {
		return driver.Entry{}, err
	}
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusNoContent, http.StatusOK:
		drain(resp)
	case http.StatusConflict: // 目标的父目录不存在
		drain(resp)
		return driver.Entry{}, driver.ErrNotFound
	default:
		return driver.Entry{}, respErr(resp)
	}
	return w.Stat(ctx, driver.Ref{Path: dst})
}

// Rename 在同一目录内改名。目标已存在时报错，不覆盖。
func (w *WebDAV) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := validName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := cleanPath(obj.Path)
	return w.transfer(ctx, "MOVE", p, path.Join(path.Dir(p), newName), false)
}

// Move 移动到同一存储的另一个目录。
func (w *WebDAV) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	p := cleanPath(obj.Path)
	return w.transfer(ctx, "MOVE", p, path.Join(cleanPath(dstDir.Path), path.Base(p)), false)
}

// Copy 在服务器端复制（目录连同内容）。
func (w *WebDAV) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	p := cleanPath(obj.Path)
	return w.transfer(ctx, "COPY", p, path.Join(cleanPath(dstDir.Path), path.Base(p)), false)
}

// Remove 删除文件或目录（连同内容）。不允许删根目录。
func (w *WebDAV) Remove(ctx context.Context, obj driver.Ref) error {
	p := cleanPath(obj.Path)
	if p == "/" {
		return errors.New("不能删除存储的根目录")
	}
	e, err := w.Stat(ctx, obj)
	if err != nil {
		return err
	}
	return w.delete(ctx, w.full(p), e.IsDir)
}

func (w *WebDAV) delete(ctx context.Context, serverPath string, dir bool) error {
	resp, err := w.do(ctx, http.MethodDelete, w.href(serverPath, dir), nil, nil, 0, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted {
		drain(resp)
		return nil
	}
	return respErr(resp)
}

// Put 先上传到同目录下的临时名，传完再 MOVE 成目标名，中途失败不会留下半个文件。
func (w *WebDAV) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := validName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	d := cleanPath(dir.Path)
	dst := path.Join(d, up.Name)
	old, err := w.Stat(ctx, driver.Ref{Path: dst})
	exists := err == nil
	if exists {
		if !up.Overwrite {
			return driver.Entry{}, driver.ErrExists
		}
		if old.IsDir {
			return driver.Entry{}, errors.New("同名的目录已经存在")
		}
	} else if !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	b := make([]byte, 6)
	rand.Read(b)
	tmp := path.Join(d, ".lumibox-upload-"+hex.EncodeToString(b))
	size := up.Size
	if size < 0 {
		size = -1
	}
	// 没传完就停了的，有的服务器会留下半个文件。用新的上下文清理：原来的可能已经取消了。
	// 取消时是我们这边断开的连接，服务器要过一会儿才发现：这之前文件可能还锁着（423），也可能还没建出来（404），
	// 只删一次会把它留在用户的目录里，所以没删掉时隔一会儿再试，最多 tries 次。
	clean := func(tries int) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		wait, missing := 100*time.Millisecond, 0
		for {
			err := w.delete(cctx, w.full(tmp), false)
			if errors.Is(err, driver.ErrNotFound) {
				missing++
			}
			if tries--; err == nil || tries <= 0 || missing == 4 {
				return
			}
			select {
			case <-cctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, 2*time.Second)
		}
	}
	resp, err := w.do(ctx, http.MethodPut, w.href(w.full(tmp), false), nil, ctxReader{ctx, up.Reader}, size, nil)
	if err != nil {
		clean(8)
		return driver.Entry{}, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		err := respErr(resp)
		clean(1) // 服务器写到一半自己失败了（例如盘满）的，也会留下半个文件
		if errors.Is(err, driver.ErrNotFound) || resp.StatusCode == http.StatusConflict {
			return driver.Entry{}, driver.ErrNotFound
		}
		return driver.Entry{}, err
	}
	drain(resp)
	// 取消和读到结尾赶在一起时，读到的可能只是半截内容：不能拿它换下旧文件。
	if err := ctx.Err(); err != nil {
		clean(8)
		return driver.Entry{}, err
	}
	// 从这里开始，取消了也要换完，再留 30 秒：协议规定 MOVE 覆盖时服务器先删旧文件，我们一断开，有的服务器就停在改名之前，
	// 接着临时文件又被清理掉，新旧两份都没有了。
	fin, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(30*time.Second, stop) })()
	e, err := w.transfer(fin, "MOVE", tmp, dst, up.Overwrite)
	if err != nil && exists {
		// 服务器删掉旧文件之后才失败的，临时文件是唯一的一份内容：看到旧文件还在才清理。
		if _, serr := w.Stat(fin, driver.Ref{Path: dst}); serr != nil {
			return driver.Entry{}, driver.LeftAs(path.Base(tmp), err)
		}
	}
	if err != nil {
		clean(8)
		return driver.Entry{}, err
	}
	return e, nil
}

// ctxReader 在每次读之前检查取消。
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// ---- 认证 ----

// authState 记住服务器要的认证方式。没有用户名时不认证；收到 401 之前不发送密码，
// 这样只要求 Digest 的服务器不会在明文 http 上收到 Basic 密码。
type authState struct {
	user, pass string

	mu     sync.Mutex
	scheme string // "" / "basic" / "digest"
	digest digestChallenge
	nc     uint32
}

// learn 根据 401 的 WWW-Authenticate 选择认证方式；能用的方式和之前不同（或者 Digest 的 nonce 变了）时返回真。
func (a *authState) learn(values []string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	var basic bool
	for _, v := range values {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
		switch strings.ToLower(scheme) {
		case "digest":
			ch := parseDigestChallenge(rest)
			if ch.nonce == "" || (ch.algorithm != "" && !strings.EqualFold(ch.algorithm, "MD5")) {
				continue
			}
			if ch.qop != "" && !hasToken(ch.qop, "auth") {
				continue
			}
			if a.scheme == "digest" && a.digest.nonce == ch.nonce {
				return false
			}
			a.scheme, a.digest, a.nc = "digest", ch, 0
			return true
		case "basic":
			basic = true
		}
	}
	if basic && a.scheme != "basic" {
		a.scheme = "basic"
		return true
	}
	return false
}

// header 生成这次请求的 Authorization 头。
func (a *authState) header(method, uri string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch a.scheme {
	case "basic":
		r := &http.Request{Header: http.Header{}}
		r.SetBasicAuth(a.user, a.pass)
		return r.Header.Get("Authorization")
	case "digest":
		a.nc++
		b := make([]byte, 8)
		rand.Read(b)
		return digestHeader(a.digest, a.user, a.pass, method, uri, a.nc, hex.EncodeToString(b))
	}
	return ""
}
