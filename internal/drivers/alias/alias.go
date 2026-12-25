// Package alias 把别的挂载点里的若干目录合成一个目录：根目录下每一项是一个被引用的目录，
// 往下的访问全部转给对应的存储。
package alias

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/tsienwan/lumibox/internal/driver"
)

// Config 是别名的配置。Paths 每行一个全局路径，另起了名字的写成 名字:路径，例如 照片:/对象存储/photos。
type Config struct {
	Paths    string `json:"paths" type:"dirs" label:"引用的目录" help:"每个目录在别名里显示成一项，名字可以另起" required:"true"`
	ReadOnly bool   `json:"read_only" label:"只读"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "alias", Name: "别名（合并目录）", Category: driver.CategoryVirtual, Config: Config{}, NoCache: true,
		New: func() driver.Driver { return &Alias{} },
	})
}

// Alias 是别名驱动。
type Alias struct {
	names    []string
	targets  map[string]string
	readOnly bool
	r        driver.Resolver
}

// Init 解析配置。
func (a *Alias) Init(_ context.Context, env driver.Env) error {
	var cfg Config
	if err := env.Config(&cfg); err != nil {
		return err
	}
	re, ok := env.(driver.ResolverEnv)
	if !ok {
		return errors.New("运行环境不支持组合驱动")
	}
	a.r, a.readOnly, a.targets = re.Resolver(), cfg.ReadOnly, map[string]string{}
	for _, line := range strings.Split(cfg.Paths, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, p, ok := strings.Cut(line, ":")
		if !ok || !strings.HasPrefix(p, "/") {
			name, p = "", line
		}
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			return errors.New("引用的目录要写成以 / 开头的全局路径：" + line)
		}
		p = path.Clean(p)
		if name == "" {
			name = path.Base(p)
		}
		if name == "/" || strings.ContainsAny(name, "/\\") {
			return errors.New("名字不合法：" + line)
		}
		if _, dup := a.targets[name]; dup {
			return errors.New("名字重复：" + name)
		}
		a.names = append(a.names, name)
		a.targets[name] = p
	}
	if len(a.names) == 0 {
		return errors.New("至少引用一个目录")
	}
	return nil
}

// Close 无需释放。
func (a *Alias) Close() error { return nil }

// real 把别名内的路径换成全局路径；根目录返回空串。
func (a *Alias) real(p string) (string, error) {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	if p == "" {
		return "", nil
	}
	first, rest, _ := strings.Cut(p, "/")
	t, ok := a.targets[first]
	if !ok {
		return "", driver.ErrNotFound
	}
	return path.Join(t, rest), nil
}

// Target 实现 driver.Pointer。
func (a *Alias) Target(obj driver.Ref) string {
	r, _ := a.real(obj.Path)
	return r
}

// Mirror 实现 driver.Mirrored。引用的目录本身被改名的不算：别名的配置还指着原来的路径，这一项打不开了。
func (a *Alias) Mirror(from, to string) [][2]string {
	var out [][2]string
	for _, n := range a.names {
		f, ok := a.seen(n, from)
		if !ok {
			continue
		}
		t, ok := a.seen(n, to)
		for i := 0; !ok && i < len(a.names); i++ { // 从一个引用的目录搬到了另一个里
			t, ok = a.seen(a.names[i], to)
		}
		if ok {
			out = append(out, [2]string{f, t})
		}
	}
	return out
}

// seen 返回全局路径 p 在引用 name 下面的样子；不在引用的目录里面时返回 false。
func (a *Alias) seen(name, p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, strings.TrimSuffix(a.targets[name], "/")+"/")
	return path.Join("/", name, rest), ok && rest != ""
}

func (a *Alias) writable(p string) (string, error) {
	if a.readOnly {
		return "", errors.New("这个存储是只读的")
	}
	r, err := a.real(p)
	if err == nil && r == "" {
		err = errors.New("不能修改别名的根目录")
	}
	return r, err
}

// List 列出目录。
func (a *Alias) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	r, err := a.real(dir.Path)
	if err != nil {
		return nil, err
	}
	if r == "" {
		out := make([]driver.Entry, 0, len(a.names))
		for _, n := range a.names {
			e, _ := a.r.Stat(ctx, a.targets[n])
			out = append(out, driver.Entry{Name: n, IsDir: true, ModTime: e.ModTime})
		}
		return out, nil
	}
	return a.r.List(ctx, r)
}

// Stat 取单个对象。
func (a *Alias) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	r, err := a.real(obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if r == "" {
		return driver.Entry{IsDir: true}, nil
	}
	e, err := a.r.Stat(ctx, r)
	e.Name = path.Base(obj.Path)
	return e, err
}

// Open 转给底层存储。
func (a *Alias) Open(ctx context.Context, file driver.Ref, opt driver.OpenOptions) (*driver.Link, error) {
	r, err := a.real(file.Path)
	if err != nil {
		return nil, err
	}
	return a.r.Open(ctx, r, opt)
}

// Mkdir 新建目录。
func (a *Alias) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	r, err := a.writable(parent.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	return a.r.Mkdir(ctx, r, name)
}

// Rename 改名（不能改引用本身的名字）。
func (a *Alias) Rename(ctx context.Context, obj driver.Ref, name string) (driver.Entry, error) {
	r, name, err := a.MapRename(obj, name, false)
	if err != nil {
		return driver.Entry{}, err
	}
	return a.r.Rename(ctx, r, name)
}

// MapRename 引用里面的文件和目录在底层都照原来的名字。
func (a *Alias) MapRename(obj driver.Ref, name string, _ bool) (string, string, error) {
	if strings.Count(strings.Trim(path.Clean("/"+obj.Path), "/"), "/") == 0 {
		return "", "", errors.New("引用的目录请在存储设置里改名")
	}
	r, err := a.writable(obj.Path)
	return r, name, err
}

// Forward 实现 driver.Forwarder：要删除的对象实际在哪里（不能删引用本身）。
func (a *Alias) Forward(obj driver.Ref) (string, error) {
	if strings.Count(strings.Trim(path.Clean("/"+obj.Path), "/"), "/") == 0 {
		return "", errors.New("引用的目录请在存储设置里移除")
	}
	return a.writable(obj.Path)
}

// Remove 删除。
func (a *Alias) Remove(ctx context.Context, obj driver.Ref) error {
	r, err := a.Forward(obj)
	if err != nil {
		return err
	}
	return a.r.Remove(ctx, r)
}

// Put 上传。
func (a *Alias) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	r, err := a.writable(dir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	return a.r.Put(ctx, r, up)
}
