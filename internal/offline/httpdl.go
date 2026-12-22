package offline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// HTTPConfig 是内置下载的配置。
type HTTPConfig struct {
	AllowPrivate bool  `json:"allow_private" label:"允许下载内网地址" help:"默认禁止连接本机、内网和链路本地地址，防止被用来探测内网"`
	MaxSize      int64 `json:"max_size" label:"单个文件大小上限（字节）" help:"0 表示不限" default:"0"`
}

// HTTP 是内置的 HTTP(S) 下载工具：在后台把文件下到指定目录。任务只保存在内存里，进程重启后就没了。
type HTTP struct {
	cfg    HTTPConfig
	client *http.Client

	mu    sync.Mutex
	tasks map[string]*httpTask
}

type httpTask struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	st       Status
	file     string // 已经创建的文件的完整路径
	winStart time.Time
	winBytes int64
}

// 内置下载的错误。
var (
	errBlockedAddr      = errors.New("不允许连接本机、内网或保留地址")
	errTooManyRedirects = errors.New("重定向次数太多")
	errRedirectScheme   = errors.New("只允许重定向到 http(s) 地址")
	errHTTPOnly         = errors.New("内置下载只支持 http(s) 地址")
	errTooLarge         = errors.New("文件超过了大小上限")
	errCancelled        = errors.New("下载已取消")
	errStalled          = errors.New("对方长时间没有发来数据，下载已中止")
)

const maxRedirects = 5

// NewHTTP 建立内置下载工具。它用自己的 HTTP 客户端：不走代理，连接建立时检查最终的 IP 地址（覆盖 DNS 解析和每一次重定向）。
func NewHTTP(cfg HTTPConfig) *HTTP {
	return &HTTP{cfg: cfg, client: SafeClient(cfg.AllowPrivate), tasks: map[string]*httpTask{}}
}

// SafeClient 是连外部地址用的 HTTP 客户端：不走代理，连接建立时检查最终的 IP 地址（覆盖 DNS 解析和每一次重定向），
// 只允许 http(s) 重定向。allowPrivate 为真时不拦本机和内网地址。
func SafeClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = ssrfControl
	}
	tr := &http.Transport{
		Proxy:                 nil, // 走代理时检查不到真正的目标地址
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          16,
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errTooManyRedirects
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errRedirectScheme
			}
			return nil
		},
	}
	return client
}

func (h *HTTP) Slug() string { return "http" }

// Ready 内置工具总是可用。
func (h *HTTP) Ready(context.Context) error { return nil }

// ssrfControl 在连接建立前检查目标地址；address 已经是解析后的 IP。
func ssrfControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errBlockedAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil || blockedAddr(a) {
		return errBlockedAddr
	}
	return nil
}

// blockedAddr 判断地址是不是本机、内网、链路本地、未指定、组播或其他不该从公网下载里连到的地址。
// IPv4 映射的 IPv6 地址按里面的 IPv4 判断。
func blockedAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() ||
		a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() || a.IsMulticast() ||
		a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() {
		return true
	}
	if a.Is4() {
		b := a.As4()
		switch {
		case b[0] == 0: // 本网络
			return true
		case b[0] == 100 && b[1]&0xc0 == 64: // 运营商级 NAT（100.64/10）
			return true
		case b[0] == 192 && b[1] == 0 && b[2] == 0: // IETF 协议分配（192.0.0/24）
			return true
		case b[0] == 198 && b[1]&0xfe == 18: // 基准测试（198.18/15）
			return true
		case b[0] >= 240: // 保留和广播
			return true
		}
		return false
	}
	b := a.As16()
	switch {
	case b[0] == 0xfe && b[1]&0xc0 == 0xc0: // 已废弃的站点本地地址（fec0::/10）
		return true
	case b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b: // NAT64（64:ff9b::/96 和 64:ff9b:1::/48），按里面的 IPv4 判断
		return blockedAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	case b[0] == 0x20 && b[1] == 0x02: // 6to4（2002::/16），按里面的 IPv4 判断
		return blockedAddr(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	}
	return false
}

