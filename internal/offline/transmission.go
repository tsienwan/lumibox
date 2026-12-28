package offline

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// TransmissionConfig 是 Transmission 的配置。需要打开远程访问，并且和 Lumibox 看到同一个下载目录。
type TransmissionConfig struct {
	URL      string `json:"url" label:"RPC 地址" help:"例如 http://192.0.2.10:9091，只写主机和端口时自动补上 /transmission/rpc" required:"true"`
	Username string `json:"username" label:"用户名"`
	Password string `json:"password" label:"密码" secret:"true"`
}

// Transmission 是 Transmission RPC 的客户端。
type Transmission struct {
	url      string
	user     string
	password string
	c        *http.Client

	mu      sync.Mutex
	session string // X-Transmission-Session-Id
}

// NewTransmission 建立 Transmission 客户端，不发请求。
func NewTransmission(cfg TransmissionConfig, client *http.Client) (*Transmission, error) {
	b, err := baseURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(b)
	if u.Path == "" || u.Path == "/" {
		u.Path = "/transmission/rpc"
	}
	return &Transmission{url: u.String(), user: cfg.Username, password: cfg.Password, c: defaultClient(client)}, nil
}

func (t *Transmission) Slug() string { return "transmission" }

func (t *Transmission) EndpointID() string { return endpointID(t.Slug(), t.url) }

const transmissionSessionHeader = "X-Transmission-Session-Id"

var errTransmissionSession = errors.New("Transmission 一直要求换会话号")

