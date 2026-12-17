// Package quarkopen 是夸克网盘开放平台的驱动。应用 ID 和签名密钥由用户自己填写：可以是自己在开放平台申请的应用，
// 也可以是夸克官方网盘 Skill 用的公共应用（这时在存储表单里点“用夸克 App 授权”，见 appauth.go）。
// 令牌只在服务器和夸克官方接口之间刷新，不经过任何第三方中转服务。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/quark_open：接口地址、请求签名（x-pan-token）、
// 预上传的 proof 校验算法、分片上传与完成的流程。
package quarkopen

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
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

// Config 是夸克网盘开放平台的配置。
type Config struct {
	AppID        string `json:"app_id" label:"应用 ID（app_id）" required:"true" help:"自己在夸克网盘开放平台创建的应用的 ID；或者夸克官方网盘 Skill 用的公共应用 ID，再点下面的“用夸克 App 授权”"`
	SignKey      string `json:"sign_key" label:"签名密钥（sign_key）" secret:"true" required:"true" help:"和应用 ID 配套的签名密钥，用来给每个请求签名"`
	RefreshToken string `json:"refresh_token" label:"刷新令牌（refresh_token）" secret:"true" required:"true" help:"用自己的应用完成一次授权得到；用夸克 App 授权时会自动填好。之后程序会自动刷新并保存新的令牌"`
	AccessToken  string `json:"access_token" label:"访问令牌（access_token）" secret:"true" help:"可以留空，程序会自动获取并保存"`
	DeviceID     string `json:"device_id" label:"授权设备 ID" help:"用夸克 App 授权时自动填写，令牌绑定在这个设备上；用自己的应用时留空"`
	RootID       string `json:"root_id" label:"根目录 ID" default:"0" help:"只显示这个文件夹里的内容：网页版打开文件夹后地址里 # 后面最后一段的 ID；0 表示整个网盘"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "quark-open", Name: "夸克网盘（开放平台）", Category: driver.CategoryCloud, Config: Config{},
		// 下载地址要带上应用和令牌组成的 Cookie，只能由服务器代理。
		ProxyOnly: true,
		IDBased:   true,
		Authorize: appAuth{},
		New:       func() driver.Driver { return &Quark{} },
	})
}

const (
	defaultAPI = "https://open-api-drive.quark.cn"
	// refreshPath 是开放平台换取令牌的地址（和授权接口 /oauth/authorize、/oauth/code 同在一个域名下）。
	refreshPath = "/oauth/token"
	userAgent   = "Mozilla/5.0 (compatible; lumibox)"
)

// Quark 是夸克网盘开放平台驱动。
type Quark struct {
	cfg    Config
	env    driver.Env
	http   *http.Client
	api    string // 接口地址；测试时指向假服务端
	tree   *cnbase.Tree
	lim    *cnbase.Limiter
	userID string

	mu     sync.Mutex // 保护 access 和 cfg.RefreshToken
	access string
}

// Init 读取配置、必要时刷新令牌、取得用户 ID。
func (d *Quark) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	d.env, d.http = env, env.HTTP()
	if d.api == "" {
		d.api = defaultAPI
	}
	if strings.TrimSpace(d.cfg.AppID) == "" || d.cfg.SignKey == "" || d.cfg.RefreshToken == "" {
		return errors.New("请填写应用 ID、签名密钥和刷新令牌")
	}
	if d.cfg.RootID == "" {
		d.cfg.RootID = "0"
	}
	if d.lim == nil {
		d.lim = cnbase.NewLimiter(5)
	}
	d.access = d.cfg.AccessToken
	if d.access == "" {
		if err := d.refresh(ctx, ""); err != nil {
			return err
		}
	}
	var info struct {
		UserID string `json:"user_id"`
	}
	if err := d.call(ctx, http.MethodGet, "/open/v1/user/info", nil, &info); err != nil {
		return fmt.Errorf("读取账号信息失败：%w", err)
	}
	if info.UserID == "" {
		return errors.New("网盘没有返回用户 ID")
	}
	d.userID = info.UserID
	d.tree = cnbase.NewTree(d.cfg.RootID, d.listDir)
	return nil
}

// Close 无需释放。
func (d *Quark) Close() error { return nil }

func (d *Quark) token() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.access
}

// sign 生成一次请求的签名：x-pan-token = sha256(方法&路径&毫秒时间戳&sign_key)。
func (d *Quark) sign(method, uri string) (tm, tok string) {
	tm = strconv.FormatInt(time.Now().UnixMilli(), 10)
	return tm, signWith(d.cfg.SignKey, method, uri, tm)
}

func signWith(key, method, uri, tm string) string {
	sum := sha256.Sum256([]byte(method + "&" + uri + "&" + tm + "&" + key))
	return hex.EncodeToString(sum[:])
}

// reqID 生成随机的请求 ID（UUID v4 格式）。
func reqID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

type baseResp struct {
	Status    cnbase.Num      `json:"status"`
	Errno     cnbase.Num      `json:"errno"`
	ErrorInfo string          `json:"error_info"`
	Data      json.RawMessage `json:"data"`
}

// refresh 用 refresh_token 换新令牌并写回。used 是调用方刚才用过的访问令牌：别的请求已经换过了就不再换。
func (d *Quark) refresh(ctx context.Context, used string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.access != "" && d.access != used {
		return nil
	}
	// 刷新过程不跟随调用方取消：网盘一旦发出新令牌，旧的就作废了，必须把新令牌收下并保存。
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	type tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	var got tokens
	// 用夸克 App 授权的令牌绑定在设备上，用另一个接口轮换。
	p, payload := refreshPath, map[string]string{"client_id": d.cfg.AppID, "grant_type": "refresh_token", "refresh_token": d.cfg.RefreshToken}
	if d.cfg.DeviceID != "" {
		p, payload = rotatePath, map[string]string{"refresh_token": d.cfg.RefreshToken, "device_id": d.cfg.DeviceID}
	}
	err := cnbase.Retry(rctx, 3, func() error {
		body, _ := json.Marshal(payload)
		tm, tok := d.sign(http.MethodPost, p)
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, d.api+p+"?req_id="+reqID(), bytes.NewReader(body))
		if err != nil {
			return cnbase.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("x-pan-tm", tm)
		req.Header.Set("x-pan-token", tok)
		req.Header.Set("x-pan-client-id", d.cfg.AppID)
		status, _, b, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		var r struct {
			baseResp
			tokens
		}
		_ = json.Unmarshal(b, &r)
		got = r.tokens
		if got.AccessToken == "" && len(r.Data) > 0 {
			_ = json.Unmarshal(r.Data, &got)
		}
		if got.AccessToken == "" || got.RefreshToken == "" {
			return cnbase.Permanent(fmt.Errorf("刷新令牌失败：%w", &cnbase.APIError{Code: strconv.Itoa(int(r.Errno)), Msg: r.ErrorInfo}))
		}
		return nil
	})
	if err != nil {
		return err
	}
	d.access, d.cfg.RefreshToken = got.AccessToken, got.RefreshToken
	d.env.Logger().Info("夸克网盘令牌已刷新")
	if err := cnbase.SaveSecret(d.env, "refresh_token", got.RefreshToken); err != nil {
		return err
	}
	if err := cnbase.SaveSecret(d.env, "access_token", got.AccessToken); err != nil {
		d.env.Logger().Warn("访问令牌没有保存，下次启动会重新获取", "err", err)
	}
	return nil
}

func (d *Quark) call(ctx context.Context, method, uri string, body, out any) error {
	return d.callWith(ctx, method, uri, func(string) (any, error) { return body, nil }, out)
}

// callWith 发出一次签名请求。build 拿到本次请求的 x-pan-token 后生成请求体（预上传的 proof 依赖它）。
// 令牌失效时刷新后重试，限流和服务端错误时退避重试。
func (d *Quark) callWith(ctx context.Context, method, uri string, build func(xPanToken string) (any, error), out any) error {
	refreshed := false
	return cnbase.Retry(ctx, 5, func() error {
		if err := d.lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		access := d.token()
		tm, xtok := d.sign(method, uri)
		body, err := build(xtok)
		if err != nil {
			return cnbase.Permanent(err)
		}
		var rd io.Reader
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				return cnbase.Permanent(err)
			}
			rd = bytes.NewReader(data)
		}
		q := url.Values{"req_id": {reqID()}, "access_token": {access}}
		if d.cfg.DeviceID != "" {
			q.Set("device_id", d.cfg.DeviceID)
		}
		req, err := http.NewRequestWithContext(ctx, method, d.api+uri+"?"+q.Encode(), rd)
		if err != nil {
			return cnbase.Permanent(err)
		}
		if rd != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json, text/plain, */*")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("x-pan-tm", tm)
		req.Header.Set("x-pan-token", xtok)
		req.Header.Set("x-pan-client-id", d.cfg.AppID)
		status, _, b, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		var r baseResp
		jerr := json.Unmarshal(b, &r)
		if status == http.StatusTooManyRequests || (status >= 500 && r.Errno == 0) {
			return &cnbase.APIError{Code: strconv.Itoa(status), Msg: r.ErrorInfo}
		}
		if jerr != nil {
			return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对（%d）", status))
		}
		if r.Errno == 0 && r.Status < 400 && status < 400 {
			if out != nil && len(r.Data) > 0 && string(r.Data) != "null" {
				if err := json.Unmarshal(r.Data, out); err != nil {
					return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
				}
			}
			return nil
		}
		apiErr := &cnbase.APIError{Code: strconv.Itoa(int(r.Errno)), Msg: r.ErrorInfo}
		if r.Errno == 11001 || (r.Errno == 14001 && strings.Contains(r.ErrorInfo, "access_token")) || status == http.StatusUnauthorized {
			if refreshed {
				return cnbase.Permanent(apiErr)
			}
			refreshed = true
			if err := d.refresh(ctx, access); err != nil {
				return cnbase.Permanent(err)
			}
			return cnbase.RetryNow
		}
		return mapErr(status, apiErr)
	})
}

// mapErr 把业务错误映射成 driver 的错误。夸克的错误码没有公开文档，按状态码和错误信息判断。
func mapErr(status int, e *cnbase.APIError) error {
	msg := strings.ToLower(e.Msg)
	switch {
	case status == http.StatusNotFound || strings.Contains(msg, "not exist") || strings.Contains(msg, "not found") || strings.Contains(msg, "不存在"):
		return driver.ErrNotFound
	case status == http.StatusConflict || strings.Contains(msg, "exist") || strings.Contains(msg, "同名") || strings.Contains(msg, "已存在"):
		return driver.ErrExists
	}
	return cnbase.Permanent(e)
}

type file struct {
	Fid          string `json:"fid"`
	FileName     string `json:"filename"`
	Size         int64  `json:"size"`
	FileType     string `json:"file_type"` // "0" 是目录
	ThumbnailURL string `json:"thumbnail_url"`
	UpdatedAt    int64  `json:"updated_at"`
}

func (f file) entry() driver.Entry {
	e := driver.Entry{Name: f.FileName, Size: f.Size, IsDir: f.FileType == "0", ID: f.Fid, Thumb: f.ThumbnailURL}
	if f.UpdatedAt > 0 {
		e.ModTime = time.UnixMilli(f.UpdatedAt)
	}
	if e.IsDir {
		e.Size = 0
	}
	return e
}

type cursor struct {
	Version string `json:"version"`
	Token   string `json:"token"`
}

// listDir 列出目录的全部内容（按 query_cursor 翻页）。
func (d *Quark) listDir(ctx context.Context, _ string, id string) ([]driver.Entry, error) {
	var out []driver.Entry
	var cur cursor
	for {
		body := map[string]any{"parent_fid": id, "size": 100, "sort": "file_name:asc"}
		if cur.Token != "" {
			body["query_cursor"] = cur
		}
		var resp struct {
			FileList        []file `json:"file_list"`
			LastPage        bool   `json:"last_page"`
			NextQueryCursor cursor `json:"next_query_cursor"`
		}
		if err := d.call(ctx, http.MethodPost, "/open/v1/file/list", body, &resp); err != nil {
			return nil, err
		}
		for _, f := range resp.FileList {
			out = append(out, f.entry())
		}
		if resp.LastPage || resp.NextQueryCursor.Token == "" || len(resp.FileList) == 0 {
			return out, nil
		}
		cur = resp.NextQueryCursor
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

// Open 取下载地址。地址要带上应用 ID 和访问令牌组成的 Cookie，只能由服务器代理。
func (d *Quark) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := d.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	var resp struct {
		DownloadURL string `json:"download_url"`
	}
	if err := d.call(ctx, http.MethodPost, "/open/v1/file/get_download_url", map[string]any{"fid": e.ID}, &resp); err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			d.tree.Drop(f.Path)
		}
		return nil, err
	}
	if resp.DownloadURL == "" {
		return nil, errors.New("网盘没有返回下载地址")
	}
	h := http.Header{}
	h.Set("Cookie", "x_pan_client_id="+d.cfg.AppID+"; x_pan_access_token="+d.token())
	h.Set("User-Agent", userAgent)
	return &driver.Link{URL: resp.DownloadURL, Header: h, Expires: time.Now().Add(10 * time.Minute), Size: e.Size, ModTime: e.ModTime}, nil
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
		Fid string `json:"fid"`
	}
	if err := d.call(ctx, http.MethodPost, "/open/v1/dir", map[string]any{"dir_path": name, "pdir_fid": pd.ID}, &resp); err != nil {
		return driver.Entry{}, err
	}
	if resp.Fid == "" {
		d.tree.Drop(p)
		return d.tree.Lookup(ctx, p)
	}
	e := driver.Entry{Name: name, IsDir: true, ID: resp.Fid, ModTime: time.Now()}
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
	return d.call(ctx, http.MethodPost, "/open/v1/file/rename", map[string]any{"fid": id, "file_name": name, "conflict_mode": "REUSE"}, nil)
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
	if err := d.call(ctx, http.MethodPost, "/open/v1/file/move", map[string]any{"action_type": 1, "fid_list": []string{e.ID}, "to_pdir_fid": dd.ID}, nil); err != nil {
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
	return d.call(ctx, http.MethodPost, "/open/v1/file/delete", map[string]any{"action_type": 1, "fid_list": []string{id}}, nil)
}

// proofCode 读取文件里由 seed 决定的 8 个字节，证明确实持有这个文件。
func proofCode(sp *cnbase.Spool, seed string) (string, error) {
	if sp.Size == 0 {
		return "", nil
	}
	sum := md5.Sum([]byte(seed))
	n, err := strconv.ParseUint(hex.EncodeToString(sum[:])[:16], 16, 64)
	if err != nil {
		return "", err
	}
	start := int64(n % uint64(sp.Size))
	end := min(start+8, sp.Size)
	buf := make([]byte, end-start)
	if _, err := sp.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

type preResp struct {
	Finish   bool   `json:"finish"`
	TaskID   string `json:"task_id"`
	Fid      string `json:"fid"`
	PartSize int64  `json:"part_size"`
}

type upURLs struct {
	UploadURLs []struct {
		PartNumber    int `json:"part_number"`
		SignatureInfo struct {
			Signature string `json:"signature"`
		} `json:"signature_info"`
		UploadURL string `json:"upload_url"`
	} `json:"upload_urls"`
	CommonHeaders struct {
		XOssContentSha256 string `json:"X-Oss-Content-Sha256"`
		XOssDate          string `json:"X-Oss-Date"`
	} `json:"common_headers"`
}

// tempName 是覆盖上传时先用的临时名字：传完再删旧文件、改回原名，上传失败时旧文件还在。
func tempName() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return ".lumibox-upload-" + hex.EncodeToString(b[:])
}

// Put 上传文件：先落盘算 MD5 和 SHA-1，预上传（命中时秒传），否则按网盘给的分片大小上传各片，最后确认完成。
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
	now := time.Now().UnixMilli()
	lm := now
	if !mtime.IsZero() {
		lm = mtime.UnixMilli()
	}
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	var pre preResp
	err := d.callWith(ctx, http.MethodPost, "/open/v1/file/upload_pre", func(xtok string) (any, error) {
		seed1, seed2 := md5Hex(d.userID+xtok), md5Hex(strconv.FormatInt(sp.Size, 10))
		c1, err := proofCode(sp, seed1)
		if err != nil {
			return nil, err
		}
		c2, err := proofCode(sp, seed2)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"file_name": name, "size": sp.Size, "format_type": ctype, "md5": sp.MD5, "sha1": sp.SHA1,
			"l_created_at": lm, "l_updated_at": lm, "pdir_fid": parentID, "same_path_reuse": true,
			"proof_version": "v1", "proof_seed1": seed1, "proof_seed2": seed2, "proof_code1": c1, "proof_code2": c2,
		}, nil
	}, &pre)
	if err != nil {
		return "", err
	}
	if pre.Finish {
		return pre.Fid, nil
	}
	if pre.TaskID == "" || pre.PartSize <= 0 {
		return "", errors.New("网盘没有返回上传信息")
	}
	n := cnbase.PartCount(sp.Size, pre.PartSize)
	parts := make([]map[string]any, n)
	for i := range parts {
		parts[i] = map[string]any{"part_number": i + 1, "part_size": min(pre.PartSize, sp.Size-int64(i)*pre.PartSize)}
	}
	var urls upURLs
	if err := d.call(ctx, http.MethodPost, "/open/v1/file/get_upload_urls", map[string]any{"task_id": pre.TaskID, "part_info_list": parts}, &urls); err != nil {
		return "", err
	}
	if len(urls.UploadURLs) != n {
		return "", errors.New("网盘返回的分片数量不对")
	}
	etags := make([]string, n)
	err = cnbase.RunParts(ctx, cnbase.Concurrency(d.env), n, func(ctx context.Context, i int) error {
		u := urls.UploadURLs[i]
		off := int64(i) * pre.PartSize
		ln := parts[i]["part_size"].(int64)
		return cnbase.Retry(ctx, 3, func() error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.UploadURL, sp.Section(off, ln))
			if err != nil {
				return cnbase.Permanent(err)
			}
			req.ContentLength = ln
			req.Header.Set("Authorization", u.SignatureInfo.Signature)
			req.Header.Set("X-Oss-Date", urls.CommonHeaders.XOssDate)
			req.Header.Set("X-Oss-Content-Sha256", urls.CommonHeaders.XOssContentSha256)
			status, h, _, err := cnbase.Do(d.http, req)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return &cnbase.APIError{Code: strconv.Itoa(status), Msg: "上传分片失败"}
			}
			etags[i] = h.Get("ETag")
			return nil
		})
	})
	if err != nil {
		return "", err
	}
	for i := range parts {
		parts[i]["etag"] = etags[i]
	}
	var fin struct {
		Fid    string `json:"fid"`
		Finish bool   `json:"finish"`
	}
	if err := d.call(ctx, http.MethodPost, "/open/v1/file/upload_finish", map[string]any{"task_id": pre.TaskID, "part_info_list": parts}, &fin); err != nil {
		return "", err
	}
	if !fin.Finish {
		return "", errors.New("网盘没有确认上传结果")
	}
	if fin.Fid != "" {
		return fin.Fid, nil
	}
	return pre.Fid, nil
}
