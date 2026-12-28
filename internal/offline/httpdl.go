package offline

import (
	"context"
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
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

// HTTP 是内置的 HTTP(S) 下载工具：在后台把文件下到指定目录。有可靠版本标识时，断点保存在任务目录里。
type HTTP struct {
	cfg    HTTPConfig
	client *http.Client

	mu    sync.Mutex
	tasks map[string]*httpTask
}

type httpTask struct {
	control  sync.Mutex
	removed  bool
	id       string
	src      Source
	cp       httpCheckpoint
	cancel   context.CancelFunc
	done     chan struct{}
	dir      *os.Root    // 下载期间固定目录，不能被换成链接
	original os.FileInfo // 暂停后重新打开时核对原目录

	mu       sync.Mutex
	st       Status
	file     string // 已经创建的文件名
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
func (h *HTTP) Add(ctx context.Context, src Source, dir string) (string, error) {
	id := randomID(16)
	if err := h.start(ctx, id, src, dir, false); err != nil {
		return "", err
	}
	return id, nil
}

// Restorable 让内置工具在重启、网络故障或暂停后，使用任务原有的标识和新一轮的限速上下文接着下。
type Restorable interface {
	Pausable
	Restore(ctx context.Context, handle string, src Source, dir string) error
}

func (h *HTTP) Restore(ctx context.Context, handle string, src Source, dir string) error {
	return h.start(ctx, handle, src, dir, true)
}

func (h *HTTP) start(ctx context.Context, id string, src Source, dir string, restore bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id == "" {
		return ErrNotFound
	}
	if dir == "" {
		return errNoDir
	}
	if src.URL == "" {
		return ErrUnsupported
	}
	u, err := url.Parse(src.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errHTTPOnly
	}
	t := h.task(id)
	if t == nil {
		root, err := OpenDir(dir)
		if err != nil {
			return err
		}
		fresh := &httpTask{id: id, src: src, dir: root, st: Status{State: Waiting, Name: src.Name, Dir: dir}}
		fresh.original, err = root.Stat(".")
		if err != nil {
			root.Close()
			return err
		}
		if restore && !fresh.loadCheckpoint() {
			root.Close()
			return ErrNotFound
		}
		h.mu.Lock()
		t = h.tasks[id]
		if t == nil {
			h.tasks[id] = fresh
			fresh.launch(h, src)
			h.mu.Unlock()
			return nil
		}
		h.mu.Unlock()
		root.Close()
	}
	t.control.Lock()
	defer t.control.Unlock()
	if t.removed || t.src.URL != src.URL || t.st.Dir != dir {
		return ErrNotFound
	}
	return t.resume(h, src)
}

func (t *httpTask) reopen() error {
	if t.dir != nil {
		return nil
	}
	root, err := OpenDir(t.st.Dir)
	if err != nil {
		return err
	}
	if got, err := root.Stat("."); err != nil || !os.SameFile(t.original, got) {
		root.Close()
		return errTaskDir
	}
	t.dir = root
	return nil
}

func (t *httpTask) resume(h *HTTP, src Source) error {
	t.mu.Lock()
	state := t.st.State
	t.mu.Unlock()
	if state != Paused && state != Failed {
		return nil
	}
	<-t.done
	if err := t.reopen(); err != nil {
		return err
	}
	t.launch(h, src)
	return nil
}

// launch、stop 和删除由 control 串行化。等上一轮关闭文件，才能让下一轮写同一个断点。
func (t *httpTask) launch(h *HTTP, src Source) {
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel, t.done, t.src = cancel, make(chan struct{}), src
	t.mu.Lock()
	t.st.State, t.st.Error = Waiting, ""
	t.mu.Unlock()
	go h.run(ctx, t)
}

func (t *httpTask) stop(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.cancel()
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *HTTP) run(ctx context.Context, t *httpTask) {
	defer close(t.done)
	defer t.cancel()
	err := h.download(ctx, t)
	if err != nil {
		// 暂停、失败后，队列可能用全新的工具处理继续或取消，不能靠垃圾回收释放目录。
		t.dir.Close()
		t.dir = nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.Speed = 0
	if err == nil {
		t.st.State = Done
		return
	}
	t.st.Files = nil
	if ctx.Err() != nil {
		t.st.State = Paused
		return
	}
	t.st.State = Failed
	switch {
	case errors.Is(err, errBlockedAddr):
		t.st.Error = errBlockedAddr.Error()
	case errors.Is(err, errTooManyRedirects):
		t.st.Error = errTooManyRedirects.Error()
	case errors.Is(err, errRedirectScheme):
		t.st.Error = errRedirectScheme.Error()
	default:
		// net/http 的错误会捎带整个请求地址，里面可能含临时令牌。
		if _, ok := errors.AsType[*url.Error](err); ok {
			t.st.Error = "下载失败"
		} else {
			t.st.Error = err.Error()
		}
	}
}

// stallTimeout 是下载中允许多久收不到数据。对方发完响应头就不再发数据时，不能让任务一直挂在“下载中”。
var stallTimeout = 2 * time.Minute

func (h *HTTP) download(ctx context.Context, t *httpTask) (err error) {
	var digest hash.Hash
	var f *os.File
	var offset int64
	if t.cp.Done > 0 {
		if max := h.cfg.MaxSize; max > 0 && (t.cp.Total > max || t.cp.Done > max) {
			return errTooLarge
		}
		f, digest, err = t.openPartial(ctx)
		if err != nil {
			return err
		}
		if f != nil {
			offset = t.cp.Done
			defer f.Close()
		}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	defer watchdog.Stop()
	defer func() {
		if err != nil && errors.Is(context.Cause(ctx), errStalled) {
			err = errStalled
		}
	}()
	resp, err := h.request(ctx, t, offset)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if max := h.cfg.MaxSize; max > 0 && resp.StatusCode == http.StatusPartialContent && t.cp.Total > max {
		return errTooLarge
	}
	if resp.StatusCode == http.StatusOK {
		if f != nil {
			f.Close()
		}
		if err := t.discard(); err != nil {
			return err
		}
		if h.cfg.MaxSize > 0 && resp.ContentLength > h.cfg.MaxSize {
			return errTooLarge
		}
		f, t.file, err = createUnique(t.dir, fileNameFrom(resp))
		if err != nil {
			return err
		}
		defer f.Close()
		offset = 0
		t.cp = httpCheckpoint{
			V: 1, Name: t.file, Total: resp.ContentLength,
			URL: sha256.Sum256([]byte(resp.Request.URL.String())), Validator: validator(resp),
		}
		if t.cp.Validator != "" {
			digest = sha256.New()
		} else {
			digest = nil
		}
	}
	t.mu.Lock()
	t.st.State = Downloading
	t.st.Name = t.src.Name
	if t.st.Name == "" {
		t.st.Name = t.file
	}
	t.st.Total, t.st.Done = max(t.cp.Total, 0), offset
	t.winStart, t.winBytes = time.Now(), 0
	t.mu.Unlock()

	var body io.Reader = resp.Body
	limit := h.cfg.MaxSize
	if t.cp.Total >= 0 && (limit <= 0 || t.cp.Total < limit) {
		limit = t.cp.Total
	}
	if limit > 0 && limit < math.MaxInt64 {
		body = io.LimitReader(body, limit-offset+1)
	}
	if t.src.Wrap != nil {
		body = t.src.Wrap(body)
	}
	out := &httpWriter{file: f, t: t, digest: digest, watchdog: watchdog}
	n, err := io.Copy(out, body)
	size := n + offset
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if h.cfg.MaxSize > 0 && size > h.cfg.MaxSize {
		err = errTooLarge
	} else if err == nil && t.cp.Total >= 0 && size != t.cp.Total {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		// 断网、暂停或进程正常退出时，尽量保留最后写入的字节。没有可靠版本标识时重下。
		if digest != nil && size > 0 && (t.cp.Total < 0 || size < t.cp.Total) && !errors.Is(err, errTooLarge) {
			t.saveCheckpoint(size, digest)
		} else if !errors.Is(context.Cause(ctx), context.Canceled) || errors.Is(err, errTooLarge) {
			_ = t.discard()
		}
		return err
	}
	_ = t.dir.Remove(t.checkpointName())
	t.cp = httpCheckpoint{}
	t.mu.Lock()
	t.st.Total, t.st.Done = size, size
	t.st.Files = []File{{Path: t.file, Size: size}}
	t.mu.Unlock()
	return nil
}

// httpWriter 只计入实际写进磁盘的字节，不把还在读缓冲区里的内容算作可续传。
type httpWriter struct {
	file     *os.File
	t        *httpTask
	digest   hash.Hash
	watchdog *time.Timer
}

func (w *httpWriter) Write(b []byte) (int, error) {
	n, err := w.file.Write(b)
	if n == 0 {
		return n, err
	}
	w.watchdog.Reset(stallTimeout)
	t := w.t
	t.mu.Lock()
	t.st.Done += int64(n)
	done := t.st.Done
	t.winBytes += int64(n)
	if el := time.Since(t.winStart); el >= time.Second {
		t.st.Speed = int64(float64(t.winBytes) / el.Seconds())
		t.winStart, t.winBytes = time.Now(), 0
	}
	t.mu.Unlock()
	if w.digest != nil {
		_, _ = w.digest.Write(b[:n])
		if (t.cp.Done == 0 || done-t.cp.Done >= 8<<20) && (t.cp.Total < 0 || done < t.cp.Total) {
			t.saveCheckpoint(done, w.digest)
		}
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

// createUnique 在 dir 里新建文件，重名时加“ (1)”“ (2)”……，不会覆盖已有文件。返回实际用的文件名。
func createUnique(dir *os.Root, name string) (*os.File, string, error) {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		n := name
		if i > 0 {
			n = stem + " (" + strconv.Itoa(i) + ")" + ext
		}
		f, err := dir.OpenFile(n, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return f, n, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("下载目录里同名文件太多")
}

// Status 返回任务的当前状态。
func (h *HTTP) Status(_ context.Context, handle string) (Status, error) {
	t := h.task(handle)
	if t == nil {
		return Status{}, ErrNotFound
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.st
	st.Files = append([]File(nil), t.st.Files...)
	return st, nil
}

func (h *HTTP) task(handle string) *httpTask {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tasks[handle]
}

func (h *HTTP) Pause(ctx context.Context, handle string) error {
	t := h.task(handle)
	if t == nil {
		return ErrNotFound
	}
	t.control.Lock()
	defer t.control.Unlock()
	if t.removed {
		return ErrNotFound
	}
	return t.stop(ctx)
}

func (h *HTTP) Resume(ctx context.Context, handle string) error {
	t := h.task(handle)
	if t == nil {
		return ErrNotFound
	}
	t.control.Lock()
	defer t.control.Unlock()
	if t.removed {
		return ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return t.resume(h, t.src)
}

// Remove 取消下载并忘掉这个任务；deleteFiles 时删掉已经下完的文件（没下完的文件总是会被删掉）。
func (h *HTTP) Remove(ctx context.Context, handle string, deleteFiles bool) error {
	t := h.task(handle)
	if t == nil {
		return ErrNotFound
	}
	t.control.Lock()
	defer t.control.Unlock()
	if t.removed {
		return ErrNotFound
	}
	if err := t.stop(ctx); err != nil {
		return err
	}
	h.mu.Lock()
	delete(h.tasks, handle)
	h.mu.Unlock()
	t.removed = true
	if t.dir == nil && t.file == "" {
		return nil
	}
	if err := t.reopen(); err != nil {
		return err
	}
	defer t.dir.Close()
	if deleteFiles || t.st.State != Done {
		return t.discard()
	}
	return nil
}
