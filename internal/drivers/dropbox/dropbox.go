// Package dropbox 是 Dropbox 的驱动，走 Dropbox API v2 官方接口。
//
// 部分实现参照 OpenList（AGPL-3.0）drivers/dropbox：接口的调用方式和分片上传会话的流程。
package dropbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/drivers/cloud"
)

// Config 是 Dropbox 存储的配置。
type Config struct {
	AppKey       string `json:"app_key" label:"App key" required:"true" help:"在 Dropbox 开发者后台的 App Console 里创建自己的应用（Scoped access），权限勾选 files.metadata.read、files.content.read、files.content.write，重定向 URI 加上 http://localhost:53682/"`
	AppSecret    string `json:"app_secret" label:"App secret" secret:"true" required:"true" help:"应用设置页里的 App secret"`
	RefreshToken string `json:"refresh_token" label:"刷新令牌" secret:"true" required:"true" help:"在自己的电脑上运行 rclone authorize dropbox AppKey AppSecret，在浏览器里登录授权后，从输出的 JSON 里复制 refresh_token。令牌只在你的电脑、Dropbox 和本服务器之间传递"`
	Root         string `json:"root" label:"根目录" help:"只显示这个目录下的内容，留空表示整个 Dropbox"`
	ChunkSize    int    `json:"chunk_size" label:"分片大小（MB）" default:"8" help:"超过这个大小的文件分片上传，1 到 150"`
}

func init() {
	driver.Register(driver.Info{
		Slug: "dropbox", Name: "Dropbox", Category: driver.CategoryCloud, Config: Config{}, Trash: driver.TrashNative,
		New: func() driver.Driver { return &Dropbox{} },
	})
}

// endpoints 是接口地址，测试可以换成假服务端。
type endpoints struct {
	Token   string
	API     string // RPC 接口
	Content string // 上传下载接口
}

func defaultEndpoints() endpoints {
	return endpoints{
		Token:   "https://api.dropboxapi.com/oauth2/token",
		API:     "https://api.dropboxapi.com/2",
		Content: "https://content.dropboxapi.com/2",
	}
}

// linkTTL 是临时下载链接的有效期：官方是 4 小时，留些余量。
const linkTTL = 3*time.Hour + 30*time.Minute

// Dropbox 是 Dropbox 驱动。
type Dropbox struct {
	cfg   Config
	ep    *endpoints
	api   *cloud.Client
	root  string
	chunk int64
}

// Init 读取配置，换取访问令牌并确认根目录可用。
func (d *Dropbox) Init(ctx context.Context, env driver.Env) error {
	if err := env.Config(&d.cfg); err != nil {
		return err
	}
	if d.ep == nil {
		e := defaultEndpoints()
		d.ep = &e
	}
	if strings.TrimSpace(d.cfg.AppKey) == "" {
		return errors.New("请填写 App key")
	}
	ts := cloud.NewTokenSource(env, env.HTTP(), cloud.OAuth{
		TokenURL: d.ep.Token, ClientID: strings.TrimSpace(d.cfg.AppKey), ClientSecret: d.cfg.AppSecret,
		RefreshToken: d.cfg.RefreshToken, Service: "Dropbox",
	})
	d.api = cloud.NewClient(env.HTTP(), ts, "Dropbox", env.Logger())
	d.api.ParseError = parseError
	d.root = cloud.CleanPath(d.cfg.Root)
	mb := d.cfg.ChunkSize
	if mb <= 0 {
		mb = 8
	}
	if mb > 150 {
		mb = 150
	}
	d.chunk = int64(mb) << 20

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if d.root == "/" {
		var r struct{}
		if err := d.rpc(cctx, "/files/list_folder", map[string]any{"path": "", "limit": 1}, &r); err != nil {
			return fmt.Errorf("连接 Dropbox 失败：%w", err)
		}
		return nil
	}
	e, err := d.Stat(cctx, driver.Ref{Path: "/"})
	if err != nil {
		if errors.Is(err, driver.ErrNotFound) {
			return errors.New("根目录不存在")
		}
		return fmt.Errorf("连接 Dropbox 失败：%w", err)
	}
	if !e.IsDir {
		return errors.New("根目录不是一个目录")
	}
	return nil
}

