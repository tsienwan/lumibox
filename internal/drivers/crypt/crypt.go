// Package crypt 是加密层：套在任意一个已挂载的存储上，文件名和内容在 Lumibox 服务器上加密后才写进去，
// 浏览和下载时透明解密。格式兼容 rclone crypt：同样的口令和盐，rclone 能直接读写。
// 口令和盐只存在凭据库里；派生出的密钥只在本驱动的内存里，Close 时清零。
package crypt

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"time"

	cc "github.com/tsienwan/lumibox/internal/crypt"
	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是加密层的配置。
type Config struct {
	Remote         string `json:"remote" type:"dir" label:"密文存放位置" help:"另一个存储里的目录，加密后的文件放在这里" required:"true"`
	Password       string `json:"password" label:"口令" secret:"true" required:"true" generate:"offer" help:"内容和文件名的密钥都由口令和盐算出来。建议用随机生成的长口令：短口令拿到密文就能离线猜"`
	Salt           string `json:"salt" label:"盐" secret:"true" generate:"auto" help:"相当于 rclone 的 password2。新建时留空会自动生成随机盐；和 rclone 互通时两边要一致"`
	FilenameMode   string `json:"filename_mode" label:"文件名加密" type:"select" options:"standard,obfuscate,off" default:"standard" help:"standard 为真加密；obfuscate 只防肉眼；off 不加密文件名，只加后缀"`
	DirNameEncrypt bool   `json:"dir_name_encrypt" label:"加密目录名" default:"true"`
	Encoding       string `json:"encoding" label:"文件名编码" type:"select" options:"base32,base64,base32768" default:"base32" help:"和 rclone 默认一致的是 base32"`
	Suffix         string `json:"suffix" label:"不加密文件名时的后缀" default:".bin"`
	ShowRemote     bool   `json:"show_remote" label:"在文件列表里显示密文目录" help:"默认不显示：密文存放位置那个目录在文件列表、搜索、WebDAV、MCP 和分享里都不列出，免得误删误改。知道路径仍然能直接打开"`
	LockMinutes    int    `json:"lock_minutes" label:"空闲自动锁定（分钟）" default:"0" help:"在网页上这么久没有访问就自动锁上，要重新输入登录密码才能查看；0 表示不锁。不影响正在进行的上传下载、后台任务、API 令牌和 MCP"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "crypt", Name: "加密层", Category: driver.CategoryVirtual, Config: Config{},
		ProxyOnly: true, NoCache: true,
		New: func() driver.Driver { return &Crypt{} },
	})
}

// Crypt 是加密层驱动。
type Crypt struct {
	remote string
	show   bool
	lock   time.Duration
	c      *cc.Cipher
	r      driver.Resolver
}

// Init 派生密钥。底层存储可以晚于本存储加载，这里不访问它。
func (d *Crypt) Init(_ context.Context, env driver.Env) error {
	var cfg Config
	if err := env.Config(&cfg); err != nil {
		return err
	}
	re, ok := env.(driver.ResolverEnv)
	if !ok {
		return errors.New("运行环境不支持组合驱动")
	}
	if strings.Contains(cfg.Remote, "..") || !strings.HasPrefix(cfg.Remote, "/") {
		return errors.New("密文存放位置要写成以 / 开头的全局路径")
	}
	c, err := cc.New(cc.Options{Password: cfg.Password, Salt: cfg.Salt, FilenameMode: cfg.FilenameMode,
		DirNameEncrypt: cfg.DirNameEncrypt, Encoding: cfg.Encoding, Suffix: cfg.Suffix})
	if err != nil {
		return err
	}
	d.remote, d.c, d.r, d.show = path.Clean(cfg.Remote), c, re.Resolver(), cfg.ShowRemote
	if cfg.LockMinutes > 0 {
		d.lock = time.Duration(cfg.LockMinutes) * time.Minute
	}
	return nil
}

// Close 清零密钥。
func (d *Crypt) Close() error {
	if d.c != nil {
		d.c.Close()
	}
	return nil
}

func (d *Crypt) dirPath(p string) (string, error) {
	p = path.Clean("/" + p)
	if p == "/" {
		return d.remote, nil
	}
	enc, err := d.c.EncryptDirPath(strings.TrimPrefix(p, "/"))
	if err != nil {
		return "", err
	}
	return path.Join(d.remote, enc), nil
}

func (d *Crypt) filePath(p string) (string, error) {
	p = path.Clean("/" + p)
	enc, err := d.c.EncryptPath(strings.TrimPrefix(p, "/"))
	if err != nil {
		return "", err
	}
	return path.Join(d.remote, enc), nil
}

// List 列出目录并解密名字和大小；解不开的条目（不是用这个口令加密的）直接跳过。
func (d *Crypt) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	rp, err := d.dirPath(dir.Path)
	if err != nil {
		return nil, err
	}
	ents, err := d.r.List(ctx, rp)
	if err != nil {
		return nil, err
	}
	out := make([]driver.Entry, 0, len(ents))
	for _, e := range ents {
		if de, ok := d.decryptEntry(e); ok {
			out = append(out, de)
		}
	}
	return out, nil
}

func (d *Crypt) decryptEntry(e driver.Entry) (driver.Entry, bool) {
	var err error
	if e.IsDir {
		e.Name, err = d.c.DecryptDirName(e.Name)
		e.Size = 0
	} else {
		if e.Name, err = d.c.DecryptName(e.Name); err == nil {
			e.Size, err = cc.DecryptedSize(e.Size)
		}
	}
	e.Hashes, e.Thumb, e.ID = nil, "", ""
	return e, err == nil
}

// Stat 取单个对象：先按文件找，找不到再按目录找。
func (d *Crypt) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	p := path.Clean("/" + obj.Path)
	if p == "/" {
		e, err := d.r.Stat(ctx, d.remote)
		e.Name = ""
		return e, err
	}
	if fp, err := d.filePath(p); err == nil {
		if e, err := d.r.Stat(ctx, fp); err == nil && !e.IsDir {
			if de, ok := d.decryptEntry(withName(e, path.Base(fp))); ok {
				return de, nil
			}
		}
	}
	dp, err := d.dirPath(p)
	if err != nil {
		return driver.Entry{}, err
	}
	e, err := d.r.Stat(ctx, dp)
	if err != nil {
		return driver.Entry{}, err
	}
	if !e.IsDir {
		return driver.Entry{}, driver.ErrNotFound
	}
	return driver.Entry{Name: path.Base(p), IsDir: true, ModTime: e.ModTime}, nil
}

func withName(e driver.Entry, n string) driver.Entry { e.Name = n; return e }

// Open 返回解密后的按范围读取器（解密在服务器上，只能代理）。
func (d *Crypt) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	fp, err := d.filePath(file.Path)
	if err != nil {
		return nil, err
	}
	l, err := d.r.Open(ctx, fp, driver.OpenOptions{})
	if err != nil {
		return nil, err
	}
	if l.Reader == nil {
		return nil, errors.New("底层存储不支持按范围读取，无法解密")
	}
	encSize := l.Size
	if encSize <= 0 {
		e, err := d.r.Stat(ctx, fp)
		if err != nil {
			return nil, err
		}
		encSize = e.Size
	}
	size, err := cc.DecryptedSize(encSize)
	if err != nil {
		return nil, err
	}
	under := l.Reader
	c := d.c
	return &driver.Link{
		Size: size, ModTime: l.ModTime, Closer: l.Closer,
		Reader: driver.RangeReaderFunc(func(ctx context.Context, off, length int64) (io.ReadCloser, error) {
			return c.DecryptRange(ctx, cc.OpenFunc(under.ReadRange), encSize, off, length)
		}),
	}, nil
}

// Mkdir 新建（加密名字的）目录。
func (d *Crypt) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	pp, err := d.dirPath(parent.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	enc, err := d.c.EncryptDirName(name)
	if err != nil {
		return driver.Entry{}, err
	}
	e, err := d.r.Mkdir(ctx, pp, enc)
	e.Name = name
	return e, err
}

// Rename 改名。
func (d *Crypt) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	e, err := d.Stat(ctx, obj)
	if err != nil {
		return driver.Entry{}, err
	}
	src, enc, err := d.MapRename(obj, newName, e.IsDir)
	if err != nil {
		return driver.Entry{}, err
	}
	if _, err := d.r.Rename(ctx, src, enc); err != nil {
		return driver.Entry{}, err
	}
	e.Name = newName
	return e, nil
}

// MapRename 单个改名和整棵子树合并复制都用同一种换算。目录名可能不加密，文件名还可能有后缀。
func (d *Crypt) MapRename(obj driver.Ref, newName string, isDir bool) (src, enc string, err error) {
	if isDir {
		if src, err = d.dirPath(obj.Path); err == nil {
			enc, err = d.c.EncryptDirName(newName)
		}
	} else if src, err = d.filePath(obj.Path); err == nil {
		enc, err = d.c.EncryptName(newName)
	}
	return src, enc, err
}

// Move 在加密层内移动（底层同一存储内）。
func (d *Crypt) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	e, err := d.Stat(ctx, obj)
	if err != nil {
		return driver.Entry{}, err
	}
	src, err := d.encPath(obj.Path, e.IsDir)
	if err != nil {
		return driver.Entry{}, err
	}
	dd, err := d.dirPath(dstDir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if _, err := d.r.Move(ctx, src, dd); err != nil {
		return driver.Entry{}, err
	}
	return e, nil
}

// Copy 在加密层内复制（密文直接复制，内容不用重新加密）。
func (d *Crypt) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	e, err := d.Stat(ctx, obj)
	if err != nil {
		return driver.Entry{}, err
	}
	src, err := d.encPath(obj.Path, e.IsDir)
	if err != nil {
		return driver.Entry{}, err
	}
	dd, err := d.dirPath(dstDir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if _, err := d.r.Copy(ctx, src, dd); err != nil {
		return driver.Entry{}, err
	}
	return e, nil
}

func (d *Crypt) encPath(p string, isDir bool) (string, error) {
	if isDir {
		return d.dirPath(p)
	}
	return d.filePath(p)
}

// Remove 删除文件或目录。
func (d *Crypt) Remove(ctx context.Context, obj driver.Ref) error {
	if path.Clean("/"+obj.Path) == "/" {
		return errors.New("不能删除存储的根目录")
	}
	e, err := d.Stat(ctx, obj)
	if err != nil {
		return err
	}
	p, err := d.encPath(obj.Path, e.IsDir)
	if err != nil {
		return err
	}
	return d.r.Remove(ctx, p)
}

// Put 在服务器上流式加密后写进底层存储。
func (d *Crypt) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	dp, err := d.dirPath(dir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	enc, err := d.c.EncryptName(up.Name)
	if err != nil {
		return driver.Entry{}, err
	}
	r, err := d.c.NewEncryptReader(up.Reader)
	if err != nil {
		return driver.Entry{}, err
	}
	size := int64(-1)
	if up.Size >= 0 {
		size = cc.EncryptedSize(up.Size)
	}
	e, err := d.r.Put(ctx, dp, driver.Upload{Name: enc, Size: size, ModTime: up.ModTime, Reader: r, Overwrite: up.Overwrite})
	if err != nil {
		return driver.Entry{}, err
	}
	e.Name, e.Size, e.Hashes = up.Name, up.Size, nil
	return e, nil
}

// BackingDir 返回要在列表里隐藏的密文目录；设了显示时返回空。
func (d *Crypt) BackingDir() string {
	if d.show {
		return ""
	}
	return d.remote
}

// Under 实现 driver.Layered：密文所在的目录。
func (d *Crypt) Under() string { return d.remote }

// LockAfter 实现 driver.Locker。
func (d *Crypt) LockAfter() time.Duration { return d.lock }
