package offline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// QbitConfig 是 qBittorrent 的配置。需要打开 Web UI，并且和 Lumibox 看到同一个下载目录。
type QbitConfig struct {
	URL      string `json:"url" label:"Web UI 地址" help:"例如 http://192.0.2.10:8080" required:"true"`
	Username string `json:"username" label:"用户名"`
	Password string `json:"password" label:"密码" secret:"true"`
}

// Qbit 是 qBittorrent Web API v2 的客户端。
type Qbit struct {
	base     string
	user     string
	password string
	c        *http.Client

	mu      sync.Mutex
	cookies []*http.Cookie // 登录拿到的会话 Cookie（SID）
	logged  bool
	since   time.Time // 从什么时候起等任务出现在 qBittorrent 里（加的是种子的地址时，它要先去取）
	fetched bool      // 已经出现过了
}

// NewQbit 建立 qBittorrent 客户端，不发请求。
func NewQbit(cfg QbitConfig, client *http.Client) (*Qbit, error) {
	u, err := baseURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	return &Qbit{base: u, user: cfg.Username, password: cfg.Password, c: defaultClient(client)}, nil
}

func (q *Qbit) Slug() string { return "qbittorrent" }

var (
	errQbitBanned  = errors.New("qBittorrent 拒绝登录：失败次数太多，这个 IP 被暂时封禁了")
	errQbitRefused = errors.New("qBittorrent 没有接受这个任务（可能已经存在，或者种子无效）")
	errQbitFetch   = errors.New("qBittorrent 里一直没有出现这个任务。加的是种子的地址时，请确认地址没错，并且 qBittorrent 连得上")
)

// qbitFetchTimeout 是加了任务以后，等它出现在 qBittorrent 里的最长时间。
var qbitFetchTimeout = 2 * time.Minute

// succeeded：以前成功都是 200；5.3.1 登录成功是 204，加地址是 202。
func succeeded(code int) bool { return code >= 200 && code < 300 }

// qbitTag 是 Lumibox 添加的任务都带的标签，方便在 qBittorrent 里认出来。
const qbitTag = "lumibox"

