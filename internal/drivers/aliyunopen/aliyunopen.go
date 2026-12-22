// Package aliyunopen 是阿里云盘开放平台的驱动。
// 只用用户自己在开放平台申请的应用（client_id/client_secret）刷新令牌，不经过任何第三方中转服务。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/aliyundrive_open：接口地址、分片大小、秒传校验码的算法。
package aliyunopen

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// Config 是阿里云盘开放平台的配置。
type Config struct {
	ClientID     string `json:"client_id" label:"应用 ID（client_id）" required:"true" help:"在阿里云盘开放平台（https://www.alipan.com/developer）创建自己的应用后，在应用详情里查看"`
	ClientSecret string `json:"client_secret" label:"应用密钥（client_secret）" secret:"true" required:"true" help:"和应用 ID 在同一个页面"`
	RefreshToken string `json:"refresh_token" label:"刷新令牌（refresh_token）" secret:"true" required:"true" help:"用自己的应用完成一次 OAuth 授权得到；之后程序会自动刷新并保存新的令牌"`
	AccessToken  string `json:"access_token" label:"访问令牌（access_token）" secret:"true" help:"可以留空，程序会自动获取并保存"`
	DriveType    string `json:"drive_type" label:"空间" type:"select" options:"resource,backup,default" default:"resource" help:"resource 是资源库，backup 是备份盘，default 是账号的默认空间"`
	RootID       string `json:"root_id" label:"根目录 ID" default:"root" help:"只显示这个文件夹里的内容：网页版打开文件夹后地址栏最后一段就是它的 ID；root 表示整个空间"`
	RemoveWay    string `json:"remove_way" label:"删除方式" type:"select" options:"trash,delete" default:"trash" help:"trash 放进回收站，delete 直接永久删除"`
	RapidUpload  bool   `json:"rapid_upload" label:"尝试秒传" help:"上传前先把文件写到临时目录并计算 SHA-1，网盘里已有相同内容时不用再传数据"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "aliyun-open", Name: "阿里云盘（开放平台）", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		IDBased: true,
		New:     func() driver.Driver { return &Aliyun{} },
	})
}

const defaultAPI = "https://openapi.alipan.com"

// Aliyun 是阿里云盘开放平台驱动。
type Aliyun struct {
	cfg     Config
	env     driver.Env
	http    *http.Client
	api     string // 接口地址；测试时指向假服务端
	partSz  int64  // 非零时固定分片大小（测试用）
	driveID string
	tree    *cnbase.Tree

	mu     sync.Mutex // 保护 access 和 cfg.RefreshToken
	access string

	// 开放平台按用户和应用限流：列表约 4 次/秒，取链接约 1 次/秒，其余约 15 次/秒。
	limList, limLink, limOther *cnbase.Limiter
}

// Init 读取配置、必要时刷新令牌、取得空间 ID。
func (a *Aliyun) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&a.cfg); err != nil {
		return err
	}
	a.env, a.http = env, env.HTTP()
	if a.api == "" {
		a.api = defaultAPI
	}
	if strings.TrimSpace(a.cfg.ClientID) == "" || a.cfg.ClientSecret == "" || a.cfg.RefreshToken == "" {
		return errors.New("请填写应用 ID、应用密钥和刷新令牌")
	}
	if a.cfg.RootID == "" {
		a.cfg.RootID = "root"
	}
	if a.cfg.DriveType == "" {
		a.cfg.DriveType = "resource"
	}
	if a.limList == nil {
		a.limList, a.limLink, a.limOther = cnbase.NewLimiter(3.9), cnbase.NewLimiter(0.9), cnbase.NewLimiter(14.9)
	}
	a.access = a.cfg.AccessToken
	if a.access == "" {
		if err := a.refresh(ctx, ""); err != nil {
			return err
		}
	}
	var info map[string]any
	if err := a.call(ctx, a.limOther, "/adrive/v1.0/user/getDriveInfo", map[string]any{}, &info); err != nil {
		return fmt.Errorf("读取空间信息失败：%w", err)
	}
	id, _ := info[a.cfg.DriveType+"_drive_id"].(string)
	if id == "" {
		return errors.New("这个账号没有所选的空间")
	}
	a.driveID = id
	a.tree = cnbase.NewTree(a.cfg.RootID, a.listDir)
	return nil
}

// Close 无需释放。
func (a *Aliyun) Close() error { return nil }

type errResp struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (a *Aliyun) token() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.access
}

// refresh 用 refresh_token 换新令牌并写回。used 是调用方刚才用过的访问令牌：别的请求已经换过了就不再换。
func (a *Aliyun) refresh(ctx context.Context, used string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.access != "" && a.access != used {
		return nil
	}
	// 刷新过程不跟随调用方取消：网盘一旦发出新令牌，旧的就作废了，必须把新令牌收下并保存。
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		errResp
	}
	err := cnbase.Retry(rctx, 3, func() error {
		body, _ := json.Marshal(map[string]string{
			"client_id": a.cfg.ClientID, "client_secret": a.cfg.ClientSecret,
			"grant_type": "refresh_token", "refresh_token": a.cfg.RefreshToken,
		})
		req, err := http.NewRequestWithContext(rctx, http.MethodPost, a.api+"/oauth/access_token", bytes.NewReader(body))
		if err != nil {
			return cnbase.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/json")
		status, _, b, err := cnbase.Do(a.http, req)
		if err != nil {
			return err
		}
		out = struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			errResp
		}{}
		_ = json.Unmarshal(b, &out)
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status), Msg: out.Message}
		}
		if status != http.StatusOK || out.AccessToken == "" || out.RefreshToken == "" {
			return cnbase.Permanent(fmt.Errorf("刷新令牌失败：%w", &cnbase.APIError{Code: out.Code, Msg: out.Message}))
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.access = out.AccessToken
	a.cfg.RefreshToken = out.RefreshToken
	a.env.Logger().Info("阿里云盘令牌已刷新")
	if err := cnbase.SaveSecret(a.env, "refresh_token", out.RefreshToken); err != nil {
		return err
	}
	if err := cnbase.SaveSecret(a.env, "access_token", out.AccessToken); err != nil {
		a.env.Logger().Warn("访问令牌没有保存，下次启动会重新获取", "err", err)
	}
	return nil
}

// call 发出一次接口请求（POST JSON）。令牌失效时刷新后重试，限流和服务端错误时退避重试。
func (a *Aliyun) call(ctx context.Context, lim *cnbase.Limiter, uri string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	refreshed := false
	return cnbase.Retry(ctx, 5, func() error {
		if err := lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		tok := a.token()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.api+uri, bytes.NewReader(data))
		if err != nil {
			return cnbase.Permanent(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		status, _, b, err := cnbase.Do(a.http, req)
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(b, out); err != nil {
				return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
			}
			return nil
		}
		var e errResp
		_ = json.Unmarshal(b, &e)
		switch {
		case status == http.StatusUnauthorized || e.Code == "AccessTokenInvalid" || e.Code == "AccessTokenExpired" || e.Code == "I400JD":
			if refreshed {
				return cnbase.Permanent(&cnbase.APIError{Code: e.Code, Msg: e.Message})
			}
			refreshed = true
			if err := a.refresh(ctx, tok); err != nil {
				return cnbase.Permanent(err)
			}
			return cnbase.RetryNow
		case strings.HasPrefix(e.Code, "NotFound") || status == http.StatusNotFound:
			return driver.ErrNotFound
		case strings.HasPrefix(e.Code, "AlreadyExist"):
			return driver.ErrExists
		case status == http.StatusTooManyRequests || e.Code == "TooManyRequests" || status >= 500:
			return &cnbase.APIError{Code: strconv.Itoa(status), Msg: e.Message}
		}
		return cnbase.Permanent(&cnbase.APIError{Code: e.Code, Msg: e.Message})
	})
}

type file struct {
	FileID      string    `json:"file_id"`
	Name        string    `json:"name"`
	FileName    string    `json:"file_name"`
	Type        string    `json:"type"`
	Size        int64     `json:"size"`
	ContentHash string    `json:"content_hash"`
	Thumbnail   string    `json:"thumbnail"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (f file) entry() driver.Entry {
	name := f.Name
	if name == "" {
		name = f.FileName
	}
	e := driver.Entry{Name: name, Size: f.Size, ModTime: f.UpdatedAt, IsDir: f.Type == "folder", ID: f.FileID, Thumb: f.Thumbnail}
	if f.ContentHash != "" && !e.IsDir {
		e.Hashes = map[string]string{"sha1": strings.ToLower(f.ContentHash)}
	}
	return e
}

// listDir 列出目录的全部内容（按 marker 翻页）。
func (a *Aliyun) listDir(ctx context.Context, _ string, id string) ([]driver.Entry, error) {
	var out []driver.Entry
	marker := ""
	for {
		var resp struct {
			Items      []file `json:"items"`
			NextMarker string `json:"next_marker"`
		}
		err := a.call(ctx, a.limList, "/adrive/v1.0/openFile/list", map[string]any{
			"drive_id": a.driveID, "parent_file_id": id, "limit": 100, "marker": marker,
			"order_by": "name", "order_direction": "ASC",
		}, &resp)
		if err != nil {
			return nil, err
		}
		for _, f := range resp.Items {
			out = append(out, f.entry())
		}
		if resp.NextMarker == "" {
			return out, nil
		}
		marker = resp.NextMarker
	}
}

// List 列出目录。
func (a *Aliyun) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	d, err := a.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return nil, err
	}
	return a.tree.List(ctx, dir.Path, d.ID)
}

