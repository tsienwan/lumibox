// Package local 是本地目录驱动。所有访问都经过 os.Root，符号链接和 .. 都逃不出根目录。
package local

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是本地存储的配置。
type Config struct {
	Root       string `json:"root" label:"目录" help:"服务器上的绝对路径" required:"true"`
	ShowHidden bool   `json:"show_hidden" label:"显示隐藏文件" help:"显示以点开头的文件和目录"`
	ReadOnly   bool   `json:"read_only" label:"只读"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "local", Name: "本地目录", Category: driver.CategoryLocal, Config: Config{}, Trash: driver.TrashMove,
		ProxyOnly: true, NoCache: true,
		New: func() driver.Driver { return &Local{} },
	})
}

// Local 是本地目录驱动。
type Local struct {
	cfg  Config
	root *os.Root
}

// Init 打开根目录。
func (l *Local) Init(_ context.Context, env driver.Env) error {
	if err := env.Config(&l.cfg); err != nil {
		return err
	}
	if !path.IsAbs(strings.ReplaceAll(l.cfg.Root, `\`, "/")) && !isWinAbs(l.cfg.Root) {
		return errors.New("目录必须是绝对路径")
	}
	st, err := os.Stat(l.cfg.Root)
	switch {
	case errors.Is(err, fs.ErrNotExist): // 不在这里建，见 Prepare
		return fmt.Errorf("目录不存在：%s。检查它所在的硬盘或挂进来的目录有没有挂上", l.cfg.Root)
	case errors.Is(err, fs.ErrPermission):
		return errNoAccess(l.cfg.Root)
	case errors.Is(err, syscall.ENOTDIR):
		return errors.New("这不是一个目录")
	case err != nil:
		return fmt.Errorf("打不开目录：%w", err)
	}
	if !st.IsDir() {
		return errors.New("这不是一个目录")
	}
	r, err := os.OpenRoot(l.cfg.Root)
	if errors.Is(err, fs.ErrPermission) {
		return errNoAccess(l.cfg.Root)
	}
	if err != nil {
		return fmt.Errorf("打不开目录：%w", err)
	}
	l.root = r
	return nil
}

func errNoAccess(dir string) error {
	return fmt.Errorf("没有权限打开目录：%s。让%s能读写它", dir, runner())
}

// runner 说明程序是用哪个用户运行的，好去改目录的权限。
func runner() string {
	if uid := os.Getuid(); uid >= 0 {
		return fmt.Sprintf("运行 Lumibox 的用户（uid %d）", uid)
	}
	return "运行 Lumibox 的用户" // Windows 上没有 uid
}

func isWinAbs(p string) bool { return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') }

// Close 关闭根目录。
func (l *Local) Close() error {
	if l.root != nil {
		return l.root.Close()
	}
	return nil
}

// rel 把存储内路径（/a/b）变成 os.Root 用的相对路径（a/b）；根目录是 "."。
func rel(p string) string {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" {
		return "."
	}
	return p
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return driver.ErrNotFound
	case errors.Is(err, fs.ErrExist):
		return driver.ErrExists
	}
	return err
}

func toEntry(fi fs.FileInfo) driver.Entry {
	e := driver.Entry{Name: fi.Name(), ModTime: fi.ModTime(), IsDir: fi.IsDir()}
	if !e.IsDir {
		e.Size = fi.Size()
	}
	return e
}

// OSInfo 实现 driver.OSFile（跟随符号链接）。
func (l *Local) OSInfo(obj driver.Ref) (fs.FileInfo, error) { return l.root.Stat(rel(obj.Path)) }

// List 列出目录。
func (l *Local) List(_ context.Context, dir driver.Ref) ([]driver.Entry, error) {
	f, err := l.root.Open(rel(dir.Path))
	if err != nil {
		return nil, mapErr(err)
	}
	defer f.Close()
	ents, err := f.ReadDir(-1)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]driver.Entry, 0, len(ents))
	for _, de := range ents {
		if !l.cfg.ShowHidden && strings.HasPrefix(de.Name(), ".") {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue // 列目录期间被删掉了
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			// 跟随符号链接取目标的信息；指向根目录外的链接 os.Root 会拒绝，直接跳过。
			if t, err := l.root.Stat(path.Join(rel(dir.Path), de.Name())); err == nil {
				fi = renamed{t, de.Name()}
			} else {
				continue
			}
		}
		out = append(out, toEntry(fi))
	}
	return out, nil
}

type renamed struct {
	fs.FileInfo
	name string
}

func (r renamed) Name() string { return r.name }

// Stat 取单个对象。
func (l *Local) Stat(_ context.Context, obj driver.Ref) (driver.Entry, error) {
	fi, err := l.root.Stat(rel(obj.Path))
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	e := toEntry(fi)
	if obj.Path == "/" || obj.Path == "" {
		e.Name = ""
	} else {
		e.Name = path.Base(obj.Path)
	}
	return e, nil
}

// Open 返回一个按范围读取本地文件的 Reader（本地文件只能代理）。
func (l *Local) Open(_ context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	name := rel(file.Path)
	fi, err := l.root.Stat(name)
	if err != nil {
		return nil, mapErr(err)
	}
	if fi.IsDir() {
		return nil, errors.New("这是一个目录")
	}
	root := l.root
	return &driver.Link{
		Size: fi.Size(), ModTime: fi.ModTime(),
		Reader: driver.RangeReaderFunc(func(_ context.Context, off, length int64) (io.ReadCloser, error) {
			f, err := root.Open(name)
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

func (l *Local) writable() error {
	if l.cfg.ReadOnly {
		return errors.New("这个存储是只读的")
	}
	return nil
}

func validName(n string) error {
	if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\`) || strings.ContainsRune(n, 0) {
		return errors.New("名字不合法")
	}
	return nil
}

// Mkdir 新建目录。
func (l *Local) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := l.writable(); err != nil {
		return driver.Entry{}, err
	}
	if err := validName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(parent.Path, name)
	if err := l.root.Mkdir(rel(p), 0o755); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return l.Stat(ctx, driver.Ref{Path: p})
}

// Rename 在同一目录内改名。目标已存在时报错，不覆盖。
func (l *Local) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := l.writable(); err != nil {
		return driver.Entry{}, err
	}
	if err := validName(newName); err != nil {
		return driver.Entry{}, err
	}
	dst := path.Join(path.Dir(obj.Path), newName)
	if dst != path.Clean(obj.Path) && l.taken(obj.Path, dst) {
		return driver.Entry{}, driver.ErrExists
	}
	if err := l.root.Rename(rel(obj.Path), rel(dst)); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return l.Stat(ctx, driver.Ref{Path: dst})
}

// taken 报告同一目录里是不是已经有别的东西叫 dst。只差大小写时，不分大小写的硬盘上看到的 dst 就是 p 自己，
// 分大小写的硬盘上却是另一个文件，直接改名会把它盖掉：看目录里是不是真有一个正好叫这个名字的。
func (l *Local) taken(p, dst string) bool {
	if _, err := l.root.Lstat(rel(dst)); err != nil {
		return false
	}
	if !strings.EqualFold(p, dst) {
		return true
	}
	f, err := l.root.Open(rel(path.Dir(dst)))
	if err != nil {
		return true
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	return err != nil || slices.Contains(names, path.Base(dst))
}

// Move 移动到同一存储的另一个目录。
func (l *Local) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	if err := l.writable(); err != nil {
		return driver.Entry{}, err
	}
	dst := path.Join(dstDir.Path, path.Base(obj.Path))
	if _, err := l.root.Lstat(rel(dst)); err == nil {
		return driver.Entry{}, driver.ErrExists
	}
	if err := l.root.Rename(rel(obj.Path), rel(dst)); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	return l.Stat(ctx, driver.Ref{Path: dst})
}

// Remove 删除文件或目录（连同内容）。不允许删根目录。
func (l *Local) Remove(_ context.Context, obj driver.Ref) error {
	if err := l.writable(); err != nil {
		return err
	}
	if rel(obj.Path) == "." {
		return errors.New("不能删除存储的根目录")
	}
	if _, err := l.root.Lstat(rel(obj.Path)); err != nil {
		return mapErr(err)
	}
	return mapErr(l.root.RemoveAll(rel(obj.Path)))
}

// Put 先写到同目录下的临时文件，写完再改名，中途失败不会留下半个文件。
func (l *Local) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := l.writable(); err != nil {
		return driver.Entry{}, err
	}
	if err := validName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	dst := rel(path.Join(dir.Path, up.Name))
	if !up.Overwrite {
		if _, err := l.root.Lstat(dst); err == nil {
			return driver.Entry{}, driver.ErrExists
		}
	}
	b := make([]byte, 6)
	rand.Read(b)
	tmp := rel(path.Join(dir.Path, ".lumibox-upload-"+hex.EncodeToString(b)))
	f, err := l.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return driver.Entry{}, mapErr(err)
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			l.root.Remove(tmp)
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
		l.root.Chtimes(tmp, time.Now(), up.ModTime)
	}
	if err := l.root.Rename(tmp, dst); err != nil {
		return driver.Entry{}, mapErr(err)
	}
	ok = true
	return l.Stat(ctx, driver.Ref{Path: path.Join(dir.Path, up.Name)})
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
