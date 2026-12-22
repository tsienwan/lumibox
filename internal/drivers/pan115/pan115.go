// Package pan115 是 115 网盘开放平台的驱动。令牌只在 115 官方接口刷新，不经过任何第三方中转服务。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/115_open 及其使用的 115-sdk-go：接口地址、上传前的校验流程、OSS 回调上传。
package pan115

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// Config 是 115 开放平台的配置。
type Config struct {
	RefreshToken string `json:"refresh_token" label:"刷新令牌（refresh_token）" secret:"true" required:"true" help:"在 115 开放平台（https://open.115.com）申请应用后，用设备码授权（手机扫码）取得；之后程序会自动刷新并保存新的令牌"`
	AccessToken  string `json:"access_token" label:"访问令牌（access_token）" secret:"true" help:"可以留空，程序会自动获取并保存"`
	RootID       string `json:"root_id" label:"根目录 ID" default:"0" help:"只显示这个文件夹里的内容：网页版打开文件夹后地址里 cid= 后面的数字；0 表示整个网盘"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "115-open", Name: "115 网盘（开放平台）", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		IDBased: true,
		// 下载地址绑定取地址时用的 User-Agent。
		LinkBinding: driver.BindUA,
		New:         func() driver.Driver { return &Pan115{} },
	})
}

const (
	defaultAPI      = "https://proapi.115.com"
	defaultPassport = "https://passportapi.115.com"
	// serverUA 是服务器自己代理下载时用的 User-Agent。
	serverUA = "Mozilla/5.0 (compatible; lumibox)"
)

// Pan115 是 115 开放平台驱动。
type Pan115 struct {
	cfg  Config
	env  driver.Env
	http *http.Client
	// 接口地址；测试时指向假服务端。
	api, passport string
	partSz        int64 // 非零时固定分片大小（测试用）
	tree          *cnbase.Tree
	lim           *cnbase.Limiter

	pcMu sync.Mutex
	pc   map[string]string // 文件 ID → 提取码（取下载地址要用）

	mu     sync.Mutex // 保护 access 和 cfg.RefreshToken
	access string
}

// Init 读取配置、必要时刷新令牌、确认账号可用。
func (d *Pan115) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	d.env, d.http = env, env.HTTP()
	if d.api == "" {
		d.api, d.passport = defaultAPI, defaultPassport
	}
	if d.cfg.RefreshToken == "" {
		return errors.New("请填写刷新令牌")
	}
	if d.cfg.RootID == "" {
		d.cfg.RootID = "0"
	}
	if d.lim == nil {
		// 开放平台对请求频率比较敏感，限制在每秒 2 次以内。
		d.lim = cnbase.NewLimiter(2)
	}
	d.pc = map[string]string{}
	d.access = d.cfg.AccessToken
	if d.access == "" {
		if err := d.refresh(ctx, ""); err != nil {
			return err
		}
	}
	if _, _, err := d.Space(ctx); err != nil {
		return fmt.Errorf("读取账号信息失败：%w", err)
	}
	d.tree = cnbase.NewTree(d.cfg.RootID, d.listDir)
	return nil
}

// Close 无需释放。
func (d *Pan115) Close() error { return nil }

func (d *Pan115) token() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.access
}

// refresh 换新令牌并写回。115 的刷新令牌只能用一次。
func (d *Pan115) refresh(ctx context.Context, used string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.access != "" && d.access != used {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	type tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	var got tokens
	err := cnbase.Retry(rctx, 3, func() error {
		form := url.Values{"refresh_token": {d.cfg.RefreshToken}}
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, d.passport+"/open/refreshToken", strings.NewReader(form.Encode()))
		if err != nil {
			return cnbase.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		status, _, body, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		if status >= 500 {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		var resp struct {
			Code    cnbase.Num      `json:"code"`
			Message string          `json:"message"`
			Error   string          `json:"error"`
			Data    json.RawMessage `json:"data"`
			tokens
		}
		_ = json.Unmarshal(body, &resp)
		got = resp.tokens
		if t := cnbase.FirstObject(resp.Data); len(t) > 0 {
			var dt tokens
			if json.Unmarshal(t, &dt) == nil && dt.AccessToken != "" {
				got = dt
			}
		}
		if got.AccessToken == "" || got.RefreshToken == "" {
			msg := resp.Message
			if msg == "" {
				msg = resp.Error
			}
			return cnbase.Permanent(fmt.Errorf("刷新令牌失败：%w", &cnbase.APIError{Code: strconv.FormatInt(int64(resp.Code), 10), Msg: msg}))
		}
		return nil
	})
	if err != nil {
		return err
	}
	d.access = got.AccessToken
	d.cfg.RefreshToken = got.RefreshToken
	d.env.Logger().Info("115 网盘令牌已刷新")
	if err := cnbase.SaveSecret(d.env, "refresh_token", got.RefreshToken); err != nil {
		return err
	}
	if err := cnbase.SaveSecret(d.env, "access_token", got.AccessToken); err != nil {
		d.env.Logger().Warn("访问令牌没有保存，下次启动会重新获取", "err", err)
	}
	return nil
}

type baseResp struct {
	State   json.RawMessage `json:"state"`
	Code    cnbase.Num      `json:"code"`
	Message string          `json:"message"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

func (r baseResp) ok() bool {
	s := strings.TrimSpace(string(r.State))
	if s == "true" || s == "1" {
		return true
	}
	if s == "" {
		return r.Code == 0
	}
	return false
}

// needRefresh 报告错误码是不是“令牌无效/过期”（99 或 401 开头）。
func needRefresh(code int64) bool {
	return code == 99 || strings.HasPrefix(strconv.FormatInt(code, 10), "401")
}

// call 调用接口。form 为空时发 GET（q 作查询参数），否则发 POST 表单。成功时返回完整响应体并把 data 解析到 out。
func (d *Pan115) call(ctx context.Context, method, uri string, q, form url.Values, ua string, out any) ([]byte, error) {
	var body []byte
	refreshed := false
	err := cnbase.Retry(ctx, 5, func() error {
		if err := d.lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		tok := d.token()
		u := d.api + uri
		if len(q) > 0 {
			u += "?" + q.Encode()
		}
		var rd io.Reader
		if form != nil {
			rd = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return cnbase.Permanent(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		status, _, data, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		var r baseResp
		if err := json.Unmarshal(data, &r); err != nil {
			return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对（%d）", status))
		}
		if status == http.StatusUnauthorized || (!r.ok() && needRefresh(int64(r.Code))) {
			if refreshed {
				return cnbase.Permanent(&cnbase.APIError{Code: strconv.FormatInt(int64(r.Code), 10), Msg: r.Message})
			}
			refreshed = true
			if err := d.refresh(ctx, tok); err != nil {
				return cnbase.Permanent(err)
			}
			return cnbase.RetryNow
		}
		if !r.ok() {
			msg := r.Message
			if msg == "" {
				msg = r.Error
			}
			switch r.Code {
			case 20004, 20021:
				return driver.ErrExists
			case 70004, 50028, 990002:
				return driver.ErrNotFound
			}
			return cnbase.Permanent(&cnbase.APIError{Code: strconv.FormatInt(int64(r.Code), 10), Msg: msg})
		}
		body = data
		if out != nil && len(r.Data) > 0 && string(r.Data) != "null" {
			if err := json.Unmarshal(r.Data, out); err != nil {
				return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
			}
		}
		return nil
	})
	return body, err
}

type file struct {
	Fid   cnbase.Str `json:"fid"`
	Pid   cnbase.Str `json:"pid"`
	Fc    cnbase.Str `json:"fc"` // 0 是目录，1 是文件
	Fn    string     `json:"fn"`
	Fs    cnbase.Num `json:"fs"`
	Pc    string     `json:"pc"`
	Upt   cnbase.Num `json:"upt"`
	Sha1  string     `json:"sha1"`
	Thumb string     `json:"thumb"`
}

func (f file) entry() driver.Entry {
	e := driver.Entry{Name: f.Fn, Size: int64(f.Fs), IsDir: f.Fc == "0", ID: string(f.Fid), Thumb: f.Thumb}
	if f.Upt > 0 {
		e.ModTime = time.Unix(int64(f.Upt), 0)
	}
	if f.Sha1 != "" && !e.IsDir {
		e.Hashes = map[string]string{"sha1": strings.ToLower(f.Sha1)}
	}
	return e
}

func (d *Pan115) setPC(id, pc string) {
	if id == "" || pc == "" {
		return
	}
	d.pcMu.Lock()
	defer d.pcMu.Unlock()
	if len(d.pc) > 200_000 {
		d.pc = map[string]string{}
	}
	d.pc[id] = pc
}

func (d *Pan115) getPC(id string) string {
	d.pcMu.Lock()
	defer d.pcMu.Unlock()
	return d.pc[id]
}

// listDir 列出目录（每页 200 项）。
func (d *Pan115) listDir(ctx context.Context, _ string, id string) ([]driver.Entry, error) {
	const limit = 200
	var out []driver.Entry
	for offset := 0; ; {
		q := url.Values{
			"cid": {id}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)},
			"show_dir": {"1"}, "cur": {"1"}, "asc": {"1"}, "o": {"file_name"},
		}
		var files []file
		body, err := d.call(ctx, http.MethodGet, "/open/ufile/files", q, nil, "", &files)
		if err != nil {
			return nil, err
		}
		var top struct {
			Count cnbase.Num `json:"count"`
			Cid   cnbase.Str `json:"cid"`
		}
		_ = json.Unmarshal(body, &top)
		// 目录不存在时 115 会返回根目录的内容，用返回的 cid 识别出来。
		if top.Cid != "" && string(top.Cid) != id {
			return nil, driver.ErrNotFound
		}
		for _, f := range files {
			out = append(out, f.entry())
			d.setPC(string(f.Fid), f.Pc)
		}
		offset += len(files)
		if len(files) == 0 || offset >= int(top.Count) {
			return out, nil
		}
	}
}

// List 列出目录。
func (d *Pan115) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	e, err := d.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return nil, err
	}
	return d.tree.List(ctx, dir.Path, e.ID)
}

