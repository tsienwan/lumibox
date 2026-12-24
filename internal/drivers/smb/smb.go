// Package smb 是 SMB2/3 共享（Windows 共享、Samba、NAS）的驱动。
// 一条会话可以并发使用；连接断开后下一次操作自动重连。
package smb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudsoda/go-smb2"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是 SMB 存储的配置。
type Config struct {
	Address  string `json:"address" label:"服务器地址" help:"主机名或 IP，可以带端口，例如 nas.example.com 或 192.0.2.10:445" required:"true"`
	Username string `json:"username" label:"用户名" required:"true"`
	Password string `json:"password" label:"密码" secret:"true"`
	Domain   string `json:"domain" label:"域" help:"不在域里时留空"`
	Share    string `json:"share" label:"共享名" help:"共享文件夹的名字，不带斜杠，例如 public" required:"true"`
	Root     string `json:"root" label:"根路径" help:"只显示共享里这个路径下的内容，留空表示整个共享"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "smb", Name: "SMB 共享", Category: driver.CategoryProtocol, Config: Config{}, Trash: driver.TrashMove, Direct: true,
		ProxyOnly: true,
		New:       func() driver.Driver { return &SMB{} },
	})
}

// SMB 是 SMB 驱动。
type SMB struct {
	cfg  Config
	addr string
	root string // 共享内的路径，以 / 开头

	mu     sync.Mutex
	conn   *conn
	closed bool
}

type conn struct {
	net     net.Conn
	session *smb2.Session
	share   *smb2.Share
}

func (c *conn) close() {
	c.share.Umount()
	c.session.Logoff()
	c.net.Close()
}

// Init 校验配置、连接一次，并确认根路径是一个目录。
func (s *SMB) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&s.cfg); err != nil {
		return err
	}
	addr, err := normAddr(s.cfg.Address)
	if err != nil {
		return err
	}
	s.addr = addr
	s.cfg.Share = strings.Trim(strings.TrimSpace(s.cfg.Share), `/\`)
	if s.cfg.Share == "" || strings.ContainsAny(s.cfg.Share, `/\`) {
		return errors.New("共享名不合法")
	}
	s.root = cleanPath(s.cfg.Root)

	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var fi fs.FileInfo
	err = s.do(cctx, func(sh *smb2.Share) (err error) {
		fi, err = sh.Stat(sharePath(s.root, "/"))
		return err
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("根路径不存在")
		}
		return err
	}
	if !fi.IsDir() {
		return errors.New("根路径不是一个目录")
	}
	return nil
}

// normAddr 把“主机[:端口]”规范成 host:port，默认端口 445。
func normAddr(s string) (string, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "smb://")
	s = strings.TrimLeft(s, `\`)
	s = strings.TrimRight(s, `/\`)
	if s == "" || strings.ContainsAny(s, `/\ @`) {
		return "", errors.New("服务器地址要写成 主机名 或 主机名:端口 的形式")
	}
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		h, p = strings.Trim(s, "[]"), "445"
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 || h == "" {
		return "", errors.New("服务器地址要写成 主机名 或 主机名:端口 的形式")
	}
	return net.JoinHostPort(h, p), nil
}

// cleanPath 把任意路径规范成以 / 开头、不含 .. 的形式；.. 最多回到 /。
func cleanPath(p string) string {
	return path.Clean("/" + strings.ReplaceAll(p, `\`, "/"))
}

// sharePath 把存储内路径拼到根路径下，变成 go-smb2 要的共享内相对路径（不以 / 开头，共享根是 ""）。
func sharePath(root, p string) string {
	return strings.TrimPrefix(path.Join(root, cleanPath(p)), "/")
}

func (s *SMB) full(p string) string { return sharePath(s.root, p) }

func (s *SMB) dial(ctx context.Context) (*conn, error) {
	d := net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	nc, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("连接服务器失败：%w", err)
	}
	dialer := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: s.cfg.Username, Password: s.cfg.Password, Domain: s.cfg.Domain}}
	sess, err := dialer.DialConn(ctx, nc, s.addr)
	if err != nil {
		nc.Close()
		return nil, loginErr(err)
	}
	share, err := sess.WithContext(ctx).Mount(s.cfg.Share)
	if err != nil {
		sess.Logoff()
		nc.Close()
		var re *smb2.ResponseError
		if errors.As(err, &re) && re.Code == statusBadNetworkName {
			return nil, errors.New("共享不存在")
		}
		return nil, fmt.Errorf("打开共享失败：%w", err)
	}
	return &conn{net: nc, session: sess, share: share}, nil
}

// NTSTATUS 里用到的几个值。
const (
	statusLogonFailure      = 0xC000006D
	statusAccessDenied      = 0xC0000022
	statusBadNetworkName    = 0xC00000CC
	statusObjectNameCollide = 0xC0000035
	statusDirectoryNotEmpty = 0xC0000101
	statusDiskFull          = 0xC000007F
)

func loginErr(err error) error {
	var re *smb2.ResponseError
	if errors.As(err, &re) && (re.Code == statusLogonFailure || re.Code == statusAccessDenied) {
		return errors.New("用户名或密码不对")
	}
	return fmt.Errorf("登录失败：%w", err)
}

// get 返回当前连接，没有时新建。
func (s *SMB) get(ctx context.Context) (*conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("存储已经关闭")
	}
	if s.conn != nil {
		return s.conn, nil
	}
	c, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	s.conn = c
	return c, nil
}

// drop 丢掉一条坏掉的连接。
func (s *SMB) drop(c *conn) {
	s.mu.Lock()
	if s.conn == c {
		s.conn = nil
	}
	s.mu.Unlock()
	c.close()
}

// isConnErr 判断错误是不是连接层面的（需要重连），而不是服务器对这次操作的回答。
func isConnErr(err error) bool {
	if err == nil {
		return false
	}
	var re *smb2.ResponseError
	if errors.As(err, &re) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrPermission) {
		return false
	}
	var te *smb2.TransportError
	var ie *smb2.InternalError
	var ne net.Error
	return errors.As(err, &te) || errors.As(err, &ie) || errors.As(err, &ne) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}

// do 在共享上执行 fn（带 ctx）；遇到连接错误时重连一次再试。
func (s *SMB) do(ctx context.Context, fn func(sh *smb2.Share) error) error {
	c, err := s.get(ctx)
	if err != nil {
		return err
	}
	err = fn(c.share.WithContext(ctx))
	if !isConnErr(err) || ctx.Err() != nil {
		return err
	}
	s.drop(c)
	if c, err = s.get(ctx); err != nil {
		return err
	}
	return fn(c.share.WithContext(ctx))
}

// Close 断开连接。
func (s *SMB) Close() error {
	s.mu.Lock()
	c := s.conn
	s.conn, s.closed = nil, true
	s.mu.Unlock()
	if c != nil {
		c.close()
	}
	return nil
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return driver.ErrNotFound
	}
	if errors.Is(err, fs.ErrExist) {
		return driver.ErrExists
	}
	if errors.Is(err, fs.ErrPermission) {
		return errors.New("SMB 服务器拒绝了这个操作")
	}
	var re *smb2.ResponseError
	if errors.As(err, &re) {
		switch re.Code {
		case statusObjectNameCollide:
			return driver.ErrExists
		case statusAccessDenied:
			return errors.New("SMB 服务器拒绝了这个操作")
		case statusDiskFull:
			return errors.New("SMB 服务器的空间不够")
		case statusDirectoryNotEmpty:
			return errors.New("目录不是空的")
		}
	}
	return err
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

func toEntry(fi fs.FileInfo) driver.Entry {
	e := driver.Entry{Name: fi.Name(), ModTime: fi.ModTime(), IsDir: fi.IsDir()}
	if !e.IsDir {
		e.Size = fi.Size()
	}
	return e
}

// List 列出目录。
func (s *SMB) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	var infos []fs.FileInfo
	err := s.do(ctx, func(sh *smb2.Share) error {
		fi, err := sh.Stat(s.full(dir.Path))
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return errors.New("这不是一个目录")
		}
		infos, err = sh.ReadDir(s.full(dir.Path))
		return err
	})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]driver.Entry, 0, len(infos))
	for _, fi := range infos {
		if fi.Name() == "." || fi.Name() == ".." {
			continue
		}
		out = append(out, toEntry(fi))
	}
	return out, nil
}

// Stat 取单个对象。
func (s *SMB) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	var fi fs.FileInfo
	err := s.do(ctx, func(sh *smb2.Share) (err error) {
		fi, err = sh.Stat(s.full(obj.Path))
		return err
	})
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	e := toEntry(fi)
	p := cleanPath(obj.Path)
	e.Name = ""
	if p != "/" {
		e.Name = path.Base(p)
	}
	return e, nil
}

// Open 返回一个按范围读取的 Reader：每次读取打开一个新的文件句柄并定位。
func (s *SMB) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := s.Stat(ctx, file)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("这是一个目录")
	}
	full := s.full(file.Path)
	return &driver.Link{
		Size: e.Size, ModTime: e.ModTime,
		Reader: driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
			if off < 0 {
				return nil, errors.New("位置不能是负数")
			}
			var f *smb2.File
			err := s.do(ctx, func(sh *smb2.Share) (err error) {
				f, err = sh.Open(full)
				return err
			})
			if err != nil {
				return nil, mapErr(err)
			}
			if off > 0 {
				if _, err := f.Seek(off, io.SeekStart); err != nil {
					f.Close()
					return nil, err
				}
			}
			if length < 0 {
				return f, nil
			}
			return struct {
				io.Reader
				io.Closer
			}{io.LimitReader(f, length), f}, nil
		}),
	}, nil
}

// exists 报告路径是否存在。
func (s *SMB) exists(ctx context.Context, full string) (bool, error) {
	err := s.do(ctx, func(sh *smb2.Share) error {
		_, err := sh.Lstat(full)
		return err
	})
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, mapErr(err)
}

// Mkdir 新建目录。
func (s *SMB) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := validName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cleanPath(parent.Path), name)
	if err := s.do(ctx, func(sh *smb2.Share) error { return sh.Mkdir(s.full(p), 0o755) }); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return s.Stat(ctx, driver.Ref{Path: p})
}

// taken 报告 dst 是不是已经有别的东西。SMB 通常不分大小写，只改大小写时看到的 dst 就是 src 自己；
// 但 Samba 可以设成区分大小写，那时是另一个文件，直接改名会把它盖掉：看目录里是不是真有一个正好叫这个名字的。
func (s *SMB) taken(ctx context.Context, src, dst string) (bool, error) {
	ok, err := s.exists(ctx, s.full(dst))
	if err != nil || !ok || !strings.EqualFold(src, dst) {
		return ok, err
	}
	ents, err := s.List(ctx, driver.Ref{Path: path.Dir(dst)})
	return slices.ContainsFunc(ents, func(e driver.Entry) bool { return e.Name == path.Base(dst) }), err
}

// rename 把 src 改成 dst（都是存储内路径）。目标已存在时报错，不覆盖。
func (s *SMB) rename(ctx context.Context, src, dst string) (driver.Entry, error) {
	src, dst = cleanPath(src), cleanPath(dst)
	if src == "/" {
		return driver.Entry{}, errors.New("不能移动存储的根目录")
	}
	if dst == src || strings.HasPrefix(dst, src+"/") {
		return driver.Entry{}, errors.New("不能移动到自己里面")
	}
	if ok, err := s.exists(ctx, s.full(src)); err != nil {
		return driver.Entry{}, err
	} else if !ok {
		return driver.Entry{}, driver.ErrNotFound
	}
	if ok, err := s.taken(ctx, src, dst); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	if err := s.do(ctx, func(sh *smb2.Share) error { return sh.Rename(s.full(src), s.full(dst)) }); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return s.Stat(ctx, driver.Ref{Path: dst})
}

// Rename 在同一目录内改名。
func (s *SMB) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := validName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := cleanPath(obj.Path)
	return s.rename(ctx, p, path.Join(path.Dir(p), newName))
}

// Move 移动到同一存储的另一个目录。
func (s *SMB) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	p := cleanPath(obj.Path)
	return s.rename(ctx, p, path.Join(cleanPath(dstDir.Path), path.Base(p)))
}

// Remove 删除文件或目录（连同内容）。不允许删根目录。
func (s *SMB) Remove(ctx context.Context, obj driver.Ref) error {
	if cleanPath(obj.Path) == "/" {
		return errors.New("不能删除存储的根目录")
	}
	full := s.full(obj.Path)
	if ok, err := s.exists(ctx, full); err != nil {
		return err
	} else if !ok {
		return driver.ErrNotFound
	}
	return mapErr(s.do(ctx, func(sh *smb2.Share) error { return sh.RemoveAll(full) }))
}

// Put 先写到同目录下的临时文件，写完再改名，中途失败不会留下半个文件。
func (s *SMB) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := validName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	d := cleanPath(dir.Path)
	dst := s.full(path.Join(d, up.Name))
	var old fs.FileInfo
	err := s.do(ctx, func(sh *smb2.Share) (err error) {
		old, err = sh.Lstat(dst)
		return err
	})
	switch {
	case err == nil && !up.Overwrite:
		return driver.Entry{}, driver.ErrExists
	case err == nil && old.IsDir():
		return driver.Entry{}, errors.New("同名的目录已经存在")
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return driver.Entry{}, mapErr(err)
	}
	b := make([]byte, 6)
	rand.Read(b)
	tmp := s.full(path.Join(d, ".lumibox-upload-"+hex.EncodeToString(b)))

	// 上传不重试：数据流已经读过一部分了。
	c, err := s.get(ctx)
	if err != nil {
		return driver.Entry{}, err
	}
	// 文件上的操作用另一个上下文，取消之后再留 15 秒：文件没关上就删不掉（共享冲突），临时文件会留在用户的目录里。
	// 取消由 ctxReader 在两次写之间发现。
	fctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(15*time.Second, stop) })()
	f, err := c.share.WithContext(fctx).OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if isConnErr(err) {
			s.drop(c)
		}
		return driver.Entry{}, mapErr(err)
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			// 用新的上下文清理：原来的可能已经取消了。
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			c.share.WithContext(cctx).Remove(tmp)
			cancel()
		}
	}()
	_, err = io.Copy(f, ctxReader{ctx, up.Reader})
	if err == nil {
		// 取消和读到结尾赶在一起时，读到的可能只是半截内容：不能拿它换下旧文件。
		err = ctx.Err()
	}
	if err != nil {
		// 上传的人断开时，读到的也像连接错误，坏的却不是和 SMB 服务器的这条：断开它就清理不了临时文件了。
		if isConnErr(err) && ctx.Err() == nil {
			s.drop(c)
		}
		return driver.Entry{}, mapErr(err)
	}
	if err := f.Close(); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	// 从这里开始，取消了也要换完：换好了才取消的，不能报成失败。
	fin, done := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer done()
	sh := c.share.WithContext(fin)
	if !up.ModTime.IsZero() {
		sh.Chtimes(tmp, time.Now(), up.ModTime)
	}
	// 不先删旧文件：这个库的 Rename 会让服务器直接盖掉同名的，换不上时旧文件还在。
	err = sh.Rename(tmp, dst)
	if errors.Is(err, fs.ErrPermission) && old != nil && old.Mode()&0o200 == 0 && sh.Chmod(dst, 0o666) == nil {
		// 只读的文件不让盖掉，去掉只读再换一次；还是不行就改回只读。
		if err = sh.Rename(tmp, dst); err != nil {
			sh.Chmod(dst, 0o444)
		}
	}
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	ok = true
	return s.Stat(fin, driver.Ref{Path: path.Join(d, up.Name)})
}

// Space 报告共享所在卷的容量。
func (s *SMB) Space(ctx context.Context) (used, total int64, err error) {
	var info smb2.FileFsInfo
	err = s.do(ctx, func(sh *smb2.Share) (err error) {
		info, err = sh.Statfs(s.full("/"))
		return err
	})
	if err != nil {
		return 0, 0, mapErr(err)
	}
	unit := info.BlockSize() * info.FragmentSize()
	if unit == 0 {
		unit = info.BlockSize()
	}
	t := info.TotalBlockCount() * unit
	free := info.FreeBlockCount() * unit
	return int64(t - free), int64(t), nil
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
