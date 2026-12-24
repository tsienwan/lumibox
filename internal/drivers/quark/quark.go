// Package quark 是夸克网盘网页版接口的驱动，用浏览器里复制的 Cookie 登录。
// Cookie 只发给夸克官方的接口和它返回的上传、下载地址，不经过任何第三方中转服务；
// 服务器在响应里续期的 Cookie（例如 __puus）会合并后写回凭据库。存储加载后在后台定时访问一次夸克（保活），
// 长时间没人用时 Cookie 也会一直续着。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/quark_uc：接口地址、请求参数、
// 预上传 → 提交哈希（秒传）→ 逐片向网盘要签名后直传对象存储 → 提交分片列表 → 完成 的上传流程。
package quark

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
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

// Config 是夸克网盘网页版的配置。
type Config struct {
	Cookie string `json:"cookie" label:"Cookie" secret:"true" required:"true" type:"text" help:"用电脑浏览器登录 https://pan.quark.cn 后按 F12 打开开发者工具，切到“网络（Network）”面板并刷新页面，点开任意一个发往 drive.quark.cn 的请求，在“请求标头（Request Headers）”里把 Cookie 一行的值整段复制过来。退出网页登录会让它失效；程序会自动保存网盘续期后的 Cookie，并且每半小时在后台访问一次夸克，长时间不用也会一直续着"`
	RootID string `json:"root_id" label:"根目录 ID" default:"0" help:"只显示这个文件夹里的内容：网页版打开文件夹后地址里 # 后面最后一段的 ID；0 表示整个网盘"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "quark", Name: "夸克网盘", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		// 下载地址要带上 Cookie 和网盘客户端的 User-Agent，只能由服务器代理。
		ProxyOnly: true,
		IDBased:   true,
		New:       func() driver.Driver { return &Quark{} },
	})
}

const (
	defaultAPI = "https://drive.quark.cn/1/clouddrive"
	referer    = "https://pan.quark.cn"
	// userAgent 是夸克电脑客户端的 User-Agent；下载地址只认这一类客户端。
	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) quark-cloud-drive/2.5.20 Chrome/100.0.4896.160 Electron/18.3.5.4-b478491100 Safari/537.36 Channel/pckk_other_ch" // hygiene:allow（版本号，不是 IP）
	// ossUA 是对象存储签名里固定的 x-oss-user-agent。
	ossUA = "aliyun-sdk-js/6.6.1 Chrome 98.0.4758.80 on Windows 10 64-bit"
)

// Quark 是夸克网盘网页版驱动。
type Quark struct {
	cfg  Config
	env  driver.Env
	http *http.Client
	api  string // 接口地址；测试时指向假服务端
	tree *cnbase.Tree
	lim  *cnbase.Limiter
	poll time.Duration // 查询异步任务的间隔
	page int           // 列目录时每页的条数；测试时改小以验证翻页
	// alive 是后台保活的间隔；测试时改小。
	alive time.Duration
	stop  chan struct{}
	once  sync.Once

	mu      sync.Mutex // 保护 cookie 和 expired
	cookie  string
	expired bool // 最近一次请求发现 Cookie 已失效
}

// Init 读取配置并确认 Cookie 有效。
func (d *Quark) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	d.env, d.http = env, env.HTTP()
	if d.api == "" {
		d.api = defaultAPI
	}
	d.cookie = strings.TrimSpace(d.cfg.Cookie)
	if d.cookie == "" {
		return errors.New("请填写 Cookie")
	}
	if strings.ContainsAny(d.cookie, "\r\n") {
		return errors.New("Cookie 里不能有换行，请只复制 Cookie 这一行的值")
	}
	if d.cfg.RootID == "" {
		d.cfg.RootID = "0"
	}
	if d.lim == nil {
		d.lim = cnbase.NewLimiter(5)
	}
	if d.poll == 0 {
		d.poll = 500 * time.Millisecond
	}
	if d.page == 0 {
		d.page = 100
	}
	if err := d.call(ctx, http.MethodGet, "/config", nil, nil, nil); err != nil {
		return fmt.Errorf("读取账号信息失败：%w", err)
	}
	d.tree = cnbase.NewTree(d.cfg.RootID, d.listDir)
	if d.alive == 0 {
		d.alive = keepAlive
	}
	d.stop = make(chan struct{})
	go d.keepAlive()
	return nil
}

// keepAlive 是后台保活的默认间隔。夸克网页登录里有的 Cookie（例如 __puus）有效期很短，平时靠每次请求的响应续期；
// 存储长时间没人用时就没有请求，过期后可能要重新复制。定时访问一次就能一直续着。
const keepAlive = 30 * time.Minute

// keepAlive 定时访问一次夸克，让服务器续期 Cookie（call 会把续期后的 Cookie 写回）。失效时存储显示为出错，但不停止：
// 用户重新填 Cookie 会重建这个存储。
func (d *Quark) keepAlive() {
	t := time.NewTicker(d.alive)
	defer t.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := d.call(ctx, http.MethodGet, "/config", nil, nil, nil)
			cancel()
			if err != nil && !errors.Is(err, errExpired) { // 失效由 track 记日志和提醒
				d.env.Logger().Info("夸克网盘保活失败，稍后再试", "err", err)
			}
		}
	}
}

// Close 停止后台保活。
func (d *Quark) Close() error {
	d.once.Do(func() {
		if d.stop != nil {
			close(d.stop)
		}
	})
	return nil
}

func (d *Quark) getCookie() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cookie
}

// mergeCookie 把服务器下发的 Set-Cookie 合并进原来的 Cookie 字符串，保持原有顺序；返回是否有变化。
func mergeCookie(old string, set []*http.Cookie) (string, bool) {
	type kv struct{ k, v string }
	var pairs []kv
	for _, p := range strings.Split(old, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k, v, _ := strings.Cut(p, "=")
		pairs = append(pairs, kv{strings.TrimSpace(k), v})
	}
	changed := false
	for _, c := range set {
		if c.Name == "" || c.Value == "" || c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(time.Now())) {
			continue
		}
		found := false
		for i := range pairs {
			if pairs[i].k == c.Name {
				found = true
				if pairs[i].v != c.Value {
					pairs[i].v, changed = c.Value, true
				}
				break
			}
		}
		if !found {
			pairs, changed = append(pairs, kv{c.Name, c.Value}), true
		}
	}
	if !changed {
		return old, false
	}
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "; "), true
}

// absorb 合并响应里续期的 Cookie 并写回凭据库。
func (d *Quark) absorb(h http.Header) {
	set := (&http.Response{Header: h}).Cookies()
	if len(set) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	merged, changed := mergeCookie(d.cookie, set)
	if !changed {
		return
	}
	d.cookie = merged
	if err := cnbase.SaveSecret(d.env, "cookie", merged); err != nil {
		d.env.Logger().Warn("续期后的 Cookie 没有保存，重启后可能要重新复制", "err", err)
	}
}

type baseResp struct {
	Status  cnbase.Num `json:"status"`
	Code    cnbase.Num `json:"code"`
	Message string     `json:"message"`
}

// errExpired 是 Cookie 失效时的错误。
var errExpired = errors.New("Cookie 已失效，请重新从浏览器复制")

// call 调用接口。q 是额外的查询参数，body 不为空时作为 JSON 请求体，成功时把整个响应解析到 out。
func (d *Quark) call(ctx context.Context, method, uri string, q url.Values, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	err := cnbase.Retry(ctx, 5, func() error {
		if err := d.lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		qq := url.Values{"pr": {"ucpro"}, "fr": {"pc"}}
		for k, v := range q {
			qq[k] = v
		}
		var rd io.Reader
		if data != nil {
			rd = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, d.api+uri+"?"+qq.Encode(), rd)
		if err != nil {
			return cnbase.Permanent(err)
		}
		if data != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Cookie", d.getCookie())
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("Referer", referer)
		req.Header.Set("User-Agent", userAgent)
		status, h, b, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		d.absorb(h)
		var r baseResp
		jerr := json.Unmarshal(b, &r)
		if status == http.StatusTooManyRequests || (status >= 500 && r.Code == 0) {
			return &cnbase.APIError{Code: strconv.Itoa(status), Msg: r.Message}
		}
		if jerr != nil {
			return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对（%d）", status))
		}
		if r.Code == 0 && r.Status < 400 && status < 400 {
			if out != nil {
				if err := json.Unmarshal(b, out); err != nil {
					return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
				}
			}
			return nil
		}
		if status == http.StatusUnauthorized || r.Code == 31001 || r.Status == 401 {
			return cnbase.Permanent(errExpired)
		}
		return mapErr(status, &cnbase.APIError{Code: strconv.Itoa(int(r.Code)), Msg: r.Message})
	})
	d.track(err)
	return err
}

// track 按请求结果记下 Cookie 是否失效：失效时存储显示为出错并提醒管理员，之后有请求成功就恢复。
func (d *Quark) track(err error) {
	expired := errors.Is(err, errExpired)
	if err != nil && !expired {
		return // 网络、限流之类的错误说明不了 Cookie 的状态
	}
	d.mu.Lock()
	was := d.expired
	d.expired = expired
	d.mu.Unlock()
	if expired && !was {
		d.env.Logger().Warn("夸克网盘的 Cookie 已失效，请重新从浏览器复制")
	} else if !expired && was {
		d.env.Logger().Info("夸克网盘的 Cookie 恢复可用")
	}
}

// Health 报告 Cookie 是否已失效。
func (d *Quark) Health() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.expired {
		return errExpired
	}
	return nil
}

// mapErr 把业务错误映射成 driver 的错误。夸克的错误码没有公开文档，按状态码和错误信息判断。
func mapErr(status int, e *cnbase.APIError) error {
	msg := strings.ToLower(e.Msg)
	switch {
	case status == http.StatusNotFound || strings.Contains(msg, "not exist") || strings.Contains(msg, "not found") || strings.Contains(msg, "不存在"):
		return driver.ErrNotFound
	case strings.Contains(msg, "同名冲突") || strings.Contains(msg, "already exist") || strings.Contains(msg, "已存在"):
		return driver.ErrExists
	}
	return cnbase.Permanent(e)
}

type file struct {
	Fid       string `json:"fid"`
	FileName  string `json:"file_name"`
	Size      int64  `json:"size"`
	File      bool   `json:"file"`
	Thumbnail string `json:"thumbnail"`
	UpdatedAt int64  `json:"updated_at"`
}

func (f file) entry() driver.Entry {
	e := driver.Entry{Name: html.UnescapeString(f.FileName), Size: f.Size, IsDir: !f.File, ID: f.Fid, Thumb: f.Thumbnail}
	if f.UpdatedAt > 0 {
		e.ModTime = time.UnixMilli(f.UpdatedAt)
	}
	if e.IsDir {
		e.Size = 0
	}
	return e
}

// listDir 列出目录的全部内容（按页码翻页）。
func (d *Quark) listDir(ctx context.Context, _ string, id string) ([]driver.Entry, error) {
	var out []driver.Entry
	for page := 1; ; page++ {
		var resp struct {
			Data struct {
				List []file `json:"list"`
			} `json:"data"`
			Metadata struct {
				Total int `json:"_total"`
			} `json:"metadata"`
		}
		q := url.Values{
			"pdir_fid": {id}, "_page": {strconv.Itoa(page)}, "_size": {strconv.Itoa(d.page)}, "_fetch_total": {"1"},
			"fetch_all_file": {"1"}, "fetch_risk_file_name": {"1"}, "_sort": {"file_type:asc,file_name:asc"},
		}
		if err := d.call(ctx, http.MethodGet, "/file/sort", q, nil, &resp); err != nil {
			return nil, err
		}
		for _, f := range resp.Data.List {
			out = append(out, f.entry())
		}
		if len(resp.Data.List) == 0 || page*d.page >= resp.Metadata.Total {
			return out, nil
		}
	}
}

// List 列出目录。
func (d *Quark) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	e, err := d.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return nil, err
	}
	return d.tree.List(ctx, dir.Path, e.ID)
}

// Stat 取单个对象（来自最近一次列目录的结果）。
func (d *Quark) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	return d.tree.Lookup(ctx, obj.Path)
}

// Open 取下载地址。下载时必须带上 Cookie、Referer 和客户端的 User-Agent，所以只能由服务器代理。
func (d *Quark) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := d.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	var resp struct {
		Data []struct {
			DownloadURL string `json:"download_url"`
		} `json:"data"`
	}
	if err := d.call(ctx, http.MethodPost, "/file/download", nil, map[string]any{"fids": []string{e.ID}}, &resp); err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			d.tree.Drop(f.Path)
		}
		return nil, err
	}
	if len(resp.Data) == 0 || resp.Data[0].DownloadURL == "" {
		return nil, errors.New("网盘没有返回下载地址")
	}
	h := http.Header{}
	h.Set("Cookie", d.getCookie())
	h.Set("Referer", referer)
	h.Set("User-Agent", userAgent)
	return &driver.Link{URL: resp.Data[0].DownloadURL, Header: h, Expires: time.Now().Add(10 * time.Minute), Size: e.Size, ModTime: e.ModTime}, nil
}

func (d *Quark) exists(ctx context.Context, p string) (driver.Entry, bool, error) {
	e, err := d.tree.Lookup(ctx, p)
	if errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, false, nil
	}
	return e, err == nil, err
}

// Mkdir 新建目录。
func (d *Quark) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cnbase.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	pd, err := d.tree.LookupDir(ctx, parent.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cnbase.Clean(parent.Path), name)
	if _, ok, err := d.exists(ctx, p); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	var resp struct {
		Data struct {
			Fid string `json:"fid"`
		} `json:"data"`
	}
	err = d.call(ctx, http.MethodPost, "/file", nil, map[string]any{"dir_init_lock": false, "dir_path": "", "file_name": name, "pdir_fid": pd.ID}, &resp)
	if err != nil {
		return driver.Entry{}, err
	}
	if resp.Data.Fid == "" {
		d.tree.Drop(p)
		return d.tree.Lookup(ctx, p)
	}
	e := driver.Entry{Name: name, IsDir: true, ID: resp.Data.Fid, ModTime: time.Now()}
	d.tree.Put(p, e)
	return e, nil
}

// Rename 在原目录内改名。
func (d *Quark) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cnbase.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	if cnbase.IsRoot(obj.Path) {
		return driver.Entry{}, cnbase.ErrRoot
	}
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	np := path.Join(path.Dir(cnbase.Clean(obj.Path)), newName)
	if _, ok, err := d.exists(ctx, np); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	if err := d.renameID(ctx, e.ID, newName); err != nil {
		return driver.Entry{}, err
	}
	e.Name = newName
	d.tree.Drop(obj.Path)
	d.tree.Put(np, e)
	return e, nil
}

func (d *Quark) renameID(ctx context.Context, id, name string) error {
	return d.call(ctx, http.MethodPost, "/file/rename", nil, map[string]any{"fid": id, "file_name": name}, nil)
}

type taskResp struct {
	Data struct {
		TaskID string `json:"task_id"`
		Finish bool   `json:"finish"`
		Status int    `json:"status"`
	} `json:"data"`
}

// runTask 调用会产生异步任务的接口（移动、删除），并等任务完成。
func (d *Quark) runTask(ctx context.Context, uri string, body map[string]any) error {
	var r taskResp
	if err := d.call(ctx, http.MethodPost, uri, nil, body, &r); err != nil {
		return err
	}
	if r.Data.Finish || r.Data.TaskID == "" {
		return nil
	}
	for i := 0; i < 120; i++ {
		var t taskResp
		q := url.Values{"task_id": {r.Data.TaskID}, "retry_index": {strconv.Itoa(i)}}
		if err := d.call(ctx, http.MethodGet, "/task", q, nil, &t); err != nil {
			return err
		}
		if t.Data.Status == 2 {
			return nil
		}
		if err := cnbase.Sleep(ctx, d.poll); err != nil {
			return err
		}
	}
	return errors.New("网盘的任务迟迟没有完成")
}

// Move 移动到另一个目录。
func (d *Quark) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	if cnbase.IsRoot(obj.Path) {
		return driver.Entry{}, cnbase.ErrRoot
	}
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	dd, err := d.tree.LookupDir(ctx, dstDir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	np := path.Join(cnbase.Clean(dstDir.Path), e.Name)
	if _, ok, err := d.exists(ctx, np); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	err = d.runTask(ctx, "/file/move", map[string]any{"action_type": 1, "exclude_fids": []string{}, "filelist": []string{e.ID}, "to_pdir_fid": dd.ID})
	if err != nil {
		return driver.Entry{}, err
	}
	d.tree.Drop(obj.Path)
	d.tree.Put(np, e)
	return e, nil
}

// Remove 删除文件或目录（进入网盘的回收站）。
func (d *Quark) Remove(ctx context.Context, obj driver.Ref) error {
	if cnbase.IsRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return err
	}
	if err := d.removeID(ctx, e.ID); err != nil {
		return err
	}
	d.tree.Drop(obj.Path)
	return nil
}

func (d *Quark) removeID(ctx context.Context, id string) error {
	return d.runTask(ctx, "/file/delete", map[string]any{"action_type": 1, "exclude_fids": []string{}, "filelist": []string{id}})
}

// Space 报告容量。
func (d *Quark) Space(ctx context.Context) (int64, int64, error) {
	var resp struct {
		Data struct {
			TotalCapacity int64 `json:"total_capacity"`
			UseCapacity   int64 `json:"use_capacity"`
		} `json:"data"`
	}
	q := url.Values{"fetch_subscribe": {"false"}, "_ch": {"home"}, "fetch_identity": {"false"}}
	if err := d.call(ctx, http.MethodGet, "/member", q, nil, &resp); err != nil {
		return 0, 0, err
	}
	return resp.Data.UseCapacity, resp.Data.TotalCapacity, nil
}

type preResp struct {
	Data struct {
		TaskID    string `json:"task_id"`
		Finish    bool   `json:"finish"`
		UploadID  string `json:"upload_id"`
		ObjKey    string `json:"obj_key"`
		UploadURL string `json:"upload_url"`
		Fid       string `json:"fid"`
		Bucket    string `json:"bucket"`
		Callback  struct {
			CallbackURL  string `json:"callbackUrl"`
			CallbackBody string `json:"callbackBody"`
		} `json:"callback"`
		AuthInfo string `json:"auth_info"`
	} `json:"data"`
	Metadata struct {
		PartSize int64 `json:"part_size"`
	} `json:"metadata"`
}

// tempName 是覆盖上传时先用的临时名字：传完再删旧文件、改回原名，上传失败时旧文件还在。
func tempName() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return ".lumibox-upload-" + hex.EncodeToString(b[:])
}

// Put 上传文件：先落盘算 MD5 和 SHA-1；预上传后提交哈希（命中时秒传），否则逐片上传到对象存储。
func (d *Quark) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cnbase.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	pd, err := d.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	dirPath := cnbase.Clean(dir.Path)
	p := path.Join(dirPath, up.Name)
	old, had, err := d.exists(ctx, p)
	if err != nil {
		return driver.Entry{}, err
	}
	if had && (!up.Overwrite || old.IsDir) {
		return driver.Entry{}, driver.ErrExists
	}
	sp, err := cnbase.NewSpool(ctx, up.Reader, up.Size, 0)
	if err != nil {
		return driver.Entry{}, err
	}
	defer sp.Close()
	name := up.Name
	if had {
		name = tempName()
	}
	fid, err := d.upload(ctx, pd.ID, name, sp, up.ModTime)
	if err != nil {
		return driver.Entry{}, err
	}
	if fid == "" {
		d.tree.Drop(path.Join(dirPath, name))
		e, err := d.tree.Lookup(ctx, path.Join(dirPath, name))
		if err != nil {
			return driver.Entry{}, fmt.Errorf("上传后找不到文件：%w", err)
		}
		fid = e.ID
	}
	if had {
		// 取消了也要换完：停在删掉旧文件和改名之间的话，文件就只剩临时名字了。
		ctx, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer done()
		if err := d.removeID(ctx, old.ID); err != nil {
			_ = d.removeID(ctx, fid)
			return driver.Entry{}, err
		}
		d.tree.Drop(p)
		if err := d.renameID(ctx, fid, up.Name); err != nil {
			return driver.Entry{}, err
		}
	}
	e := driver.Entry{Name: up.Name, Size: sp.Size, ModTime: time.Now(), ID: fid, Hashes: map[string]string{"md5": sp.MD5, "sha1": sp.SHA1}}
	d.tree.Put(p, e)
	return e, nil
}

// upload 执行一次完整的上传，返回文件 ID（网盘没有给出时为空）。
func (d *Quark) upload(ctx context.Context, parentID, name string, sp *cnbase.Spool, mtime time.Time) (string, error) {
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	lm := time.Now().UnixMilli()
	if !mtime.IsZero() {
		lm = mtime.UnixMilli()
	}
	var pre preResp
	err := d.call(ctx, http.MethodPost, "/file/upload/pre", nil, map[string]any{
		"ccp_hash_update": true, "dir_name": "", "file_name": name, "format_type": ctype,
		"l_created_at": lm, "l_updated_at": lm, "pdir_fid": parentID, "size": sp.Size,
	}, &pre)
	if err != nil {
		return "", err
	}
	if pre.Data.Finish {
		return pre.Data.Fid, nil
	}
	if pre.Data.TaskID == "" {
		return "", errors.New("网盘没有返回上传信息")
	}
	var hr struct {
		Data struct {
			Finish bool   `json:"finish"`
			Fid    string `json:"fid"`
		} `json:"data"`
	}
	err = d.call(ctx, http.MethodPost, "/file/update/hash", nil, map[string]any{"md5": sp.MD5, "sha1": sp.SHA1, "task_id": pre.Data.TaskID}, &hr)
	if err != nil {
		return "", err
	}
	if hr.Data.Finish {
		if hr.Data.Fid != "" {
			return hr.Data.Fid, nil
		}
		return pre.Data.Fid, nil
	}
	ps := pre.Metadata.PartSize
	if ps <= 0 || pre.Data.UploadID == "" || pre.Data.Bucket == "" || pre.Data.ObjKey == "" {
		return "", errors.New("网盘没有返回上传信息")
	}
	base, err := ossURL(pre.Data.UploadURL, pre.Data.Bucket, pre.Data.ObjKey)
	if err != nil {
		return "", err
	}
	n := cnbase.PartCount(sp.Size, ps)
	etags := make([]string, n)
	err = cnbase.RunParts(ctx, cnbase.Concurrency(d.env), n, func(ctx context.Context, i int) error {
		off := int64(i) * ps
		ln := min(ps, sp.Size-off)
		return cnbase.Retry(ctx, 3, func() error {
			etag, err := d.putPart(ctx, &pre, base, ctype, i+1, sp.Section(off, ln), ln)
			etags[i] = etag
			return err
		})
	})
	if err != nil {
		return "", err
	}
	if err := cnbase.Retry(ctx, 3, func() error { return d.commit(ctx, &pre, base, etags) }); err != nil {
		return "", err
	}
	var fin struct {
		Data struct {
			Fid string `json:"fid"`
		} `json:"data"`
	}
	if err := d.call(ctx, http.MethodPost, "/file/upload/finish", nil, map[string]any{"obj_key": pre.Data.ObjKey, "task_id": pre.Data.TaskID}, &fin); err != nil {
		return "", err
	}
	if fin.Data.Fid != "" {
		return fin.Data.Fid, nil
	}
	return pre.Data.Fid, nil
}

// ossURL 返回对象的地址。网盘给的上传地址是域名时用虚拟主机风格（https://桶.域名/对象），
// 是 IP（例如测试用的本地服务）时用路径风格。
func ossURL(uploadURL, bucket, key string) (string, error) {
	ep := uploadURL
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return "", errors.New("网盘返回的上传地址不对")
	}
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	k := strings.Join(segs, "/")
	if net.ParseIP(u.Hostname()) != nil {
		return u.Scheme + "://" + u.Host + "/" + bucket + "/" + k, nil
	}
	return "https://" + bucket + "." + u.Host + "/" + k, nil
}

// auth 请网盘为一次对象存储请求签名。meta 是待签名的字符串。
func (d *Quark) auth(ctx context.Context, pre *preResp, meta string) (string, error) {
	var resp struct {
		Data struct {
			AuthKey string `json:"auth_key"`
		} `json:"data"`
	}
	if err := d.call(ctx, http.MethodPost, "/file/upload/auth", nil, map[string]any{"auth_info": pre.Data.AuthInfo, "auth_meta": meta, "task_id": pre.Data.TaskID}, &resp); err != nil {
		return "", err
	}
	if resp.Data.AuthKey == "" {
		return "", cnbase.Permanent(errors.New("网盘没有返回上传凭据"))
	}
	return resp.Data.AuthKey, nil
}

func ossDo(c *http.Client, req *http.Request) (http.Header, error) {
	status, h, b, err := cnbase.Do(c, req)
	if err != nil {
		return nil, err
	}
	if status == http.StatusOK {
		return h, nil
	}
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	_ = xml.Unmarshal(b, &e)
	apiErr := &cnbase.APIError{Code: e.Code, Msg: e.Message}
	if apiErr.Code == "" {
		apiErr.Code = strconv.Itoa(status)
	}
	if status >= 500 || status == http.StatusTooManyRequests || status == http.StatusForbidden {
		// 403 多半是签名过期，重新签名后重试。
		return nil, apiErr
	}
	return nil, cnbase.Permanent(apiErr)
}

// putPart 上传一个分片，返回 ETag。
func (d *Quark) putPart(ctx context.Context, pre *preResp, base, ctype string, no int, body io.Reader, size int64) (string, error) {
	date := time.Now().UTC().Format(http.TimeFormat)
	sub := "partNumber=" + strconv.Itoa(no) + "&uploadId=" + pre.Data.UploadID
	meta := "PUT\n\n" + ctype + "\n" + date + "\nx-oss-date:" + date + "\nx-oss-user-agent:" + ossUA +
		"\n/" + pre.Data.Bucket + "/" + pre.Data.ObjKey + "?" + sub
	key, err := d.auth(ctx, pre, meta)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"?partNumber="+strconv.Itoa(no)+"&uploadId="+url.QueryEscape(pre.Data.UploadID), body)
	if err != nil {
		return "", cnbase.Permanent(err)
	}
	req.ContentLength = size
	req.Header.Set("Authorization", key)
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("Referer", referer+"/")
	req.Header.Set("x-oss-date", date)
	req.Header.Set("x-oss-user-agent", ossUA)
	h, err := ossDo(d.http, req)
	if err != nil {
		return "", err
	}
	return h.Get("ETag"), nil
}

// commit 提交分片列表；对象存储完成后回调网盘登记文件。
func (d *Quark) commit(ctx context.Context, pre *preResp, base string, etags []string) error {
	var sb strings.Builder
	sb.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<CompleteMultipartUpload>\n")
	for i, e := range etags {
		fmt.Fprintf(&sb, "<Part>\n<PartNumber>%d</PartNumber>\n<ETag>%s</ETag>\n</Part>\n", i+1, e)
	}
	sb.WriteString("</CompleteMultipartUpload>")
	body := sb.String()
	sum := md5.Sum([]byte(body))
	cmd5 := base64.StdEncoding.EncodeToString(sum[:])
	cb, err := json.Marshal(pre.Data.Callback)
	if err != nil {
		return cnbase.Permanent(err)
	}
	cb64 := base64.StdEncoding.EncodeToString(cb)
	date := time.Now().UTC().Format(http.TimeFormat)
	meta := "POST\n" + cmd5 + "\napplication/xml\n" + date + "\nx-oss-callback:" + cb64 + "\nx-oss-date:" + date +
		"\nx-oss-user-agent:" + ossUA + "\n/" + pre.Data.Bucket + "/" + pre.Data.ObjKey + "?uploadId=" + pre.Data.UploadID
	key, err := d.auth(ctx, pre, meta)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"?uploadId="+url.QueryEscape(pre.Data.UploadID), strings.NewReader(body))
	if err != nil {
		return cnbase.Permanent(err)
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("Content-MD5", cmd5)
	req.Header.Set("Content-Type", "application/xml")
	req.Header.Set("Referer", referer+"/")
	req.Header.Set("x-oss-callback", cb64)
	req.Header.Set("x-oss-date", date)
	req.Header.Set("x-oss-user-agent", ossUA)
	_, err = ossDo(d.http, req)
	return err
}
