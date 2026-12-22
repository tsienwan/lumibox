// Package cloud189 是天翼云盘（个人云和家庭云）的驱动。账号密码只提交给天翼官方的账号中心，
// 令牌只在官方接口刷新，不经过任何第三方中转服务。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/189pc：接口地址、请求签名（HMAC-SHA1）与参数加密（AES）、
// 列表与批量任务接口、分片上传（initMultiUpload → getMultiUploadUrls → commitMultiUploadFile）和分片大小规则。
package cloud189

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cnbase"
)

// Config 是天翼云盘的配置。
type Config struct {
	Username     string `json:"username" label:"账号" help:"天翼云盘的登录账号（手机号或邮箱）；填了刷新令牌时可以不填"`
	Password     string `json:"password" label:"密码" secret:"true" help:"天翼云盘的登录密码。只会按官方网页的方式在本机用 RSA 加密后提交给天翼账号中心；填了刷新令牌时可以不填，但令牌彻底失效后就无法自动重新登录"`
	RefreshToken string `json:"refresh_token" label:"刷新令牌（refresh_token）" secret:"true" help:"可以留空：用账号密码登录后程序会自动保存并按需刷新；也可以只填它而不填账号密码"`
	AccessToken  string `json:"access_token" label:"访问令牌（access_token）" secret:"true" help:"可以留空，程序会自动获取并保存"`
	Type         string `json:"type" label:"空间" type:"select" options:"personal,family" default:"personal" required:"true" help:"personal 是个人云，family 是家庭云"`
	FamilyID     string `json:"family_id" label:"家庭云 ID" help:"只在空间选 family 时使用；留空时自动选账号的第一个家庭"`
	RootID       string `json:"root_id" label:"根目录 ID" help:"只显示这个文件夹里的内容：网页版打开文件夹后地址里的数字 ID；留空表示整个空间"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "cloud189", Name: "天翼云盘", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		IDBased: true,
		New:     func() driver.Driver { return &Cloud189{} },
	})
}

const (
	defaultWeb    = "https://cloud.189.cn"
	defaultAuth   = "https://open.e.189.cn"
	defaultAPI    = "https://api.cloud.189.cn"
	defaultUpload = "https://upload.cloud.189.cn"
	userAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36" // hygiene:allow（版本号，不是 IP）
)

// cst 是天翼云盘接口时间的时区（返回的时间不带时区，是北京时间）。
var cst = time.FixedZone("UTC+8", 8*3600)

// Cloud189 是天翼云盘驱动。
type Cloud189 struct {
	cfg  Config
	env  driver.Env
	http *http.Client
	// 各个服务的地址；测试时指向假服务端。
	web, auth, api, upload string
	family                 bool
	tree                   *cnbase.Tree
	lim                    *cnbase.Limiter
	partSz                 int64         // 非零时固定分片大小（测试用）
	page                   int           // 列目录时每页的条数
	poll                   time.Duration // 查询批量任务的间隔

	mu   sync.Mutex // 保护 sess 和 cfg 里的令牌
	sess session
}

// Init 读取配置、登录、确定家庭云和根目录。
func (d *Cloud189) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	d.env, d.http = env, env.HTTP()
	if d.api == "" {
		d.web, d.auth, d.api, d.upload = defaultWeb, defaultAuth, defaultAPI, defaultUpload
	}
	if d.cfg.RefreshToken == "" && d.cfg.AccessToken == "" && (strings.TrimSpace(d.cfg.Username) == "" || d.cfg.Password == "") {
		return errors.New("请填写账号和密码，或者刷新令牌")
	}
	switch d.cfg.Type {
	case "", "personal":
		d.family = false
	case "family":
		d.family = true
	default:
		return errors.New("空间只能是 personal 或 family")
	}
	if d.lim == nil {
		d.lim = cnbase.NewLimiter(5)
	}
	if d.page == 0 {
		d.page = 200
	}
	if d.poll == 0 {
		d.poll = 400 * time.Millisecond
	}
	if err := d.renew(ctx, ""); err != nil {
		return err
	}
	if d.family && d.cfg.FamilyID == "" {
		var r struct {
			List []struct {
				FamilyID cnbase.Str `json:"familyId"`
			} `json:"familyInfoResp"`
		}
		if err := d.call(ctx, http.MethodGet, d.api+"/family/manage/getFamilyList.action", nil, nil, nil, true, &r); err != nil {
			return fmt.Errorf("读取家庭云失败：%w", err)
		}
		if len(r.List) == 0 || r.List[0].FamilyID == "" {
			return errors.New("这个账号没有家庭云，请填写家庭云 ID")
		}
		d.cfg.FamilyID = string(r.List[0].FamilyID)
	}
	root := d.cfg.RootID
	if root == "" && !d.family {
		root = "-11"
	}
	d.tree = cnbase.NewTree(root, d.listDir)
	if _, _, err := d.Space(ctx); err != nil {
		return fmt.Errorf("读取账号信息失败：%w", err)
	}
	return nil
}

// Close 无需释放。
func (d *Cloud189) Close() error { return nil }

func (d *Cloud189) current() session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sess
}

// signature 是接口请求的签名：HMAC-SHA1(sessionSecret, SessionKey=…&Operate=…&RequestURI=…&Date=…[&params=…])。
func signature(secret, key, method, uri, date, params string) string {
	mac := hmac.New(sha1.New, []byte(secret))
	data := "SessionKey=" + key + "&Operate=" + method + "&RequestURI=" + uri + "&Date=" + date
	if params != "" {
		data += "&params=" + params
	}
	mac.Write([]byte(data))
	return strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
}

// encodeParams 把参数按键名排序拼成 k=v&k=v（不转义，和官方客户端一致）。
func encodeParams(p map[string]string) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + p[k]
	}
	return strings.Join(parts, "&")
}

type respErr struct {
	ResCode    json.RawMessage `json:"res_code"`
	ResMessage string          `json:"res_message"`
	Code       string          `json:"code"`
	Msg        string          `json:"msg"`
	Message    string          `json:"message"`
	ErrorCode  string          `json:"errorCode"`
	ErrorMsg   string          `json:"errorMsg"`
}

// err 返回响应里的业务错误；没有错误时返回 nil。
func (e respErr) err() *cnbase.APIError {
	if c := resCode(e.ResCode); c != "" {
		return &cnbase.APIError{Code: c, Msg: e.ResMessage}
	}
	if e.Code != "" && e.Code != "SUCCESS" {
		return &cnbase.APIError{Code: e.Code, Msg: e.Msg + e.Message}
	}
	if e.ErrorCode != "" {
		return &cnbase.APIError{Code: e.ErrorCode, Msg: e.ErrorMsg}
	}
	return nil
}

// mapErr 把天翼的错误码映射成 driver 的错误。
func mapErr(e *cnbase.APIError) error {
	switch c := e.Code; {
	case strings.Contains(c, "NotFound") || strings.Contains(c, "NotExist") || strings.Contains(c, "NoSuch"):
		return driver.ErrNotFound
	case strings.Contains(c, "AlreadyExist") || strings.Contains(c, "SameName"):
		return driver.ErrExists
	}
	return cnbase.Permanent(e)
}

// call 发出一次签名的接口请求。q 是查询参数；form 不为空时作为表单请求体；enc 不为空时加密后放进 params。
// family 表示用家庭云的会话签名。会话失效时重新取得会话后重试一次。
func (d *Cloud189) call(ctx context.Context, method, fullURL string, q, form url.Values, enc map[string]string, family bool, out any) error {
	renewed := false
	return cnbase.Retry(ctx, 5, func() error {
		if err := d.lim.Wait(ctx); err != nil {
			return cnbase.Permanent(err)
		}
		s := d.current()
		key, secret := s.SessionKey, s.SessionSecret
		if family {
			key, secret = s.FamilySessionKey, s.FamilySessionSecret
		}
		u, err := url.Parse(fullURL)
		if err != nil {
			return cnbase.Permanent(err)
		}
		qq := clientSuffix()
		for k, v := range q {
			qq[k] = v
		}
		params := ""
		if enc != nil {
			if len(secret) < 16 {
				return cnbase.Permanent(errors.New("天翼云盘的会话不完整"))
			}
			if params, err = aesECB(encodeParams(enc), secret[:16]); err != nil {
				return cnbase.Permanent(err)
			}
			qq.Set("params", params)
		}
		u.RawQuery = qq.Encode()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
		if err != nil {
			return cnbase.Permanent(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		date := time.Now().UTC().Format(http.TimeFormat)
		req.Header.Set("Accept", "application/json;charset=UTF-8")
		req.Header.Set("Referer", d.web)
		req.Header.Set("Date", date)
		req.Header.Set("SessionKey", key)
		req.Header.Set("X-Request-ID", reqID())
		req.Header.Set("Signature", signature(secret, key, method, u.Path, date, params))
		status, _, b, err := cnbase.Do(d.http, req)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "InvalidSessionKey") || strings.Contains(string(b), "userSessionBO is null") {
			if renewed {
				return cnbase.Permanent(errors.New("天翼云盘的会话失效了，重新登录后仍然不行"))
			}
			renewed = true
			if err := d.renew(ctx, s.SessionKey); err != nil {
				return cnbase.Permanent(err)
			}
			return cnbase.RetryNow
		}
		var e respErr
		_ = json.Unmarshal(b, &e)
		if ae := e.err(); ae != nil {
			if status >= 500 {
				return ae
			}
			return mapErr(ae)
		}
		if status >= 500 || status == http.StatusTooManyRequests {
			return &cnbase.APIError{Code: strconv.Itoa(status)}
		}
		if status >= 400 {
			if status == http.StatusNotFound {
				return driver.ErrNotFound
			}
			return cnbase.Permanent(&cnbase.APIError{Code: strconv.Itoa(status)})
		}
		if out != nil {
			if err := json.Unmarshal(b, out); err != nil {
				return cnbase.Permanent(fmt.Errorf("网盘的响应格式不对：%w", err))
			}
		}
		return nil
	})
}

// apiURL 返回个人云或家庭云的接口地址。
func (d *Cloud189) apiURL(personal, family string) string {
	if d.family {
		return d.api + family
	}
	return d.api + personal
}

type file struct {
	ID         cnbase.Str `json:"id"`
	Name       string     `json:"name"`
	Size       int64      `json:"size"`
	Md5        string     `json:"md5"`
	LastOpTime string     `json:"lastOpTime"`
	Icon       struct {
		SmallURL string `json:"smallUrl"`
	} `json:"icon"`
}

func parseTime(s string) time.Time {
	t, _ := time.ParseInLocation("2006-01-02 15:04:05", s, cst)
	return t
}

func (f file) entry(dir bool) driver.Entry {
	e := driver.Entry{Name: strings.ReplaceAll(f.Name, `\'`, "'"), ID: string(f.ID), IsDir: dir, ModTime: parseTime(f.LastOpTime)}
	if !dir {
		e.Size, e.Thumb = f.Size, f.Icon.SmallURL
		if f.Md5 != "" {
			e.Hashes = map[string]string{"md5": strings.ToLower(f.Md5)}
		}
	}
	return e
}