func (q *Qbit) login(ctx context.Context) error {
	form := url.Values{"username": {q.user}, "password": {q.password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, q.base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.base+"/")
	resp, err := q.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := readBody(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusForbidden {
		return errQbitBanned
	}
	if resp.StatusCode == http.StatusUnauthorized || strings.TrimSpace(string(body)) == "Fails." {
		return ErrAuth
	}
	if !succeeded(resp.StatusCode) {
		return remoteErr("qBittorrent", body)
	}
	q.mu.Lock()
	q.cookies = resp.Cookies()
	q.logged = true
	q.mu.Unlock()
	return nil
}

// do 发请求；没登录先登录，会话过期（403）时重新登录再试一次。
func (q *Qbit) do(ctx context.Context, method, p string, body []byte, contentType string) ([]byte, error) {
	q.mu.Lock()
	logged := q.logged
	q.mu.Unlock()
	if !logged {
		if err := q.login(ctx); err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, q.base+p, rd)
		if err != nil {
			return nil, err
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("Referer", q.base+"/")
		q.mu.Lock()
		for _, c := range q.cookies {
			req.AddCookie(c)
		}
		q.mu.Unlock()
		resp, err := q.c.Do(req)
		if err != nil {
			return nil, err
		}
		data, err := readBody(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		switch {
		case resp.StatusCode == http.StatusForbidden && attempt == 0:
			if err := q.login(ctx); err != nil {
				return nil, err
			}
			continue
		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized:
			return nil, ErrAuth
		case resp.StatusCode == http.StatusNotFound:
			return nil, ErrNotFound
		case resp.StatusCode == http.StatusConflict:
			return nil, errQbitRefused
		case !succeeded(resp.StatusCode):
			return nil, remoteErr("qBittorrent", data)
		}
		return data, nil
	}
}

// Ready 登录并读取版本号。
func (q *Qbit) Ready(ctx context.Context) error {
	if err := q.login(ctx); err != nil {
		return err
	}
	_, err := q.do(ctx, http.MethodGet, "/api/v2/app/version", nil, "")
	return err
}

// Add 添加任务。handle 是 "tag:" 加一个只有这个任务才有的标签，不用 infohash：同时带 v1 和 v2 的种子
// 在 qBittorrent 里的标识是截短的 v2 哈希，磁力链取到元数据之后标识也可能变，按事先算好的 v1 去找会找不到。
func (q *Qbit) Add(ctx context.Context, src Source, dir string) (string, error) {
	if err := checkSource(src, dir); err != nil {
		return "", err
	}
	if src.URL == "" {
		if _, err := torrentInfoHash(src.Torrent); err != nil {
			return "", err
		}
	}
	tag := qbitTag + "-" + randomID(8)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if src.URL != "" {
		_ = mw.WriteField("urls", src.URL)
	} else {
		fw, err := mw.CreateFormFile("torrents", "task.torrent")
		if err != nil {
			return "", err
		}
		if _, err := fw.Write(src.Torrent); err != nil {
			return "", err
		}
	}
	_ = mw.WriteField("savepath", dir)
	_ = mw.WriteField("tags", qbitTag+","+tag)
	if err := mw.Close(); err != nil {
		return "", err
	}
	data, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/add", buf.Bytes(), mw.FormDataContentType())
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(data)) == "Fails." {
		return "", errQbitRefused
	}
	q.mu.Lock()
	q.since, q.fetched = time.Now(), false
	q.mu.Unlock()
	return "tag:" + tag, nil
}

type qbitTorrent struct {
	Hash      string  `json:"hash"`
	Name      string  `json:"name"`
	State     string  `json:"state"`
	Size      int64   `json:"size"`
	Completed int64   `json:"completed"`
	DLSpeed   int64   `json:"dlspeed"`
	Progress  float64 `json:"progress"`
	SavePath  string  `json:"save_path"`
}

func (q *Qbit) find(ctx context.Context, handle string) (qbitTorrent, error) {
	v := url.Values{}
	if t, ok := strings.CutPrefix(handle, "tag:"); ok {
		v.Set("tag", t)
	} else {
		v.Set("hashes", handle)
	}
	data, err := q.do(ctx, http.MethodGet, "/api/v2/torrents/info?"+v.Encode(), nil, "")
	if errors.Is(err, ErrNotFound) {
		// 没有这个任务时它给的是空列表。404 是前面的反向代理说的，或者地址不对，不能当成任务没了、把下好的文件清掉。
		return qbitTorrent{}, remoteErr("qBittorrent", []byte("404"))
	}
	if err != nil {
		return qbitTorrent{}, err
	}
	var list []qbitTorrent
	if err := json.Unmarshal(data, &list); err != nil {
		return qbitTorrent{}, remoteErr("qBittorrent", data)
	}
	if len(list) == 0 {
		return qbitTorrent{}, ErrNotFound
	}
	return list[0], nil
}

// fetching 是按标签找不到任务时的状态：qBittorrent 先答应下来，过一会儿才出现在列表里；加的是种子的地址时，它要先自己去取来。
func (q *Qbit) fetching() (Status, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case q.fetched: // 出现过又没了，是在 qBittorrent 里被删掉了
		return Status{}, ErrNotFound
	case q.since.IsZero(): // 程序重启过，从现在算起
		q.since = time.Now()
	case time.Since(q.since) > qbitFetchTimeout:
		return Status{State: Failed, Error: errQbitFetch.Error()}, nil
	}
	return Status{State: Waiting}, nil
}

// Status 查询任务状态，完成或做种时带上文件列表。
func (q *Qbit) Status(ctx context.Context, handle string) (Status, error) {
	t, err := q.find(ctx, handle)
	if errors.Is(err, ErrNotFound) && strings.HasPrefix(handle, "tag:") {
		return q.fetching()
	}
	if err != nil {
		return Status{}, err
	}
	q.mu.Lock()
	q.fetched = true
	q.mu.Unlock()
	out := Status{Name: t.Name, Total: t.Size, Done: t.Completed, Speed: t.DLSpeed, Dir: t.SavePath}
	switch t.State {
	case "error", "missingFiles":
		out.State = Failed
		out.Error = "qBittorrent 报告任务出错：" + t.State
	case "uploading", "stalledUP", "queuedUP", "forcedUP", "checkingUP":
		out.State = Seeding
	case "pausedUP", "stoppedUP":
		out.State = Done
	case "downloading", "metaDL", "forcedMetaDL", "stalledDL", "forcedDL", "checkingDL", "allocating", "moving":
		out.State = Downloading
	default:
		out.State = Waiting
	}
	if out.State == Done || out.State == Seeding {
		data, err := q.do(ctx, http.MethodGet, "/api/v2/torrents/files?"+url.Values{"hash": {t.Hash}}.Encode(), nil, "")
		if err != nil {
			return Status{}, err
		}
		var files []struct {
			Name     string `json:"name"`
			Size     int64  `json:"size"`
			Priority int    `json:"priority"`
		}
		if err := json.Unmarshal(data, &files); err != nil {
			return Status{}, remoteErr("qBittorrent", data)
		}
		for _, f := range files {
			if f.Priority == 0 {
				continue
			}
			if r, ok := relPath(t.SavePath, f.Name); ok {
				out.Files = append(out.Files, File{Path: r, Size: f.Size})
			}
		}
	}
	return out, nil
}

// justAdded 说明任务是这几秒里加的、还没有在列表里出现过。
func (q *Qbit) justAdded() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.fetched && time.Since(q.since) < 5*time.Second
}

// Remove 删除任务和它的标签，deleteFiles 时让 qBittorrent 一起删掉下载的文件。
func (q *Qbit) Remove(ctx context.Context, handle string, deleteFiles bool) error {
	hash := handle
	if tag, ok := strings.CutPrefix(handle, "tag:"); ok {
		// 任务没了标签还在，不删的话 qBittorrent 的标签列表会越来越长。
		defer q.do(ctx, http.MethodPost, "/api/v2/torrents/deleteTags", []byte(url.Values{"tags": {tag}}.Encode()), "application/x-www-form-urlencoded")
		t, err := q.find(ctx, handle)
		// 刚加的任务过一会儿才查得到：马上取消时扑个空就走，它会在 qBittorrent 里一直下、没有人管。
		for errors.Is(err, ErrNotFound) && q.justAdded() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			t, err = q.find(ctx, handle)
		}
		if err != nil {
			return err
		}
		hash = t.Hash
	}
	del := "false"
	if deleteFiles {
		del = "true"
	}
	form := url.Values{"hashes": {hash}, "deleteFiles": {del}}
	_, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/delete", []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}