// Stat 取单个对象的最新信息。
func (a *Aliyun) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	e, err := a.tree.Lookup(ctx, obj.Path)
	if err != nil || cnbase.IsRoot(obj.Path) {
		return e, err
	}
	var f file
	if err := a.call(ctx, a.limOther, "/adrive/v1.0/openFile/get", map[string]any{"drive_id": a.driveID, "file_id": e.ID}, &f); err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			a.tree.Drop(obj.Path)
		}
		return driver.Entry{}, err
	}
	ne := f.entry()
	a.tree.Put(obj.Path, ne)
	return ne, nil
}

// Open 取有效期内的下载地址，可以直接跳转。
func (a *Aliyun) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := a.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	var resp struct {
		URL        string `json:"url"`
		Expiration string `json:"expiration"`
	}
	err = a.call(ctx, a.limLink, "/adrive/v1.0/openFile/getDownloadUrl", map[string]any{
		"drive_id": a.driveID, "file_id": e.ID, "expire_sec": 14400,
	}, &resp)
	if err != nil {
		return nil, err
	}
	if resp.URL == "" {
		return nil, errors.New("网盘没有返回下载地址")
	}
	exp := time.Now().Add(15 * time.Minute)
	if t, err := time.Parse(time.RFC3339, resp.Expiration); err == nil && t.After(time.Now()) {
		exp = t
	}
	return &driver.Link{URL: resp.URL, Expires: exp, Size: e.Size, ModTime: e.ModTime}, nil
}