// listDir 列出目录的全部内容（按页码翻页）。
func (d *Cloud189) listDir(ctx context.Context, _ string, id string) ([]driver.Entry, error) {
	var out []driver.Entry
	for page := 1; ; page++ {
		q := url.Values{
			"folderId": {id}, "fileType": {"0"}, "mediaAttr": {"0"}, "iconOption": {"5"},
			"pageNum": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(d.page)}, "descending": {"false"},
		}
		if d.family {
			q.Set("familyId", d.cfg.FamilyID)
			q.Set("orderBy", "1")
		} else {
			q.Set("recursive", "0")
			q.Set("orderBy", "filename")
		}
		var r struct {
			FileListAO struct {
				Count      int    `json:"count"`
				FileList   []file `json:"fileList"`
				FolderList []file `json:"folderList"`
			} `json:"fileListAO"`
		}
		if err := d.call(ctx, http.MethodGet, d.apiURL("/listFiles.action", "/family/file/listFiles.action"), q, nil, nil, d.family, &r); err != nil {
			return nil, err
		}
		for _, f := range r.FileListAO.FolderList {
			out = append(out, f.entry(true))
		}
		for _, f := range r.FileListAO.FileList {
			out = append(out, f.entry(false))
		}
		if n := len(r.FileListAO.FolderList) + len(r.FileListAO.FileList); r.FileListAO.Count == 0 || n < d.page {
			return out, nil
		}
	}
}