// Close 无需释放。
func (d *Dropbox) Close() error { return nil }

func parseError(status int, body []byte) (string, string, error) {
	var e struct {
		Summary string `json:"error_summary"`
	}
	if json.Unmarshal(body, &e) != nil || e.Summary == "" {
		return "", strings.TrimSpace(string(body)), nil
	}
	s := e.Summary
	switch {
	case strings.Contains(s, "not_found"):
		return s, s, driver.ErrNotFound
	case strings.Contains(s, "/conflict"):
		return s, s, driver.ErrExists
	}
	return s, s, nil
}

// ---- 请求 ----

// dbxPath 把存储内路径变成 Dropbox 的路径：根目录是空串。
func (d *Dropbox) dbxPath(p string) string {
	full := cloud.Join(d.root, p)
	if full == "/" {
		return ""
	}
	return full
}

func (d *Dropbox) rpc(ctx context.Context, endpoint string, args, out any) error {
	r := &cloud.Request{Method: http.MethodPost, URL: d.ep.API + endpoint}
	if args != nil {
		r.JSON = args
	}
	return d.api.JSON(ctx, r, out)
}

// apiArg 把参数编码成 Dropbox-API-Arg 头：HTTP 头里只能有 ASCII，非 ASCII 字符要写成 \uXXXX。
func apiArg(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, r := range string(b) {
		if r < 0x80 {
			sb.WriteRune(r)
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&sb, `\u%04x`, u)
		}
	}
	return sb.String(), nil
}

// content 调用上传接口：参数放在头里，请求体是数据。
func (d *Dropbox) content(ctx context.Context, endpoint string, args any, data []byte, out any) error {
	arg, err := apiArg(args)
	if err != nil {
		return err
	}
	if data == nil {
		data = []byte{}
	}
	return d.api.JSON(ctx, &cloud.Request{
		Method: http.MethodPost, URL: d.ep.Content + endpoint, Body: data,
		Header: http.Header{"Dropbox-API-Arg": {arg}, "Content-Type": {"application/octet-stream"}},
	}, out)
}

type metadata struct {
	Tag            string    `json:".tag"`
	Name           string    `json:"name"`
	ID             string    `json:"id"`
	Size           int64     `json:"size"`
	ServerModified time.Time `json:"server_modified"`
	ClientModified time.Time `json:"client_modified"`
	ContentHash    string    `json:"content_hash"`
}

func (m *metadata) entry() driver.Entry {
	e := driver.Entry{Name: m.Name, ID: m.ID, IsDir: m.Tag == "folder"}
	if !e.IsDir {
		e.Size = m.Size
		e.ModTime = m.ClientModified
		if e.ModTime.IsZero() {
			e.ModTime = m.ServerModified
		}
		if m.ContentHash != "" {
			e.Hashes = map[string]string{"dropbox": m.ContentHash}
		}
	}
	return e
}

// ---- 读 ----

// List 列出目录，用 list_folder/continue 翻页。
func (d *Dropbox) List(ctx context.Context, dir driver.Ref) ([]driver.Entry, error) {
	var out []driver.Entry
	var page struct {
		Entries []metadata `json:"entries"`
		Cursor  string     `json:"cursor"`
		HasMore bool       `json:"has_more"`
	}
	if err := d.rpc(ctx, "/files/list_folder", map[string]any{"path": d.dbxPath(dir.Path), "limit": 2000}, &page); err != nil {
		return nil, err
	}
	for {
		for i := range page.Entries {
			if m := &page.Entries[i]; m.Tag == "file" || m.Tag == "folder" {
				out = append(out, m.entry())
			}
		}
		if !page.HasMore {
			return out, nil
		}
		cursor := page.Cursor
		page.Entries, page.HasMore = nil, false
		if err := d.rpc(ctx, "/files/list_folder/continue", map[string]any{"cursor": cursor}, &page); err != nil {
			return nil, err
		}
	}
}

