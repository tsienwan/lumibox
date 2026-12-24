// Package dav 是 WebDAV 服务：挂在 /dav，只在加密连接上提供（见 httpsec），用应用密码认证（登录密码不能用，所以开了两步验证也没有旁路），
// 权限照样由 access 判定：要有 webdav 动作，再加上对应的读写动作；应用密码还可以限定路径和只读。
package dav

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/webdav"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/flow"
	"github.com/tsienwan/lumibox/internal/httpsec"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// Prefix 是 WebDAV 的地址前缀。
const Prefix = "/dav"

// InsecureMsg 是从明文连接访问 WebDAV 时的提示。
const InsecureMsg = "WebDAV 只能通过 HTTPS 使用：明文连接上的应用密码和文件内容会被人截获和篡改。请改用 https 地址；反向代理要带上 X-Forwarded-Proto 请求头"

// Server 是 WebDAV 服务。
type Server struct {
	Auth     *auth.Service
	Access   *access.Engine
	FS       *vfs.Manager
	Meta     *meta.Store // 目录密码和隐藏规则：WebDAV 客户端没法输入目录密码，设了密码的目录对非管理员不可见
	ClientIP func(*http.Request) string
	OnChange func(p string)                                                              // 写操作之后通知（更新搜索索引等）
	Remove   func(ctx context.Context, u *auth.User, p string) (trashed bool, err error) // 删除：能放回收站的先放回收站
	Record   func(e activity.Event)                                                      // 写一条操作记录
	Failed   func(r *http.Request, name string)                                          // 应用密码不对
	locks    webdav.LockSystem
	once     sync.Once
}

type ctxKey int

const credKey ctxKey = 1

