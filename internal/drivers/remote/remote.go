// Package remote 把另一台 OpenList 或 AList（v3 接口）挂成一个存储，走它们的 /api/fs/* 接口。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/alist_v3：接口的请求和响应格式、上传时用的请求头。
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cloud"
)

// Config 是远端 OpenList / AList 存储的配置。
type Config struct {
	Address      string `json:"address" label:"服务地址" required:"true" help:"对方的网址，例如 https://files.example.com，不带路径"`
	Username     string `json:"username" label:"用户名" help:"用账号登录时填写；留空时用令牌，或者以游客身份访问"`
	Password     string `json:"password" label:"密码" secret:"true"`
	Token        string `json:"token" label:"令牌" secret:"true" help:"对方管理后台“设置 → 其他”里的令牌；填了就不用用户名和密码。这个令牌有管理员权限，只在信任对方时使用"`
	MetaPassword string `json:"meta_password" label:"目录密码" secret:"true" help:"对方给目录设置了访问密码时填写"`
	Root         string `json:"root" label:"根路径" help:"只显示对方这个路径下的内容，留空表示全部"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "openlist", Name: "OpenList / AList", Category: driver.CategoryProtocol, Config: Config{},
		New: func() driver.Driver { return &Remote{} },
	})
}

// linkTTL 是下载地址的缓存时间：对方给的可能是上游的短期直链，保守一些。
const linkTTL = 5 * time.Minute

// Remote 是远端 OpenList / AList 驱动。
type Remote struct {
	cfg  Config
	base string // 服务地址，不以 / 结尾
	root string
	api  *cloud.Client

	mu    sync.Mutex
	token string // 登录得到的会话令牌只放在内存里
}

// Init 校验地址，需要时登录，并确认根路径是一个目录。
func (r *Remote) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&r.cfg); err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimSpace(r.cfg.Address))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("服务地址要写成 https://主机名 的形式")
	}
	if u.User != nil {
		return errors.New("用户名和密码请填在单独的字段里，不要写进服务地址")
	}
	r.base = strings.TrimSuffix(u.Scheme+"://"+u.Host+u.Path, "/")
	r.root = cloud.CleanPath(r.cfg.Root)
	r.api = cloud.NewClient(env.HTTP(), nil, "OpenList", env.Logger())
	r.token = strings.TrimSpace(r.cfg.Token)

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if r.token == "" && r.cfg.Username != "" {
		if err := r.login(cctx); err != nil {
			return err
		}
	}
	e, err := r.Stat(cctx, driver.Ref{Path: "/"})
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return errors.New("根路径不存在")
		}
		return fmt.Errorf("连接服务器失败：%w", err)
	}
	if !e.IsDir {
		return errors.New("根路径不是一个目录")
	}
	return nil
}

// Close 无需释放。
func (r *Remote) Close() error { return nil }

// ---- 请求 ----

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (r *Remote) login(ctx context.Context) error {
	var env envelope
	err := r.api.JSON(ctx, &cloud.Request{Method: http.MethodPost, URL: r.base + "/api/auth/login",
		JSON: map[string]string{"username": r.cfg.Username, "password": r.cfg.Password}}, &env)
	if err != nil {
		return fmt.Errorf("登录失败：%w", err)
	}
	if env.Code != http.StatusOK {
		return fmt.Errorf("登录失败：%s", cloud.Truncate(env.Message, 300))
	}
	var d struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(env.Data, &d) != nil || d.Token == "" {
		return errors.New("登录失败：服务器没有返回令牌")
	}
	r.mu.Lock()
	r.token = d.Token
	r.mu.Unlock()
	return nil
}

func (r *Remote) currentToken() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.token
}

// call 调用一个 JSON 接口。会话令牌过期（code 401）时重新登录再试一次。
func (r *Remote) call(ctx context.Context, api string, body, out any) error {
	for attempt := 0; ; attempt++ {
		hdr := http.Header{}
		if t := r.currentToken(); t != "" {
			hdr.Set("Authorization", t)
		}
		var env envelope
		if err := r.api.JSON(ctx, &cloud.Request{Method: http.MethodPost, URL: r.base + "/api" + api, Header: hdr, JSON: body}, &env); err != nil {
			return err
		}
		if env.Code == http.StatusOK {
			if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
				if err := json.Unmarshal(env.Data, out); err != nil {
					return fmt.Errorf("%s 接口的响应格式不对：%v", "OpenList", err)
				}
			}
			return nil
		}
		if env.Code == http.StatusUnauthorized && attempt == 0 && r.cfg.Username != "" && strings.TrimSpace(r.cfg.Token) == "" {
			if err := r.login(ctx); err != nil {
				return err
			}
			continue
		}
		return mapErr(env.Code, env.Message)
	}
}

func mapErr(code int, msg string) error {
	m := strings.ToLower(msg)
	switch {
	case strings.Contains(m, "not found") || strings.Contains(m, "not exist"):
		return driver.ErrNotFound
	case strings.Contains(m, "exists") || strings.Contains(m, "already exist"):
		return driver.ErrExists
	}
	return &cloud.HTTPError{Service: "OpenList", Status: code, Message: cloud.Truncate(msg, 300)}
}

func (r *Remote) full(p string) string { return cloud.Join(r.root, p) }

type object struct {
	Name     string    `json:"name"`
	Size     int64     `json:"size"`
	IsDir    bool      `json:"is_dir"`
	Modified time.Time `json:"modified"`
	Sign     string    `json:"sign"`
	Thumb    string    `json:"thumb"`
	HashInfo string    `json:"hashinfo"`
	RawURL   string    `json:"raw_url"`
}

func (o *object) entry() driver.Entry {
	e := driver.Entry{Name: o.Name, Size: o.Size, IsDir: o.IsDir, ModTime: o.Modified, Thumb: o.Thumb}
	if e.IsDir {
		e.Size = 0
	}
	if o.HashInfo != "" && o.HashInfo != "null" {
		var h map[string]string
		if json.Unmarshal([]byte(o.HashInfo), &h) == nil && len(h) > 0 {
			e.Hashes = h
		}
	}
	return e
}

func (r *Remote) get(ctx context.Context, p string) (*object, error) {
	var o object
	if err := r.call(ctx, "/fs/get", map[string]any{"path": r.full(p), "password": r.cfg.MetaPassword}, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// ---- 读 ----

// List 列出目录（一次取全部）。
func (r *Remote) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	var res struct {
		Content []object `json:"content"`
	}
	err := r.call(ctx, "/fs/list", map[string]any{
		"path": r.full(dir.Path), "password": r.cfg.MetaPassword, "page": 1, "per_page": 0, "refresh": false,
	}, &res)
	if err != nil {
		return nil, err
	}
	out := make([]driver.Entry, 0, len(res.Content))
	for i := range res.Content {
		out = append(out, res.Content[i].entry())
	}
	return out, nil
}

// Stat 取单个条目。
func (r *Remote) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	o, err := r.get(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	e := o.entry()
	if cloud.CleanPath(obj.Path) == "/" {
		e.Name = ""
	}
	return e, nil
}

// Open 返回对方给出的下载地址；没有时拼出对方的签名下载链接。
func (r *Remote) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	o, err := r.get(ctx, file.Path)
	if err != nil {
		return nil, err
	}
	if o.IsDir {
		return nil, errors.New("这是一个目录")
	}
	u := o.RawURL
	if u == "" {
		u = r.base + "/d" + escapePath(r.full(file.Path))
		if o.Sign != "" {
			u += "?sign=" + url.QueryEscape(o.Sign)
		}
	}
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") {
		return nil, errors.New("服务器返回的下载地址不合法")
	}
	return &driver.Link{URL: u, Expires: time.Now().Add(linkTTL), Size: o.Size, ModTime: o.Modified}, nil
}

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// ---- 写 ----

func (r *Remote) absent(ctx context.Context, p string) error {
	_, err := r.get(ctx, p)
	if err == nil {
		return driver.ErrExists
	}
	if errors.Is(err, driver.ErrNotFound) {
		return nil
	}
	return err
}

// Mkdir 新建目录，同名时返回 ErrExists。
func (r *Remote) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cloud.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cloud.CleanPath(parent.Path), name)
	if err := r.absent(ctx, p); err != nil {
		return driver.Entry{}, err
	}
	if err := r.call(ctx, "/fs/mkdir", map[string]any{"path": r.full(p)}, nil); err != nil {
		return driver.Entry{}, err
	}
	return r.Stat(ctx, driver.Ref{Path: p})
}

// Rename 在同一目录内改名。
func (r *Remote) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cloud.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := cloud.CleanPath(obj.Path)
	if p == "/" {
		return driver.Entry{}, cloud.ErrRenameRoot
	}
	dst := path.Join(path.Dir(p), newName)
	if dst != p {
		err := r.absent(ctx, dst)
		if errors.Is(err, driver.ErrExists) && strings.EqualFold(dst, p) { // 对方不分大小写时，查到的可能就是它自己
			var ents []driver.Entry
			ents, err = r.List(ctx, driver.Ref{Path: path.Dir(p)})
			if slices.ContainsFunc(ents, func(e driver.Entry) bool { return e.Name == newName }) {
				err = driver.ErrExists
			}
		}
		if err != nil {
			return driver.Entry{}, err
		}
	}
	if err := r.call(ctx, "/fs/rename", map[string]any{"path": r.full(p), "name": newName}, nil); err != nil {
		return driver.Entry{}, err
	}
	return r.Stat(ctx, driver.Ref{Path: dst})
}

func (r *Remote) transfer(ctx context.Context, api string, obj, dstDir driver.Ref) (string, string, error) {
	sp, dp := cloud.CleanPath(obj.Path), cloud.CleanPath(dstDir.Path)
	if sp == "/" {
		return "", "", cloud.ErrMoveRoot
	}
	if dp == sp || strings.HasPrefix(dp, sp+"/") {
		return "", "", errors.New("不能移动到自己里面")
	}
	dst := path.Join(dp, path.Base(sp))
	if err := r.absent(ctx, dst); err != nil {
		return "", "", err
	}
	err := r.call(ctx, api, map[string]any{
		"src_dir": r.full(path.Dir(sp)), "dst_dir": r.full(dp), "names": []string{path.Base(sp)},
	}, nil)
	return sp, dst, err
}

// Move 移到另一个目录。
func (r *Remote) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	_, dst, err := r.transfer(ctx, "/fs/move", obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	return r.Stat(ctx, driver.Ref{Path: dst})
}

// Copy 复制到另一个目录。对方可能把复制做成后台任务：等一会儿；还没完成时按源文件返回。
func (r *Remote) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	src, err := r.Stat(ctx, obj)
	if err != nil {
		return driver.Entry{}, err
	}
	_, dst, err := r.transfer(ctx, "/fs/copy", obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	for wait := 200 * time.Millisecond; wait < 5*time.Second; wait *= 2 {
		e, err := r.Stat(ctx, driver.Ref{Path: dst})
		if err == nil {
			return e, nil
		}
		if !errors.Is(err, driver.ErrNotFound) {
			return driver.Entry{}, err
		}
		if err := cloud.Sleep(ctx, wait); err != nil {
			return driver.Entry{}, err
		}
	}
	return src, nil
}

// Remove 删除文件或目录。不允许删根目录。
func (r *Remote) Remove(ctx context.Context, obj driver.Ref) error {
	p := cloud.CleanPath(obj.Path)
	if p == "/" {
		return cloud.ErrRemoveRoot
	}
	if _, err := r.get(ctx, p); err != nil {
		return err
	}
	return r.call(ctx, "/fs/remove", map[string]any{"dir": r.full(path.Dir(p)), "names": []string{path.Base(p)}}, nil)
}

// Put 用 /api/fs/put 流式上传。
func (r *Remote) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cloud.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	dp := cloud.CleanPath(dir.Path)
	pe, err := r.Stat(ctx, driver.Ref{Path: dp})
	if err != nil {
		return driver.Entry{}, err
	}
	if !pe.IsDir {
		return driver.Entry{}, errors.New("目标不是一个目录")
	}
	dst := path.Join(dp, up.Name)
	if old, err := r.get(ctx, dst); err == nil {
		if !up.Overwrite {
			return driver.Entry{}, driver.ErrExists
		}
		if old.IsDir {
			return driver.Entry{}, errors.New("同名的目录已经存在")
		}
	} else if !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	hdr := http.Header{
		"File-Path":    {url.PathEscape(r.full(dst))},
		"As-Task":      {"false"},
		"Overwrite":    {strconv.FormatBool(up.Overwrite)},
		"Content-Type": {"application/octet-stream"},
	}
	if t := r.currentToken(); t != "" {
		hdr.Set("Authorization", t)
	}
	if r.cfg.MetaPassword != "" {
		hdr.Set("Password", r.cfg.MetaPassword)
	}
	if !up.ModTime.IsZero() {
		hdr.Set("Last-Modified", strconv.FormatInt(up.ModTime.UnixMilli(), 10))
	}
	req := &cloud.Request{Method: http.MethodPut, URL: r.base + "/api/fs/put", Header: hdr, Stream: up.Reader, StreamSize: up.Size}
	if up.Size == 0 {
		req.Stream, req.Body = nil, []byte{}
	} else if up.Size > 0 {
		hdr.Set("X-File-Size", strconv.FormatInt(up.Size, 10))
	}
	var env envelope
	if err := r.api.JSON(ctx, req, &env); err != nil {
		return driver.Entry{}, err
	}
	if env.Code != http.StatusOK {
		return driver.Entry{}, mapErr(env.Code, env.Message)
	}
	return r.Stat(ctx, driver.Ref{Path: dst})
}
