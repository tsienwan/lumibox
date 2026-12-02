package offline

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Aria2Config 是 aria2 的配置。aria2 要用 --enable-rpc 启动，并且和 Lumibox 看到同一个下载目录。
type Aria2Config struct {
	URL    string `json:"url" label:"RPC 地址" help:"例如 http://192.0.2.10:6800/jsonrpc" required:"true"`
	Secret string `json:"secret" label:"RPC 密钥" help:"aria2 的 --rpc-secret，没设置就留空" secret:"true"`
}

// Aria2 是 aria2 的 JSON-RPC 客户端。
type Aria2 struct {
	url    string
	secret string
	c      *http.Client
	seq    atomic.Int64
}

// NewAria2 建立 aria2 客户端，不发请求。
func NewAria2(cfg Aria2Config, client *http.Client) (*Aria2, error) {
	u, err := baseURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	return &Aria2{url: u, secret: cfg.Secret, c: defaultClient(client)}, nil
}

func (a *Aria2) Slug() string { return "aria2" }

type aria2Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (a *Aria2) call(ctx context.Context, method string, out any, params ...any) error {
	if a.secret != "" {
		params = append([]any{"token:" + a.secret}, params...)
	}
	if params == nil {
		params = []any{}
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": strconv.FormatInt(a.seq.Add(1), 10), "method": method, "params": params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := readBody(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrAuth
	}
	var r struct {
		Result json.RawMessage `json:"result"`
		Error  *aria2Error     `json:"error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return remoteErr("aria2", raw)
	}
	if r.Error != nil {
		switch {
		case r.Error.Message == "Unauthorized":
			return ErrAuth
		case strings.Contains(r.Error.Message, "is not found"):
			return ErrNotFound
		}
		return remoteErr("aria2", []byte(r.Error.Message))
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

// Ready 用 aria2.getVersion 确认连得上、密钥对。
func (a *Aria2) Ready(ctx context.Context) error {
	return a.call(ctx, "aria2.getVersion", nil)
}

// Add 添加任务。磁力链和指向种子的地址会先下元数据，aria2 再用 followedBy 生成真正的任务，Status 会顺着找过去。
func (a *Aria2) Add(ctx context.Context, src Source, dir string) (string, error) {
	if err := checkSource(src, dir); err != nil {
		return "", err
	}
	opts := map[string]string{"dir": dir}
	var gid string
	var err error
	if src.URL != "" {
		err = a.call(ctx, "aria2.addUri", &gid, []string{src.URL}, opts)
	} else {
		err = a.call(ctx, "aria2.addTorrent", &gid, base64.StdEncoding.EncodeToString(src.Torrent), []string{}, opts)
	}
	if err != nil {
		return "", err
	}
	return gid, nil
}

type aria2Status struct {
	GID             string   `json:"gid"`
	Status          string   `json:"status"`
	TotalLength     string   `json:"totalLength"`
	CompletedLength string   `json:"completedLength"`
	DownloadSpeed   string   `json:"downloadSpeed"`
	ErrorCode       string   `json:"errorCode"`
	ErrorMessage    string   `json:"errorMessage"`
	Dir             string   `json:"dir"`
	Seeder          string   `json:"seeder"`
	FollowedBy      []string `json:"followedBy"`
	Files           []struct {
		Path            string `json:"path"`
		Length          string `json:"length"`
		CompletedLength string `json:"completedLength"`
		Selected        string `json:"selected"`
	} `json:"files"`
	Bittorrent *struct {
		Info *struct {
			Name string `json:"name"`
		} `json:"info"`
	} `json:"bittorrent"`
}

var aria2Keys = []string{"gid", "status", "totalLength", "completedLength", "downloadSpeed", "errorCode",
	"errorMessage", "dir", "seeder", "followedBy", "files", "bittorrent"}

// chain 从 handle 出发顺着 followedBy 走到最后一个任务，返回经过的所有 gid 和最后一个任务的状态。
func (a *Aria2) chain(ctx context.Context, gid string) ([]string, aria2Status, error) {
	var gids []string
	for range 8 {
		var st aria2Status
		if err := a.call(ctx, "aria2.tellStatus", &st, gid, aria2Keys); err != nil {
			return gids, st, err
		}
		gids = append(gids, gid)
		if len(st.FollowedBy) == 0 {
			return gids, st, nil
		}
		gid = st.FollowedBy[0]
	}
	return gids, aria2Status{}, errors.New("aria2 的后续任务链太长")
}

func atoi64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// Status 查询任务状态。
func (a *Aria2) Status(ctx context.Context, handle string) (Status, error) {
	_, st, err := a.chain(ctx, handle)
	if err != nil {
		return Status{}, err
	}
	out := Status{
		Total: atoi64(st.TotalLength), Done: atoi64(st.CompletedLength), Speed: atoi64(st.DownloadSpeed),
		Dir: st.Dir, Name: aria2Name(st),
	}
	switch st.Status {
	case "active":
		out.State = Downloading
		if st.Seeder == "true" {
			out.State = Seeding
		}
	case "waiting", "paused":
		out.State = Waiting
	case "complete":
		out.State = Done
	case "error":
		out.State = Failed
		out.Error = st.ErrorMessage
		if out.Error == "" {
			out.Error = "aria2 错误码 " + st.ErrorCode // 对应词典里的模板“aria2 错误码 {code}”
		}
	case "removed":
		out.State = Failed
		out.Error = "任务已经在 aria2 里被删除"
	default:
		out.State = Waiting
	}
	// 磁力链的元数据阶段还不是真正的下载，即使元数据下完了也不能算完成。
	if out.State == Done && isMetadataOnly(st) {
		out.State = Downloading
	}
	if out.State == Done || out.State == Seeding {
		for _, f := range st.Files {
			if f.Selected == "false" {
				continue
			}
			if r, ok := relPath(st.Dir, f.Path); ok {
				out.Files = append(out.Files, File{Path: r, Size: atoi64(f.Length)})
			}
		}
	}
	return out, nil
}

func isMetadataOnly(st aria2Status) bool {
	return len(st.Files) == 1 && strings.HasPrefix(st.Files[0].Path, "[METADATA]")
}

func aria2Name(st aria2Status) string {
	if st.Bittorrent != nil && st.Bittorrent.Info != nil && st.Bittorrent.Info.Name != "" {
		return st.Bittorrent.Info.Name
	}
	if len(st.Files) > 0 && st.Files[0].Path != "" {
		p := filepath.ToSlash(st.Files[0].Path)
		return strings.TrimPrefix(path.Base(p), "[METADATA]")
	}
	return ""
}

// Remove 删除整条任务链。aria2 自己不删文件，deleteFiles 时由这里删掉下载目录里属于这个任务的文件。
func (a *Aria2) Remove(ctx context.Context, handle string, deleteFiles bool) error {
	gids, st, err := a.chain(ctx, handle)
	if err != nil && len(gids) == 0 {
		return err
	}
	if errors.Is(err, ErrAuth) {
		return err
	}
	for _, g := range gids {
		_ = a.call(ctx, "aria2.forceRemove", nil, g)
	}
	for _, g := range gids {
		// forceRemove 之后任务要过一会儿才变成 removed，变了之后才能清掉结果。
		for i := 0; i < 20; i++ {
			var s aria2Status
			if err := a.call(ctx, "aria2.tellStatus", &s, g, []string{"status"}); err != nil {
				break
			}
			if s.Status != "active" && s.Status != "waiting" && s.Status != "paused" {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		_ = a.call(ctx, "aria2.removeDownloadResult", nil, g)
	}
	if !deleteFiles || !filepath.IsAbs(st.Dir) {
		return nil
	}
	var rels []string
	if name := aria2Name(st); name != "" && !isMetadataOnly(st) {
		if r, ok := relPath(st.Dir, name+".aria2"); ok && !strings.Contains(r, "/") {
			rels = append(rels, r)
		}
	}
	for _, f := range st.Files {
		if r, ok := relPath(st.Dir, f.Path); ok && !strings.HasPrefix(path.Base(r), "[METADATA]") {
			rels = append(rels, r, r+".aria2")
		}
	}
	return removeUnder(st.Dir, rels)
}