func (t *Transmission) call(ctx context.Context, method string, args any, out any) error {
	body, err := json.Marshal(map[string]any{"method": method, "arguments": args})
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if t.user != "" || t.password != "" {
			req.SetBasicAuth(t.user, t.password)
		}
		t.mu.Lock()
		if t.session != "" {
			req.Header.Set(transmissionSessionHeader, t.session)
		}
		t.mu.Unlock()
		resp, err := t.c.Do(req)
		if err != nil {
			return err
		}
		data, err := readBody(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		switch resp.StatusCode {
		case http.StatusConflict:
			// 会话号过期或第一次请求：换上服务器给的新会话号重试。
			t.mu.Lock()
			t.session = resp.Header.Get(transmissionSessionHeader)
			t.mu.Unlock()
			continue
		case http.StatusUnauthorized, http.StatusForbidden:
			return ErrAuth
		case http.StatusOK:
		default:
			return remoteErr("Transmission", data)
		}
		var r struct {
			Result    string          `json:"result"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return remoteErr("Transmission", data)
		}
		if r.Result != "success" {
			return remoteErr("Transmission", []byte(r.Result))
		}
		if out != nil {
			return json.Unmarshal(r.Arguments, out)
		}
		return nil
	}
	return errTransmissionSession
}

// Ready 用 session-get 确认连得上、认证通过。
func (t *Transmission) Ready(ctx context.Context) error {
	return t.call(ctx, "session-get", map[string]any{"fields": []string{"version"}}, nil)
}

// Add 添加任务，handle 是 infohash。
func (t *Transmission) Add(ctx context.Context, src Source, dir string) (string, error) {
	if err := checkSource(src, dir); err != nil {
		return "", err
	}
	args := map[string]any{"download-dir": dir}
	if src.URL != "" {
		args["filename"] = src.URL
	} else {
		args["metainfo"] = base64.StdEncoding.EncodeToString(src.Torrent)
	}
	type added struct {
		ID         int64  `json:"id"`
		HashString string `json:"hashString"`
	}
	var r struct {
		Added     *added `json:"torrent-added"`
		Duplicate *added `json:"torrent-duplicate"`
	}
	if err := t.call(ctx, "torrent-add", args, &r); err != nil {
		return "", err
	}
	switch {
	case r.Added != nil && hexID(r.Added.HashString, 40):
		return r.Added.HashString, nil
	case r.Duplicate != nil:
		// 重复种子可能是其他人添加的，不能接管，然后暂停或删掉它。
		hash := r.Duplicate.HashString
		tt, err := t.find(ctx, hash, []string{"hashString", "downloadDir"})
		if err != nil {
			return "", controlErr(ctx, err)
		}
		if !sameToolDir(tt.DownloadDir, dir) {
			return "", ErrTaskMismatch
		}
		return hash, nil
	}
	return "", errors.New("Transmission 没有返回新任务的信息")
}

var transmissionFields = []string{"hashString", "name", "status", "error", "errorString", "sizeWhenDone",
	"leftUntilDone", "rateDownload", "downloadDir", "percentDone", "files", "wanted"}

type transmissionTorrent struct {
	HashString    string  `json:"hashString"`
	Name          string  `json:"name"`
	Status        *int    `json:"status"`
	Error         int     `json:"error"`
	ErrorString   string  `json:"errorString"`
	SizeWhenDone  int64   `json:"sizeWhenDone"`
	LeftUntilDone int64   `json:"leftUntilDone"`
	RateDownload  int64   `json:"rateDownload"`
	DownloadDir   string  `json:"downloadDir"`
	PercentDone   float64 `json:"percentDone"`
	Files         []struct {
		Name   string `json:"name"`
		Length int64  `json:"length"`
	} `json:"files"`
	Wanted []json.RawMessage `json:"wanted"` // 不同版本是布尔或 0/1
}

func (t *Transmission) find(ctx context.Context, handle string, fields []string) (transmissionTorrent, error) {
	if !hexID(handle, 40) {
		return transmissionTorrent{}, ErrTaskMismatch
	}
	var r struct {
		Torrents []transmissionTorrent `json:"torrents"`
	}
	if err := t.call(ctx, "torrent-get", map[string]any{"ids": []string{handle}, "fields": fields}, &r); err != nil {
		return transmissionTorrent{}, err
	}
	if r.Torrents == nil {
		return transmissionTorrent{}, errNotConfirmed
	}
	if len(r.Torrents) == 0 {
		return transmissionTorrent{}, ErrNotFound
	}
	if len(r.Torrents) != 1 || !strings.EqualFold(r.Torrents[0].HashString, handle) {
		return transmissionTorrent{}, ErrTaskMismatch
	}
	return r.Torrents[0], nil
}

func (tt transmissionTorrent) state() State {
	// error 3 是本地错误（磁盘满、没权限等），1、2 只是 tracker 的警告，不影响下载。
	if tt.Error == 3 {
		return Failed
	}
	if tt.Status == nil {
		return ""
	}
	switch *tt.Status {
	case 4:
		return Downloading
	case 5, 6:
		return Seeding
	case 0:
		if tt.PercentDone >= 1 && tt.SizeWhenDone > 0 {
			return Done
		}
		return Paused
	case 1, 2, 3:
		return Waiting
	default:
		return ""
	}
}

// Status 查询任务状态，完成或做种时带上文件列表。
func (t *Transmission) Status(ctx context.Context, handle string) (Status, error) {
	tt, err := t.find(ctx, handle, transmissionFields)
	if err != nil {
		return Status{}, err
	}
	out := Status{
		State: tt.state(),
		Name:  tt.Name, Total: tt.SizeWhenDone, Done: tt.SizeWhenDone - tt.LeftUntilDone,
		Speed: tt.RateDownload, Dir: tt.DownloadDir,
	}
	if out.State == "" {
		return Status{}, errNotConfirmed
	}
	if out.State == Failed {
		out.Error = tt.ErrorString
		if out.Error == "" {
			out.Error = "Transmission 报告本地错误"
		}
	}
	if out.State == Done || out.State == Seeding {
		for i, f := range tt.Files {
			if i < len(tt.Wanted) {
				if w := string(tt.Wanted[i]); w == "false" || w == "0" {
					continue
				}
			}
			if rp, ok := relPath(tt.DownloadDir, f.Name); ok {
				out.Files = append(out.Files, File{Path: rp, Size: f.Length})
			}
		}
	}
	return out, nil
}

func (t *Transmission) Pause(ctx context.Context, handle string) error {
	return t.setPaused(ctx, handle, true)
}

func (t *Transmission) Resume(ctx context.Context, handle string) error {
	return t.setPaused(ctx, handle, false)
}

func (t *Transmission) setPaused(ctx context.Context, handle string, pause bool) error {
	fields := []string{"hashString", "status", "error", "percentDone", "sizeWhenDone"}
	return changePaused(ctx, pause, func(ctx context.Context) (string, State, error) {
		tt, err := t.find(ctx, handle, fields)
		return handle, tt.state(), err
	}, func(ctx context.Context, hash string) error {
		method := "torrent-start"
		if pause {
			method = "torrent-stop"
		}
		return t.call(ctx, method, map[string]any{"ids": []string{hash}}, nil)
	})
}

func (t *Transmission) RemoveInDir(ctx context.Context, handle, dir string, deleteFiles bool) error {
	tt, err := t.find(ctx, handle, []string{"hashString", "downloadDir"})
	if err != nil {
		return controlErr(ctx, err)
	}
	if !sameToolDir(tt.DownloadDir, dir) {
		return ErrTaskMismatch
	}
	return t.Remove(ctx, handle, deleteFiles)
}

// Remove 删除任务，deleteFiles 时让 Transmission 一起删掉下载的文件。
func (t *Transmission) Remove(ctx context.Context, handle string, deleteFiles bool) error {
	if !hexID(handle, 40) {
		return ErrTaskMismatch
	}
	return t.call(ctx, "torrent-remove", map[string]any{"ids": []string{handle}, "delete-local-data": deleteFiles}, nil)
}