// Stat 取单个条目。Dropbox 不支持取根目录的信息，根目录直接当作目录。
func (d *Dropbox) Stat(ctx context.Context, obj driver.Ref) (driver.Entry, error) {
	p := d.dbxPath(obj.Path)
	if p == "" {
		return driver.Entry{IsDir: true}, nil
	}
	var m metadata
	if err := d.rpc(ctx, "/files/get_metadata", map[string]any{"path": p}, &m); err != nil {
		return driver.Entry{}, err
	}
	if m.Tag != "file" && m.Tag != "folder" {
		return driver.Entry{}, driver.ErrNotFound
	}
	e := m.entry()
	if cloud.CleanPath(obj.Path) == "/" {
		e.Name = ""
	}
	return e, nil
}

// Open 返回临时下载链接（4 小时有效），可以直接 302。
func (d *Dropbox) Open(ctx context.Context, file driver.Ref, _ driver.OpenOptions) (*driver.Link, error) {
	p := d.dbxPath(file.Path)
	if p == "" {
		return nil, errors.New("这是一个目录")
	}
	var r struct {
		Metadata metadata `json:"metadata"`
		Link     string   `json:"link"`
	}
	if err := d.rpc(ctx, "/files/get_temporary_link", map[string]any{"path": p}, &r); err != nil {
		if strings.Contains(err.Error(), "not_file") {
			return nil, errors.New("这是一个目录")
		}
		return nil, err
	}
	if r.Link == "" {
		return nil, errors.New("Dropbox 没有返回下载地址")
	}
	e := r.Metadata.entry()
	return &driver.Link{URL: r.Link, Expires: time.Now().Add(linkTTL), Size: e.Size, ModTime: e.ModTime}, nil
}

// Space 报告容量（团队空间报告团队的分配额度）。
func (d *Dropbox) Space(ctx context.Context) (int64, int64, error) {
	var r struct {
		Used       int64 `json:"used"`
		Allocation struct {
			Allocated int64 `json:"allocated"`
		} `json:"allocation"`
	}
	if err := d.rpc(ctx, "/users/get_space_usage", nil, &r); err != nil {
		return 0, 0, err
	}
	return r.Used, r.Allocation.Allocated, nil
}

// ---- 写 ----

// Mkdir 新建目录，同名时返回 ErrExists。
func (d *Dropbox) Mkdir(ctx context.Context, parent driver.Ref, name string) (driver.Entry, error) {
	if err := cloud.ValidName(name); err != nil {
		return driver.Entry{}, err
	}
	var r struct {
		Metadata metadata `json:"metadata"`
	}
	p := cloud.Join(d.root, path.Join(cloud.CleanPath(parent.Path), name))
	if err := d.rpc(ctx, "/files/create_folder_v2", map[string]any{"path": p, "autorename": false}, &r); err != nil {
		return driver.Entry{}, err
	}
	r.Metadata.Tag = "folder"
	return r.Metadata.entry(), nil
}

// relocate 调用 move_v2 或 copy_v2。
func (d *Dropbox) relocate(ctx context.Context, endpoint, src, dst string) (driver.Entry, error) {
	var r struct {
		Metadata metadata `json:"metadata"`
	}
	err := d.rpc(ctx, endpoint, map[string]any{
		"from_path": d.dbxPath(src), "to_path": d.dbxPath(dst), "autorename": false, "allow_ownership_transfer": false,
	}, &r)
	if err != nil {
		return driver.Entry{}, err
	}
	return r.Metadata.entry(), nil
}

// Rename 在同一目录内改名。
func (d *Dropbox) Rename(ctx context.Context, obj driver.Ref, newName string) (driver.Entry, error) {
	if err := cloud.ValidName(newName); err != nil {
		return driver.Entry{}, err
	}
	p := cloud.CleanPath(obj.Path)
	if p == "/" {
		return driver.Entry{}, cloud.ErrRenameRoot
	}
	return d.relocate(ctx, "/files/move_v2", p, path.Join(path.Dir(p), newName))
}

func (d *Dropbox) checkTransfer(ctx context.Context, obj, dstDir driver.Ref) (string, string, error) {
	sp, dp := cloud.CleanPath(obj.Path), cloud.CleanPath(dstDir.Path)
	if sp == "/" {
		return "", "", cloud.ErrMoveRoot
	}
	if dp == sp || strings.HasPrefix(dp, sp+"/") {
		return "", "", errors.New("不能移动到自己里面")
	}
	e, err := d.Stat(ctx, driver.Ref{Path: dp})
	if err != nil {
		return "", "", err
	}
	if !e.IsDir {
		return "", "", errors.New("目标不是一个目录")
	}
	return sp, path.Join(dp, path.Base(sp)), nil
}

