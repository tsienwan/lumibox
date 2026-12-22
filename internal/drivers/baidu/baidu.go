// Package baidu 是百度网盘开放平台（xpan 接口）的驱动。
// 只用用户自己在开放平台申请的应用（AppKey/SecretKey）刷新令牌，不经过任何第三方中转服务。
// 百度网盘按路径操作，但下载要用 fs_id，所以也缓存路径到 fs_id 的解析。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/baidu_netdisk：接口参数、分片大小、上传服务器的查询方式。
package baidu

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// Config 是百度网盘的配置。
type Config struct {
	ClientID     string `json:"client_id" label:"AppKey" required:"true" help:"在百度网盘开放平台（https://pan.baidu.com/union）创建自己的应用后，在应用信息里查看"`
	ClientSecret string `json:"client_secret" label:"SecretKey" secret:"true" required:"true" help:"和 AppKey 在同一个页面"`
	RefreshToken string `json:"refresh_token" label:"刷新令牌（refresh_token）" secret:"true" required:"true" help:"用自己的应用按授权码模式完成一次授权得到；之后程序会自动刷新并保存新的令牌"`
	AccessToken  string `json:"access_token" label:"访问令牌（access_token）" secret:"true" help:"可以留空，程序会自动获取并保存"`
	RootPath     string `json:"root_path" label:"根目录" default:"/" help:"只显示这个目录里的内容，例如 /我的资源；/ 表示整个网盘"`
	UserAgent    string `json:"user_agent" label:"下载用的 User-Agent" default:"pan.baidu.com" help:"百度网盘只给带这个 User-Agent 的请求下载，一般不用改"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "baidu", Name: "百度网盘", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		// 下载地址必须带特定的 User-Agent，浏览器做不到，只能由服务器代理。
		ProxyOnly: true,
		New:       func() driver.Driver { return &Baidu{} },
	})
}

const (
	defaultAPI   = "https://pan.baidu.com"
	defaultOAuth = "https://openapi.baidu.com"
	defaultPCS   = "https://d.pcs.baidu.com"
)

// Baidu 是百度网盘驱动。
type Baidu struct {
	cfg  Config
	env  driver.Env
	http *http.Client
	// 接口地址；测试时指向假服务端。
	api, oauth, pcs string
	sliceSz         int64 // 非零时固定分片大小（测试用）
	root            string
	vip             int // 0 普通用户、1 会员、2 超级会员，决定分片大小
	tree            *cnbase.Tree
	lim             *cnbase.Limiter

	mu     sync.Mutex // 保护 access 和 cfg.RefreshToken
	access string
}

// Init 读取配置、必要时刷新令牌、读取会员类型。
func (b *Baidu) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&b.cfg); err != nil {
		return err
	}
	b.env, b.http = env, env.HTTP()
	if b.api == "" {
		b.api, b.oauth, b.pcs = defaultAPI, defaultOAuth, defaultPCS
	}
	if strings.TrimSpace(b.cfg.ClientID) == "" || b.cfg.ClientSecret == "" || b.cfg.RefreshToken == "" {
		return errors.New("请填写 AppKey、SecretKey 和刷新令牌")
	}
	b.root = cnbase.Clean(b.cfg.RootPath)
	if b.cfg.UserAgent == "" {
		b.cfg.UserAgent = "pan.baidu.com"
	}
	if b.lim == nil {
		b.lim = cnbase.NewLimiter(8)
	}
	b.access = b.cfg.AccessToken
	if b.access == "" {
		if err := b.refresh(ctx, ""); err != nil {
			return err
		}
	}
	var info struct {
		VipType int `json:"vip_type"`
	}
	if err := b.call(ctx, http.MethodGet, "/rest/2.0/xpan/nas", url.Values{"method": {"uinfo"}}, nil, &info); err != nil {
		return fmt.Errorf("读取账号信息失败：%w", err)
	}
	b.vip = info.VipType
	b.tree = cnbase.NewTree(b.root, b.listDir)
	if b.root != "/" {
		if _, err := b.listDir(ctx, "/", b.root); err != nil {
			return fmt.Errorf("打不开根目录：%w", err)
		}
	}
	return nil
}

// Close 无需释放。
func (b *Baidu) Close() error { return nil }

// abs 把存储内路径变成网盘里的绝对路径。
func (b *Baidu) abs(p string) string { return path.Join(b.root, cnbase.Clean(p)) }

func (b *Baidu) token() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.access
}

// refresh 换新令牌并写回。百度的刷新令牌只能用一次，换新后旧的立即失效。
func (b *Baidu) refresh(ctx context.Context, used string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.access != "" && b.access != used {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	type tokenResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	var out tokenResp
	err := cnbase.Retry(rctx, 3, func() error {
		q := url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {b.cfg.RefreshToken},
			"client_id": {b.cfg.ClientID}, "client_secret": {b.cfg.ClientSecret},
		}
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, b.oauth+"/oauth/2.0/token?"+q.Encode(), nil)
		if err != nil {
			return cnbase.Permanent(err)
		}
		status, _, body, err := cnbase.Do(b.http, req)
		if err != nil {
			return err
		}
		out = tokenResp{}
		_ = json.Unmarshal(body, &out)
		if status >= 500 {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		if out.AccessToken == "" || out.RefreshToken == "" {
			return cnbase.Permanent(fmt.Errorf("刷新令牌失败：%w", &cnbase.APIError{Code: out.Error, Msg: out.Description}))
		}
		return nil
	})
	if err != nil {
		return err
	}
	b.access = out.AccessToken
	b.cfg.RefreshToken = out.RefreshToken
	b.env.Logger().Info("百度网盘令牌已刷新")
	if err := cnbase.SaveSecret(b.env, "refresh_token", out.RefreshToken); err != nil {
		return err
	}
	if err := cnbase.SaveSecret(b.env, "access_token", out.AccessToken); err != nil {
		b.env.Logger().Warn("访问令牌没有保存，下次启动会重新获取", "err", err)
	}
	return nil
}

type baseResp struct {
	Errno  int    `json:"errno"`
	Errmsg string `json:"errmsg"`
	// 文件管理接口里 info 是逐项结果的数组；预上传接口里它是文件信息对象。
	Info json.RawMessage `json:"info"`
}

// mapErrno 把百度的错误码翻成驱动错误。
func mapErrno(n int, msg string) error {
	switch n {
	case -9, 31066:
		return driver.ErrNotFound
	case -8, 31061:
		return driver.ErrExists
	}
	return &cnbase.APIError{Code: strconv.Itoa(n), Msg: msg}
}

// call 调用 pan.baidu.com 上的接口。令牌失效时刷新后重试，频率超限和服务端错误时退避重试。
func (b *Baidu) call(ctx context.Context, method, uri string, q, form url.Values, out any) error {
	refreshed := false
	return cnbase.Retry(ctx, 5, func() error {
		if err := b.lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		tok := b.token()
		qq := url.Values{}
		for k, v := range q {
			qq[k] = v
		}
		qq.Set("access_token", tok)
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, b.api+uri+"?"+qq.Encode(), body)
		if err != nil {
			return cnbase.Permanent(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.Header.Set("User-Agent", "pan.baidu.com")
		status, _, data, err := cnbase.Do(b.http, req)
		if err != nil {
			return err
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		var br baseResp
		if err := json.Unmarshal(data, &br); err != nil {
			return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对（%d）", status))
		}
		switch br.Errno {
		case 0:
			if out != nil {
				if err := json.Unmarshal(data, out); err != nil {
					return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
				}
			}
			return nil
		case 111, -6:
			if refreshed {
				return cnbase.Permanent(mapErrno(br.Errno, br.Errmsg))
			}
			refreshed = true
			if err := b.refresh(ctx, tok); err != nil {
				return cnbase.Permanent(err)
			}
			return cnbase.RetryNow
		case 31034, 9013, 9019:
			// 请求太频繁，退避后重试。
			return mapErrno(br.Errno, br.Errmsg)
		case 12:
			// 批量操作失败：看第一项的具体原因。
			var items []struct {
				Errno int `json:"errno"`
			}
			if json.Unmarshal(br.Info, &items) == nil && len(items) > 0 && items[0].Errno != 0 {
				return cnbase.Permanent(mapErrno(items[0].Errno, br.Errmsg))
			}
		}
		return cnbase.Permanent(mapErrno(br.Errno, br.Errmsg))
	})
}

type file struct {
	FsID     int64  `json:"fs_id"`
	Path     string `json:"path"`
	Filename string `json:"server_filename"`
	Size     int64  `json:"size"`
	Isdir    int    `json:"isdir"`
	Mtime    int64  `json:"server_mtime"`
	Mtime2   int64  `json:"mtime"`
	Thumbs   struct {
		URL3 string `json:"url3"`
	} `json:"thumbs"`
}

func (f file) entry() driver.Entry {
	name := f.Filename
	if name == "" {
		name = path.Base(f.Path)
	}
	mt := f.Mtime
	if mt == 0 {
		mt = f.Mtime2
	}
	e := driver.Entry{Name: name, Size: f.Size, IsDir: f.Isdir == 1, ID: strconv.FormatInt(f.FsID, 10), Thumb: f.Thumbs.URL3}
	if mt > 0 {
		e.ModTime = time.Unix(mt, 0)
	}
	// 百度返回的 md5 不是文件内容的 MD5，不放进 Hashes。
	return e
}

// listDir 列出目录（每页 1000 项）。
func (b *Baidu) listDir(ctx context.Context, dir, _ string) ([]driver.Entry, error) {
	const limit = 1000
	var out []driver.Entry
	for start := 0; ; start += limit {
		var resp struct {
			List []file `json:"list"`
		}
		q := url.Values{
			"method": {"list"}, "dir": {b.abs(dir)}, "web": {"1"},
			"start": {strconv.Itoa(start)}, "limit": {strconv.Itoa(limit)},
		}
		if err := b.call(ctx, http.MethodGet, "/rest/2.0/xpan/file", q, nil, &resp); err != nil {
			return nil, err
		}
		for _, f := range resp.List {
			out = append(out, f.entry())
		}
		if len(resp.List) < limit {
			return out, nil
		}
	}
}

// List 列出目录。
func (b *Baidu) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	if _, err := b.tree.LookupDir(ctx, dir.Path); err != nil {
		return nil, err
	}
	return b.tree.List(ctx, dir.Path, "")
}

// Stat 取单个对象（来自最近一次列目录的结果）。
func (b *Baidu) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	return b.tree.Lookup(ctx, obj.Path)
}

// Open 取下载地址。地址要带特定的 User-Agent 才能访问，所以只能代理。
func (b *Baidu) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := b.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	var resp struct {
		List []struct {
			Dlink string `json:"dlink"`
		} `json:"list"`
	}
	q := url.Values{"method": {"filemetas"}, "fsids": {"[" + e.ID + "]"}, "dlink": {"1"}}
	if err := b.call(ctx, http.MethodGet, "/rest/2.0/xpan/multimedia", q, nil, &resp); err != nil {
		return nil, err
	}
	if len(resp.List) == 0 || resp.List[0].Dlink == "" {
		return nil, driver.ErrNotFound
	}
	// dlink 要加上访问令牌才能用；它会跳转到真正的下载地址。先解析出跳转目标，免得令牌出现在链接里。
	dl, err := url.Parse(resp.List[0].Dlink)
	if err != nil {
		return nil, errors.New("网盘返回的下载地址不对")
	}
	q2 := dl.Query()
	q2.Set("access_token", b.token())
	dl.RawQuery = q2.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, dl.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", b.cfg.UserAgent)
	status, h, _, err := cnbase.Do(cnbase.NoRedirect(b.http), req)
	if err != nil {
		return nil, err
	}
	loc := h.Get("Location")
	if status < 300 || status >= 400 || loc == "" {
		return nil, fmt.Errorf("取下载地址失败（%d）", status)
	}
	if u, err := dl.Parse(loc); err == nil {
		loc = u.String()
	}
	return &driver.Link{
		URL:     loc,
		Header:  http.Header{"User-Agent": {b.cfg.UserAgent}},
		Expires: time.Now().Add(30 * time.Minute),
		Size:    e.Size, ModTime: e.ModTime,
	}, nil
}

func (b *Baidu) exists(ctx context.Context, p string) (bool, error) {
	_, err := b.tree.Lookup(ctx, p)
	if errors.Is(err, driver.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Mkdir 新建目录。
func (b *Baidu) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cnbase.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	if _, err := b.tree.LookupDir(ctx, parent.Path); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cnbase.Clean(parent.Path), name)
	if ok, err := b.exists(ctx, p); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	var f file
	form := url.Values{"path": {b.abs(p)}, "isdir": {"1"}, "rtype": {"0"}}
	if err := b.call(ctx, http.MethodPost, "/rest/2.0/xpan/file", url.Values{"method": {"create"}}, form, &f); err != nil {
		return driver.Entry{}, err
	}
	e := f.entry()
	e.Name, e.IsDir = name, true
	if e.ModTime.IsZero() {
		e.ModTime = time.Now()
	}
	b.tree.Put(p, e)
	return e, nil
}

// manage 调用文件管理接口（同步执行，重名时失败）。
func (b *Baidu) manage(ctx context.Context, opera string, list any) error {
	data, _ := json.Marshal(list)
	form := url.Values{"async": {"0"}, "filelist": {string(data)}, "ondup": {"fail"}}
	return b.call(ctx, http.MethodPost, "/rest/2.0/xpan/file", url.Values{"method": {"filemanager"}, "opera": {opera}}, form, nil)
}

// Rename 在原目录内改名。
func (b *Baidu) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cnbase.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	if cnbase.IsRoot(obj.Path) {
		return driver.Entry{}, cnbase.ErrRoot
	}
	e, err := b.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	np := path.Join(path.Dir(cnbase.Clean(obj.Path)), newName)
	if ok, err := b.exists(ctx, np); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	if err := b.manage(ctx, "rename", []map[string]string{{"path": b.abs(obj.Path), "newname": newName}}); err != nil {
		return driver.Entry{}, err
	}
	e.Name = newName
	b.tree.Drop(obj.Path)
	b.tree.Put(np, e)
	return e, nil
}

// Move 移动到另一个目录。
func (b *Baidu) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return b.transfer(ctx, obj, dstDir, "move")
}

// Copy 复制到另一个目录。
func (b *Baidu) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return b.transfer(ctx, obj, dstDir, "copy")
}

func (b *Baidu) transfer(ctx context.Context, obj, dstDir driver.Ref, opera string) (driver.Entry, error) {
	if cnbase.IsRoot(obj.Path) {
		return driver.Entry{}, cnbase.ErrRoot
	}
	e, err := b.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if _, err := b.tree.LookupDir(ctx, dstDir.Path); err != nil {
		return driver.Entry{}, err
	}
	np := path.Join(cnbase.Clean(dstDir.Path), e.Name)
	if ok, err := b.exists(ctx, np); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	list := []map[string]string{{"path": b.abs(obj.Path), "dest": b.abs(dstDir.Path), "newname": e.Name}}
	if err := b.manage(ctx, opera, list); err != nil {
		return driver.Entry{}, err
	}
	ne := e
	ne.ModTime = time.Now()
	if opera == "move" {
		b.tree.Drop(obj.Path)
		b.tree.Put(np, ne)
	} else {
		// 复制出来的对象有新的 fs_id，下次用到时重新列目录取得。
		b.tree.Drop(np)
		ne.ID = ""
	}
	return ne, nil
}

// Remove 删除文件或目录（进入网盘的回收站）。
func (b *Baidu) Remove(ctx context.Context, obj driver.Ref) error {
	if cnbase.IsRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	if _, err := b.tree.Lookup(ctx, obj.Path); err != nil {
		return err
	}
	if err := b.manage(ctx, "delete", []string{b.abs(obj.Path)}); err != nil {
		return err
	}
	b.tree.Drop(obj.Path)
	return nil
}

// Space 报告容量。
func (b *Baidu) Space(ctx context.Context) (int64, int64, error) {
	var resp struct {
		Total int64 `json:"total"`
		Used  int64 `json:"used"`
	}
	if err := b.call(ctx, http.MethodGet, "/api/quota", url.Values{"checkfree": {"1"}}, nil, &resp); err != nil {
		return 0, 0, err
	}
	return resp.Used, resp.Total, nil
}

// sliceSize 按会员类型决定分片大小：普通用户 4MB，会员 16MB，超级会员 32MB。
func (b *Baidu) sliceSize() int64 {
	if b.sliceSz > 0 {
		return b.sliceSz
	}
	switch b.vip {
	case 1:
		return 16 << 20
	case 2:
		return 32 << 20
	}
	return 4 << 20
}

type precreateResp struct {
	ReturnType int    `json:"return_type"`
	UploadID   string `json:"uploadid"`
	BlockList  []int  `json:"block_list"`
	Info       file   `json:"info"`
}

// Put 上传文件：先落盘算出整体和各分片的 MD5，precreate（命中时秒传），再并发上传缺的分片，最后 create。
func (b *Baidu) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cnbase.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	if up.Size == 0 {
		return driver.Entry{}, errors.New("百度网盘不能上传空文件")
	}
	if _, err := b.tree.LookupDir(ctx, dir.Path); err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cnbase.Clean(dir.Path), up.Name)
	old, err := b.tree.Lookup(ctx, p)
	had := err == nil
	if err != nil && !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	if had && (!up.Overwrite || old.IsDir) {
		return driver.Entry{}, driver.ErrExists
	}
	ss := b.sliceSize()
	sp, err := cnbase.NewSpool(ctx, up.Reader, up.Size, ss)
	if err != nil {
		return driver.Entry{}, err
	}
	defer sp.Close()
	if sp.Size == 0 {
		return driver.Entry{}, errors.New("百度网盘不能上传空文件")
	}
	sliceMD5, err := sp.HashRange(md5.New(), 0, min(256<<10, sp.Size))
	if err != nil {
		return driver.Entry{}, err
	}
	blocks, _ := json.Marshal(sp.Blocks)
	rtype := "0"
	if had {
		rtype = "3" // 覆盖
	}
	abs := b.abs(p)
	mtime := up.ModTime
	if mtime.IsZero() {
		mtime = time.Now()
	}
	ts := strconv.FormatInt(mtime.Unix(), 10)
	form := url.Values{
		"path": {abs}, "size": {strconv.FormatInt(sp.Size, 10)}, "isdir": {"0"}, "autoinit": {"1"},
		"rtype": {rtype}, "block_list": {string(blocks)}, "content-md5": {sp.MD5}, "slice-md5": {sliceMD5},
		"local_mtime": {ts}, "local_ctime": {ts},
	}
	var pre precreateResp
	if err := b.call(ctx, http.MethodPost, "/rest/2.0/xpan/file", url.Values{"method": {"precreate"}}, form, &pre); err != nil {
		return driver.Entry{}, err
	}
	var f file
	if pre.ReturnType == 2 {
		f = pre.Info
	} else {
		todo := pre.BlockList
		if len(todo) == 0 {
			for i := range sp.Blocks {
				todo = append(todo, i)
			}
		}
		server := b.uploadServer(ctx, abs, pre.UploadID)
		err = cnbase.RunParts(ctx, cnbase.Concurrency(b.env), len(todo), func(ctx context.Context, i int) error {
			seq := todo[i]
			if seq < 0 || seq >= len(sp.Blocks) {
				return cnbase.Permanent(errors.New("网盘要求的分片序号不对"))
			}
			return cnbase.Retry(ctx, 3, func() error {
				return b.uploadSlice(ctx, server, abs, pre.UploadID, seq, sp.Section(int64(seq)*ss, ss))
			})
		})
		if err != nil {
			return driver.Entry{}, err
		}
		form := url.Values{
			"path": {abs}, "size": {strconv.FormatInt(sp.Size, 10)}, "isdir": {"0"}, "rtype": {rtype},
			"uploadid": {pre.UploadID}, "block_list": {string(blocks)}, "local_mtime": {ts}, "local_ctime": {ts},
		}
		if err := b.call(ctx, http.MethodPost, "/rest/2.0/xpan/file", url.Values{"method": {"create"}}, form, &f); err != nil {
			return driver.Entry{}, err
		}
	}
	e := f.entry()
	e.Name, e.IsDir = up.Name, false
	if f.Path != "" {
		e.Name = path.Base(f.Path)
	}
	if e.Size == 0 {
		e.Size = sp.Size
	}
	// 百度返回的时间是服务器当前时间，实际保存的是上传时给的时间。
	e.ModTime = mtime
	b.tree.Put(path.Join(cnbase.Clean(dir.Path), e.Name), e)
	return e, nil
}

// uploadServer 查询这次上传应该用的服务器，查不到时用默认地址。
func (b *Baidu) uploadServer(ctx context.Context, abs, uploadID string) string {
	q := url.Values{"method": {"locateupload"}, "appid": {"250528"}, "path": {abs}, "uploadid": {uploadID}, "upload_version": {"2.0"}}
	q.Set("access_token", b.token())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.pcs+"/rest/2.0/pcs/file?"+q.Encode(), nil)
	if err != nil {
		return b.pcs
	}
	status, _, data, err := cnbase.Do(b.http, req)
	if err != nil || status != http.StatusOK {
		return b.pcs
	}
	var resp struct {
		Servers []struct {
			Server string `json:"server"`
		} `json:"servers"`
	}
	if json.Unmarshal(data, &resp) != nil {
		return b.pcs
	}
	for _, s := range resp.Servers {
		if u, err := url.Parse(s.Server); err == nil && u.Scheme == "https" && u.Host != "" {
			return strings.TrimSuffix(s.Server, "/")
		}
	}
	return b.pcs
}

// uploadSlice 上传一个分片（multipart 表单，字段名 file）。
func (b *Baidu) uploadSlice(ctx context.Context, server, abs, uploadID string, seq int, sec *io.SectionReader) error {
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	if _, err := mw.CreateFormFile("file", "blob"); err != nil {
		return cnbase.Permanent(err)
	}
	hl := head.Len()
	if err := mw.Close(); err != nil {
		return cnbase.Permanent(err)
	}
	all := head.Bytes()
	body := io.MultiReader(bytes.NewReader(all[:hl]), io.NewSectionReader(sec, 0, sec.Size()), bytes.NewReader(all[hl:]))
	q := url.Values{
		"method": {"upload"}, "type": {"tmpfile"}, "path": {abs}, "uploadid": {uploadID},
		"partseq": {strconv.Itoa(seq)}, "access_token": {b.token()},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/rest/2.0/pcs/superfile2?"+q.Encode(), body)
	if err != nil {
		return cnbase.Permanent(err)
	}
	req.ContentLength = int64(len(all)) + sec.Size()
	req.Header.Set("Content-Type", mw.FormDataContentType())
	status, _, data, err := cnbase.Do(b.http, req)
	if err != nil {
		return err
	}
	var resp struct {
		Errno     int    `json:"errno"`
		ErrorCode int    `json:"error_code"`
		ErrorMsg  string `json:"error_msg"`
		MD5       string `json:"md5"`
	}
	_ = json.Unmarshal(data, &resp)
	if status != http.StatusOK || resp.Errno != 0 || resp.ErrorCode != 0 {
		code := resp.ErrorCode
		if code == 0 {
			code = resp.Errno
		}
		if code == 0 {
			code = status
		}
		return &cnbase.APIError{Code: strconv.Itoa(code), Msg: resp.ErrorMsg}
	}
	return nil
}
