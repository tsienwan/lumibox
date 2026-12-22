// Package pan123 是 123 云盘开放平台的驱动。用用户自己申请的 client_id/client_secret 向 123 官方接口换取访问令牌，
// 不经过任何第三方中转服务。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/123_open：接口地址、v2 分片上传流程、列表翻页方式。
package pan123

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

// Config 是 123 云盘开放平台的配置。
type Config struct {
	ClientID     string `json:"client_id" label:"client_id" required:"true" help:"在 123 云盘开放平台（https://www.123pan.com/developer）申请成为开发者后获得"`
	ClientSecret string `json:"client_secret" label:"client_secret" secret:"true" required:"true" help:"和 client_id 一起发放"`
	AccessToken  string `json:"access_token" label:"访问令牌（access_token）" secret:"true" help:"可以留空，程序会自动获取并保存"`
	RootID       string `json:"root_id" label:"根目录 ID" default:"0" help:"只显示这个文件夹里的内容：网页版打开文件夹后地址里的数字 ID；0 表示整个网盘"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "123-open", Name: "123 云盘（开放平台）", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		IDBased: true,
		New:     func() driver.Driver { return &Pan123{} },
	})
}

const defaultAPI = "https://open-api.123pan.com"

// Pan123 是 123 云盘开放平台驱动。
type Pan123 struct {
	cfg  Config
	env  driver.Env
	http *http.Client
	api  string // 接口地址；测试时指向假服务端
	tree *cnbase.Tree
	lim  *cnbase.Limiter

	mu      sync.Mutex // 保护 access 和 expires
	access  string
	expires time.Time // 零值表示不知道（从凭据库读出来的令牌）
}

// Init 读取配置、取得访问令牌、确认账号可用。
func (d *Pan123) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	d.env, d.http = env, env.HTTP()
	if d.api == "" {
		d.api = defaultAPI
	}
	if strings.TrimSpace(d.cfg.ClientID) == "" || d.cfg.ClientSecret == "" {
		return errors.New("请填写 client_id 和 client_secret")
	}
	if d.cfg.RootID == "" {
		d.cfg.RootID = "0"
	}
	if _, err := strconv.ParseInt(d.cfg.RootID, 10, 64); err != nil {
		return errors.New("根目录 ID 应该是数字")
	}
	if d.lim == nil {
		d.lim = cnbase.NewLimiter(3)
	}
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
func (d *Pan123) Close() error { return nil }

func (d *Pan123) token(ctx context.Context) (string, error) {
	d.mu.Lock()
	tok, exp := d.access, d.expires
	d.mu.Unlock()
	if tok != "" && (exp.IsZero() || time.Until(exp) > 5*time.Minute) {
		return tok, nil
	}
	if err := d.refresh(ctx, tok); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.access, nil
}

// refresh 用 client_id/client_secret 换一个新的访问令牌并写回。
func (d *Pan123) refresh(ctx context.Context, used string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.access != "" && d.access != used {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			AccessToken string `json:"accessToken"`
			ExpiredAt   string `json:"expiredAt"`
		} `json:"data"`
	}
	err := cnbase.Retry(rctx, 3, func() error {
		body, _ := json.Marshal(map[string]string{"clientID": d.cfg.ClientID, "clientSecret": d.cfg.ClientSecret})
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, d.api+"/api/v1/access_token", bytes.NewReader(body))
		if err != nil {
			return cnbase.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Platform", "open_platform")
		status, _, data, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		_ = json.Unmarshal(data, &out)
		if out.Code == 429 {
			return &cnbase.APIError{Code: "429", Msg: out.Message}
		}
		if out.Code != 0 || out.Data.AccessToken == "" {
			return cnbase.Permanent(fmt.Errorf("获取访问令牌失败：%w", &cnbase.APIError{Code: strconv.Itoa(out.Code), Msg: out.Message}))
		}
		return nil
	})
	if err != nil {
		return err
	}
	d.access = out.Data.AccessToken
	d.expires = time.Time{}
	if t, err := time.Parse(time.RFC3339, out.Data.ExpiredAt); err == nil {
		d.expires = t
	}
	d.env.Logger().Info("123 云盘访问令牌已更新")
	if err := cnbase.SaveSecret(d.env, "access_token", d.access); err != nil {
		d.env.Logger().Warn("访问令牌没有保存，下次启动会重新获取", "err", err)
	}
	return nil
}

type baseResp struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// call 调用接口：q 是查询参数，body 不为空时作为 JSON 请求体。成功时把 data 解析到 out。
func (d *Pan123) call(ctx context.Context, method, uri string, q url.Values, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	refreshed := false
	return cnbase.Retry(ctx, 5, func() error {
		if err := d.lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		tok, err := d.token(ctx)
		if err != nil {
			return cnbase.Permanent(err)
		}
		u := d.api + uri
		if len(q) > 0 {
			u += "?" + q.Encode()
		}
		var rd io.Reader
		if data != nil {
			rd = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, rd)
		if err != nil {
			return cnbase.Permanent(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Platform", "open_platform")
		req.Header.Set("Content-Type", "application/json")
		status, _, resp, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		var r baseResp
		if err := json.Unmarshal(resp, &r); err != nil {
			return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对（%d）", status))
		}
		switch r.Code {
		case 0:
			if out != nil && len(r.Data) > 0 && string(r.Data) != "null" {
				if err := json.Unmarshal(r.Data, out); err != nil {
					return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
				}
			}
			return nil
		case 401:
			if refreshed {
				return cnbase.Permanent(&cnbase.APIError{Code: "401", Msg: r.Message})
			}
			refreshed = true
			if err := d.refresh(ctx, tok); err != nil {
				return cnbase.Permanent(err)
			}
			return cnbase.RetryNow
		case 429:
			return &cnbase.APIError{Code: "429", Msg: r.Message}
		}
		return cnbase.Permanent(&cnbase.APIError{Code: strconv.Itoa(r.Code), Msg: r.Message})
	})
}

type file struct {
	FileID   int64  `json:"fileId"`
	Filename string `json:"filename"`
	Type     int    `json:"type"` // 1 是目录
	Size     int64  `json:"size"`
	Etag     string `json:"etag"`
	Trashed  int    `json:"trashed"`
	UpdateAt string `json:"updateAt"`
}

// cst 是 123 云盘接口时间的时区（返回的时间不带时区，是北京时间）。
var cst = time.FixedZone("UTC+8", 8*3600)

func (f file) entry() driver.Entry {
	e := driver.Entry{Name: f.Filename, Size: f.Size, IsDir: f.Type == 1, ID: strconv.FormatInt(f.FileID, 10)}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", f.UpdateAt, cst); err == nil {
		e.ModTime = t
	}
	if f.Etag != "" && !e.IsDir {
		e.Hashes = map[string]string{"md5": strings.ToLower(f.Etag)}
	}
	return e
}

func atoi(id string) int64 {
	n, _ := strconv.ParseInt(id, 10, 64)
	return n
}

// listDir 列出目录（按 lastFileId 翻页，-1 表示最后一页）。
func (d *Pan123) listDir(ctx context.Context, _ string, id string) ([]driver.Entry, error) {
	var out []driver.Entry
	last := int64(0)
	for {
		var resp struct {
			LastFileID int64  `json:"lastFileId"`
			FileList   []file `json:"fileList"`
		}
		q := url.Values{"parentFileId": {id}, "limit": {"100"}, "lastFileId": {strconv.FormatInt(last, 10)}}
		if err := d.call(ctx, http.MethodGet, "/api/v2/file/list", q, nil, &resp); err != nil {
			return nil, err
		}
		for _, f := range resp.FileList {
			// 接口的 trashed 参数不起作用，回收站里的项目要自己过滤掉。
			if f.Trashed == 0 {
				out = append(out, f.entry())
			}
		}
		if resp.LastFileID == -1 || len(resp.FileList) == 0 {
			return out, nil
		}
		last = resp.LastFileID
	}
}

// List 列出目录。
func (d *Pan123) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	e, err := d.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return nil, err
	}
	return d.tree.List(ctx, dir.Path, e.ID)
}

// Stat 取单个对象（来自最近一次列目录的结果）。
func (d *Pan123) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	return d.tree.Lookup(ctx, obj.Path)
}

// Open 取下载地址。
func (d *Pan123) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := d.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	var resp struct {
		DownloadURL string `json:"downloadUrl"`
	}
	if err := d.call(ctx, http.MethodGet, "/api/v1/file/download_info", url.Values{"fileId": {e.ID}}, nil, &resp); err != nil {
		return nil, err
	}
	if resp.DownloadURL == "" {
		return nil, errors.New("网盘没有返回下载地址")
	}
	return &driver.Link{URL: resp.DownloadURL, Expires: time.Now().Add(10 * time.Minute), Size: e.Size, ModTime: e.ModTime}, nil
}

func (d *Pan123) exists(ctx context.Context, p string) (driver.Entry, bool, error) {
	e, err := d.tree.Lookup(ctx, p)
	if errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, false, nil
	}
	return e, err == nil, err
}

// Mkdir 新建目录。
func (d *Pan123) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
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
		DirID int64 `json:"dirID"`
	}
	if err := d.call(ctx, http.MethodPost, "/upload/v1/file/mkdir", nil, map[string]any{"name": name, "parentID": atoi(pd.ID)}, &resp); err != nil {
		return driver.Entry{}, err
	}
	if resp.DirID == 0 {
		d.tree.Drop(p)
		return d.tree.Lookup(ctx, p)
	}
	e := driver.Entry{Name: name, IsDir: true, ID: strconv.FormatInt(resp.DirID, 10), ModTime: time.Now()}
	d.tree.Put(p, e)
	return e, nil
}

// Rename 在原目录内改名。
func (d *Pan123) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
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
	if err := d.call(ctx, http.MethodPut, "/api/v1/file/name", nil, map[string]any{"fileId": atoi(e.ID), "fileName": newName}, nil); err != nil {
		return driver.Entry{}, err
	}
	e.Name = newName
	d.tree.Drop(obj.Path)
	d.tree.Put(np, e)
	return e, nil
}

// Move 移动到另一个目录。
func (d *Pan123) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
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
	if err := d.call(ctx, http.MethodPost, "/api/v1/file/move", nil, map[string]any{"fileIDs": []int64{atoi(e.ID)}, "toParentFileID": atoi(dd.ID)}, nil); err != nil {
		return driver.Entry{}, err
	}
	d.tree.Drop(obj.Path)
	d.tree.Put(np, e)
	return e, nil
}

// Copy 只支持文件：用源文件的 MD5 在目标目录“秒传”一份。目录和秒传不成功时请上层兜底。
func (d *Pan123) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if e.IsDir || e.Hashes["md5"] == "" {
		return driver.Entry{}, driver.ErrNotSupported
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
	cr, err := d.create(ctx, dd.ID, e.Name, e.Hashes["md5"], e.Size, 1)
	if err != nil {
		return driver.Entry{}, err
	}
	if !cr.Reuse || cr.FileID == 0 {
		return driver.Entry{}, driver.ErrNotSupported
	}
	ne := e
	ne.ID, ne.ModTime = strconv.FormatInt(cr.FileID, 10), time.Now()
	d.tree.Put(np, ne)
	return ne, nil
}

// Remove 删除文件或目录（进入网盘的回收站）。
func (d *Pan123) Remove(ctx context.Context, obj driver.Ref) error {
	if cnbase.IsRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return err
	}
	if err := d.call(ctx, http.MethodPost, "/api/v1/file/trash", nil, map[string]any{"fileIDs": []int64{atoi(e.ID)}}, nil); err != nil {
		return err
	}
	d.tree.Drop(obj.Path)
	return nil
}

// Space 报告容量（永久空间加临时空间）。
func (d *Pan123) Space(ctx context.Context) (int64, int64, error) {
	var resp struct {
		SpaceUsed      int64 `json:"spaceUsed"`
		SpacePermanent int64 `json:"spacePermanent"`
		SpaceTemp      int64 `json:"spaceTemp"`
	}
	if err := d.call(ctx, http.MethodGet, "/api/v1/user/info", nil, nil, &resp); err != nil {
		return 0, 0, err
	}
	return resp.SpaceUsed, resp.SpacePermanent + resp.SpaceTemp, nil
}

type createResp struct {
	FileID      int64    `json:"fileID"`
	PreuploadID string   `json:"preuploadID"`
	Reuse       bool     `json:"reuse"`
	SliceSize   int64    `json:"sliceSize"`
	Servers     []string `json:"servers"`
}

// create 创建文件（v2）。duplicate：1 保留两者，2 覆盖。
func (d *Pan123) create(ctx context.Context, parent, name, etag string, size int64, duplicate int) (createResp, error) {
	var cr createResp
	err := d.call(ctx, http.MethodPost, "/upload/v2/file/create", nil, map[string]any{
		"parentFileId": atoi(parent), "filename": name, "etag": strings.ToLower(etag),
		"size": size, "duplicate": duplicate, "containDir": false,
	}, &cr)
	return cr, err
}

// Put 上传文件：先落盘算 MD5，create（命中时秒传），否则并发上传各分片，最后轮询 upload_complete。
func (d *Pan123) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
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
	dup := 1
	if had {
		dup = 2
	}
	cr, err := d.create(ctx, pd.ID, up.Name, sp.MD5, sp.Size, dup)
	if err != nil {
		return driver.Entry{}, err
	}
	fileID := cr.FileID
	if !cr.Reuse || fileID == 0 {
		if cr.PreuploadID == "" || len(cr.Servers) == 0 || cr.SliceSize <= 0 {
			return driver.Entry{}, errors.New("网盘没有返回上传信息")
		}
		server := strings.TrimSuffix(cr.Servers[0], "/")
		n := cnbase.PartCount(sp.Size, cr.SliceSize)
		err = cnbase.RunParts(ctx, cnbase.Concurrency(d.env), n, func(ctx context.Context, i int) error {
			sec := sp.Section(int64(i)*cr.SliceSize, cr.SliceSize)
			sum := md5.New()
			if _, err := io.Copy(sum, io.NewSectionReader(sec, 0, sec.Size())); err != nil {
				return err
			}
			return cnbase.Retry(ctx, 3, func() error {
				return d.uploadSlice(ctx, server, cr.PreuploadID, i+1, fmt.Sprintf("%x", sum.Sum(nil)), up.Name, sec)
			})
		})
		if err != nil {
			return driver.Entry{}, err
		}
		if fileID, err = d.complete(ctx, cr.PreuploadID); err != nil {
			return driver.Entry{}, err
		}
	}
	e := driver.Entry{Name: up.Name, Size: sp.Size, ModTime: time.Now(), ID: strconv.FormatInt(fileID, 10), Hashes: map[string]string{"md5": sp.MD5}}
	d.tree.Put(p, e)
	return e, nil
}

// complete 通知网盘上传完毕。合并需要时间，completed 为假时每秒轮询一次，最多一分钟。
func (d *Pan123) complete(ctx context.Context, preuploadID string) (int64, error) {
	var last error
	for i := 0; i < 60; i++ {
		var resp struct {
			Completed bool  `json:"completed"`
			FileID    int64 `json:"fileID"`
		}
		err := d.call(ctx, http.MethodPost, "/upload/v2/file/upload_complete", nil, map[string]any{"preuploadID": preuploadID}, &resp)
		if err == nil && resp.Completed && resp.FileID != 0 {
			return resp.FileID, nil
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		last = err
		if err := cnbase.Sleep(ctx, time.Second); err != nil {
			return 0, err
		}
	}
	if last != nil {
		return 0, last
	}
	return 0, errors.New("网盘迟迟没有确认上传结果")
}

// uploadSlice 上传一个分片（multipart 表单）。
func (d *Pan123) uploadSlice(ctx context.Context, server, preuploadID string, no int, sliceMD5, name string, sec *io.SectionReader) error {
	tok, err := d.token(ctx)
	if err != nil {
		return cnbase.Permanent(err)
	}
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	_ = mw.WriteField("preuploadID", preuploadID)
	_ = mw.WriteField("sliceNo", strconv.Itoa(no))
	_ = mw.WriteField("sliceMD5", sliceMD5)
	if _, err := mw.CreateFormFile("slice", fmt.Sprintf("%s.part%d", name, no)); err != nil {
		return cnbase.Permanent(err)
	}
	hl := head.Len()
	if err := mw.Close(); err != nil {
		return cnbase.Permanent(err)
	}
	all := head.Bytes()
	body := io.MultiReader(bytes.NewReader(all[:hl]), io.NewSectionReader(sec, 0, sec.Size()), bytes.NewReader(all[hl:]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/upload/v2/file/slice", body)
	if err != nil {
		return cnbase.Permanent(err)
	}
	req.ContentLength = int64(len(all)) + sec.Size()
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Platform", "open_platform")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	status, _, data, err := cnbase.Do(d.http, req)
	if err != nil {
		return err
	}
	var r baseResp
	_ = json.Unmarshal(data, &r)
	if status != http.StatusOK || r.Code != 0 {
		code := strconv.Itoa(r.Code)
		if status != http.StatusOK {
			code = strconv.Itoa(status)
		}
		return &cnbase.APIError{Code: code, Msg: r.Message}
	}
	return nil
}