// List 列出目录。
func (d *Cloud189) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	e, err := d.tree.LookupDir(ctx, dir.Path)
	if err != nil {
		return nil, err
	}
	return d.tree.List(ctx, dir.Path, e.ID)
}

// Stat 取单个对象（来自最近一次列目录的结果）。
func (d *Cloud189) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	return d.tree.Lookup(ctx, obj.Path)
}

// Open 取下载地址：接口给出的地址会再跳转一次，跳转后的地址可以直接访问。
func (d *Cloud189) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	e, err := d.tree.Lookup(ctx, f.Path)
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return nil, errors.New("不能下载目录")
	}
	q := url.Values{"fileId": {e.ID}}
	if d.family {
		q.Set("familyId", d.cfg.FamilyID)
	} else {
		q.Set("dt", "3")
		q.Set("flag", "1")
	}
	var r struct {
		URL string `json:"fileDownloadUrl"`
	}
	if err := d.call(ctx, http.MethodGet, d.apiURL("/getFileDownloadUrl.action", "/family/file/getFileDownloadUrl.action"), q, nil, nil, d.family, &r); err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			d.tree.Drop(f.Path)
		}
		return nil, err
	}
	link := strings.ReplaceAll(r.URL, "&amp;", "&")
	if link == "" {
		return nil, errors.New("网盘没有返回下载地址")
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return nil, errors.New("网盘返回的下载地址不对")
	}
	if u.Scheme == "http" && net.ParseIP(u.Hostname()) == nil {
		u.Scheme = "https"
	}
	link = u.String()
	if loc, err := d.follow(ctx, link); err != nil {
		return nil, err
	} else if loc != "" {
		link = loc
	}
	h := http.Header{}
	h.Set("User-Agent", userAgent)
	return &driver.Link{URL: link, Header: h, Expires: time.Now().Add(10 * time.Minute), Size: e.Size, ModTime: e.ModTime}, nil
}