// exists 报告 dir 下是否已有名为 name 的对象，有的话返回它。
func (a *Aliyun) exists(ctx context.Context, dir, name string) (driver.Entry, bool, error) {
	e, err := a.tree.Lookup(ctx, path.Join(dir, name))
	if errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, false, nil
	}
	if err != nil {
		return driver.Entry{}, false, err
	}
	return e, true, nil
}

// Mkdir 新建目录。
func (a *Aliyun) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cnbase.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	pd, err := a.tree.LookupDir(ctx, parent.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if _, ok, err := a.exists(ctx, parent.Path, name); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	var resp struct {
		file
		Exist bool `json:"exist"`
	}
	err = a.call(ctx, a.limOther, "/adrive/v1.0/openFile/create", map[string]any{
		"drive_id": a.driveID, "parent_file_id": pd.ID, "name": name, "type": "folder", "check_name_mode": "refuse",
	}, &resp)
	if err != nil {
		return driver.Entry{}, err
	}
	if resp.Exist {
		return driver.Entry{}, driver.ErrExists
	}
	e := resp.entry()
	e.Name, e.IsDir = name, true
	if e.ModTime.IsZero() {
		e.ModTime = time.Now()
	}
	a.tree.Put(path.Join(parent.Path, name), e)
	return e, nil
}

// Rename 在原目录内改名。
func (a *Aliyun) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cnbase.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	if cnbase.IsRoot(obj.Path) {
		return driver.Entry{}, cnbase.ErrRoot
	}
	e, err := a.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	dir := path.Dir(cnbase.Clean(obj.Path))
	if _, ok, err := a.exists(ctx, dir, newName); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	var f file
	err = a.call(ctx, a.limOther, "/adrive/v1.0/openFile/update", map[string]any{
		"drive_id": a.driveID, "file_id": e.ID, "name": newName, "check_name_mode": "refuse",
	}, &f)
	if err != nil {
		return driver.Entry{}, err
	}
	ne := f.entry()
	if ne.ID == "" {
		ne = e
	}
	ne.Name = newName
	a.tree.Drop(obj.Path)
	a.tree.Put(path.Join(dir, newName), ne)
	return ne, nil
}

