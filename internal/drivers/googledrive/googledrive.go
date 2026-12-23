// Package googledrive 是 Google Drive 的驱动，走 Drive API v3 官方接口。
//
// Google Drive 按 ID 定位，同一目录里允许同名：驱动内部把路径解析成 ID 并缓存，
// 重名的条目在名字后面加上 ID 的前几位来区分。Google 文档、表格、幻灯片没有原始文件，
// 可以选择不显示，或者导出成 Office 格式的只读条目。下载要带认证头，只能由服务器代理。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/google_drive：列目录的字段、可续传上传的流程。
package googledrive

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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cloud"
)

// Config 是 Google Drive 存储的配置。
type Config struct {
	ClientID      string `json:"client_id" label:"客户端 ID" required:"true" help:"在 Google Cloud 控制台里新建项目，启用 Google Drive API，在“凭据”里创建 OAuth 客户端 ID（应用类型选“桌面应用”）"`
	ClientSecret  string `json:"client_secret" label:"客户端密钥" secret:"true" required:"true" help:"创建 OAuth 客户端 ID 时一起给出的客户端密钥"`
	RefreshToken  string `json:"refresh_token" label:"刷新令牌" secret:"true" required:"true" help:"在自己的电脑上运行 rclone authorize drive 客户端ID 客户端密钥，在浏览器里登录授权后，从输出的 JSON 里复制 refresh_token。令牌只在你的电脑、Google 和本服务器之间传递"`
	RootFolderID  string `json:"root_folder_id" label:"根目录 ID" help:"只显示这个文件夹下的内容：在网页上打开文件夹，地址栏 folders/ 后面的部分就是 ID。留空表示“我的云端硬盘”"`
	SharedDriveID string `json:"shared_drive_id" label:"共享云端硬盘 ID" help:"挂共享云端硬盘时填写它的 ID；留空表示自己的云端硬盘"`
	GoogleDocs    string `json:"google_docs" label:"Google 文档" type:"select" options:"export,skip" default:"export" help:"Google 文档、表格、幻灯片没有原始文件：export 导出成 docx、xlsx、pptx（绘图导出成 pdf）的只读条目，最大 10 MB；skip 不显示"`
	ChunkSize     int    `json:"chunk_size" label:"分片大小（MB）" default:"8" help:"上传时每片的大小，1 到 256"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "googledrive", Name: "Google Drive", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		ProxyOnly: true,
		New:       func() driver.Driver { return &GoogleDrive{} },
	})
}

// endpoints 是接口地址，测试可以换成假服务端。
type endpoints struct {
	Token  string
	API    string
	Upload string
}

func defaultEndpoints() endpoints {
	return endpoints{
		Token:  "https://oauth2.googleapis.com/token",
		API:    "https://www.googleapis.com/drive/v3",
		Upload: "https://www.googleapis.com/upload/drive/v3",
	}
}

const (
	folderMime   = "application/vnd.google-apps.folder"
	appsPrefix   = "application/vnd.google-apps."
	fileFields   = "id,name,mimeType,size,modifiedTime,md5Checksum,sha1Checksum,sha256Checksum,parents"
	exportLimit  = 10 << 20 // Drive 导出文件的上限
	chunkUnit    = 256 << 10
	cacheTTL     = 5 * time.Minute
	tokenReserve = 3 * time.Minute // 交给代理的认证头至少还能用这么久
)

// exportTypes 是 Google 文档类文件导出的格式：MIME 类型和扩展名。
var exportTypes = map[string][2]string{
	appsPrefix + "document":     {"application/vnd.openxmlformats-officedocument.wordprocessingml.document", ".docx"},
	appsPrefix + "spreadsheet":  {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"},
	appsPrefix + "presentation": {"application/vnd.openxmlformats-officedocument.presentationml.presentation", ".pptx"},
	appsPrefix + "drawing":      {"application/pdf", ".pdf"},
}

// GoogleDrive 是 Google Drive 驱动。
type GoogleDrive struct {
	cfg   Config
	ep    *endpoints // 为空时用官方地址
	ts    *cloud.TokenSource
	api   *cloud.Client
	root  string // 根文件夹的真实 ID
	drive string // 共享云端硬盘 ID
	chunk int64

	mu    sync.Mutex
	nodes map[string]cached // 存储内路径 → 条目
}

// node 是解析出来的一个条目。
type node struct {
	f      file
	name   string // 显示的名字（重名时带 ID 前缀，导出的文档带扩展名）
	export string // 非空表示 Google 文档，值是导出的 MIME 类型
}

type cached struct {
	n  node
	at time.Time
}

type file struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	MimeType     string    `json:"mimeType"`
	Size         string    `json:"size"`
	ModifiedTime time.Time `json:"modifiedTime"`
	MD5          string    `json:"md5Checksum"`
	SHA1         string    `json:"sha1Checksum"`
	SHA256       string    `json:"sha256Checksum"`
	Parents      []string  `json:"parents"`
}

func (f *file) isDir() bool { return f.MimeType == folderMime }

// Init 读取配置，换取访问令牌并确认根目录是一个文件夹。
func (g *GoogleDrive) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&g.cfg); err != nil {
		return err
	}
	if g.ep == nil {
		e := defaultEndpoints()
		g.ep = &e
	}
	if strings.TrimSpace(g.cfg.ClientID) == "" {
		return errors.New("请填写客户端 ID")
	}
	g.ts = cloud.NewTokenSource(env, env.HTTP(), cloud.OAuth{
		TokenURL: g.ep.Token, ClientID: strings.TrimSpace(g.cfg.ClientID), ClientSecret: g.cfg.ClientSecret,
		RefreshToken: g.cfg.RefreshToken, Service: "Google Drive",
	})
	g.api = cloud.NewClient(env.HTTP(), g.ts, "Google Drive", env.Logger())
	g.api.ParseError = parseError
	// Drive 用 403 表示限流：当作暂时的错误重试。
	g.api.ShouldRetry = func(status int, code string) bool {
		return status == http.StatusForbidden && (code == "userRateLimitExceeded" || code == "rateLimitExceeded")
	}
	g.drive = strings.TrimSpace(g.cfg.SharedDriveID)
	root := strings.TrimSpace(g.cfg.RootFolderID)
	if root == "" {
		root = g.drive
	}
	if root == "" {
		root = "root"
	}
	mb := g.cfg.ChunkSize
	if mb <= 0 {
		mb = 8
	}
	if mb > 256 {
		mb = 256
	}
	g.chunk = int64(mb) << 20 / chunkUnit * chunkUnit
	g.nodes = map[string]cached{}

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	f, err := g.getFile(cctx, root)
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return errors.New("根目录不存在")
		}
		return fmt.Errorf("连接 Google Drive 失败：%w", err)
	}
	if !f.isDir() {
		return errors.New("根目录不是一个文件夹")
	}
	g.root = f.ID
	return nil
}

// Close 无需释放。
func (g *GoogleDrive) Close() error { return nil }

type apiErr struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Errors  []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func parseError(status int, body []byte) (string, string, error) {
	var e apiErr
	_ = json.Unmarshal(body, &e)
	reason := ""
	if len(e.Error.Errors) > 0 {
		reason = e.Error.Errors[0].Reason
	}
	if status == http.StatusNotFound || reason == "notFound" {
		return reason, e.Error.Message, driver.ErrNotFound
	}
	return reason, e.Error.Message, nil
}

// ---- 请求 ----

func (g *GoogleDrive) query(v url.Values) string {
	if v == nil {
		v = url.Values{}
	}
	v.Set("supportsAllDrives", "true")
	return v.Encode()
}

func (g *GoogleDrive) getFile(ctx context.Context, id string) (file, error) {
	var f file
	u := g.ep.API + "/files/" + url.PathEscape(id) + "?" + g.query(url.Values{"fields": {fileFields}})
	err := g.api.JSON(ctx, &cloud.Request{Method: http.MethodGet, URL: u}, &f)
	return f, err
}

// listAll 列出文件夹里没进回收站的全部条目。
func (g *GoogleDrive) listAll(ctx context.Context, q string) ([]file, error) {
	var out []file
	token := ""
	for {
		v := url.Values{
			"q":         {q},
			"fields":    {"nextPageToken,files(" + fileFields + ")"},
			"pageSize":  {"1000"},
			"orderBy":   {"createdTime"},
			"pageToken": {token},
		}
		v.Set("includeItemsFromAllDrives", "true")
		if g.drive != "" {
			v.Set("corpora", "drive")
			v.Set("driveId", g.drive)
		}
		if token == "" {
			v.Del("pageToken")
		}
		var page struct {
			NextPageToken string `json:"nextPageToken"`
			Files         []file `json:"files"`
		}
		if err := g.api.JSON(ctx, &cloud.Request{Method: http.MethodGet, URL: g.ep.API + "/files?" + g.query(v)}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Files...)
		if page.NextPageToken == "" {
			return out, nil
		}
		token = page.NextPageToken
	}
}

func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// ---- 路径到 ID 的解析 ----

// toNode 决定一个文件怎么显示；返回假表示不显示（快捷方式、不能导出的 Google 文件）。
func (g *GoogleDrive) toNode(f file) (node, bool) {
	n := node{f: f, name: f.Name}
	if f.isDir() {
		return n, true
	}
	if strings.HasPrefix(f.MimeType, appsPrefix) {
		t, ok := exportTypes[f.MimeType]
		if !ok || g.cfg.GoogleDocs == "skip" {
			return n, false
		}
		n.export = t[0]
		if !strings.HasSuffix(strings.ToLower(n.name), t[1]) {
			n.name += t[1]
		}
	}
	return n, true
}

// disambiguate 给同名条目改个能区分的名字：先建的保留原名，后面的加上 ID 的前 8 位。
func disambiguate(nodes []node) {
	seen := map[string]bool{}
	for i := range nodes {
		n := &nodes[i]
		key := strings.ToLower(n.name)
		if seen[key] {
			ext := path.Ext(n.name)
			if n.f.isDir() {
				ext = ""
			}
			id := n.f.ID
			if len(id) > 8 {
				id = id[:8]
			}
			n.name = strings.TrimSuffix(n.name, ext) + " [" + id + "]" + ext
		}
		seen[key] = true
	}
}

func (n node) entry() driver.Entry {
	e := driver.Entry{Name: n.name, ModTime: n.f.ModifiedTime, IsDir: n.f.isDir(), ID: n.f.ID}
	if !e.IsDir {
		e.Size, _ = strconv.ParseInt(n.f.Size, 10, 64)
		h := map[string]string{}
		if n.f.MD5 != "" {
			h["md5"] = n.f.MD5
		}
		if n.f.SHA1 != "" {
			h["sha1"] = n.f.SHA1
		}
		if n.f.SHA256 != "" {
			h["sha256"] = n.f.SHA256
		}
		if len(h) > 0 {
			e.Hashes = h
		}
	}
	return e
}

func (g *GoogleDrive) remember(p string, n node) {
	g.mu.Lock()
	g.nodes[p] = cached{n, time.Now()}
	g.mu.Unlock()
}

// forget 删掉一个路径和它下面的全部缓存。
func (g *GoogleDrive) forget(p string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.nodes {
		if k == p || strings.HasPrefix(k, p+"/") {
			delete(g.nodes, k)
		}
	}
}

func (g *GoogleDrive) lookup(p string) (node, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.nodes[p]
	if !ok || time.Since(c.at) > cacheTTL {
		return node{}, false
	}
	return c.n, true
}

func (g *GoogleDrive) rootNode() node {
	return node{f: file{ID: g.root, MimeType: folderMime}}
}

// resolve 把存储内路径解析成条目。
func (g *GoogleDrive) resolve(ctx context.Context, p string) (node, error) {
	p = cloud.CleanPath(p)
	if p == "/" {
		return g.rootNode(), nil
	}
	if n, ok := g.lookup(p); ok {
		return n, nil
	}
	parent, err := g.resolve(ctx, path.Dir(p))
	if err != nil {
		return node{}, err
	}
	if !parent.f.isDir() {
		return node{}, driver.ErrNotFound
	}
	name := path.Base(p)
	// 先按名字精确查询；只有一个结果且显示名不变时直接用，否则（重名、导出的文档）列一遍父目录。
	files, err := g.listAll(ctx, quote(parent.f.ID)+" in parents and name = "+quote(name)+" and trashed = false")
	if err != nil {
		return node{}, err
	}
	if len(files) == 1 {
		if n, ok := g.toNode(files[0]); ok && n.name == name {
			g.remember(p, n)
			return n, nil
		}
	}
	if _, err := g.listDir(ctx, path.Dir(p), parent.f.ID); err != nil {
		return node{}, err
	}
	if n, ok := g.lookup(p); ok {
		return n, nil
	}
	return node{}, driver.ErrNotFound
}

// listDir 列出目录并把子项放进缓存。
func (g *GoogleDrive) listDir(ctx context.Context, dirPath, id string) ([]node, error) {
	files, err := g.listAll(ctx, quote(id)+" in parents and trashed = false")
	if err != nil {
		return nil, err
	}
	nodes := make([]node, 0, len(files))
	for _, f := range files {
		if n, ok := g.toNode(f); ok {
			nodes = append(nodes, n)
		}
	}
	disambiguate(nodes)
	now := time.Now()
	g.mu.Lock()
	for _, n := range nodes {
		g.nodes[path.Join(dirPath, n.name)] = cached{n, now}
	}
	g.mu.Unlock()
	return nodes, nil
}

// notFound 在远端说条目不存在时清掉缓存。
func (g *GoogleDrive) notFound(p string, err error) error {
	if errors.Is(err, driver.ErrNotFound) {
		g.forget(cloud.CleanPath(p))
	}
	return err
}

// ---- 读 ----

// List 列出目录。
func (g *GoogleDrive) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	p := cloud.CleanPath(dir.Path)
	n, err := g.resolve(ctx, p)
	if err != nil {
		return nil, err
	}
	if !n.f.isDir() {
		return nil, errors.New("这不是一个目录")
	}
	nodes, err := g.listDir(ctx, p, n.f.ID)
	if err != nil {
		return nil, g.notFound(p, err)
	}
	out := make([]driver.Entry, len(nodes))
	for i, n := range nodes {
		out[i] = n.entry()
	}
	return out, nil
}

// Stat 取单个条目的最新信息。
func (g *GoogleDrive) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	p := cloud.CleanPath(obj.Path)
	n, err := g.resolve(ctx, p)
	if err != nil {
		return driver.Entry{}, err
	}
	f, err := g.getFile(ctx, n.f.ID)
	if err != nil {
		return driver.Entry{}, g.notFound(p, err)
	}
	n.f = f
	if p == "/" {
		return driver.Entry{IsDir: true, ModTime: f.ModifiedTime, ID: f.ID}, nil
	}
	g.remember(p, n)
	return n.entry(), nil
}

// Open 返回带认证头的下载地址（只能由服务器代理）；Google 文档导出成 Office 格式。
func (g *GoogleDrive) Open(ctx context.Context, f driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	p := cloud.CleanPath(f.Path)
	n, err := g.resolve(ctx, p)
	if err != nil {
		return nil, err
	}
	if n.f.isDir() {
		return nil, errors.New("这是一个目录")
	}
	if n.export != "" {
		return g.openExport(ctx, p, n)
	}
	tok, err := g.ts.Token(ctx)
	if err != nil {
		return nil, err
	}
	e := n.entry()
	return &driver.Link{
		URL:     g.ep.API + "/files/" + url.PathEscape(n.f.ID) + "?" + g.query(url.Values{"alt": {"media"}}),
		Header:  http.Header{"Authorization": {"Bearer " + tok}},
		Expires: g.ts.Expiry().Add(-tokenReserve),
		Size:    e.Size, ModTime: e.ModTime,
	}, nil
}

// openExport 导出 Google 文档。导出最大 10 MB，整个读进内存，按范围读取时从内存里切。
func (g *GoogleDrive) openExport(ctx context.Context, p string, n node) (*driver.Link, error) {
	u := g.ep.API + "/files/" + url.PathEscape(n.f.ID) + "/export?" + g.query(url.Values{"mimeType": {n.export}})
	resp, err := g.api.Do(ctx, &cloud.Request{Method: http.MethodGet, URL: u})
	if err != nil {
		return nil, g.notFound(p, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, exportLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > exportLimit {
		return nil, errors.New("导出的文件超过 10 MB")
	}
	rr := driver.RangeReaderFunc(func(_ context.Context, off, length int64) (io.ReadCloser, error) {
		if off > int64(len(data)) {
			off = int64(len(data))
		}
		end := int64(len(data))
		if length >= 0 && off+length < end {
			end = off + length
		}
		return io.NopCloser(bytes.NewReader(data[off:end])), nil
	})
	return &driver.Link{Reader: rr, Size: int64(len(data)), ModTime: n.f.ModifiedTime}, nil
}

// Space 报告容量。共享云端硬盘没有容量的概念。
func (g *GoogleDrive) Space(ctx context.Context) (int64, int64, error) {
	if g.drive != "" {
		return 0, 0, driver.ErrNotSupported
	}
	var about struct {
		StorageQuota struct {
			Limit string `json:"limit"`
			Usage string `json:"usage"`
		} `json:"storageQuota"`
	}
	if err := g.api.JSON(ctx, &cloud.Request{Method: http.MethodGet, URL: g.ep.API + "/about?" + g.query(url.Values{"fields": {"storageQuota"}})}, &about); err != nil {
		return 0, 0, err
	}
	used, _ := strconv.ParseInt(about.StorageQuota.Usage, 10, 64)
	total, _ := strconv.ParseInt(about.StorageQuota.Limit, 10, 64) // 不限容量时没有 limit
	return used, total, nil
}

// ---- 写 ----

// absent 确认目录 dir 下没有叫 name 的条目。
func (g *GoogleDrive) absent(ctx context.Context, dir, name string) error {
	_, err := g.resolve(ctx, path.Join(dir, name))
	if err == nil {
		return driver.ErrExists
	}
	if errors.Is(err, driver.ErrNotFound) {
		return nil
	}
	return err
}

func (g *GoogleDrive) dirNode(ctx context.Context, p string) (node, error) {
	n, err := g.resolve(ctx, p)
	if err != nil {
		return node{}, err
	}
	if !n.f.isDir() {
		return node{}, errors.New("目标不是一个目录")
	}
	return n, nil
}

// fileURL 是条目的接口地址，带上返回字段。
func (g *GoogleDrive) fileURL(id, suffix string, v url.Values) string {
	if v == nil {
		v = url.Values{}
	}
	v.Set("fields", fileFields)
	return g.ep.API + "/files/" + url.PathEscape(id) + suffix + "?" + g.query(v)
}

// Mkdir 新建文件夹。Drive 允许同名，这里不允许。
func (g *GoogleDrive) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cloud.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	dp := cloud.CleanPath(parent.Path)
	pn, err := g.dirNode(ctx, dp)
	if err != nil {
		return driver.Entry{}, err
	}
	if err := g.absent(ctx, dp, name); err != nil {
		return driver.Entry{}, err
	}
	var f file
	err = g.api.JSON(ctx, &cloud.Request{
		Method: http.MethodPost, URL: g.ep.API + "/files?" + g.query(url.Values{"fields": {fileFields}}),
		JSON: map[string]any{"name": name, "mimeType": folderMime, "parents": []string{pn.f.ID}},
	}, &f)
	if err != nil {
		return driver.Entry{}, err
	}
	n, _ := g.toNode(f)
	g.remember(path.Join(dp, n.name), n)
	return n.entry(), nil
}

// Rename 改名。导出的 Google 文档只能在 Google Drive 里改名。
func (g *GoogleDrive) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cloud.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := cloud.CleanPath(obj.Path)
	if p == "/" {
		return driver.Entry{}, cloud.ErrRenameRoot
	}
	n, err := g.resolve(ctx, p)
	if err != nil {
		return driver.Entry{}, err
	}
	if n.export != "" {
		return driver.Entry{}, errors.New("Google 文档只能在 Google Drive 里改名")
	}
	if newName != n.name { // 按名字查找分大小写，只改大小写时查不到自己
		if err := g.absent(ctx, path.Dir(p), newName); err != nil {
			return driver.Entry{}, err
		}
	}
	var f file
	if err := g.api.JSON(ctx, &cloud.Request{Method: http.MethodPatch, URL: g.fileURL(n.f.ID, "", nil), JSON: map[string]any{"name": newName}}, &f); err != nil {
		return driver.Entry{}, g.notFound(p, err)
	}
	g.forget(p)
	nn, _ := g.toNode(f)
	g.remember(path.Join(path.Dir(p), nn.name), nn)
	return nn.entry(), nil
}

func (g *GoogleDrive) prepareTransfer(ctx context.Context, obj, dstDir driver.Ref) (string, node, node, error) {
	sp, dp := cloud.CleanPath(obj.Path), cloud.CleanPath(dstDir.Path)
	if sp == "/" {
		return "", node{}, node{}, cloud.ErrMoveRoot
	}
	if dp == sp || strings.HasPrefix(dp, sp+"/") {
		return "", node{}, node{}, errors.New("不能移动到自己里面")
	}
	src, err := g.resolve(ctx, sp)
	if err != nil {
		return "", node{}, node{}, err
	}
	dst, err := g.dirNode(ctx, dp)
	if err != nil {
		return "", node{}, node{}, err
	}
	if err := g.absent(ctx, dp, src.name); err != nil {
		return "", node{}, node{}, err
	}
	return sp, src, dst, nil
}

// Move 把条目移到另一个文件夹（换父文件夹，ID 不变）。
func (g *GoogleDrive) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	sp, src, dst, err := g.prepareTransfer(ctx, obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	cur, err := g.getFile(ctx, src.f.ID)
	if err != nil {
		return driver.Entry{}, g.notFound(sp, err)
	}
	v := url.Values{"addParents": {dst.f.ID}}
	if len(cur.Parents) > 0 {
		v.Set("removeParents", strings.Join(cur.Parents, ","))
	}
	var f file
	if err := g.api.JSON(ctx, &cloud.Request{Method: http.MethodPatch, URL: g.fileURL(src.f.ID, "", v), JSON: map[string]any{}}, &f); err != nil {
		return driver.Entry{}, err
	}
	g.forget(sp)
	n, _ := g.toNode(f)
	n.name = src.name
	g.remember(path.Join(cloud.CleanPath(dstDir.Path), n.name), n)
	return n.entry(), nil
}

// Copy 复制文件。Drive 不能复制文件夹，交给上层逐个复制。
func (g *GoogleDrive) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	_, src, dst, err := g.prepareTransfer(ctx, obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	if src.f.isDir() {
		return driver.Entry{}, driver.ErrNotSupported
	}
	var f file
	err = g.api.JSON(ctx, &cloud.Request{Method: http.MethodPost, URL: g.fileURL(src.f.ID, "/copy", nil), JSON: map[string]any{
		"name": src.f.Name, "parents": []string{dst.f.ID},
	}}, &f)
	if err != nil {
		return driver.Entry{}, err
	}
	n, _ := g.toNode(f)
	n.name = src.name
	g.remember(path.Join(cloud.CleanPath(dstDir.Path), n.name), n)
	return n.entry(), nil
}

// Remove 把条目移进 Google Drive 的回收站（可以在网页上恢复）。不允许删根目录。
func (g *GoogleDrive) Remove(ctx context.Context, obj driver.Ref) error {
	p := cloud.CleanPath(obj.Path)
	if p == "/" {
		return cloud.ErrRemoveRoot
	}
	n, err := g.resolve(ctx, p)
	if err != nil {
		return err
	}
	err = g.api.JSON(ctx, &cloud.Request{Method: http.MethodPatch, URL: g.fileURL(n.f.ID, "", nil), JSON: map[string]any{"trashed": true}}, nil)
	g.forget(p)
	if errors.Is(err, driver.ErrNotFound) {
		return driver.ErrNotFound
	}
	return err
}

// Put 用可续传上传：先建会话，再按块 PUT。覆盖已有文件时更新它的内容，ID 不变。
func (g *GoogleDrive) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cloud.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	dp := cloud.CleanPath(dir.Path)
	pn, err := g.dirNode(ctx, dp)
	if err != nil {
		return driver.Entry{}, err
	}
	dst := path.Join(dp, up.Name)
	meta := map[string]any{}
	if !up.ModTime.IsZero() {
		meta["modifiedTime"] = up.ModTime.UTC().Format(time.RFC3339Nano)
	}
	method, target := http.MethodPost, g.ep.Upload+"/files"
	old, err := g.resolve(ctx, dst)
	switch {
	case err == nil:
		if !up.Overwrite {
			return driver.Entry{}, driver.ErrExists
		}
		if old.f.isDir() || old.export != "" {
			return driver.Entry{}, errors.New("同名的目录或 Google 文档已经存在")
		}
		method, target = http.MethodPatch, g.ep.Upload+"/files/"+url.PathEscape(old.f.ID)
	case errors.Is(err, driver.ErrNotFound):
		meta["name"] = up.Name
		meta["parents"] = []string{pn.f.ID}
	default:
		return driver.Entry{}, err
	}

	hdr := http.Header{"X-Upload-Content-Type": {"application/octet-stream"}}
	if up.Size >= 0 {
		hdr.Set("X-Upload-Content-Length", strconv.FormatInt(up.Size, 10))
	}
	resp, err := g.api.Do(ctx, &cloud.Request{
		Method: method, URL: target + "?" + g.query(url.Values{"uploadType": {"resumable"}, "fields": {fileFields}}),
		Header: hdr, JSON: meta,
	})
	if err != nil {
		return driver.Entry{}, err
	}
	session := resp.Header.Get("Location")
	resp.Body.Close()
	if session == "" {
		return driver.Entry{}, errors.New("Google Drive 没有返回上传地址")
	}

	var f file
	_, err = cloud.UploadChunks(ctx, up.Reader, cloud.ChunkOptions{
		ChunkSize: g.chunk, Size: up.Size,
		Send: func(ctx context.Context, c cloud.Chunk) error {
			total := "*"
			if c.Total >= 0 {
				total = strconv.FormatInt(c.Total, 10)
			}
			rng := "bytes */" + total
			if len(c.Data) > 0 {
				rng = fmt.Sprintf("bytes %d-%d/%s", c.Offset, c.Offset+int64(len(c.Data))-1, total)
			}
			resp, err := g.api.Do(ctx, &cloud.Request{Method: http.MethodPut, URL: session, Body: c.Data, Header: http.Header{"Content-Range": {rng}}})
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusPermanentRedirect { // 308：还没传完
				if c.Last {
					return errors.New("Google Drive 没有确认上传完成")
				}
				want := c.Offset + int64(len(c.Data)) - 1
				if r := resp.Header.Get("Range"); r != "" && r != fmt.Sprintf("bytes=0-%d", want) {
					return errors.New("Google Drive 只收到了部分分片")
				}
				return nil
			}
			return cloud.DecodeJSON(resp, &f, "Google Drive")
		},
	})
	if err != nil {
		return driver.Entry{}, err
	}
	n, _ := g.toNode(f)
	g.remember(dst, n)
	return n.entry(), nil
}