// follow 请求一次下载地址但不跟随跳转，返回跳转目标（没有跳转时为空）。
func (d *Cloud189) follow(ctx context.Context, link string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := cnbase.NoRedirect(d.http).Do(req)
	if err != nil {
		return "", cnbase.NetErr(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc, err := resp.Location()
		if err != nil {
			return "", errors.New("网盘返回的下载地址不对")
		}
		return loc.String(), nil
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("取下载地址失败（%d）", resp.StatusCode)
	}
	return "", nil
}

func (d *Cloud189) exists(ctx context.Context, p string) (driver.Entry, bool, error) {
	e, err := d.tree.Lookup(ctx, p)
	if errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, false, nil
	}
	return e, err == nil, err
}

// Mkdir 新建目录。
func (d *Cloud189) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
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
	q := url.Values{"folderName": {name}, "relativePath": {""}}
	if d.family {
		q.Set("familyId", d.cfg.FamilyID)
		q.Set("parentId", pd.ID)
	} else {
		q.Set("parentFolderId", pd.ID)
	}
	var f file
	if err := d.call(ctx, http.MethodPost, d.apiURL("/createFolder.action", "/family/file/createFolder.action"), q, nil, nil, d.family, &f); err != nil {
		return driver.Entry{}, err
	}
	if f.ID == "" {
		d.tree.Drop(p)
		return d.tree.Lookup(ctx, p)
	}
	e := f.entry(true)
	e.Name = name
	if e.ModTime.IsZero() {
		e.ModTime = time.Now()
	}
	d.tree.Put(p, e)
	return e, nil
}