type moveResp struct {
	Exist  bool   `json:"exist"`
	FileID string `json:"file_id"`
}

// Move 移动到同一空间的另一个目录。
func (a *Aliyun) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return a.transfer(ctx, obj, dstDir, "/adrive/v1.0/openFile/move", true)
}

// Copy 复制到同一空间的另一个目录。
func (a *Aliyun) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return a.transfer(ctx, obj, dstDir, "/adrive/v1.0/openFile/copy", false)
}

func (a *Aliyun) transfer(ctx context.Context, obj, dstDir driver.Ref, uri string, move bool) (driver.Entry, error) {
	if cnbase.IsRoot(obj.Path) {
		return driver.Entry{}, cnbase.ErrRoot
	}
	e, err := a.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	dd, err := a.tree.LookupDir(ctx, dstDir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	if _, ok, err := a.exists(ctx, dstDir.Path, e.Name); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	body := map[string]any{"drive_id": a.driveID, "file_id": e.ID, "to_parent_file_id": dd.ID}
	if move {
		body["check_name_mode"] = "refuse"
	} else {
		body["auto_rename"] = false
	}
	var resp moveResp
	if err := a.call(ctx, a.limOther, uri, body, &resp); err != nil {
		return driver.Entry{}, err
	}
	if resp.Exist {
		return driver.Entry{}, driver.ErrExists
	}
	ne := e
	if resp.FileID != "" {
		ne.ID = resp.FileID
	}
	ne.ModTime = time.Now()
	if move {
		a.tree.Drop(obj.Path)
	}
	a.tree.Put(path.Join(dstDir.Path, e.Name), ne)
	return ne, nil
}

// Remove 删除文件或目录（按配置放进回收站或永久删除）。
func (a *Aliyun) Remove(ctx context.Context, obj driver.Ref) error {
	if cnbase.IsRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	e, err := a.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return err
	}
	if err := a.removeID(ctx, e.ID); err != nil {
		return err
	}
	a.tree.Drop(obj.Path)
	return nil
}

func (a *Aliyun) removeID(ctx context.Context, id string) error {
	uri := "/adrive/v1.0/openFile/recyclebin/trash"
	if a.cfg.RemoveWay == "delete" {
		uri = "/adrive/v1.0/openFile/delete"
	}
	return a.call(ctx, a.limOther, uri, map[string]any{"drive_id": a.driveID, "file_id": id}, nil)
}

// TrashKind 实现 driver.TrashReporter：设成直接删除时，删掉就没了。
func (a *Aliyun) TrashKind() driver.TrashKind {
	if a.cfg.RemoveWay == "delete" {
		return driver.TrashNone
	}
	return driver.TrashNative
}

// Space 报告容量。
func (a *Aliyun) Space(ctx context.Context) (int64, int64, error) {
	var resp struct {
		Info struct {
			Total int64 `json:"total_size"`
			Used  int64 `json:"used_size"`
		} `json:"personal_space_info"`
	}
	if err := a.call(ctx, a.limOther, "/adrive/v1.0/user/getSpaceInfo", map[string]any{}, &resp); err != nil {
		return 0, 0, err
	}
	return resp.Info.Used, resp.Info.Total, nil
}

type partInfo struct {
	PartNumber int    `json:"part_number"`
	UploadURL  string `json:"upload_url"`
}

type createResp struct {
	FileID       string     `json:"file_id"`
	UploadID     string     `json:"upload_id"`
	RapidUpload  bool       `json:"rapid_upload"`
	Exist        bool       `json:"exist"`
	PartInfoList []partInfo `json:"part_info_list"`
}

func partList(n int) []map[string]int {
	out := make([]map[string]int, n)
	for i := range out {
		out[i] = map[string]int{"part_number": i + 1}
	}
	return out
}

