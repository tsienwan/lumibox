// Package onedrive 是 OneDrive 的驱动，走 Microsoft Graph 官方接口：
// 个人版、工作或学校账户、SharePoint 站点的文档库都可以挂；区域支持国际版和世纪互联。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/onedrive：区域和接口地址的对应、按路径寻址的写法。
package onedrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cloud"
)

// Config 是 OneDrive 存储的配置。
type Config struct {
	Region       string `json:"region" label:"区域" type:"select" options:"global,cn" default:"global" help:"global 是国际版（个人账户、工作或学校账户）；cn 是由世纪互联运营的 Microsoft 365"`
	Tenant       string `json:"tenant" label:"租户" default:"common" help:"个人账户和多租户应用填 common；只允许本组织账户登录的应用填租户 ID"`
	ClientID     string `json:"client_id" label:"应用程序（客户端）ID" required:"true" help:"在 Microsoft Entra 管理中心的“应用注册”里注册你自己的应用：重定向 URI 选“Web”并填 http://localhost:53682/，API 权限加上 Files.ReadWrite.All 和 offline_access（挂 SharePoint 时再加 Sites.ReadWrite.All）"`
	ClientSecret string `json:"client_secret" label:"客户端密码" secret:"true" help:"应用的“证书和密码”里新建的客户端密码的值（不是密码 ID）"`
	RefreshToken string `json:"refresh_token" label:"刷新令牌" secret:"true" required:"true" help:"在自己的电脑上运行 rclone authorize onedrive 客户端ID 客户端密码，在浏览器里登录授权后，从输出的 JSON 里复制 refresh_token。令牌只在你的电脑、微软和本服务器之间传递；微软换发新令牌后会自动保存"`
	SiteID       string `json:"site_id" label:"SharePoint 站点 ID" help:"挂 SharePoint 站点的文档库时填写；留空表示自己的 OneDrive"`
	DriveID      string `json:"drive_id" label:"驱动器 ID" help:"挂指定的驱动器时填写，优先于站点 ID；一般留空"`
	Root         string `json:"root" label:"根目录" help:"只显示这个目录下的内容，留空表示整个驱动器"`
	ChunkSize    int    `json:"chunk_size" label:"分片大小（MB）" default:"10" help:"大文件分片上传时每片的大小，1 到 60"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "onedrive", Name: "OneDrive", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative, SizeFirst: true,
		New: func() driver.Driver { return &OneDrive{} },
	})
}

// hosts 是一个区域的登录地址和接口地址。
type hosts struct {
	Login string
	Graph string
}

func regionHosts(region string) (hosts, error) {
	switch region {
	case "", "global":
		return hosts{Login: "https://login.microsoftonline.com", Graph: "https://graph.microsoft.com"}, nil
	case "cn":
		return hosts{Login: "https://login.chinacloudapi.cn", Graph: "https://microsoftgraph.chinacloudapi.cn"}, nil
	}
	return hosts{}, errors.New("区域不合法")
}

// smallLimit 以内的文件一次上传，更大的走上传会话。
const smallLimit = 4 << 20

// chunkUnit 是上传会话的分片必须对齐的大小（320 KiB）。
const chunkUnit = 320 << 10

// OneDrive 是 OneDrive 驱动。
type OneDrive struct {
	cfg   Config
	hosts *hosts // 测试可以预先填入假服务端的地址
	api   *cloud.Client
	poll  *http.Client // 轮询异步复制用：不跟随跳转
	drive string       // 驱动器的接口地址，例如 …/v1.0/me/drive
	root  string
	chunk int64
}

// Init 读取配置，换取访问令牌并确认根目录可用。
func (d *OneDrive) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	if d.hosts == nil {
		h, err := regionHosts(d.cfg.Region)
		if err != nil {
			return err
		}
		d.hosts = &h
	}
	if strings.TrimSpace(d.cfg.ClientID) == "" {
		return errors.New("请填写应用程序（客户端）ID")
	}
	tenant := strings.TrimSpace(d.cfg.Tenant)
	if tenant == "" {
		tenant = "common"
	}
	if !safeID(tenant) || !safeID(d.cfg.SiteID) || !safeID(d.cfg.DriveID) {
		return errors.New("租户、站点 ID 或驱动器 ID 里有不允许的字符")
	}
	ts := cloud.NewTokenSource(env, env.HTTP(), cloud.OAuth{
		TokenURL:     d.hosts.Login + "/" + tenant + "/oauth2/v2.0/token",
		ClientID:     strings.TrimSpace(d.cfg.ClientID),
		ClientSecret: d.cfg.ClientSecret,
		RefreshToken: d.cfg.RefreshToken,
		Service:      "OneDrive",
	})
	d.api = cloud.NewClient(env.HTTP(), ts, "OneDrive", env.Logger())
	d.api.ParseError = parseError
	d.poll = &http.Client{Transport: d.api.HTTP.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	graph := d.hosts.Graph + "/v1.0"
	switch {
	case strings.TrimSpace(d.cfg.DriveID) != "":
		d.drive = graph + "/drives/" + strings.TrimSpace(d.cfg.DriveID)
	case strings.TrimSpace(d.cfg.SiteID) != "":
		d.drive = graph + "/sites/" + strings.TrimSpace(d.cfg.SiteID) + "/drive"
	default:
		d.drive = graph + "/me/drive"
	}
	d.root = cloud.CleanPath(d.cfg.Root)
	mb := d.cfg.ChunkSize
	if mb <= 0 {
		mb = 10
	}
	if mb > 60 {
		mb = 60
	}
	d.chunk = int64(mb) << 20 / chunkUnit * chunkUnit

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	e, err := d.Stat(cctx, driver.Ref{Path: "/"})
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return errors.New("根目录不存在")
		}
		return fmt.Errorf("连接 OneDrive 失败：%w", err)
	}
	if !e.IsDir {
		return errors.New("根目录不是一个目录")
	}
	return nil
}

// Close 无需释放。
func (d *OneDrive) Close() error { return nil }

// safeID 检查拼进接口路径的标识里没有路径分隔符之类的字符。
func safeID(s string) bool {
	return !strings.ContainsAny(strings.TrimSpace(s), "/?#%\\ ")
}

// ---- 接口数据 ----

type item struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Size         int64     `json:"size"`
	LastModified time.Time `json:"lastModifiedDateTime"`
	Folder       *struct {
		ChildCount int `json:"childCount"`
	} `json:"folder"`
	File *struct {
		Hashes struct {
			SHA1     string `json:"sha1Hash"`
			SHA256   string `json:"sha256Hash"`
			QuickXor string `json:"quickXorHash"`
		} `json:"hashes"`
	} `json:"file"`
	Root           *struct{} `json:"root"`
	FileSystemInfo struct {
		LastModified time.Time `json:"lastModifiedDateTime"`
	} `json:"fileSystemInfo"`
	ParentReference struct {
		DriveID string `json:"driveId"`
		ID      string `json:"id"`
	} `json:"parentReference"`
	DownloadURL string `json:"@microsoft.graph.downloadUrl"`
}

func (it *item) isDir() bool { return it.Folder != nil || it.Root != nil }

func (it *item) entry() driver.Entry {
	e := driver.Entry{Name: it.Name, Size: it.Size, ModTime: it.FileSystemInfo.LastModified, IsDir: it.isDir(), ID: it.ID}
	if e.ModTime.IsZero() {
		e.ModTime = it.LastModified
	}
	if e.IsDir {
		e.Size = 0
	}
	if it.File != nil {
		h := map[string]string{}
		if v := it.File.Hashes.SHA1; v != "" {
			h["sha1"] = strings.ToLower(v)
		}
		if v := it.File.Hashes.SHA256; v != "" {
			h["sha256"] = strings.ToLower(v)
		}
		if v := it.File.Hashes.QuickXor; v != "" {
			h["quickxor"] = v
		}
		if len(h) > 0 {
			e.Hashes = h
		}
	}
	return e
}

type graphErr struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func parseError(status int, body []byte) (string, string, error) {
	var ge graphErr
	json.Unmarshal(body, &ge)
	code := ge.Error.Code
	switch {
	case code == "itemNotFound" || status == http.StatusNotFound:
		return code, ge.Error.Message, driver.ErrNotFound
	case code == "nameAlreadyExists" || (status == http.StatusConflict && code == ""):
		return code, ge.Error.Message, driver.ErrExists
	}
	return code, ge.Error.Message, nil
}

// ---- 地址 ----

func escapePath(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return "/" + strings.Join(segs, "/")
}

// pathURL 是按路径寻址的条目地址；suffix 是后面的动作（例如 /children）。p 是驱动器里的完整路径。
func (d *OneDrive) pathURL(p, suffix string) string {
	if p == "/" {
		return d.drive + "/root" + suffix
	}
	return d.drive + "/root:" + escapePath(p) + ":" + suffix
}

func (d *OneDrive) itemURL(id, suffix string) string {
	return d.drive + "/items/" + url.PathEscape(id) + suffix
}

func (d *OneDrive) full(p string) string { return cloud.Join(d.root, p) }

// ---- 读 ----

func (d *OneDrive) getItem(ctx context.Context, p string) (*item, error) {
	var it item
	if err := d.api.JSON(ctx, &cloud.Request{Method: http.MethodGet, URL: d.pathURL(d.full(p), "")}, &it); err != nil {
		return nil, err
	}
	return &it, nil
}

// List 列出目录，按 @odata.nextLink 翻页。
func (d *OneDrive) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	next := d.pathURL(d.full(dir.Path), "/children?$top=1000")
	var out []driver.Entry
	for next != "" {
		var page struct {
			Value    []item `json:"value"`
			NextLink string `json:"@odata.nextLink"`
		}
		if err := d.api.JSON(ctx, &cloud.Request{Method: http.MethodGet, URL: next}, &page); err != nil {
			return nil, err
		}
		for i := range page.Value {
			it := &page.Value[i]
			if it.Folder == nil && it.File == nil {
				continue // OneNote 笔记本之类的包，不能当文件下载
			}
			out = append(out, it.entry())
		}
		next = page.NextLink
	}
	return out, nil
}

// Stat 取单个条目。
func (d *OneDrive) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	it, err := d.getItem(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	e := it.entry()
	if cloud.CleanPath(obj.Path) == "/" {
		e.Name = ""
	}
	return e, nil
}

// downloadTTL 是下载地址的有效期。Graph 没有给出准确时间，实测约一小时，这里保守一些。
const downloadTTL = 45 * time.Minute

// Open 返回预先授权的下载地址，可以直接 302。
func (d *OneDrive) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	it, err := d.getItem(ctx, file.Path)
	if err != nil {
		return nil, err
	}
	if it.isDir() {
		return nil, errors.New("这是一个目录")
	}
	if it.DownloadURL == "" {
		return nil, errors.New("OneDrive 没有返回下载地址")
	}
	e := it.entry()
	return &driver.Link{URL: it.DownloadURL, Expires: time.Now().Add(downloadTTL), Size: e.Size, ModTime: e.ModTime}, nil
}

// Space 报告驱动器的容量。
func (d *OneDrive) Space(ctx context.Context) (int64, int64, error) {
	var dr struct {
		Quota struct {
			Used  int64 `json:"used"`
			Total int64 `json:"total"`
		} `json:"quota"`
	}
	if err := d.api.JSON(ctx, &cloud.Request{Method: http.MethodGet, URL: d.drive}, &dr); err != nil {
		return 0, 0, err
	}
	return dr.Quota.Used, dr.Quota.Total, nil
}

// ---- 写 ----

// Mkdir 新建目录，同名时返回 ErrExists。
func (d *OneDrive) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cloud.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	var it item
	err := d.api.JSON(ctx, &cloud.Request{Method: http.MethodPost, URL: d.pathURL(d.full(parent.Path), "/children"), JSON: map[string]any{
		"name": name, "folder": map[string]any{}, "@microsoft.graph.conflictBehavior": "fail",
	}}, &it)
	if err != nil {
		return driver.Entry{}, err
	}
	return it.entry(), nil
}

// Rename 在同一目录内改名，目标已存在时返回 ErrExists。
func (d *OneDrive) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cloud.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	if cloud.CleanPath(obj.Path) == "/" {
		return driver.Entry{}, cloud.ErrRenameRoot
	}
	src, err := d.getItem(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	var it item
	if err := d.api.JSON(ctx, &cloud.Request{Method: http.MethodPatch, URL: d.itemURL(src.ID, ""), JSON: map[string]any{"name": newName}}, &it); err != nil {
		return driver.Entry{}, err
	}
	return it.entry(), nil
}

// prepareTransfer 取源和目标目录，并检查目标位置是否可用。
func (d *OneDrive) prepareTransfer(ctx context.Context, obj, dstDir driver.Ref) (*item, *item, error) {
	sp, dp := cloud.CleanPath(obj.Path), cloud.CleanPath(dstDir.Path)
	if sp == "/" {
		return nil, nil, cloud.ErrMoveRoot
	}
	if dp == sp || strings.HasPrefix(dp, sp+"/") {
		return nil, nil, errors.New("不能移动到自己里面")
	}
	src, err := d.getItem(ctx, sp)
	if err != nil {
		return nil, nil, err
	}
	dst, err := d.getItem(ctx, dp)
	if err != nil {
		return nil, nil, err
	}
	if !dst.isDir() {
		return nil, nil, errors.New("目标不是一个目录")
	}
	if _, err := d.getItem(ctx, path.Join(dp, src.Name)); err == nil {
		return nil, nil, driver.ErrExists
	} else if !errors.Is(err, driver.ErrNotFound) {
		return nil, nil, err
	}
	return src, dst, nil
}

// Move 移动到同一驱动器里的另一个目录。
func (d *OneDrive) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	src, dst, err := d.prepareTransfer(ctx, obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	var it item
	err = d.api.JSON(ctx, &cloud.Request{Method: http.MethodPatch, URL: d.itemURL(src.ID, ""), JSON: map[string]any{
		"parentReference": map[string]any{"id": dst.ID},
	}}, &it)
	if err != nil {
		return driver.Entry{}, err
	}
	return it.entry(), nil
}

// Copy 复制到另一个目录。Graph 的复制是异步的：轮询进度直到完成。
func (d *OneDrive) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	src, dst, err := d.prepareTransfer(ctx, obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	ref := map[string]any{"id": dst.ID}
	if dst.ParentReference.DriveID != "" {
		ref["driveId"] = dst.ParentReference.DriveID
	}
	resp, err := d.api.Do(ctx, &cloud.Request{Method: http.MethodPost, URL: d.itemURL(src.ID, "/copy"), JSON: map[string]any{"parentReference": ref}})
	if err != nil {
		return driver.Entry{}, err
	}
	monitor := resp.Header.Get("Location")
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if monitor != "" {
		if err := d.waitCopy(ctx, monitor); err != nil {
			return driver.Entry{}, err
		}
	}
	return d.Stat(ctx, driver.Ref{Path: path.Join(cloud.CleanPath(dstDir.Path), src.Name)})
}

// waitCopy 轮询异步复制的进度地址（预先授权，不带令牌）。
func (d *OneDrive) waitCopy(ctx context.Context, monitor string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	wait := 500 * time.Millisecond
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor, nil)
		if err != nil {
			return err
		}
		resp, err := d.poll.Do(req)
		if err != nil {
			if !cloud.Retryable(err) {
				return err
			}
		} else {
			var st struct {
				Status string `json:"status"`
				Error  struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st)
			resp.Body.Close()
			switch {
			case resp.StatusCode >= 300 && resp.StatusCode < 400:
				return nil // 完成后跳转到新条目
			case resp.StatusCode >= 400 && resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500:
				return &cloud.HTTPError{Service: "OneDrive", Status: resp.StatusCode, Message: st.Error.Message}
			case st.Status == "completed":
				return nil
			case st.Status == "failed":
				return fmt.Errorf("OneDrive 复制失败：%s", cloud.Truncate(st.Error.Message, 300))
			}
		}
		if err := cloud.Sleep(ctx, wait); err != nil {
			return err
		}
		if wait < 5*time.Second {
			wait *= 2
		}
	}
}

// Remove 删除文件或目录（进 OneDrive 的回收站）。不允许删根目录。
func (d *OneDrive) Remove(ctx context.Context, obj driver.Ref) error {
	if cloud.CleanPath(obj.Path) == "/" {
		return cloud.ErrRemoveRoot
	}
	it, err := d.getItem(ctx, obj.Path)
	if err != nil {
		return err
	}
	resp, err := d.api.Do(ctx, &cloud.Request{Method: http.MethodDelete, URL: d.itemURL(it.ID, "")})
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// Put 上传文件：4 MB 以内一次 PUT，更大的建上传会话分片上传。
func (d *OneDrive) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cloud.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	dp := cloud.CleanPath(dir.Path)
	parent, err := d.getItem(ctx, dp)
	if err != nil {
		return driver.Entry{}, err
	}
	if !parent.isDir() {
		return driver.Entry{}, errors.New("目标不是一个目录")
	}
	dst := path.Join(dp, up.Name)
	if old, err := d.getItem(ctx, dst); err == nil {
		if !up.Overwrite {
			return driver.Entry{}, driver.ErrExists
		}
		if old.isDir() {
			return driver.Entry{}, errors.New("同名的目录已经存在")
		}
	} else if !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	conflict := "fail"
	if up.Overwrite {
		conflict = "replace"
	}

	data, small, err := cloud.ReadSmall(ctx, up.Reader, up.Size, smallLimit)
	if err != nil {
		return driver.Entry{}, err
	}
	if small {
		var it item
		err := d.api.JSON(ctx, &cloud.Request{
			Method: http.MethodPut, URL: d.pathURL(d.full(dst), "/content?@microsoft.graph.conflictBehavior="+conflict),
			Header: http.Header{"Content-Type": {"application/octet-stream"}}, Body: data,
		}, &it)
		if err != nil {
			return driver.Entry{}, err
		}
		return it.entry(), nil
	}
	if up.Size < 0 {
		return driver.Entry{}, errors.New("OneDrive 上传大文件需要事先知道文件大小")
	}
	return d.putSession(ctx, dst, conflict, up, io.MultiReader(bytes.NewReader(data), up.Reader))
}

func (d *OneDrive) putSession(ctx context.Context, dst, conflict string, up driver.Upload, r io.Reader) (driver.Entry, error) {
	meta := map[string]any{"@microsoft.graph.conflictBehavior": conflict}
	if !up.ModTime.IsZero() {
		meta["fileSystemInfo"] = map[string]any{"lastModifiedDateTime": up.ModTime.UTC().Format(time.RFC3339)}
	}
	var sess struct {
		UploadURL string `json:"uploadUrl"`
	}
	if err := d.api.JSON(ctx, &cloud.Request{Method: http.MethodPost, URL: d.pathURL(d.full(dst), "/createUploadSession"), JSON: map[string]any{"item": meta}}, &sess); err != nil {
		return driver.Entry{}, err
	}
	if sess.UploadURL == "" {
		return driver.Entry{}, errors.New("OneDrive 没有返回上传地址")
	}
	var final item
	_, err := cloud.UploadChunks(ctx, r, cloud.ChunkOptions{
		ChunkSize: d.chunk, Size: up.Size,
		Send: func(ctx context.Context, c cloud.Chunk) error {
			end := c.Offset + int64(len(c.Data)) - 1
			// 上传地址是预先授权的，不能带令牌。
			resp, err := d.api.Do(ctx, &cloud.Request{
				Method: http.MethodPut, URL: sess.UploadURL, NoAuth: true, Body: c.Data,
				Header: http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", c.Offset, end, c.Total)}},
			})
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if c.Last {
				return cloud.DecodeJSON(resp, &final, "OneDrive")
			}
			return cloud.DecodeJSON(resp, nil, "OneDrive")
		},
	})
	if err != nil {
		// 用新的上下文取消会话：原来的可能已经取消了。
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		if resp, derr := d.api.Do(cctx, &cloud.Request{Method: http.MethodDelete, URL: sess.UploadURL, NoAuth: true}); derr == nil {
			resp.Body.Close()
		}
		cancel()
		return driver.Entry{}, err
	}
	if final.ID == "" {
		return d.Stat(ctx, driver.Ref{Path: dst})
	}
	return final.entry(), nil
}