// Stat 取单个对象（来自最近一次列目录的结果）。
func (d *Pan115) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	return d.tree.Lookup(ctx, obj.Path)
}

// Open 取下载地址。地址绑定 User-Agent：跳转时用客户端的，代理时用服务器自己的。
// pickCode 找到文件和它的提取码（下载、播放接口都按提取码取）。
func (d *Pan115) pickCode(ctx context.Context, f driver.Ref) (driver.Entry, string, error) {
	e, err := d.tree.Lookup(ctx, f.Path)
	if err != nil || e.IsDir {
		return e, "", err
	}
	pc := d.getPC(e.ID)
	if pc == "" {
		// 新上传的文件可能还没有提取码，重新列一次父目录。
		dir := path.Dir(cnbase.Clean(f.Path))
		pd, err := d.tree.LookupDir(ctx, dir)
		if err != nil {
			return e, "", err
		}
		if _, err := d.tree.List(ctx, dir, pd.ID); err != nil {
			return e, "", err
		}
		if pc = d.getPC(e.ID); pc == "" {
			return e, "", driver.ErrNotFound
		}
	}
	return e, pc, nil
}

func (d *Pan115) Open(ctx context.Context, f driver.Ref, opt driver.OpenOptions) (*driver.Link, error) {
	e, pc, err := d.pickCode(ctx, f)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	ua := serverUA
	if opt.Redirect && opt.UserAgent != "" {
		ua = opt.UserAgent
	}
	var raw json.RawMessage
	if _, err := d.call(ctx, http.MethodPost, "/open/ufile/downurl", nil, url.Values{"pick_code": {pc}}, ua, &raw); err != nil {
		return nil, err
	}
	var m map[string]struct {
		URL struct {
			URL string `json:"url"`
		} `json:"url"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return nil, driver.ErrNotFound
	}
	it, ok := m[e.ID]
	if !ok {
		for _, v := range m {
			it, ok = v, true
			break
		}
	}
	if !ok || it.URL.URL == "" {
		return nil, driver.ErrNotFound
	}
	return &driver.Link{
		URL:     it.URL.URL,
		Header:  http.Header{"User-Agent": {ua}},
		Expires: time.Now().Add(15 * time.Minute),
		Size:    e.Size, ModTime: e.ModTime,
	}, nil
}

func (d *Pan115) exists(ctx context.Context, p string) (driver.Entry, bool, error) {
	e, err := d.tree.Lookup(ctx, p)
	if errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, false, nil
	}
	return e, err == nil, err
}

// Mkdir 新建目录。
func (d *Pan115) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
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
		FileID cnbase.Str `json:"file_id"`
	}
	if _, err := d.call(ctx, http.MethodPost, "/open/folder/add", nil, url.Values{"pid": {pd.ID}, "file_name": {name}}, "", &resp); err != nil {
		return driver.Entry{}, err
	}
	e := driver.Entry{Name: name, IsDir: true, ID: string(resp.FileID), ModTime: time.Now()}
	d.tree.Put(p, e)
	return e, nil
}

// Rename 在原目录内改名。
func (d *Pan115) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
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
	if _, err := d.call(ctx, http.MethodPost, "/open/ufile/update", nil, url.Values{"file_id": {e.ID}, "file_name": {newName}}, "", nil); err != nil {
		return driver.Entry{}, err
	}
	e.Name = newName
	d.tree.Drop(obj.Path)
	d.tree.Put(np, e)
	return e, nil
}

// Move 移动到另一个目录。
func (d *Pan115) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return d.transfer(ctx, obj, dstDir, true)
}

// Copy 复制到另一个目录。
func (d *Pan115) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return d.transfer(ctx, obj, dstDir, false)
}

func (d *Pan115) transfer(ctx context.Context, obj, dstDir driver.Ref, move bool) (driver.Entry, error) {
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
	ne := e
	ne.ModTime = time.Now()
	if move {
		if _, err := d.call(ctx, http.MethodPost, "/open/ufile/move", nil, url.Values{"file_ids": {e.ID}, "to_cid": {dd.ID}}, "", nil); err != nil {
			return driver.Entry{}, err
		}
		d.tree.Drop(obj.Path)
		d.tree.Put(np, ne)
		return ne, nil
	}
	if _, err := d.call(ctx, http.MethodPost, "/open/ufile/copy", nil, url.Values{"pid": {dd.ID}, "file_id": {e.ID}, "no_dupli": {"1"}}, "", nil); err != nil {
		return driver.Entry{}, err
	}
	// 复制出来的对象有新的 ID，接口不返回，下次用到时重新列目录取得。
	d.tree.Drop(np)
	ne.ID = ""
	return ne, nil
}

// Remove 删除文件或目录（进入网盘的回收站）。
func (d *Pan115) Remove(ctx context.Context, obj driver.Ref) error {
	if cnbase.IsRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return err
	}
	pd, err := d.tree.LookupDir(ctx, path.Dir(cnbase.Clean(obj.Path)))
	if err != nil {
		return err
	}
	if err := d.removeID(ctx, e.ID, pd.ID); err != nil {
		return err
	}
	d.tree.Drop(obj.Path)
	return nil
}

func (d *Pan115) removeID(ctx context.Context, id, parent string) error {
	_, err := d.call(ctx, http.MethodPost, "/open/ufile/delete", nil, url.Values{"file_ids": {id}, "parent_id": {parent}}, "", nil)
	return err
}

// Space 报告容量。
func (d *Pan115) Space(ctx context.Context) (int64, int64, error) {
	var resp struct {
		Space struct {
			Total struct {
				Size cnbase.Num `json:"size"`
			} `json:"all_total"`
			Use struct {
				Size cnbase.Num `json:"size"`
			} `json:"all_use"`
		} `json:"rt_space_info"`
	}
	if _, err := d.call(ctx, http.MethodGet, "/open/user/info", nil, nil, "", &resp); err != nil {
		return 0, 0, err
	}
	return int64(resp.Space.Use.Size), int64(resp.Space.Total.Size), nil
}

type callback struct {
	Callback    string `json:"callback"`
	CallbackVar string `json:"callback_var"`
}

type initResp struct {
	PickCode  string          `json:"pick_code"`
	Status    cnbase.Num      `json:"status"`
	SignKey   string          `json:"sign_key"`
	SignCheck string          `json:"sign_check"`
	FileID    cnbase.Str      `json:"file_id"`
	Bucket    string          `json:"bucket"`
	Object    string          `json:"object"`
	Callback  json.RawMessage `json:"callback"`
}

func (r initResp) callback() callback {
	var cb callback
	if raw := cnbase.FirstObject(r.Callback); len(raw) > 0 {
		_ = json.Unmarshal(raw, &cb)
	}
	return cb
}

// Put 上传文件：先落盘算 SHA-1，init（命中时秒传，需要时做二次校验），否则取 OSS 临时凭据直传。
func (d *Pan115) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cnbase.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	pd, err := d.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	p := path.Join(cnbase.Clean(dir.Path), up.Name)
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
	preID, err := sp.HashRange(sha1.New(), 0, min(128<<10, sp.Size))
	if err != nil {
		return driver.Entry{}, err
	}
	form := url.Values{
		"file_name": {up.Name}, "file_size": {strconv.FormatInt(sp.Size, 10)}, "target": {"U_1_" + pd.ID},
		"fileid": {strings.ToUpper(sp.SHA1)}, "preid": {strings.ToUpper(preID)}, "topupload": {"0"},
	}
	var ir initResp
	if err := d.uploadInit(ctx, form, &ir); err != nil {
		return driver.Entry{}, err
	}
	if s := ir.Status; s == 6 || s == 7 || s == 8 {
		// 二次校验：网盘指定一段范围（含两端），要求报上这段数据的 SHA-1。
		a, b, ok := strings.Cut(ir.SignCheck, "-")
		start, e1 := strconv.ParseInt(a, 10, 64)
		end, e2 := strconv.ParseInt(b, 10, 64)
		if !ok || e1 != nil || e2 != nil || start < 0 || end < start || end >= sp.Size {
			return driver.Entry{}, errors.New("网盘要求的校验范围不对")
		}
		val, err := sp.HashRange(sha1.New(), start, end-start+1)
		if err != nil {
			return driver.Entry{}, err
		}
		form.Set("sign_key", ir.SignKey)
		form.Set("sign_val", strings.ToUpper(val))
		ir = initResp{}
		if err := d.uploadInit(ctx, form, &ir); err != nil {
			return driver.Entry{}, err
		}
	}
	fileID, pickCode := string(ir.FileID), ir.PickCode
	if ir.Status != 2 {
		if ir.Bucket == "" || ir.Object == "" {
			return driver.Entry{}, errors.New("网盘没有返回上传位置")
		}
		cred, err := d.uploadToken(ctx)
		if err != nil {
			return driver.Entry{}, err
		}
		oc := &ossClient{http: d.http, bucket: ir.Bucket, object: ir.Object, cred: cred, refresh: d.uploadToken}
		cb := ir.callback()
		ps := cnbase.TieredPartSize(sp.Size)
		if d.partSz > 0 {
			ps = d.partSz
		}
		var res []byte
		if sp.Size <= ps {
			res, err = oc.putObject(ctx, func() io.Reader { return sp.Section(0, sp.Size) }, sp.Size, cb)
		} else {
			res, err = oc.multipart(ctx, cnbase.Concurrency(d.env), sp.Size, ps, func(off, n int64) io.Reader { return sp.Section(off, n) }, cb)
		}
		if err != nil {
			return driver.Entry{}, err
		}
		var cr struct {
			State bool `json:"state"`
			Data  struct {
				FileID   cnbase.Str `json:"file_id"`
				PickCode string     `json:"pick_code"`
			} `json:"data"`
			Message string `json:"message"`
		}
		if json.Unmarshal(res, &cr) == nil && cr.Data.FileID != "" {
			fileID, pickCode = string(cr.Data.FileID), cr.Data.PickCode
		}
	}
	e := driver.Entry{Name: up.Name, Size: sp.Size, ModTime: time.Now(), ID: fileID, Hashes: map[string]string{"sha1": sp.SHA1}}
	if had && old.ID != "" && old.ID != fileID {
		if err := d.removeID(ctx, old.ID, pd.ID); err != nil {
			d.env.Logger().Warn("覆盖上传后删除旧文件失败", "err", err)
		}
	}
	if fileID == "" {
		// 回调结果里没有文件 ID：重新列目录取得。
		d.tree.Drop(p)
		if ne, err := d.tree.Lookup(ctx, p); err == nil {
			return ne, nil
		}
		return e, nil
	}
	d.setPC(fileID, pickCode)
	d.tree.Put(p, e)
	return e, nil
}

func (d *Pan115) uploadInit(ctx context.Context, form url.Values, out *initResp) error {
	var raw json.RawMessage
	if _, err := d.call(ctx, http.MethodPost, "/open/upload/init", nil, form, "", &raw); err != nil {
		return err
	}
	obj := cnbase.FirstObject(raw)
	if len(obj) == 0 {
		return errors.New("网盘没有返回上传信息")
	}
	if err := json.Unmarshal(obj, out); err != nil {
		return fmt.Errorf("网盘的响应格式不对：%w", err)
	}
	return nil
}

// uploadToken 取 OSS 临时凭据。
func (d *Pan115) uploadToken(ctx context.Context) (ossCred, error) {
	var raw json.RawMessage
	if _, err := d.call(ctx, http.MethodGet, "/open/upload/get_token", nil, nil, "", &raw); err != nil {
		return ossCred{}, err
	}
	var c ossCred
	obj := cnbase.FirstObject(raw)
	if len(obj) == 0 || json.Unmarshal(obj, &c) != nil || c.Endpoint == "" || c.AK == "" {
		return ossCred{}, errors.New("网盘没有返回上传凭据")
	}
	return c, nil
}