// Rename 在原目录内改名。
func (d *Cloud189) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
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
	q := url.Values{}
	uri := "/renameFile.action"
	if e.IsDir {
		uri = "/renameFolder.action"
		q.Set("folderId", e.ID)
		q.Set("destFolderName", newName)
	} else {
		q.Set("fileId", e.ID)
		q.Set("destFileName", newName)
	}
	method := http.MethodPost
	if d.family {
		uri = "/family/file" + uri
		method = http.MethodGet
		q.Set("familyId", d.cfg.FamilyID)
	}
	if err := d.call(ctx, method, d.api+uri, q, nil, nil, d.family, nil); err != nil {
		return driver.Entry{}, err
	}
	e.Name = newName
	d.tree.Drop(obj.Path)
	d.tree.Put(np, e)
	return e, nil
}

type batchInfo struct {
	FileID   string `json:"fileId"`
	FileName string `json:"fileName"`
	IsFolder int    `json:"isFolder"`
}

// batch 创建一个批量任务（MOVE、COPY、DELETE）并等它完成。目标已有同名对象时返回 ErrExists。
func (d *Cloud189) batch(ctx context.Context, typ string, e driver.Entry, target, targetName string) error {
	info := batchInfo{FileID: e.ID, FileName: e.Name}
	if e.IsDir {
		info.IsFolder = 1
	}
	infos, _ := json.Marshal([]batchInfo{info})
	form := url.Values{"type": {typ}, "taskInfos": {string(infos)}}
	if target != "" {
		form.Set("targetFolderId", target)
		form.Set("targetFileName", targetName)
	}
	if d.family {
		form.Set("familyId", d.cfg.FamilyID)
	}
	var cr struct {
		TaskID cnbase.Str `json:"taskId"`
	}
	if err := d.call(ctx, http.MethodPost, d.api+"/batch/createBatchTask.action", nil, form, nil, d.family, &cr); err != nil {
		return err
	}
	if cr.TaskID == "" {
		return errors.New("网盘没有返回任务 ID")
	}
	for i := 0; i < 300; i++ {
		var st struct {
			TaskStatus int `json:"taskStatus"` // 1 初始化，2 有冲突，3 执行中，4 完成
		}
		if err := d.call(ctx, http.MethodPost, d.api+"/batch/checkBatchTask.action", nil, url.Values{"type": {typ}, "taskId": {string(cr.TaskID)}}, nil, false, &st); err != nil {
			return err
		}
		switch st.TaskStatus {
		case 2:
			return driver.ErrExists
		case 4:
			return nil
		}
		if err := cnbase.Sleep(ctx, d.poll); err != nil {
			return err
		}
	}
	return errors.New("网盘的任务迟迟没有完成")
}

// Move 移动到另一个目录。
func (d *Cloud189) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return d.transfer(ctx, obj, dstDir, "MOVE")
}

// Copy 复制到另一个目录。
func (d *Cloud189) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	return d.transfer(ctx, obj, dstDir, "COPY")
}

func (d *Cloud189) transfer(ctx context.Context, obj, dstDir driver.Ref, typ string) (driver.Entry, error) {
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
	dst := cnbase.Clean(dstDir.Path)
	np := path.Join(dst, e.Name)
	if _, ok, err := d.exists(ctx, np); err != nil {
		return driver.Entry{}, err
	} else if ok {
		return driver.Entry{}, driver.ErrExists
	}
	if err := d.batch(ctx, typ, e, dd.ID, path.Base(dst)); err != nil {
		return driver.Entry{}, err
	}
	if typ == "MOVE" {
		d.tree.Drop(obj.Path)
		d.tree.Put(np, e)
		return e, nil
	}
	// 复制出来的对象 ID 不同，重新列一次目标目录取得它。
	d.tree.Drop(np)
	return d.tree.Lookup(ctx, np)
}