// Add 开始在后台下载。src.URL 必须是 http(s)；磁力链和种子不支持。
func (h *HTTP) Add(_ context.Context, src Source, dir string) (string, error) {
	if dir == "" {
		return "", errNoDir
	}
	if src.URL == "" {
		return "", ErrUnsupported
	}
	u, err := url.Parse(src.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errHTTPOnly
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &httpTask{cancel: cancel, done: make(chan struct{}), st: Status{State: Waiting, Name: src.Name, Dir: dir}}
	id := randomID(12)
	h.mu.Lock()
	h.tasks[id] = t
	h.mu.Unlock()
	go h.run(ctx, t, u, dir, src.Wrap)
	return id, nil
}

func (h *HTTP) run(ctx context.Context, t *httpTask, u *url.URL, dir string, wrap func(io.Reader) io.Reader) {
	defer close(t.done)
	err := h.download(ctx, t, u, dir, wrap)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.Speed = 0
	if err == nil {
		t.st.State = Done
		return
	}
	if t.file != "" {
		_ = os.Remove(t.file)
		t.file = ""
	}
	t.st.State = Failed
	t.st.Files = nil
	switch {
	case ctx.Err() != nil:
		t.st.Error = errCancelled.Error()
	case errors.Is(err, errBlockedAddr):
		t.st.Error = errBlockedAddr.Error()
	default:
		t.st.Error = err.Error()
	}
}

// stallTimeout 是下载中允许多久收不到数据。对方发完响应头就不再发数据时，不能让任务一直挂在“下载中”。
var stallTimeout = 2 * time.Minute

func (h *HTTP) download(ctx context.Context, t *httpTask, u *url.URL, dir string, wrap func(io.Reader) io.Reader) (err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	defer watchdog.Stop()
	defer func() {
		if err != nil && errors.Is(context.Cause(ctx), errStalled) {
			err = errStalled
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}
	if h.cfg.MaxSize > 0 && resp.ContentLength > h.cfg.MaxSize {
		return errTooLarge
	}
	name := fileNameFrom(resp)
	f, full, err := createUnique(dir, name)
	if err != nil {
		return err
	}
	defer f.Close()
	t.mu.Lock()
	t.file = full
	t.st.State = Downloading
	if t.st.Name == "" {
		t.st.Name = filepath.Base(full)
	}
	if resp.ContentLength > 0 {
		t.st.Total = resp.ContentLength
	}
	t.winStart = time.Now()
	t.mu.Unlock()

	var body io.Reader = resp.Body
	if h.cfg.MaxSize > 0 {
		body = io.LimitReader(resp.Body, h.cfg.MaxSize+1)
	}
	if wrap != nil {
		body = wrap(body)
	}
	n, err := io.Copy(f, &progressReader{r: body, t: t, kick: func() { watchdog.Reset(stallTimeout) }})
	if err != nil {
		return err
	}
	if h.cfg.MaxSize > 0 && n > h.cfg.MaxSize {
		return errTooLarge
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		return io.ErrUnexpectedEOF
	}
	if err := f.Close(); err != nil {
		return err
	}
	t.mu.Lock()
	t.st.Total, t.st.Done = n, n
	t.st.Files = []File{{Path: filepath.Base(full), Size: n}}
	t.mu.Unlock()
	return nil
}

type progressReader struct {
	r    io.Reader
	t    *httpTask
	kick func() // 收到数据时调用，推迟“长时间没有数据”的判定
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		if p.kick != nil {
			p.kick()
		}
		t := p.t
		t.mu.Lock()
		t.st.Done += int64(n)
		t.winBytes += int64(n)
		if el := time.Since(t.winStart); el >= time.Second {
			t.st.Speed = int64(float64(t.winBytes) / el.Seconds())
			t.winStart, t.winBytes = time.Now(), 0
		}
		t.mu.Unlock()
	}
	return n, err
}

// fileNameFrom 取文件名：先看 Content-Disposition（支持 filename*），再看最终地址的路径，最后用 download。
func fileNameFrom(resp *http.Response) string {
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			if n := sanitizeName(params["filename"]); n != "" {
				return n
			}
		}
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if n := sanitizeName(path.Base(resp.Request.URL.Path)); n != "" {
			return n
		}
	}
	return "download"
}

var windowsReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true}

const maxNameBytes = 200

// sanitizeName 把远端给的文件名清洗成一个安全的单级文件名：只取最后一段，去掉控制字符和
// 各平台不允许的字符，去掉首尾的空格和点，避开 Windows 保留名，限制长度。清洗后为空时返回空串。
func sanitizeName(s string) string {
	s = strings.ReplaceAll(s, "\\", "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`<>:"/\|?*`, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.Trim(s, " .")
	if s == "" {
		return ""
	}
	stem := strings.ToUpper(s)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[stem] {
		s = "_" + s
	}
	if len(s) > maxNameBytes {
		ext := path.Ext(s)
		if len(ext) > 20 || !utf8.ValidString(ext) {
			ext = ""
		}
		cut := maxNameBytes - len(ext)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimRight(s[:cut], " .") + ext
	}
	return s
}

// createUnique 在 dir 里新建文件，重名时加“ (1)”“ (2)”……，不会覆盖已有文件。
func createUnique(dir, name string) (*os.File, string, error) {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		n := name
		if i > 0 {
			n = stem + " (" + strconv.Itoa(i) + ")" + ext
		}
		full := filepath.Join(dir, n)
		f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return f, full, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("下载目录里同名文件太多")
}

// Status 返回任务的当前状态。
func (h *HTTP) Status(_ context.Context, handle string) (Status, error) {
	h.mu.Lock()
	t := h.tasks[handle]
	h.mu.Unlock()
	if t == nil {
		return Status{}, ErrNotFound
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.st
	st.Files = append([]File(nil), t.st.Files...)
	return st, nil
}

// Remove 取消下载并忘掉这个任务；deleteFiles 时删掉已经下完的文件（没下完的文件总是会被删掉）。
func (h *HTTP) Remove(ctx context.Context, handle string, deleteFiles bool) error {
	h.mu.Lock()
	t := h.tasks[handle]
	h.mu.Unlock()
	if t == nil {
		return ErrNotFound
	}
	t.cancel()
	select {
	case <-t.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	h.mu.Lock()
	delete(h.tasks, handle)
	h.mu.Unlock()
	if deleteFiles {
		t.mu.Lock()
		file := t.file
		t.mu.Unlock()
		if file != "" {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
