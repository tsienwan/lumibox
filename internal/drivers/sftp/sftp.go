// Package sftp 是 SFTP（SSH 文件传输）驱动。
// 主机指纹必须填写并且每次连接都校验，不提供跳过校验的选项。连接断开后下一次操作自动重连。
package sftp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是 SFTP 存储的配置。
type Config struct {
	Host        string `json:"host" label:"主机" help:"服务器的域名或 IP，例如 sftp.example.com" required:"true"`
	Port        int    `json:"port" label:"端口" default:"22"`
	Username    string `json:"username" label:"用户名" required:"true"`
	Password    string `json:"password" label:"密码" secret:"true" help:"密码和私钥至少填一个"`
	PrivateKey  string `json:"private_key" label:"私钥" type:"text" secret:"true" help:"OpenSSH 或 PEM 格式的私钥全文"`
	Passphrase  string `json:"passphrase" label:"私钥口令" secret:"true" help:"私钥没有口令时留空"`
	Root        string `json:"root" label:"根路径" help:"只显示这个路径下的内容，留空表示登录后的默认目录"`
	Fingerprint string `json:"host_fingerprint" label:"主机指纹" required:"true" help:"用来确认连上的是你的服务器，形如 SHA256:xxxx。在服务器上运行 ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 可以看到；也可以在自己电脑上运行 ssh-keyscan 主机名 | ssh-keygen -lf -"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "sftp", Name: "SFTP", Category: driver.CategoryProtocol, Config: Config{}, Trash: driver.TrashMove, Direct: true,
		ProxyOnly: true,
		New:       func() driver.Driver { return &SFTP{} },
	})
}

// SFTP 是 SFTP 驱动。
type SFTP struct {
	cfg    Config
	addr   string
	sshCfg *ssh.ClientConfig
	root   string // 服务器上的绝对路径

	mu     sync.Mutex
	conn   *conn
	closed bool
}

// conn 是一条 SSH 连接和上面的 SFTP 会话。
type conn struct {
	ssh  *ssh.Client
	sftp *sftp.Client
}

func (c *conn) close() {
	c.sftp.Close()
	c.ssh.Close()
}

// Init 校验配置、连接一次，并确认根路径是一个目录。
func (s *SFTP) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&s.cfg); err != nil {
		return err
	}
	host := strings.TrimSpace(s.cfg.Host)
	if host == "" || strings.ContainsAny(host, "/ ") {
		return errors.New("主机不合法")
	}
	if s.cfg.Port == 0 {
		s.cfg.Port = 22
	}
	if s.cfg.Port < 1 || s.cfg.Port > 65535 {
		return errors.New("端口不合法")
	}
	s.addr = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(s.cfg.Port))
	want, err := normFingerprint(s.cfg.Fingerprint)
	if err != nil {
		return err
	}
	auths, err := authMethods(s.cfg.Password, s.cfg.PrivateKey, s.cfg.Passphrase)
	if err != nil {
		return err
	}
	s.sshCfg = &ssh.ClientConfig{
		User:            s.cfg.Username,
		Auth:            auths,
		HostKeyCallback: checkFingerprint(want),
		Timeout:         15 * time.Second,
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	c, err := s.get(cctx)
	if err != nil {
		return err
	}
	root := strings.TrimSpace(s.cfg.Root)
	if root == "" {
		if root, err = c.sftp.Getwd(); err != nil {
			return fmt.Errorf("取默认目录失败：%w", err)
		}
	} else if !strings.HasPrefix(root, "/") {
		if wd, err := c.sftp.Getwd(); err == nil {
			root = path.Join(wd, root)
		}
	}
	s.root = path.Clean("/" + root)
	fi, err := c.sftp.Stat(s.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("根路径不存在")
		}
		return fmt.Errorf("访问根路径失败：%w", err)
	}
	if !fi.IsDir() {
		return errors.New("根路径不是一个目录")
	}
	return nil
}

// normFingerprint 把用户填的指纹规范成 ssh.FingerprintSHA256 的格式（SHA256:不带填充的 base64）。
func normFingerprint(s string) (string, error) {
	s = strings.TrimSpace(s)
	if f := strings.Fields(s); len(f) >= 2 { // 允许直接粘贴 ssh-keygen -lf 的整行输出
		for _, x := range f {
			if strings.HasPrefix(x, "SHA256:") {
				s = x
				break
			}
		}
	}
	b64, ok := strings.CutPrefix(s, "SHA256:")
	if !ok {
		return "", errors.New("主机指纹要写成 SHA256:xxxx 的形式")
	}
	b64 = strings.TrimRight(b64, "=")
	raw, err := base64.RawStdEncoding.DecodeString(b64)
	if err != nil || len(raw) != 32 {
		return "", errors.New("主机指纹要写成 SHA256:xxxx 的形式")
	}
	return "SHA256:" + b64, nil
}

// checkFingerprint 只接受指纹完全一致的主机公钥。
func checkFingerprint(want string) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if got := ssh.FingerprintSHA256(key); got != want {
			return fmt.Errorf("主机指纹不匹配，服务器的指纹是 %s", got)
		}
		return nil
	}
}

// authMethods 按私钥、密码的顺序尝试登录。
func authMethods(password, key, passphrase string) ([]ssh.AuthMethod, error) {
	var out []ssh.AuthMethod
	if strings.TrimSpace(key) != "" {
		var signer ssh.Signer
		var err error
		if passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(key), []byte(passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(key))
		}
		var missing *ssh.PassphraseMissingError
		switch {
		case errors.As(err, &missing):
			return nil, errors.New("私钥有口令，请填写私钥口令")
		case err != nil && passphrase != "":
			return nil, errors.New("私钥口令不对，或者私钥格式不对")
		case err != nil:
			return nil, errors.New("私钥格式不对")
		}
		out = append(out, ssh.PublicKeys(signer))
	}
	if password != "" {
		out = append(out, ssh.Password(password))
		out = append(out, ssh.KeyboardInteractive(func(_, _ string, qs []string, _ []bool) ([]string, error) {
			ans := make([]string, len(qs))
			for i := range ans {
				ans[i] = password
			}
			return ans, nil
		}))
	}
	if len(out) == 0 {
		return nil, errors.New("密码和私钥至少填一个")
	}
	return out, nil
}

// get 返回当前连接，没有或已经断开时重新连接。
func (s *SFTP) get(ctx context.Context) (*conn, error) {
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
	go func() {
		// 连接断开时丢掉它，下一次操作重连。
		c.ssh.Wait()
		s.drop(c)
	}()
	return c, nil
}

// drop 丢掉一条坏掉的连接。
func (s *SFTP) drop(c *conn) {
	s.mu.Lock()
	if s.conn == c {
		s.conn = nil
	}
	s.mu.Unlock()
	c.close()
}

func (s *SFTP) dial(ctx context.Context) (*conn, error) {
	d := net.Dialer{Timeout: 15 * time.Second}
	nc, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("连接服务器失败：%w", err)
	}
	// 握手期间跟随 ctx 的期限；握手完成后取消期限。
	if dl, ok := ctx.Deadline(); ok {
		nc.SetDeadline(dl)
	} else {
		nc.SetDeadline(time.Now().Add(30 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { nc.SetDeadline(time.Unix(1, 0)) })
	sc, chans, reqs, err := ssh.NewClientConn(nc, s.addr, s.sshCfg)
	stop()
	if err != nil {
		nc.Close()
		return nil, sshErr(err)
	}
	nc.SetDeadline(time.Time{})
	client := ssh.NewClient(sc, chans, reqs)
	sc2, err := sftp.NewClient(client)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("服务器没有开启 SFTP：%w", err)
	}
	return &conn{ssh: client, sftp: sc2}, nil
}

// sshErr 把握手错误变成用户看得懂的话，不带凭据。
func sshErr(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "主机指纹不匹配"):
		// 握手错误会包上 ssh: handshake failed 前缀，只保留我们自己的那句。
		if i := strings.Index(msg, "主机指纹不匹配"); i >= 0 {
			return errors.New(msg[i:])
		}
	case strings.Contains(msg, "unable to authenticate"):
		return errors.New("登录失败：用户名、密码或私钥不对")
	}
	return fmt.Errorf("SSH 握手失败：%w", err)
}

// isConnErr 判断错误是不是连接层面的（需要重连），而不是服务器对这次操作的回答。
func isConnErr(err error) bool {
	if err == nil {
		return false
	}
	var se *sftp.StatusError
	if errors.As(err, &se) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrExist) {
		return false
	}
	var ne net.Error
	return errors.Is(err, sftp.ErrSSHFxConnectionLost) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.As(err, &ne) || strings.Contains(err.Error(), "connection lost")
}

// do 在连接上执行 fn；遇到连接错误时重连一次再试。
func (s *SFTP) do(ctx context.Context, fn func(c *sftp.Client) error) error {
	c, err := s.get(ctx)
	if err != nil {
		return err
	}
	err = fn(c.sftp)
	if !isConnErr(err) || ctx.Err() != nil {
		return err
	}
	s.drop(c)
	if c, err = s.get(ctx); err != nil {
		return err
	}
	return fn(c.sftp)
}

// Close 断开连接。
func (s *SFTP) Close() error {
	s.mu.Lock()
	c := s.conn
	s.conn, s.closed = nil, true
	s.mu.Unlock()
	if c != nil {
		c.close()
	}
	return nil
}

// full 把存储内路径拼到根路径下；.. 最多回到根路径。
func (s *SFTP) full(p string) string {
	return joinRoot(s.root, p)
}

func joinRoot(root, p string) string {
	return path.Join(root, path.Clean("/"+strings.ReplaceAll(p, `\`, "/")))
}

func isRoot(p string) bool {
	return path.Clean("/"+strings.ReplaceAll(p, `\`, "/")) == "/"
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return driver.ErrNotFound
	case errors.Is(err, fs.ErrExist):
		return driver.ErrExists
	case errors.Is(err, fs.ErrPermission):
		return errors.New("SFTP 服务器拒绝了这个操作")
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

// List 列出目录。符号链接按目标的类型显示，目标不存在的跳过。
func (s *SFTP) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	full := s.full(dir.Path)
	var out []driver.Entry
	err := s.do(ctx, func(c *sftp.Client) error {
		fi, err := c.Stat(full)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return errors.New("这不是一个目录")
		}
		infos, err := c.ReadDirContext(ctx, full)
		if err != nil {
			return err
		}
		out = make([]driver.Entry, 0, len(infos))
		for _, fi := range infos {
			if fi.Name() == "." || fi.Name() == ".." {
				continue
			}
			if fi.Mode()&fs.ModeSymlink != 0 {
				t, err := c.Stat(path.Join(full, fi.Name()))
				if err != nil {
					continue
				}
				e := toEntry(t)
				e.Name = fi.Name()
				out = append(out, e)
				continue
			}
			out = append(out, toEntry(fi))
		}
		return nil
	})
	return out, mapErr(err)
}

// Stat 取单个对象。
func (s *SFTP) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	var fi fs.FileInfo
	err := s.do(ctx, func(c *sftp.Client) (err error) {
		fi, err = c.Stat(s.full(obj.Path))
		return err
	})
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	e := toEntry(fi)
	e.Name = ""
	if !isRoot(obj.Path) {
		e.Name = path.Base(path.Clean("/" + obj.Path))
	}
	return e, nil
}

// exists 报告路径是否存在（不跟随符号链接）。
func (s *SFTP) exists(ctx context.Context, full string) (bool, error) {
	err := s.do(ctx, func(c *sftp.Client) error {
		_, err := c.Lstat(full)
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

// Open 返回一个按范围读取的 Reader：每次读取打开一个新的文件句柄并定位。
func (s *SFTP) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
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
			var f *sftp.File
			err := s.do(ctx, func(c *sftp.Client) (err error) {
				f, err = c.Open(full)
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
			// 请求取消时关掉句柄，让阻塞的读取返回。
			stop := context.AfterFunc(ctx, func() { f.Close() })
			rc := &fileReader{f: f, stop: stop}
			if length >= 0 {
				rc.r = io.LimitReader(f, length)
			} else {
				rc.r = f
			}
			return rc, nil
		}),
	}, nil
}

type fileReader struct {
	f    *sftp.File
	r    io.Reader
	stop func() bool
}

func (r *fileReader) Read(p []byte) (int, error) { return r.r.Read(p) }

func (r *fileReader) Close() error {
	r.stop()
	return r.f.Close()
}

// Mkdir 新建目录。
func (s *SFTP) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := validName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(path.Clean("/"+parent.Path), name)
	full := s.full(p)
	if ok, err := s.exists(ctx, full); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	if err := s.do(ctx, func(c *sftp.Client) error { return c.Mkdir(full) }); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return s.Stat(ctx, driver.Ref{Path: p})
}

// rename 把 src 改成 dst（都是存储内路径）。目标已存在时报错，不覆盖。
func (s *SFTP) rename(ctx context.Context, src, dst string) (driver.Entry, error) {
	src, dst = path.Clean("/"+src), path.Clean("/"+dst)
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
	if ok, err := s.exists(ctx, s.full(dst)); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	if err := s.do(ctx, func(c *sftp.Client) error { return c.Rename(s.full(src), s.full(dst)) }); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return s.Stat(ctx, driver.Ref{Path: dst})
}

// Rename 在同一目录内改名。
func (s *SFTP) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := validName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := path.Clean("/" + obj.Path)
	return s.rename(ctx, p, path.Join(path.Dir(p), newName))
}

// Move 移动到同一存储的另一个目录。
func (s *SFTP) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	p := path.Clean("/" + obj.Path)
	return s.rename(ctx, p, path.Join(path.Clean("/"+dstDir.Path), path.Base(p)))
}

// Remove 删除文件或目录（连同内容）。不允许删根目录。
func (s *SFTP) Remove(ctx context.Context, obj driver.Ref) error {
	if isRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	full := s.full(obj.Path)
	return mapErr(s.do(ctx, func(c *sftp.Client) error { return c.RemoveAll(full) }))
}

// Put 先写到同目录下的临时文件，写完再改名，中途失败不会留下半个文件。
func (s *SFTP) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := validName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	d := path.Clean("/" + dir.Path)
	dst := s.full(path.Join(d, up.Name))
	var old fs.FileInfo
	err := s.do(ctx, func(c *sftp.Client) (err error) {
		old, err = c.Lstat(dst)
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
	f, err := c.sftp.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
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
			c.sftp.Remove(tmp)
		}
	}()
	if _, err := io.Copy(f, ctxReader{ctx, up.Reader}); err != nil {
		return driver.Entry{}, err
	}
	// 取消和读到结尾赶在一起时，读到的可能只是半截内容：不能拿它换下旧文件。
	if err := ctx.Err(); err != nil {
		return driver.Entry{}, err
	}
	if err := f.Close(); err != nil {
		return driver.Entry{}, err
	}
	if !up.ModTime.IsZero() {
		c.sftp.Chtimes(tmp, time.Now(), up.ModTime)
	}
	only := false // 旧文件已经没了，或者说不准还在不在：临时文件可能是唯一的一份内容
	if old != nil {
		if _, posix := c.sftp.HasExtension("posix-rename@openssh.com"); posix {
			err = c.sftp.PosixRename(tmp, dst)
		} else {
			if err = c.sftp.Remove(dst); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
			only = err == nil || isConnErr(err)
			if err == nil {
				err = c.sftp.Rename(tmp, dst)
			}
		}
	} else {
		err = c.sftp.Rename(tmp, dst)
	}
	if err != nil && only {
		ok = true // 不清理临时文件
		return driver.Entry{}, driver.LeftAs(path.Base(tmp), err)
	}
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	ok = true
	return s.Stat(ctx, driver.Ref{Path: path.Join(d, up.Name)})
}

// Space 报告根路径所在文件系统的容量（服务器支持 statvfs@openssh.com 时）。
func (s *SFTP) Space(ctx context.Context) (used, total int64, err error) {
	var st *sftp.StatVFS
	err = s.do(ctx, func(c *sftp.Client) (err error) {
		if _, ok := c.HasExtension("statvfs@openssh.com"); !ok {
			return driver.ErrNotSupported
		}
		st, err = c.StatVFS(s.root)
		return err
	})
	if err != nil {
		return 0, 0, mapErr(err)
	}
	return int64((st.Blocks - st.Bfree) * st.Frsize), int64(st.Blocks * st.Frsize), nil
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