// Remove 删除文件或目录（进入网盘的回收站）。
func (d *Cloud189) Remove(ctx context.Context, obj driver.Ref) error {
	if cnbase.IsRoot(obj.Path) {
		return errors.New("不能删除存储的根目录")
	}
	e, err := d.tree.Lookup(ctx, obj.Path)
	if err != nil {
		return err
	}
	if err := d.batch(ctx, "DELETE", e, "", ""); err != nil {
		return err
	}
	d.tree.Drop(obj.Path)
	return nil
}

// Space 报告容量（个人云或家庭云）。
func (d *Cloud189) Space(ctx context.Context) (int64, int64, error) {
	type capacity struct {
		TotalSize int64 `json:"totalSize"`
		UsedSize  int64 `json:"usedSize"`
	}
	var r struct {
		Cloud  capacity `json:"cloudCapacityInfo"`
		Family capacity `json:"familyCapacityInfo"`
	}
	if err := d.call(ctx, http.MethodGet, d.api+"/portal/getUserSizeInfo.action", nil, nil, nil, false, &r); err != nil {
		return 0, 0, err
	}
	if d.family {
		return r.Family.UsedSize, r.Family.TotalSize, nil
	}
	return r.Cloud.UsedSize, r.Cloud.TotalSize, nil
}

// sliceSize 是天翼要求的分片大小：默认 10MB；超过 999 片时 20MB；再大时按不超过 1999 片取 10MB 的整数倍（至少 50MB）。
func sliceSize(size int64) int64 {
	const unit = 10 << 20
	switch {
	case size > unit*2*999:
		n := (size + 1999*unit - 1) / (1999 * unit)
		return max(n, 5) * unit
	case size > unit*999:
		return 2 * unit
	}
	return unit
}

