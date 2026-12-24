// Package ftp 是 FTP / FTPS（显式 TLS）驱动。
// 一条 FTP 控制连接同一时刻只能做一件事，所以用一个小连接池：每个操作借一条连接，用完还回去；
// 读取文件时连接一直被占用，直到读取方关闭。
package ftp

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jlaffaye/ftp"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是 FTP 存储的配置。
type Config struct {
	Address     string `json:"address" label:"服务器地址" help:"主机名:端口，例如 ftp.example.com:21；不写端口时用 21" required:"true"`
	Username    string `json:"username" label:"用户名" help:"留空表示匿名登录"`
	Password    string `json:"password" label:"密码" secret:"true"`
	Root        string `json:"root" label:"根路径" help:"只显示这个路径下的内容，留空表示登录后的默认目录"`
	ExplicitTLS bool   `json:"explicit_tls" label:"使用显式 TLS（FTPS）" help:"登录前用 AUTH TLS 加密连接，服务器的证书必须有效"`
	MaxConns    int    `json:"max_conns" label:"最大连接数" default:"4" help:"同时打开的 FTP 连接数上限；服务器限制每个 IP 的连接数时调小"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "ftp", Name: "FTP", Category: driver.CategoryProtocol, Config: Config{}, Trash: driver.TrashMove, Direct: true,
		ProxyOnly: true,
		New:       func() driver.Driver { return &FTP{} },
	})
}

// idleCheck 是空闲多久之后借出前先 NOOP 探一下。
const idleCheck = 30 * time.Second

// FTP 是 FTP 驱动。
type FTP struct {
	cfg  Config
	addr string
	host string
	root string

	sem    chan struct{} // 限制同时打开的连接数
	mu     sync.Mutex
	idle   []*pooled
	closed bool
}

type pooled struct {
	c    *ftp.ServerConn
	used time.Time
}

// Init 校验配置、登录一次，并确认根路径是一个目录。
func (f *FTP) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&f.cfg); err != nil {
		return err
	}
	addr, host, err := normAddr(f.cfg.Address)
	if err != nil {
		return err
	}
	f.addr, f.host = addr, host
	if f.cfg.MaxConns <= 0 {
		f.cfg.MaxConns = 4
	}
	if f.cfg.MaxConns > 32 {
		f.cfg.MaxConns = 32
	}
	f.sem = make(chan struct{}, f.cfg.MaxConns)

	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	p, err := f.acquire(cctx)
	if err != nil {
		return err
	}
	root := strings.TrimSpace(f.cfg.Root)
	if root == "" || !strings.HasPrefix(root, "/") {
		wd, err := p.c.CurrentDir()
		if err != nil {
			f.release(p, err)
			return fmt.Errorf("取默认目录失败：%w", err)
		}
		root = path.Join(wd, root)
	}
	f.root = path.Clean("/" + root)
	err = p.c.ChangeDir(f.root)
	f.release(p, err)
	if err != nil {
		return errors.New("根路径不存在或者不是一个目录")
	}
	return nil
}

// normAddr 把“主机[:端口]”规范成 host:port，并返回主机名（给 TLS 校验证书用）。
func normAddr(s string) (addr, host string, err error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "ftp://")
	s = strings.TrimSuffix(s, "/")
	if s == "" || strings.ContainsAny(s, "/ @") {
		return "", "", errors.New("服务器地址要写成 主机名:端口 的形式")
	}
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		// 没写端口
		h, p = strings.Trim(s, "[]"), "21"
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 || h == "" {
		return "", "", errors.New("服务器地址要写成 主机名:端口 的形式")
	}
	return net.JoinHostPort(h, p), h, nil
}

// Close 断开所有空闲连接；借出去的连接在归还时关闭。
func (f *FTP) Close() error {
	f.mu.Lock()
	idle := f.idle
	f.idle, f.closed = nil, true
	f.mu.Unlock()
	for _, p := range idle {
		p.c.Quit()
	}
	return nil
}

func (f *FTP) dial(ctx context.Context) (*ftp.ServerConn, error) {
	opts := []ftp.DialOption{ftp.DialWithContext(ctx), ftp.DialWithTimeout(15 * time.Second)}
	if f.cfg.ExplicitTLS {
		opts = append(opts, ftp.DialWithExplicitTLS(&tls.Config{ServerName: f.host, MinVersion: tls.VersionTLS12}))
	}
	c, err := ftp.Dial(f.addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("连接服务器失败：%w", err)
	}
	user, pass := f.cfg.Username, f.cfg.Password
	if user == "" {
		user, pass = "anonymous", "anonymous"
	}
	if err := c.Login(user, pass); err != nil {
		c.Quit()
		var te *textproto.Error
		if errors.As(err, &te) && (te.Code == ftp.StatusNotLoggedIn || te.Code == ftp.StatusInvalidCredentials) {
			return nil, errors.New("用户名或密码不对")
		}
		return nil, fmt.Errorf("登录失败：%w", err)
	}
	return c, nil
}

// acquire 借一条连接：先占一个名额，再取空闲连接（空闲太久的先探活），没有就新建。
func (f *FTP) acquire(ctx context.Context) (*pooled, error) {
	select {
	case f.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	for {
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			<-f.sem
			return nil, errors.New("存储已经关闭")
		}
		var p *pooled
		if n := len(f.idle); n > 0 {
			p, f.idle = f.idle[n-1], f.idle[:n-1]
		}
		f.mu.Unlock()
		if p == nil {
			break
		}
		if time.Since(p.used) < idleCheck || p.c.NoOp() == nil {
			return p, nil
		}
		p.c.Quit()
	}
	c, err := f.dial(ctx)
	if err != nil {
		<-f.sem
		return nil, err
	}
	return &pooled{c: c}, nil
}

// release 归还连接。opErr 是连接层面的错误时关掉连接，不放回池里。
func (f *FTP) release(p *pooled, opErr error) {
	defer func() { <-f.sem }()
	if isConnErr(opErr) {
		p.c.Quit()
		return
	}
	p.used = time.Now()
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		p.c.Quit()
		return
	}
	f.idle = append(f.idle, p)
	f.mu.Unlock()
}

// with 借一条连接执行 fn。连接层面出错时换一条新连接再试一次（空闲连接可能已经被服务器关掉）。
func (f *FTP) with(ctx context.Context, fn func(c *ftp.ServerConn) error) error {
	for attempt := 0; ; attempt++ {
		p, err := f.acquire(ctx)
		if err != nil {
			return err
		}
		err = fn(p.c)
		f.release(p, err)
		if attempt == 0 && isConnErr(err) && ctx.Err() == nil {
			continue
		}
		return err
	}
}

// isConnErr 判断错误是不是连接层面的：服务器给出的应答码（textproto.Error）不算，421 除外。
func isConnErr(err error) bool {
	if err == nil {
		return false
	}
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code == ftp.StatusNotAvailable
	}
	var ne net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.As(err, &ne) || errors.Is(err, errInvalid)
}

// errInvalid 表示操作做了一半、连接状态不确定，不能放回池里。
var errInvalid = errors.New("FTP 连接状态不确定")

// mapErr 把 FTP 应答码映射成驱动的错误。550/450 多半是文件不存在；也可能是没有权限，所以调用方在需要区分时先 Stat。
func mapErr(err error) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		switch te.Code {
		case ftp.StatusFileUnavailable, ftp.StatusFileActionIgnored:
			return driver.ErrNotFound
		case ftp.StatusNotLoggedIn:
			return errors.New("用户名或密码不对")
		case ftp.Status452, ftp.StatusExceededStorage:
			return errors.New("FTP 服务器的空间不够")
		}
		return fmt.Errorf("FTP 服务器返回 %s", strings.TrimSpace(strconv.Itoa(te.Code)+" "+te.Msg))
	}
	return err
}

// full 把存储内路径拼到根路径下；.. 最多回到根路径。
func (f *FTP) full(p string) string {
	return joinRoot(f.root, p)
}

func joinRoot(root, p string) string {
	return path.Join(root, path.Clean("/"+strings.ReplaceAll(p, `\`, "/")))
}

func isRoot(p string) bool {
	return path.Clean("/"+strings.ReplaceAll(p, `\`, "/")) == "/"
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

func toEntry(e *ftp.Entry) driver.Entry {
	out := driver.Entry{Name: e.Name, ModTime: e.Time, IsDir: e.Type == ftp.EntryTypeFolder}
	if !out.IsDir {
		out.Size = int64(e.Size)
	}
	return out
}

// list 列出服务器上的目录（不含 . 和 ..）。符号链接用 CWD 判断是不是目录。
func list(c *ftp.ServerConn, full string) ([]driver.Entry, error) {
	if err := c.ChangeDir(full); err != nil {
		return nil, err
	}
	ents, err := c.List(full)
	if err != nil {
		return nil, err
	}
	out := make([]driver.Entry, 0, len(ents))
	for _, e := range ents {
		if e.Name == "." || e.Name == ".." || e.Name == "" {
			continue
		}
		d := toEntry(e)
		if e.Type == ftp.EntryTypeLink {
			if c.ChangeDir(path.Join(full, e.Name)) == nil {
				d.IsDir, d.Size = true, 0
			}
		}
		out = append(out, d)
	}
	return out, nil
}

// List 列出目录。
func (f *FTP) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	var out []driver.Entry
	err := f.with(ctx, func(c *ftp.ServerConn) (err error) {
		out, err = list(c, f.full(dir.Path))
		return err
	})
	return out, mapErr(err)
}

// Stat 列出父目录找这一项（MLST 不是所有服务器都支持）。
func (f *FTP) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	if isRoot(obj.Path) {
		return driver.Entry{IsDir: true}, nil
	}
	p := path.Clean("/" + obj.Path)
	name := path.Base(p)
	var found *driver.Entry
	err := f.with(ctx, func(c *ftp.ServerConn) error {
		ents, err := list(c, f.full(path.Dir(p)))
		if err != nil {
			return err
		}
		for i := range ents {
			if ents[i].Name == name {
				found = &ents[i]
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	if found == nil {
		return driver.Entry{}, driver.ErrNotFound
	}
	return *found, nil
}

// Open 返回一个按范围读取的 Reader：用 REST + RETR 从指定位置开始读，读取期间占用一条连接。
func (f *FTP) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := f.Stat(ctx, file)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("这是一个目录")
	}
	full := f.full(file.Path)
	return &driver.Link{
		Size: e.Size, ModTime: e.ModTime,
		Reader: driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
			if off < 0 {
				return nil, errors.New("位置不能是负数")
			}
			for attempt := 0; ; attempt++ {
				p, err := f.acquire(ctx)
				if err != nil {
					return nil, err
				}
				resp, err := p.c.RetrFrom(full, uint64(off))
				if err != nil {
					f.release(p, err)
					if attempt == 0 && isConnErr(err) && ctx.Err() == nil {
						continue
					}
					return nil, mapErr(err)
				}
				// 请求取消时关掉数据连接，让阻塞的读取返回。
				stop := context.AfterFunc(ctx, func() { resp.SetDeadline(time.Unix(1, 0)) })
				rc := &retrReader{f: f, p: p, resp: resp, stop: stop, left: length}
				return rc, nil
			}
		}),
	}, nil
}

// retrReader 读取 RETR 的数据连接；关闭时结束传输并归还控制连接。
type retrReader struct {
	f    *FTP
	p    *pooled
	resp *ftp.Response
	stop func() bool
	left int64 // < 0 表示读到末尾
	eof  bool  // 服务器那边已经传完
	err  error // 读取中出现的连接错误
	once sync.Once
}

func (r *retrReader) Read(b []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	if r.left > 0 && int64(len(b)) > r.left {
		b = b[:r.left]
	}
	n, err := r.resp.Read(b)
	if r.left > 0 {
		r.left -= int64(n)
	}
	switch {
	case err == io.EOF:
		r.eof = true
	case err != nil:
		r.err = err
	}
	return n, err
}

func (r *retrReader) Close() error {
	var err error
	r.once.Do(func() {
		r.stop()
		err = r.resp.Close()
		// 没读到服务器那边的结尾就关掉时，服务器的应答各不相同（426、451 或者 226），连接状态不可靠，不放回池里。
		if !r.eof || r.err != nil || err != nil {
			r.f.release(r.p, errInvalid)
			err = nil
			return
		}
		r.f.release(r.p, nil)
	})
	return err
}

// Mkdir 新建目录。
func (f *FTP) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := validName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(path.Clean("/"+parent.Path), name)
	if _, err := f.Stat(ctx, driver.Ref{Path: p}); err == nil {
		return driver.Entry{}, driver.ErrExists
	} else if !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	if err := f.with(ctx, func(c *ftp.ServerConn) error { return c.MakeDir(f.full(p)) }); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return f.Stat(ctx, driver.Ref{Path: p})
}

// rename 把 src 改成 dst（都是存储内路径）。目标已存在时报错，不覆盖。
func (f *FTP) rename(ctx context.Context, src, dst string) (driver.Entry, error) {
	src, dst = path.Clean("/"+src), path.Clean("/"+dst)
	if src == "/" {
		return driver.Entry{}, errors.New("不能移动存储的根目录")
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return driver.Entry{}, errors.New("不能移动到自己里面")
	}
	if _, err := f.Stat(ctx, driver.Ref{Path: src}); err != nil {
		return driver.Entry{}, err
	}
	if _, err := f.Stat(ctx, driver.Ref{Path: dst}); err == nil {
		return driver.Entry{}, driver.ErrExists
	} else if !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	if err := f.with(ctx, func(c *ftp.ServerConn) error { return c.Rename(f.full(src), f.full(dst)) }); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return f.Stat(ctx, driver.Ref{Path: dst})
}

// Rename 在同一目录内改名。
func (f *FTP) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := validName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := path.Clean("/" + obj.Path)
	return f.rename(ctx, p, path.Join(path.Dir(p), newName))
}

// Move 移动到同一存储的另一个目录。
func (f *FTP) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	p := path.Clean("/" + obj.Path)
	return f.rename(ctx, p, path.Join(path.Clean("/"+dstDir.Path), path.Base(p)))
}

// Remove 删除文件或目录（连同内容）。不允许删根目录。
func (f *FTP) Remove(ctx context.Context, obj driver.Ref) error {
	if isRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	e, err := f.Stat(ctx, obj)
	if err != nil {
		return err
	}
	full := f.full(obj.Path)
	return mapErr(f.with(ctx, func(c *ftp.ServerConn) error {
		if e.IsDir {
			return c.RemoveDirRecur(full)
		}
		return c.Delete(full)
	}))
}

// Put 先上传到同目录下的临时名，传完再改名，中途失败不会留下半个文件。
func (f *FTP) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := validName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	d := path.Clean("/" + dir.Path)
	dstRel := path.Join(d, up.Name)
	old, err := f.Stat(ctx, driver.Ref{Path: dstRel})
	exists := err == nil
	switch {
	case exists && !up.Overwrite:
		return driver.Entry{}, driver.ErrExists
	case exists && old.IsDir:
		return driver.Entry{}, errors.New("同名的目录已经存在")
	case err != nil && !errors.Is(err, driver.ErrNotFound):
		return driver.Entry{}, err
	}
	b := make([]byte, 6)
	rand.Read(b)
	tmp := f.full(path.Join(d, ".lumibox-upload-"+hex.EncodeToString(b)))
	dst := f.full(dstRel)

	// 上传不重试：数据流已经读过一部分了。
	p, err := f.acquire(ctx)
	if err != nil {
		return driver.Entry{}, err
	}
	c := p.c
	stop := context.AfterFunc(ctx, func() { c.Quit() })
	err = c.Stor(tmp, ctxReader{ctx, up.Reader})
	if err == nil && !up.ModTime.IsZero() && c.IsSetTimeSupported() {
		c.SetTime(tmp, up.ModTime)
	}
	stop()
	// 取消和读到结尾赶在一起时，读到的可能只是半截内容：不能拿它换下旧文件。
	cancelled := ctx.Err() != nil
	only := false // 旧文件已经没了，或者说不准还在不在：临时文件可能是唯一的一份内容
	if err == nil && !cancelled {
		// 从这里开始，取消了也要换完：停在删掉旧文件和改名之间的话，新旧两份都没有了。
		limit := time.AfterFunc(30*time.Second, func() { c.Quit() })
		if exists {
			// RNTO 覆盖已有文件的行为各服务器不同，先删掉旧文件。
			err = c.Delete(dst)
			// 服务器明确说没删的，旧文件还在；没等到回答的说不准。
			var te *textproto.Error
			only = !errors.As(err, &te) || isConnErr(err)
			if mapErr(err) == driver.ErrNotFound {
				// 正在用、没有权限的，也是这个应答码：列一次目录，看旧文件是不是真的没了。
				ents, lerr := list(c, f.full(d))
				only = lerr != nil || !slices.ContainsFunc(ents, func(e driver.Entry) bool { return e.Name == up.Name })
				err = nil
			}
		}
		if err == nil {
			err = c.Rename(tmp, dst)
		}
		limit.Stop()
	}
	if cancelled {
		// 已经因为取消关掉了连接，换一条新连接清理临时文件。
		f.release(p, errInvalid)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		f.with(cctx, func(c *ftp.ServerConn) error { return c.Delete(tmp) })
		cancel()
		if err == nil {
			err = ctx.Err()
		}
		return driver.Entry{}, err
	}
	if err != nil && only {
		f.release(p, err)
		return driver.Entry{}, driver.LeftAs(path.Base(tmp), err)
	}
	if err != nil {
		c.Delete(tmp)
		f.release(p, err)
		return driver.Entry{}, mapErr(err)
	}
	f.release(p, nil)
	// 已经换好了：这时才取消的，不能报成失败。
	fin, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer done()
	return f.Stat(fin, driver.Ref{Path: dstRel})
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
