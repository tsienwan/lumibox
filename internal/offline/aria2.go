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
	"slices"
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

func (a *Aria2) EndpointID() string { return endpointID(a.Slug(), a.url) }

type aria2Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (a *Aria2) call(ctx context.Context, method string, out any, params ...any) error {
	var gid string
	if len(params) > 0 {
		gid, _ = params[0].(string)
	}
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
		// RPC 方法不存在不能当成下载任务不存在，否则清理会误报成功。
		case hexID(gid, 16) && r.Error.Message == "GID "+gid+" is not found":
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
	if !hexID(gid, 16) {
		return "", ErrTaskMismatch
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
	Following       string   `json:"following"`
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

var aria2ControlKeys = []string{"gid", "status", "seeder", "followedBy", "following", "totalLength", "completedLength", "dir"}
var aria2Keys = append(aria2ControlKeys, "downloadSpeed", "errorCode", "errorMessage", "files", "bittorrent")

// chain 从 handle 顺着 followedBy 找到实际下载。删除前还要逐项核对目录，保留沿途状态。
func (a *Aria2) chain(ctx context.Context, gid string, keys []string) ([]aria2Status, aria2Status, error) {
	var chain []aria2Status
	for range 8 {
		// aria2 也接受前缀，必须使用完整 GID，不能误控另一个任务。
		if !hexID(gid, 16) || slices.ContainsFunc(chain, func(s aria2Status) bool { return s.GID == gid }) {
			return nil, aria2Status{}, ErrTaskMismatch
		}
		var st aria2Status
		if err := a.call(ctx, "aria2.tellStatus", &st, gid, keys); err != nil {
			return chain, st, err
		}
		if st.GID != gid || len(st.FollowedBy) > 1 || (st.Following != "" && len(chain) != 0 && st.Following != chain[len(chain)-1].GID) {
			return nil, aria2Status{}, ErrTaskMismatch
		}
		chain = append(chain, st)
		if len(st.FollowedBy) == 0 {
			return chain, st, nil
		}
		gid = st.FollowedBy[0]
	}
	return chain, aria2Status{}, errors.New("aria2 的后续任务链太长")
}

func atoi64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// Status 查询任务状态。
func (a *Aria2) Status(ctx context.Context, handle string) (Status, error) {
	_, st, err := a.chain(ctx, handle, aria2Keys)
	if err != nil {
		return Status{}, err
	}
	out := Status{
		Total: atoi64(st.TotalLength), Done: atoi64(st.CompletedLength), Speed: atoi64(st.DownloadSpeed),
		Dir: st.Dir, Name: aria2Name(st), State: st.state(),
	}
	switch st.Status {
	case "error":
		out.Error = st.ErrorMessage
		if out.Error == "" {
			out.Error = "aria2 错误码 " + st.ErrorCode // 对应词典里的模板“aria2 错误码 {code}”
		}
	case "removed":
		out.Error = "任务已经在 aria2 里被删除"
	}
	if out.State == "" {
		return Status{}, errNotConfirmed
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

func (st aria2Status) state() State {
	switch st.Status {
	case "active":
		if st.Seeder == "true" {
			return Seeding
		}
		return Downloading
	case "waiting":
		return Waiting
	case "paused":
		if st.Seeder == "true" || (atoi64(st.TotalLength) > 0 && st.CompletedLength == st.TotalLength) {
			return Done
		}
		return Paused
	case "complete":
		return Done
	case "error", "removed":
		return Failed
	default:
		return ""
	}
}

func (a *Aria2) Pause(ctx context.Context, handle string) error {
	return a.setPaused(ctx, handle, true)
}

func (a *Aria2) Resume(ctx context.Context, handle string) error {
	return a.setPaused(ctx, handle, false)
}

func (a *Aria2) setPaused(ctx context.Context, handle string, pause bool) error {
	return changePaused(ctx, pause, func(ctx context.Context) (string, State, error) {
		_, st, err := a.chain(ctx, handle, aria2ControlKeys)
		if err == nil && st.Status == "complete" && st.GID == handle {
			// 元数据刚完成但还没下发后续任务时，不能把它当成已经暂停。
			_, st, err = a.chain(ctx, handle, aria2Keys)
			if err == nil && st.Status == "complete" && isMetadataOnly(st) {
				return "", "", errNotConfirmed
			}
		}
		return st.GID, st.state(), err
	}, func(ctx context.Context, gid string) error {
		method := "aria2.unpause"
		if pause {
			method = "aria2.pause"
		}
		var result string
		if err := a.call(ctx, method, &result, gid); err != nil {
			return err
		}
		if result != gid {
			return ErrTaskMismatch
		}
		return nil
	})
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

// Remove 删除整条任务链。aria2 没有删文件的功能，下好的文件由调用方清空任务目录。
func (a *Aria2) Remove(ctx context.Context, handle string, _ bool) error {
	return a.remove(ctx, handle, "")
}

func (a *Aria2) RemoveInDir(ctx context.Context, handle, dir string, _ bool) error {
	if dir == "" {
		return ErrTaskMismatch
	}
	return a.remove(ctx, handle, dir)
}

var errAria2Followed = errors.New("aria2 刚生成了后续任务")

func (a *Aria2) remove(ctx context.Context, handle, dir string) error {
	// 元数据恰好下载完成时，会在停止请求途中派生子任务。重新从根任务核对整条链和目录。
	for range 8 {
		err := a.removeChain(ctx, handle, dir)
		if !errors.Is(err, errAria2Followed) {
			if err != nil {
				return controlErr(ctx, err)
			}
			return nil
		}
	}
	return errNotConfirmed
}

func (a *Aria2) removeChain(ctx context.Context, handle, dir string) error {
	chain, _, err := a.chain(ctx, handle, aria2ControlKeys)
	// 上次清理可能已经删掉子任务，剩下的元数据记录仍要清掉。
	if err != nil && !(errors.Is(err, ErrNotFound) && len(chain) > 0) {
		return err
	}
	for _, st := range chain {
		if dir != "" && !sameToolDir(st.Dir, dir) {
			return ErrTaskMismatch
		}
	}
	// 实际下载确认停下之前保留父任务，否则下次就找不到要补删的子任务了。
	for _, st := range slices.Backward(chain) {
		if err := a.removeOne(ctx, st); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// forceRemove 返回 GID 只表示已受理，确认终态才能清结果、复用临时目录。
func (a *Aria2) removeOne(ctx context.Context, st aria2Status) error {
	for i := 0; ; i++ {
		var result string
		switch st.Status {
		case "complete", "removed", "error":
			if err := a.call(ctx, "aria2.removeDownloadResult", &result, st.GID); err != nil {
				if errors.Is(err, ErrAuth) {
					return err
				}
				// 结果可能已被淘汰或同时被删。只信重新查到的状态，不凭 RPC 错误文案判断。
				if _, checkErr := a.afterRemove(ctx, st); checkErr != nil {
					return checkErr
				}
				return errNotConfirmed
			}
			if result != "OK" {
				return errNotConfirmed
			}
			return nil
		case "active", "waiting", "paused":
			if i >= 20 {
				return errNotConfirmed
			}
		default:
			return errNotConfirmed
		}
		var rejected bool
		if i == 0 {
			err := a.call(ctx, "aria2.forceRemove", &result, st.GID)
			if errors.Is(err, ErrAuth) {
				return err
			}
			// 活动队列里找不到，可能是刚好转入了已结束队列。仍要核对终态并清结果。
			rejected = err != nil
			if !rejected && result != st.GID {
				return ErrTaskMismatch
			}
		} else {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		next, err := a.afterRemove(ctx, st)
		if err != nil {
			return err
		}
		if rejected && next.Status != "complete" && next.Status != "removed" && next.Status != "error" {
			return errNotConfirmed
		}
		st = next
	}
}

func (a *Aria2) afterRemove(ctx context.Context, st aria2Status) (aria2Status, error) {
	var next aria2Status
	if err := a.call(ctx, "aria2.tellStatus", &next, st.GID, aria2ControlKeys); err != nil {
		return next, err
	}
	if next.GID != st.GID || (st.Dir != "" && !sameToolDir(next.Dir, st.Dir)) {
		return next, ErrTaskMismatch
	}
	if len(st.FollowedBy) == 0 && len(next.FollowedBy) == 1 && hexID(next.FollowedBy[0], 16) {
		return next, errAria2Followed
	}
	if !slices.Equal(next.FollowedBy, st.FollowedBy) {
		return next, ErrTaskMismatch
	}
	return next, nil
}