// ServeHTTP 认证后交给 x/net/webdav。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.once.Do(func() { s.locks = webdav.NewMemLS() })
	// 浏览器也能直接打开这里的地址（账号和应用密码可以写在链接里），而且和网页是同一个域名：用户传上来的网页文件在这里打开，
	// 脚本就能用正在看的人的登录身份。所以一律放进沙箱、只下载不打开。WebDAV 客户端不看这几个头。
	h := w.Header()
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	// 应用密码走 Basic 认证，每个请求都带着；明文连接上会被人截获，文件内容也会被看到和改掉。
	// 所以只在加密连接上提供 WebDAV，并且在要密码之前就拒绝，免得客户端弹框让人把密码填进明文连接。
	if !httpsec.Encrypted(r) {
		http.Error(w, InsecureMsg, http.StatusForbidden)
		return
	}
	name, pwd, ok := r.BasicAuth()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="Files", charset="UTF-8"`)
		http.Error(w, "需要认证", http.StatusUnauthorized)
		return
	}
	cred, err := s.Auth.CheckAppPassword(r.Context(), name, pwd, s.ClientIP(r))
	if err != nil {
		if !errors.Is(err, auth.ErrBadLogin) { // 被限速，或者没核对成：不能让客户端以为密码不对
			http.Error(w, err.Error(), http.StatusTooManyRequests)
			return
		}
		s.Failed(r, name)
		w.Header().Set("WWW-Authenticate", `Basic realm="Files", charset="UTF-8"`)
		http.Error(w, "用户名或应用密码不对（WebDAV 只能用在个人设置里生成的应用密码）", http.StatusUnauthorized)
		return
	}
	f := &fsys{s: s, cred: cred, ip: s.ClientIP(r), inside: r.Method == "COPY"}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// 确实是文件时才加：报错的文字还是直接显示。
		f.opened = func() { h.Set("Content-Disposition", "attachment") }
	}
	if r.Method == "MOVE" || r.Method == "COPY" {
		if to, same, err := f.onlyCase(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		} else if same && r.Method == "COPY" {
			http.Error(w, "源和目标是同一个", http.StatusForbidden)
			return
		} else if same {
			f.recase = to
		}
	}
	srv := &webdav.Handler{Prefix: Prefix, FileSystem: f, LockSystem: s.locks}
	srv.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), credKey, cred)))
}

type fsys struct {
	s    *Server
	cred *auth.AppCredential
	ip   string
	// inside 表示内容不经过客户端：COPY 是服务器自己读出来再写进去。
	inside bool
	// recase 是这次移动的目标，它和源是同一个东西，只换大小写写法。x/net/webdav 覆盖时会先删掉目标，那就把自己删了，
	// 所以让它以为目标不存在。
	recase string
	// opened 在打开一个文件来读时调用，可以为空。
	opened func()
}

// onlyCase 报告移动、复制的目标是不是就是源自己的另一种大小写写法，返回目标的全局路径。
func (f *fsys) onlyCase(r *http.Request) (string, bool, error) {
	u, err := url.Parse(r.Header.Get("Destination"))
	if err != nil {
		return "", false, nil // 交给 x/net/webdav 报错，下同
	}
	src, err1 := f.global(strings.TrimPrefix(r.URL.Path, Prefix), access.List)
	dst, err2 := f.global(strings.TrimPrefix(u.Path, Prefix), access.List)
	if err1 != nil || err2 != nil {
		return "", false, nil
	}
	same, err := f.s.FS.SameButCase(r.Context(), src, dst)
	return dst, same, err
}

// done 在写操作之后调用：通知改动，做成了的写一条操作记录。
func (f *fsys) done(err error, action, detail, target string, others ...string) error {
	for _, p := range append([]string{target}, others...) {
		if f.s.OnChange != nil {
			f.s.OnChange(p)
		}
	}
	if err == nil {
		f.record(action, detail, target)
	}
	return mapErr(err)
}

func (f *fsys) record(action, detail, target string) {
	f.s.Record(activity.Event{UserID: f.cred.User.ID, User: f.cred.User.Name, Via: activity.ViaWebDAV, Client: f.cred.Name, IP: f.ip,
		Action: action, Targets: []string{target}, Detail: detail})
}

// global 把 WebDAV 路径换成全局路径并判定权限。
func (f *fsys) global(name string, act access.Action) (string, error) {
	g, err := access.Join(f.cred.User, name)
	if err != nil {
		return "", os.ErrPermission
	}
	g = vfs.Clean(g)
	if !auth.InScopes(f.cred.Paths, g) {
		// 应用密码限定了目录：范围外只能看见通往某个限定目录的上级目录。
		if act == access.List && len(auth.LeadsTo(f.cred.Paths, g)) > 0 {
			return g, nil
		}
		return "", os.ErrPermission
	}
	if f.cred.ReadOnly && act != access.List && act != access.Read {
		return "", os.ErrPermission
	}
	if f.locked(g) {
		return "", os.ErrPermission
	}
	if f.s.Access.Decide(f.cred.User, g, access.WebDAV) != nil && !(act == access.List && f.s.Access.CanSee(f.cred.User, g)) {
		return "", os.ErrPermission
	}
	if act == access.List {
		if !f.s.Access.CanSee(f.cred.User, g) {
			return "", os.ErrPermission
		}
		return g, nil
	}
	if f.s.Access.Decide(f.cred.User, g, act) != nil {
		return "", os.ErrPermission
	}
	return g, nil
}

// locked 报告 g 是不是在设了目录密码的地方（它自己或所在的目录）。管理员不受目录密码限制，和网页一样。
func (f *fsys) locked(g string) bool {
	if f.cred.User.IsAdmin() || f.s.Meta == nil {
		return false
	}
	return f.s.Meta.Resolve(g).PasswordHash != "" || (g != "/" && f.s.Meta.Resolve(path.Dir(g)).PasswordHash != "")
}

// whole 检查能不能把 g 整个改名、移动或删除：下面不能有更严的权限限制，也不能有设了密码的子目录。
func (f *fsys) whole(gs ...string) error {
	if f.cred.User.IsAdmin() {
		return nil
	}
	for _, g := range gs {
		if !f.s.Access.Uniform(f.cred.User, g) || (f.s.Meta != nil && len(f.s.Meta.LockedUnder(g)) > 0) {
			return os.ErrPermission
		}
	}
	return nil
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, driver.ErrNotFound):
		return os.ErrNotExist
	case errors.Is(err, driver.ErrExists):
		return os.ErrExist
	case errors.Is(err, access.ErrDenied), errors.Is(err, vfs.ErrMountPoint), errors.Is(err, vfs.ErrVirtual):
		return os.ErrPermission
	}
	return err
}

func (f *fsys) Mkdir(ctx context.Context, name string, _ os.FileMode) error {
	g, err := f.global(name, access.Write)
	if err != nil {
		return err
	}
	_, err = f.s.FS.Mkdir(ctx, path.Dir(g), path.Base(g))
	return f.done(err, "file.mkdir", "", g)
}

func (f *fsys) RemoveAll(ctx context.Context, name string) error {
	g, err := f.global(name, access.Delete)
	if err != nil {
		return err
	}
	if err := f.whole(g); err != nil {
		return err
	}
	trashed, err := f.s.Remove(ctx, f.cred.User, g)
	if err != nil {
		return mapErr(err)
	}
	if trashed {
		f.record("file.trash", "", g)
	} else {
		f.record("file.delete", "", g)
	}
	return nil
}

func (f *fsys) Rename(ctx context.Context, oldName, newName string) error {
	src, err := f.global(oldName, access.Rename)
	if err != nil {
		return err
	}
	dst, err := f.global(newName, access.Write)
	if err != nil {
		return err
	}
	if err := f.whole(src, dst); err != nil {
		return err
	}
	if path.Dir(src) == path.Dir(dst) {
		_, err = f.s.FS.Rename(ctx, src, path.Base(dst))
		return f.done(err, "file.rename", path.Base(dst), src, dst)
	}
	// 换到别的目录还要能读取：“禁止读取”设在上级目录时，搬出来就不归那条规则管了。
	for _, act := range []access.Action{access.Move, access.Read} {
		if _, err := f.global(oldName, act); err != nil {
			return err
		}
	}
	if path.Base(src) != path.Base(dst) {
		return os.ErrPermission // 跨目录同时改名：先移动再改名的组合，第一版不支持
	}
	_, err = f.s.FS.MoveWithin(ctx, src, path.Dir(dst))
	return f.done(err, "file.move", path.Dir(dst), src, dst)
}

func (f *fsys) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	g, err := f.global(name, access.List)
	if err != nil {
		return nil, err
	}
	if g == f.recase {
		return nil, os.ErrNotExist
	}
	it, err := f.s.FS.Stat(ctx, g)
	if err != nil {
		return nil, mapErr(err)
	}
	return info{it, path.Base(name)}, nil
}

func (f *fsys) OpenFile(ctx context.Context, name string, flag int, _ os.FileMode) (webdav.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
		g, err := f.global(name, access.Write)
		if err != nil {
			return nil, err
		}
		// 写入总是覆盖：已经有这个文件时还要有删除权限（和网页上传覆盖一样）。
		if _, err := f.s.FS.Stat(ctx, g); err == nil {
			if _, err := f.global(name, access.Delete); err != nil {
				return nil, err
			}
		}
		return newWriter(ctx, f, g), nil
	}
	g, err := f.global(name, access.List)
	if err != nil {
		return nil, err
	}
	it, err := f.s.FS.Stat(ctx, g)
	if err != nil {
		return nil, mapErr(err)
	}
	if it.IsDir {
		return &dir{ctx: ctx, f: f, g: g, it: it}, nil
	}
	if _, err := f.global(name, access.Read); err != nil {
		return nil, err
	}
	if f.opened != nil {
		f.opened()
	}
	return &file{ctx: ctx, f: f, g: g, it: it}, nil
}

// ---- 文件信息 ----

type info struct {
	it   vfs.Item
	name string
}

func (i info) Name() string { return i.name }
func (i info) Size() int64  { return i.it.Size }
func (i info) Mode() fs.FileMode {
	if i.it.IsDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (i info) ModTime() time.Time {
	if i.it.ModTime.IsZero() {
		return time.Unix(0, 0)
	}
	return i.it.ModTime
}
func (i info) IsDir() bool { return i.it.IsDir }
func (i info) Sys() any    { return nil }

// ---- 目录 ----

type dir struct {
	ctx  context.Context
	f    *fsys
	g    string
	it   vfs.Item
	list []os.FileInfo
	pos  int
}

func (d *dir) Close() error                   { return nil }
func (d *dir) Read([]byte) (int, error)       { return 0, os.ErrInvalid }
func (d *dir) Seek(int64, int) (int64, error) { return 0, os.ErrInvalid }
func (d *dir) Write([]byte) (int, error)      { return 0, os.ErrPermission }
func (d *dir) Stat() (os.FileInfo, error)     { return info{d.it, path.Base(d.g)}, nil }
func (d *dir) Readdir(count int) ([]os.FileInfo, error) {
	if d.list == nil {
		items, err := d.f.s.FS.List(d.ctx, d.g, false)
		if err != nil {
			return nil, mapErr(err)
		}
		d.list = []os.FileInfo{}
		var eff *meta.Effective
		if d.f.s.Meta != nil && !d.f.cred.User.IsAdmin() {
			eff = d.f.s.Meta.Resolve(d.g)
		}
		for _, it := range items {
			child := path.Join(d.g, it.Name)
			if eff != nil && (eff.Hidden(it.Name) || d.f.locked(child)) {
				continue // 和网页一样：隐藏规则命中的不列出；设了密码的子目录 WebDAV 进不去，也不列出
			}
			if d.f.s.FS.IsBacking(child) {
				continue // 加密层的密文目录不列出（见 driver.Backed）
			}
			if d.f.s.Access.CanSee(d.f.cred.User, child) {
				d.list = append(d.list, info{it, it.Name})
			}
		}
	}
	if count <= 0 {
		out := d.list[d.pos:]
		d.pos = len(d.list)
		return out, nil
	}
	if d.pos >= len(d.list) {
		return nil, io.EOF
	}
	end := min(len(d.list), d.pos+count)
	out := d.list[d.pos:end]
	d.pos = end
	return out, nil
}

// carry 给要传的内容写上来历（见 internal/flow）。
func (f *fsys) carry(ctx context.Context, g string) context.Context {
	return flow.With(ctx, flow.Tag{User: f.cred.User.ID, Source: flow.WebDAV, Loc: f.s.FS.Bottom(g)})
}

func (f *fsys) toClient(ctx context.Context, r io.Reader) io.Reader {
	if f.inside {
		return r
	}
	return f.s.FS.Flow.ToClient(ctx, r)
}

func (f *fsys) fromClient(ctx context.Context, r io.Reader) io.Reader {
	if f.inside {
		return r
	}
	return f.s.FS.Flow.FromClient(ctx, r)
}

// ---- 读文件 ----

type file struct {
	ctx  context.Context
	f    *fsys
	g    string
	it   vfs.Item
	rr   driver.RangeReader
	done func()
	off  int64
	cur  io.ReadCloser
	body io.Reader // cur 包上限速
}

func (r *file) Stat() (os.FileInfo, error)         { return info{r.it, path.Base(r.g)}, nil }
func (r *file) Readdir(int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }
func (r *file) Write([]byte) (int, error)          { return 0, os.ErrPermission }

func (r *file) Read(p []byte) (int, error) {
	if r.off >= r.it.Size {
		return 0, io.EOF
	}
	if r.rr == nil {
		r.ctx = r.f.carry(r.ctx, r.g)
		rr, _, done, err := r.f.s.FS.RangeReaderFor(r.ctx, r.g)
		if err != nil {
			return 0, mapErr(err)
		}
		r.rr, r.done = rr, done
	}
	if r.cur == nil {
		rc, err := r.rr.ReadRange(r.ctx, r.off, -1)
		if err != nil {
			return 0, err
		}
		r.cur, r.body = rc, r.f.toClient(r.ctx, rc)
	}
	n, err := r.body.Read(p)
	r.off += int64(n)
	return n, err
}

func (r *file) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = r.off + offset
	case io.SeekEnd:
		abs = r.it.Size + offset
	}
	if abs < 0 {
		return 0, os.ErrInvalid
	}
	if abs != r.off && r.cur != nil {
		r.cur.Close()
		r.cur = nil
	}
	r.off = abs
	return abs, nil
}

func (r *file) Close() error {
	if r.cur != nil {
		r.cur.Close()
	}
	if r.done != nil {
		r.done()
	}
	return nil
}

// ---- 写文件：写入的数据通过管道交给 vfs.Put，Close 时等待上传完成 ----

type writer struct {
	f    *fsys
	g    string
	pw   *io.PipeWriter
	errc chan error
	once sync.Once
	ctx  context.Context
	cut  bool // 内容没有读完整
}

func newWriter(ctx context.Context, f *fsys, g string) *writer {
	return &writer{f: f, g: g, ctx: f.carry(ctx, g)}
}

func (w *writer) start() {
	w.once.Do(func() {
		pr, pw := io.Pipe()
		w.pw, w.errc = pw, make(chan error, 1)
		go func() {
			_, err := w.f.s.FS.Put(w.ctx, path.Dir(w.g), driver.Upload{Name: path.Base(w.g), Size: -1, Reader: w.f.fromClient(w.ctx, pr), Overwrite: true, ModTime: time.Now()})
			pr.CloseWithError(err)
			w.errc <- err
		}()
	})
}

func (w *writer) Write(p []byte) (int, error) {
	w.start()
	return w.pw.Write(p)
}

// ReadFrom 记下内容有没有读完整。x/net/webdav 用 io.Copy 写进来（上传时从请求体，COPY 时从源文件），
// 读到一半断了也照样调用 Close，不说出过错；不在这里记下，驱动就会把半截内容当成传完的，换下原来的文件。
func (w *writer) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(struct{ io.Writer }{w}, r)
	if err != nil {
		w.cut = true
	}
	return n, err
}

// errCut 代替读到的错误交给驱动：那个错误常常是 io.ErrUnexpectedEOF，有的驱动和库会把它当成读完了，
// 有的会以为是自己和服务器的连接断了。
var errCut = errors.New("内容不完整")

func (w *writer) Close() error {
	w.start()
	var cut error
	if w.cut || w.ctx.Err() != nil {
		cut = errCut
	}
	w.pw.CloseWithError(cut) // 为空就是正常读完
	err := <-w.errc
	return w.f.done(err, "file.upload", "", w.g)
}

func (w *writer) Read([]byte) (int, error) { return 0, os.ErrInvalid }
func (w *writer) Seek(off int64, whence int) (int64, error) {
	if off == 0 && whence == io.SeekStart {
		return 0, nil
	}
	return 0, os.ErrInvalid
}
func (w *writer) Readdir(int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }
func (w *writer) Stat() (os.FileInfo, error) {
	return info{vfs.Item{Entry: driver.Entry{Name: path.Base(w.g), ModTime: time.Now()}}, path.Base(w.g)}, nil
}