// Put 上传文件：先落盘算整体和每片的 MD5，initMultiUpload（网盘已有相同内容时秒传），
// 否则并发上传各分片，最后 commitMultiUploadFile。
func (d *Cloud189) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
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
	// 大小已知时边落盘边算每片的 MD5；未知时落盘后按实际大小再算一遍。
	blk := d.partSz
	if blk == 0 && up.Size >= 0 {
		blk = sliceSize(up.Size)
	}
	sp, err := cnbase.NewSpool(ctx, up.Reader, up.Size, blk)
	if err != nil {
		return driver.Entry{}, err
	}
	defer sp.Close()
	ps := d.partSz
	if ps == 0 {
		ps = sliceSize(sp.Size)
	}
	blocks := sp.Blocks
	if ps != blk {
		blocks = nil
		for off := int64(0); off < sp.Size; off += ps {
			h, err := sp.HashRange(md5.New(), off, ps)
			if err != nil {
				return driver.Entry{}, err
			}
			blocks = append(blocks, h)
		}
	}
	if len(blocks) == 0 {
		sum := md5.Sum(nil)
		blocks = []string{hex.EncodeToString(sum[:])}
	}
	fileMD5 := strings.ToUpper(sp.MD5)
	sliceMD5 := fileMD5
	if sp.Size > ps {
		ups := make([]string, len(blocks))
		for i, b := range blocks {
			ups[i] = strings.ToUpper(b)
		}
		sum := md5.Sum([]byte(strings.Join(ups, "\n")))
		sliceMD5 = strings.ToUpper(hex.EncodeToString(sum[:]))
	}
	base := d.upload + "/person"
	params := map[string]string{
		"parentFolderId": pd.ID, "fileName": url.QueryEscape(up.Name), "fileSize": strconv.FormatInt(sp.Size, 10),
		"sliceSize": strconv.FormatInt(ps, 10), "fileMd5": fileMD5, "sliceMd5": sliceMD5,
	}
	if d.family {
		base = d.upload + "/family"
		params["familyId"] = d.cfg.FamilyID
	}
	var init struct {
		Data struct {
			UploadFileID   cnbase.Str `json:"uploadFileId"`
			FileDataExists int        `json:"fileDataExists"`
		} `json:"data"`
	}
	if err := d.call(ctx, http.MethodGet, base+"/initMultiUpload", nil, nil, params, d.family, &init); err != nil {
		return driver.Entry{}, err
	}
	uid := string(init.Data.UploadFileID)
	if uid == "" {
		return driver.Entry{}, errors.New("网盘没有返回上传信息")
	}
	if init.Data.FileDataExists != 1 {
		n := cnbase.PartCount(sp.Size, ps)
		err := cnbase.RunParts(ctx, cnbase.Concurrency(d.env), n, func(ctx context.Context, i int) error {
			raw, _ := hex.DecodeString(blocks[i])
			info := strconv.Itoa(i+1) + "-" + base64.StdEncoding.EncodeToString(raw)
			off := int64(i) * ps
			ln := min(ps, sp.Size-off)
			return cnbase.Retry(ctx, 3, func() error { return d.putPart(ctx, base, uid, info, sp.Section(off, ln), ln) })
		})
		if err != nil {
			return driver.Entry{}, err
		}
	}
	op := "1"
	if had {
		op = "3" // 覆盖同名文件
	}
	var cr struct {
		File struct {
			UserFileID cnbase.Str `json:"userFileId"`
			FileName   string     `json:"fileName"`
			FileSize   int64      `json:"fileSize"`
			FileMd5    string     `json:"fileMd5"`
			CreateDate string     `json:"createDate"`
		} `json:"file"`
	}
	if err := d.call(ctx, http.MethodGet, base+"/commitMultiUploadFile", nil, nil, map[string]string{"uploadFileId": uid, "isLog": "0", "opertype": op}, d.family, &cr); err != nil {
		return driver.Entry{}, err
	}
	e := driver.Entry{Name: up.Name, Size: sp.Size, ID: string(cr.File.UserFileID), ModTime: parseTime(cr.File.CreateDate), Hashes: map[string]string{"md5": sp.MD5}}
	if e.ModTime.IsZero() {
		e.ModTime = time.Now()
	}
	if e.ID == "" {
		d.tree.Drop(p)
		return d.tree.Lookup(ctx, p)
	}
	d.tree.Put(p, e)
	return e, nil
}

// putPart 取一个分片的上传地址并上传。
func (d *Cloud189) putPart(ctx context.Context, base, uid, info string, body *io.SectionReader, size int64) error {
	var r struct {
		URLs map[string]struct {
			RequestURL    string `json:"requestURL"`
			RequestHeader string `json:"requestHeader"`
		} `json:"uploadUrls"`
	}
	if err := d.call(ctx, http.MethodGet, base+"/getMultiUploadUrls", nil, nil, map[string]string{"uploadFileId": uid, "partInfo": info}, d.family, &r); err != nil {
		return err
	}
	no, _, _ := strings.Cut(info, "-")
	u, ok := r.URLs["partNumber_"+no]
	if !ok || u.RequestURL == "" {
		return cnbase.Permanent(errors.New("网盘没有返回上传地址"))
	}
	pu, err := url.Parse(u.RequestURL)
	if err != nil {
		return cnbase.Permanent(errors.New("网盘返回的上传地址不对"))
	}
	q := pu.Query()
	for k, v := range clientSuffix() {
		q[k] = v
	}
	pu.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, pu.String(), io.NewSectionReader(body, 0, size))
	if err != nil {
		return cnbase.Permanent(err)
	}
	req.ContentLength = size
	for _, kv := range strings.Split(u.RequestHeader, "&") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			req.Header.Set(k, v)
		}
	}
	status, _, b, err := cnbase.Do(d.http, req)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return &cnbase.APIError{Code: strconv.Itoa(status), Msg: string(b[:min(len(b), 200)])}
	}
	return nil
}