// Move 移到另一个目录。
func (d *Dropbox) Move(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	src, dst, err := d.checkTransfer(ctx, obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	return d.relocate(ctx, "/files/move_v2", src, dst)
}

// Copy 复制到另一个目录。
func (d *Dropbox) Copy(ctx context.Context, obj, dstDir driver.Ref) (driver.Entry, error) {
	src, dst, err := d.checkTransfer(ctx, obj, dstDir)
	if err != nil {
		return driver.Entry{}, err
	}
	return d.relocate(ctx, "/files/copy_v2", src, dst)
}

// Remove 删除文件或目录（Dropbox 会保留一段时间，可以在网页上恢复）。不允许删根目录。
func (d *Dropbox) Remove(ctx context.Context, obj driver.Ref) error {
	p := cloud.CleanPath(obj.Path)
	if p == "/" || d.dbxPath(p) == "" {
		return cloud.ErrRemoveRoot
	}
	return d.rpc(ctx, "/files/delete_v2", map[string]any{"path": d.dbxPath(p)}, nil)
}

// Put 上传文件：不超过分片大小的一次上传，更大的走上传会话。
func (d *Dropbox) Put(ctx context.Context, dir driver.Ref, up driver.Upload) (driver.Entry, error) {
	if err := cloud.ValidName(up.Name); err != nil {
		return driver.Entry{}, err
	}
	dp := cloud.CleanPath(dir.Path)
	pe, err := d.Stat(ctx, driver.Ref{Path: dp})
	if err != nil {
		return driver.Entry{}, err
	}
	if !pe.IsDir {
		return driver.Entry{}, errors.New("目标不是一个目录")
	}
	dst := path.Join(dp, up.Name)
	if old, err := d.Stat(ctx, driver.Ref{Path: dst}); err == nil {
		if !up.Overwrite {
			return driver.Entry{}, driver.ErrExists
		}
		if old.IsDir {
			return driver.Entry{}, errors.New("同名的目录已经存在")
		}
	} else if !errors.Is(err, driver.ErrNotFound) {
		return driver.Entry{}, err
	}
	commit := map[string]any{"path": d.dbxPath(dst), "mode": "add", "autorename": false, "mute": true}
	if up.Overwrite {
		commit["mode"] = "overwrite"
	}
	if !up.ModTime.IsZero() {
		commit["client_modified"] = up.ModTime.UTC().Format("2006-01-02T15:04:05Z")
	}

	data, small, err := cloud.ReadSmall(ctx, up.Reader, up.Size, d.chunk)
	if err != nil {
		return driver.Entry{}, err
	}
	var m metadata
	if small {
		if err := d.content(ctx, "/files/upload", commit, data, &m); err != nil {
			return driver.Entry{}, err
		}
		m.Tag = "file"
		return m.entry(), nil
	}

	var session string
	_, err = cloud.UploadChunks(ctx, io.MultiReader(bytes.NewReader(data), up.Reader), cloud.ChunkOptions{
		ChunkSize: d.chunk, Size: up.Size,
		Send: func(ctx context.Context, c cloud.Chunk) error {
			off := c.Offset
			body := c.Data
			if session == "" {
				var r struct {
					SessionID string `json:"session_id"`
				}
				if err := d.content(ctx, "/files/upload_session/start", map[string]any{"close": false}, body, &r); err != nil {
					return err
				}
				if r.SessionID == "" {
					return errors.New("Dropbox 没有返回上传会话")
				}
				session = r.SessionID
				if !c.Last {
					return nil
				}
				off, body = off+int64(len(body)), nil
			}
			cursor := map[string]any{"session_id": session, "offset": off}
			if !c.Last {
				return d.content(ctx, "/files/upload_session/append_v2", map[string]any{"cursor": cursor, "close": false}, body, nil)
			}
			return d.content(ctx, "/files/upload_session/finish", map[string]any{"cursor": cursor, "commit": commit}, body, &m)
		},
	})
	if err != nil {
		return driver.Entry{}, err
	}
	m.Tag = "file"
	return m.entry(), nil
}