// proofCode 是秒传时证明“确实持有这个文件”的校验码：用访问令牌的 MD5 决定读取文件的哪 8 个字节。
func proofCode(token string, sp *cnbase.Spool) (string, error) {
	if sp.Size == 0 {
		return "", nil
	}
	sum := md5.Sum([]byte(token))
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

// Put 上传文件：先 create 拿到各分片的上传地址，按顺序 PUT 每一片，最后 complete。
// 开了秒传时先落盘算 SHA-1；大小未知时也要先落盘。
func (a *Aliyun) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cnbase.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	pd, err := a.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return driver.Entry{}, err
	}
	old, had, err := a.exists(ctx, dir.Path, up.Name)
	if err != nil {
		return driver.Entry{}, err
	}
	if had && (!up.Overwrite || old.IsDir) {
		return driver.Entry{}, driver.ErrExists
	}
	src, size := up.Reader, up.Size
	var sp *cnbase.Spool
	if a.cfg.RapidUpload || size < 0 {
		sp, err = cnbase.NewSpool(ctx, up.Reader, up.Size, 0)
		if err != nil {
			return driver.Entry{}, err
		}
		defer sp.Close()
		src, size = sp.Section(0, sp.Size), sp.Size
	}
	ps := cnbase.TieredPartSize(size)
	if a.partSz > 0 {
		ps = a.partSz
	}
	count := cnbase.PartCount(size, ps)
	mode := "refuse"
	if had {
		// 先传一个同名的新文件，成功后再删掉旧的：上传失败时旧文件还在。
		mode = "ignore"
	}
	body := map[string]any{
		"drive_id": a.driveID, "parent_file_id": pd.ID, "name": up.Name, "type": "file",
		"check_name_mode": mode, "size": size, "part_info_list": partList(count),
	}
	if !up.ModTime.IsZero() {
		body["local_modified_at"] = up.ModTime.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	if a.cfg.RapidUpload && sp != nil {
		proof, err := proofCode(a.token(), sp)
		if err != nil {
			return driver.Entry{}, err
		}
		body["content_hash_name"] = "sha1"
		body["content_hash"] = strings.ToUpper(sp.SHA1)
		body["proof_version"] = "v1"
		body["proof_code"] = proof
	}
	var cr createResp
	if err := a.call(ctx, a.limOther, "/adrive/v1.0/openFile/create", body, &cr); err != nil {
		return driver.Entry{}, err
	}
	if cr.Exist && !had {
		return driver.Entry{}, driver.ErrExists
	}
	if !cr.RapidUpload {
		if len(cr.PartInfoList) != count {
			return driver.Entry{}, errors.New("网盘返回的分片数量不对")
		}
		got := time.Now()
		var urlMu sync.Mutex
		// 开放平台要求分片按顺序上传，这里固定一次一片。
		err = cnbase.StreamParts(ctx, src, size, ps, 1, func(ctx context.Context, i int, data []byte) error {
			urlMu.Lock()
			if time.Since(got) > 50*time.Minute {
				// 上传地址大约一小时过期，提前换一批。
				var r createResp
				if err := a.call(ctx, a.limOther, "/adrive/v1.0/openFile/getUploadUrl", map[string]any{
					"drive_id": a.driveID, "file_id": cr.FileID, "upload_id": cr.UploadID, "part_info_list": partList(count),
				}, &r); err != nil {
					urlMu.Unlock()
					return err
				}
				if len(r.PartInfoList) == count {
					cr.PartInfoList, got = r.PartInfoList, time.Now()
				}
			}
			u := cr.PartInfoList[i].UploadURL
			urlMu.Unlock()
			return cnbase.Retry(ctx, 3, func() error { return a.putPart(ctx, u, data) })
		})
		if err != nil {
			return driver.Entry{}, err
		}
	}
	var f file
	if err := a.call(ctx, a.limOther, "/adrive/v1.0/openFile/complete", map[string]any{
		"drive_id": a.driveID, "file_id": cr.FileID, "upload_id": cr.UploadID,
	}, &f); err != nil {
		return driver.Entry{}, err
	}
	e := f.entry()
	if e.ID == "" {
		e.ID = cr.FileID
	}
	e.Name, e.IsDir = up.Name, false
	if e.Size == 0 {
		e.Size = size
	}
	if e.ModTime.IsZero() {
		e.ModTime = time.Now()
	}
	if had && old.ID != e.ID {
		if err := a.removeID(ctx, old.ID); err != nil {
			a.env.Logger().Warn("覆盖上传后删除旧文件失败", "err", err)
		}
	}
	a.tree.Put(path.Join(dir.Path, up.Name), e)
	return e, nil
}

func (a *Aliyun) putPart(ctx context.Context, u string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(data))
	if err != nil {
		return cnbase.Permanent(err)
	}
	req.ContentLength = int64(len(data))
	status, _, _, err := cnbase.Do(a.http, req)
	if err != nil {
		return err
	}
	// 409 表示这一片已经传过了（重试时会遇到）。
	if status != http.StatusOK && status != http.StatusConflict {
		return fmt.Errorf("上传分片失败（%d）", status)
	}
	return nil
}
