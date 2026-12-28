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
	"strconv"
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
	watches map[string]qbitWatch // 同一连接上的每个标签独立等待、确认
}

type qbitWatch struct {
	since     time.Time
	submitted bool // 这个客户端刚收到添加成功的应答
	fetched   bool // 已经见过这个任务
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

func (q *Qbit) EndpointID() string { return endpointID(q.Slug(), q.base) }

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

// qbitUnconfirmed 表示请求可能已送达，没拿到可靠的应答。登录失败和明确的拒绝不在此列。
type qbitUnconfirmed struct{ error }

func (e *qbitUnconfirmed) Unwrap() error { return e.error }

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
			return nil, &qbitUnconfirmed{err}
		}
		data, err := readBody(resp.Body)
		resp.Body.Close()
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
		case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500:
			return nil, &qbitUnconfirmed{remoteErr("qBittorrent", data)}
		case !succeeded(resp.StatusCode):
			return nil, remoteErr("qBittorrent", data)
		case err != nil:
			return nil, &qbitUnconfirmed{err}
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
	// 补删可能在另一次启动后执行。把提交时间一起记在标签里，工具还在取种子时不能当作已经删掉。
	tag := qbitTag + "-" + randomID(8) + "-" + strconv.FormatInt(time.Now().UnixMilli(), 10)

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
		// 连接重置、网关超时等情况下，任务可能已经进了队列。把标签交给调用方供之后补删。
		var uncertain *qbitUnconfirmed
		if errors.As(err, &uncertain) {
			return "tag:" + tag, err
		}
		return "", err
	}
	if strings.TrimSpace(string(data)) == "Fails." {
		return "", errQbitRefused
	}
	q.mu.Lock()
	if q.watches == nil {
		q.watches = make(map[string]qbitWatch)
	}
	q.watches[tag] = qbitWatch{since: time.Now(), submitted: true}
	q.mu.Unlock()
	return "tag:" + tag, nil
}

type qbitTorrent struct {
	Hash      string  `json:"hash"`
	Tags      string  `json:"tags"`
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
	if err := json.Unmarshal(data, &list); err != nil || list == nil {
		return qbitTorrent{}, remoteErr("qBittorrent", data)
	}
	if len(list) == 0 {
		return qbitTorrent{}, ErrNotFound
	}
	// 代理可能忽略查询条件。多条结果、标签/哈希不符时不能取第一条。
	if len(list) != 1 {
		return qbitTorrent{}, ErrTaskMismatch
	}
	if tag, ok := strings.CutPrefix(handle, "tag:"); ok {
		if !list[0].hasTag(tag) {
			return qbitTorrent{}, ErrTaskMismatch
		}
	} else if !strings.EqualFold(handle, list[0].Hash) {
		return qbitTorrent{}, ErrTaskMismatch
	}
	return list[0], nil
}

func (t qbitTorrent) hasTag(tag string) bool {
	for s := range strings.SplitSeq(t.Tags, ",") {
		if strings.TrimSpace(s) == tag {
			return true
		}
	}
	return false
}

// watch 重启后从标签里的提交时间接着等。时间不明或在未来时，从第一次查询开始留足等待期。
func (q *Qbit) watch(tag string, seen bool) qbitWatch {
	q.mu.Lock()
	defer q.mu.Unlock()
	w, ok := q.watches[tag]
	if !ok {
		if q.watches == nil {
			q.watches = make(map[string]qbitWatch)
		}
		w.since = time.Now()
		if at := strings.LastIndexByte(tag, '-'); at > len(qbitTag) && len(tag[at+1:]) == 13 {
			if ms, err := strconv.ParseInt(tag[at+1:], 10, 64); err == nil && ms > 0 && ms < w.since.UnixMilli() {
				w.since = time.UnixMilli(ms)
			}
		}
	}
	w.fetched = w.fetched || seen
	q.watches[tag] = w
	return w
}

// fetching 刚提交的任务可能还在取种子。恢复的任务超过等待期仍不在时，让上层连续核对三次后再重新下载。
func (q *Qbit) fetching(tag string) (Status, error) {
	w := q.watch(tag, false)
	switch {
	case w.fetched:
		return Status{}, ErrNotFound
	case time.Since(w.since) >= qbitFetchTimeout:
		if !w.submitted {
			return Status{}, ErrNotFound
		}
		return Status{State: Failed, Error: errQbitFetch.Error()}, nil
	}
	return Status{State: Waiting, Unconfirmed: true}, nil
}

// Status 查询任务状态，完成或做种时带上文件列表。
func (q *Qbit) Status(ctx context.Context, handle string) (Status, error) {
	t, err := q.find(ctx, handle)
	tag, tagged := strings.CutPrefix(handle, "tag:")
	if errors.Is(err, ErrNotFound) && tagged {
		return q.fetching(tag)
	}
	if err != nil {
		return Status{}, err
	}
	if tagged {
		q.watch(tag, true)
	}
	if t.State == "checkingResumeData" {
		// 启动时仍在读断点，暂时看不出本来是否暂停。留给队列稍后再查。
		return Status{}, errNotConfirmed
	}
	out := Status{State: t.state(), Name: t.Name, Total: t.Size, Done: t.Completed, Speed: t.DLSpeed, Dir: t.SavePath}
	if out.State == Failed {
		out.Error = "qBittorrent 报告任务出错：" + t.State
	}
	if out.State == "" {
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

func (t qbitTorrent) state() State {
	switch t.State {
	case "error", "missingFiles":
		return Failed
	case "uploading", "stalledUP", "queuedUP", "forcedUP", "checkingUP":
		return Seeding
	case "pausedUP", "stoppedUP":
		return Done
	case "pausedDL", "stoppedDL":
		return Paused
	case "queuedDL":
		return Waiting
	case "downloading", "metaDL", "forcedMetaDL", "stalledDL", "forcedDL", "checkingDL", "allocating", "moving":
		return Downloading
	default:
		return ""
	}
}

func (q *Qbit) Pause(ctx context.Context, handle string) error {
	return q.setPaused(ctx, handle, true)
}

func (q *Qbit) Resume(ctx context.Context, handle string) error {
	return q.setPaused(ctx, handle, false)
}

func (q *Qbit) setPaused(ctx context.Context, handle string, pause bool) error {
	tag, tagged := strings.CutPrefix(handle, "tag:")
	if tagged {
		suffix, ok := strings.CutPrefix(tag, qbitTag+"-")
		key, stamp, dated := strings.Cut(suffix, "-")
		if !ok || !hexID(key, 16) {
			return ErrTaskMismatch
		}
		if dated {
			if _, err := strconv.ParseUint(stamp, 10, 64); err != nil {
				return ErrTaskMismatch
			}
		}
	} else if !hexID(handle, 40) && !hexID(handle, 64) {
		return ErrTaskMismatch
	}
	return changePaused(ctx, pause, func(ctx context.Context) (string, State, error) {
		t, err := q.find(ctx, handle)
		if err != nil {
			if errors.Is(err, ErrNotFound) && tagged && q.pending(tag) {
				err = errNotConfirmed
			}
			return "", "", err
		}
		if !hexID(t.Hash, 40) && !hexID(t.Hash, 64) {
			return "", "", ErrTaskMismatch
		}
		return t.Hash, t.state(), nil
	}, func(ctx context.Context, hash string) error {
		action, legacy := "start", "resume"
		if pause {
			action, legacy = "stop", "pause"
		}
		form := []byte(url.Values{"hashes": {hash}}.Encode())
		post := func(method string) error {
			_, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/"+method, form, "application/x-www-form-urlencoded")
			return err
		}
		// 5.x 改了方法名。只有端点明确不存在时才回退到 4.x。
		err := post(action)
		if errors.Is(err, ErrNotFound) {
			err = post(legacy)
			if errors.Is(err, ErrNotFound) {
				return errNotConfirmed
			}
		}
		return err
	})
}

// pending 说明任务还在等待出现。取种子地址可能要几十秒，取消和查进度用同样的期限。
func (q *Qbit) pending(tag string) bool {
	w := q.watch(tag, false)
	return !w.fetched && time.Since(w.since) < qbitFetchTimeout
}

// Remove 删除任务和它的标签，deleteFiles 时让 qBittorrent 一起删掉下载的文件。
func (q *Qbit) Remove(ctx context.Context, handle string, deleteFiles bool) error {
	return q.remove(ctx, handle, "", deleteFiles)
}

func (q *Qbit) RemoveInDir(ctx context.Context, handle, dir string, deleteFiles bool) error {
	if dir == "" {
		return ErrTaskMismatch
	}
	return q.remove(ctx, handle, dir, deleteFiles)
}

func (q *Qbit) remove(ctx context.Context, handle, dir string, deleteFiles bool) error {
	hash := handle
	tag, tagged := strings.CutPrefix(handle, "tag:")
	if tagged && (!strings.HasPrefix(tag, qbitTag+"-") || strings.ContainsAny(tag, ",| \t\r\n")) {
		return ErrTaskMismatch
	}
	if !tagged && !hexID(hash, 40) && !hexID(hash, 64) {
		return ErrTaskMismatch
	}
	if tagged || dir != "" {
		t, err := q.find(ctx, handle)
		// 刚加的任务过一会儿才查得到：马上取消时扑个空就走，它会在 qBittorrent 里一直下、没有人管。
		for delay := 100 * time.Millisecond; tagged && errors.Is(err, ErrNotFound) && q.pending(tag); delay = min(2*delay, time.Second) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
			t, err = q.find(ctx, handle)
		}
		if err != nil {
			return err
		}
		if dir != "" && !sameToolDir(t.SavePath, dir) {
			return ErrTaskMismatch
		}
		hash = t.Hash
	}
	if hash == "" || strings.EqualFold(hash, "all") || strings.ContainsAny(hash, "| \t\r\n") {
		return ErrTaskMismatch
	}
	del := "false"
	if deleteFiles {
		del = "true"
	}
	form := url.Values{"hashes": {hash}, "deleteFiles": {del}}
	_, err := q.do(ctx, http.MethodPost, "/api/v2/torrents/delete", []byte(form.Encode()), "application/x-www-form-urlencoded")
	if errors.Is(err, ErrNotFound) {
		// 刚才还查到了。删除接口的 404 可能来自反向代理，不能当作已经删除。
		return remoteErr("qBittorrent", []byte("404"))
	}
	if err == nil && tagged {
		// 标签是重试时唯一能找回任务的标识，只有删除成功后才清理。
		_, _ = q.do(ctx, http.MethodPost, "/api/v2/torrents/deleteTags", []byte(url.Values{"tags": {tag}}.Encode()), "application/x-www-form-urlencoded")
	}
	return err
}
