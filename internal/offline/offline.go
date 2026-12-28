// Package offline 是离线下载工具的客户端：aria2、qBittorrent、Transmission，以及内置的 HTTP 下载。
// 工具把文件下到 Lumibox 能读到的本机临时目录，任务系统再把它们搬进网盘。
package offline

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Source 是要下载的东西：HTTP(S) 地址、磁力链，或者种子文件内容。
type Source struct {
	URL     string // http(s):// 或 magnet:?xt=…
	Torrent []byte // .torrent 文件内容（URL 为空时）
	Name    string // 显示用
	// Wrap 包住内置下载收到的内容（限速），可以为空。外部的下载工具自己上网，这里管不到。
	Wrap func(io.Reader) io.Reader
}

// State 是任务所处的阶段。
type State string

const (
	Waiting     State = "waiting"
	Paused      State = "paused"
	Downloading State = "downloading"
	Seeding     State = "seeding"
	Done        State = "done"
	Failed      State = "failed"
)

// Status 是任务的当前状态。
type Status struct {
	State       State
	Unconfirmed bool // 工具尚未列出这个任务，不能当作已找回，也不能立即重下
	Name        string
	Total       int64
	Done        int64
	Speed       int64  // 字节/秒
	Files       []File // 完成后在本机临时目录里的文件（相对 Dir 的路径，用“/”分隔）
	Dir         string // 下载目录（本机路径，Lumibox 能读到）
	Error       string
}

// File 是下载完成的一个文件。
type File struct {
	Path string
	Size int64
}

// Tool 是一个离线下载工具。
type Tool interface {
	Slug() string                    // "aria2" / "qbittorrent" / "transmission" / "http"
	Ready(ctx context.Context) error // 连得上、认证通过
	// 添加失败但 handle 不为空时，工具可能已经收到了请求，重试前要用这个标识清理。
	Add(ctx context.Context, src Source, dir string) (handle string, err error)
	Status(ctx context.Context, handle string) (Status, error)
	// Remove 删除任务。deleteFiles 只是请工具把它下的文件一起删掉（aria2 没有这个功能），清空任务目录由调用方自己做：
	// 不能按工具报告的路径在本机删文件，它说的不一定是真的。
	Remove(ctx context.Context, handle string, deleteFiles bool) error
}

// Pausable 可在保留任务和已下载数据的情况下暂停、继续同一项下载。
type Pausable interface {
	Pause(ctx context.Context, handle string) error
	Resume(ctx context.Context, handle string) error
}

// ScopedRemover 清理外部任务前核对提交时的下载目录。等待、暂停期间可能换过下载器，
// 尤其是相同的种子，在新旧实例里可以有完全一样的标识。
type ScopedRemover interface {
	RemoveInDir(ctx context.Context, handle, dir string, deleteFiles bool) error
}

// Identified 用于识别外部下载器实例。检查点不包含地址、用户名、密码或密钥。
type Identified interface {
	EndpointID() string
}

func EndpointID(tool Tool) string {
	if t, ok := tool.(Identified); ok {
		return t.EndpointID()
	}
	return ""
}

// raw 已经由 baseURL 校验过，保留端口和反向代理路径，换密码不影响原任务。
func endpointID(slug, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	u.Host = strings.ToLower(u.Host)
	sum := sha256.Sum256([]byte(slug + "\n" + u.String()))
	return hex.EncodeToString(sum[:])
}

func sameToolDir(got, expected string) bool {
	clean := func(s string) string { return path.Clean(strings.ReplaceAll(s, `\`, "/")) }
	return got != "" && expected != "" && clean(got) == clean(expected)
}

var (
	ErrTaskMismatch = errors.New("下载工具返回的任务与当前任务不符，已停止操作")
	errNotConfirmed = errors.New("下载工具未确认状态变更，请检查后重试")
)

// changePaused 先核对单个任务，再等下载器真正切换状态。接口成功时它可能还在停止，
// 也可能根本没认出这个任务。已完成的交给原来的搬运流程，不要恢复做种。
func changePaused(ctx context.Context, pause bool, read func(context.Context) (string, State, error), change func(context.Context, string) error) error {
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	requested := false
	for delay := 50 * time.Millisecond; ; delay = min(2*delay, time.Second) {
		id, state, err := read(check)
		if err != nil {
			return controlErr(ctx, err)
		}
		switch state {
		case Done, Seeding:
			return nil
		case Downloading, Waiting, Paused:
			if (state == Paused) == pause {
				return nil
			}
		default:
			return errNotConfirmed
		}
		if !requested {
			if err := change(check, id); err != nil {
				return controlErr(ctx, err)
			}
			requested = true
			continue
		}
		select {
		case <-check.Done():
			return controlErr(ctx, check.Err())
		case <-time.After(delay):
		}
	}
}

// 代理可能把请求参数、密钥或下载地址写进报错，控制任务时只返回可公开的错误。
func controlErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, known := range []error{ErrAuth, ErrNotFound, ErrTaskMismatch} {
		if errors.Is(err, known) {
			return known
		}
	}
	return errNotConfirmed
}

// 防止把前缀、批量选择符或 all 当成一个任务的标识。
func hexID(s string, length int) bool {
	if len(s) != length {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Info 是工具的静态声明。Config 是配置结构体的零值，标签风格和 internal/driver 一样，设置页据此生成表单。
type Info struct {
	Slug   string
	Name   string // 显示名（中文原文，界面显示时翻译）
	Web    bool   // 下得了普通网址
	BT     bool   // 下得了种子和磁力链
	Local  bool   // 就在本程序里下载：看到的就是本机的目录，不用“工具看到的目录”
	Config any
	// New 用配置（结构体值或指针）建立客户端。client 用来连外部工具，传 nil 时用默认客户端；
	// 内置 http 工具不用它，而是自己建一个带 SSRF 防护的客户端。
	New func(cfg any, client *http.Client) (Tool, error)
}

// Registry 返回全部工具，顺序固定。
func Registry() []Info {
	return []Info{
		{Slug: "http", Name: "内置下载", Web: true, Local: true, Config: HTTPConfig{}, New: func(cfg any, _ *http.Client) (Tool, error) {
			c, err := configAs[HTTPConfig](cfg)
			if err != nil {
				return nil, err
			}
			return NewHTTP(c), nil
		}},
		{Slug: "aria2", Name: "aria2", Web: true, BT: true, Config: Aria2Config{}, New: func(cfg any, client *http.Client) (Tool, error) {
			c, err := configAs[Aria2Config](cfg)
			if err != nil {
				return nil, err
			}
			return NewAria2(c, client)
		}},
		{Slug: "qbittorrent", Name: "qBittorrent", BT: true, Config: QbitConfig{}, New: func(cfg any, client *http.Client) (Tool, error) {
			c, err := configAs[QbitConfig](cfg)
			if err != nil {
				return nil, err
			}
			return NewQbit(c, client)
		}},
		{Slug: "transmission", Name: "Transmission", BT: true, Config: TransmissionConfig{}, New: func(cfg any, client *http.Client) (Tool, error) {
			c, err := configAs[TransmissionConfig](cfg)
			if err != nil {
				return nil, err
			}
			return NewTransmission(c, client)
		}},
	}
}

// Takes 报告这个工具下不下得了 src。以 .torrent 结尾的网址都算下得了：BT 工具取来种子接着下里面的东西，
// 内置下载把种子文件本身存下来。
func (i Info) Takes(src Source) bool {
	if src.URL == "" || strings.HasPrefix(strings.ToLower(src.URL), "magnet:") {
		return i.BT
	}
	u, err := url.Parse(src.URL)
	seed := err == nil && strings.EqualFold(path.Ext(u.Path), ".torrent")
	return i.Web || i.BT && seed
}

var (
	errUnknownTool = errors.New("不认识的下载工具")
	errDisabled    = errors.New("这个下载工具没有启用")
	errNoWebTool   = errors.New("没有能下载普通网址的工具，请管理员在“设置 → 离线下载”里启用内置下载或 aria2。这其实是种子的地址时，请指明用哪个工具")
	errNoBTTool    = errors.New("没有能下载种子和磁力链的工具，请管理员在“设置 → 离线下载”里启用 qBittorrent、aria2 或 Transmission")
)

// Pick 决定 src 用哪个工具下载。want 是指明的工具，照它的来；为空时先看默认的 def，
// 它没启用或者下不了这种来源，就换成第一个启用了又下得了的。
func Pick(want, def string, enabled map[string]bool, src Source) (Info, error) {
	if want != "" {
		for _, i := range Registry() {
			if i.Slug != want {
				continue
			}
			if !enabled[want] {
				return Info{}, errDisabled
			}
			return i, nil
		}
		return Info{}, errUnknownTool
	}
	var pick *Info
	for _, i := range Registry() {
		if enabled[i.Slug] && i.Takes(src) && (pick == nil || i.Slug == def) {
			pick = &i
		}
	}
	switch {
	case pick != nil:
		return *pick, nil
	case Info{Web: true}.Takes(src):
		return Info{}, errNoWebTool
	}
	return Info{}, errNoBTTool
}

// DefaultDir 是默认的本机临时下载目录：数据目录下的 offline/。程序启动时就建好，
// 另一个容器里的下载工具可以只挂这一个子目录，碰不到旁边的数据库和主密钥。
func DefaultDir(dataDir string) string { return filepath.Join(dataDir, "offline") }

// OpenDir 打开一个任务自己的下载目录，没有时新建。它所在的临时目录外部工具也能写，这个名字可能先被占了，
// 或者下载途中被换成链接：不是真正的目录就不用，免得跟着链接走到数据库、主密钥那里。
func OpenDir(dir string) (*os.Root, error) {
	tmp, sub := filepath.Split(filepath.Clean(dir))
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, err
	}
	base, err := os.OpenRoot(tmp)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	if err := base.Mkdir(sub, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	want, err := base.Lstat(sub)
	if err != nil {
		return nil, err
	}
	if !want.IsDir() {
		return nil, errTaskDir
	}
	root, err := base.OpenRoot(sub)
	if err != nil {
		return nil, err
	}
	// 看完到打开之间也可能被换掉，核对打开的就是刚才看到的那个。
	if got, err := root.Stat("."); err != nil || !os.SameFile(want, got) {
		root.Close()
		return nil, errTaskDir
	}
	return root, nil
}

// 公共错误。
var (
	errTaskDir     = errors.New("这个任务的下载目录被换成了别的东西，没有继续")
	ErrAuth        = errors.New("离线下载工具认证失败，检查用户名、密码或密钥")
	ErrNotFound    = errors.New("下载工具里找不到这个任务")
	ErrUnsupported = errors.New("这个下载工具不支持这种来源")
	errBadConfig   = errors.New("离线下载工具的配置类型不对")
	errBadURL      = errors.New("工具地址要写成 http(s)://主机名:端口 的形式")
	errNoSource    = errors.New("没有要下载的地址或种子")
	errBadSource   = errors.New("只支持 http(s) 地址、磁力链或种子文件")
	errNoDir       = errors.New("没有指定下载目录")
)

func configAs[T any](cfg any) (T, error) {
	switch v := cfg.(type) {
	case T:
		return v, nil
	case *T:
		if v != nil {
			return *v, nil
		}
	}
	var zero T
	return zero, errBadConfig
}

// baseURL 校验并规范化工具地址（去掉末尾的“/”）。
func baseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errBadURL
	}
	u.RawQuery, u.Fragment = "", ""
	return strings.TrimRight(u.String(), "/"), nil
}

func defaultClient(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// checkSource 校验外部工具能接受的来源：http(s)、磁力链或种子文件。
func checkSource(src Source, dir string) error {
	if dir == "" {
		return errNoDir
	}
	if src.URL == "" {
		if len(src.Torrent) == 0 {
			return errNoSource
		}
		return nil
	}
	u, err := url.Parse(src.URL)
	if err != nil {
		return errBadSource
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return errBadSource
		}
		return nil
	case "magnet":
		return nil
	}
	return errBadSource
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// relPath 把工具报告的绝对路径换成相对下载目录的路径；不在目录里时返回 false。
func relPath(dir, p string) (string, bool) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	r, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	if err != nil || r == "." || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return "", false
	}
	return filepath.ToSlash(r), true
}

const maxRPCBody = 16 << 20

// readBody 读取有上限的响应体。
func readBody(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxRPCBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxRPCBody {
		return nil, errors.New("下载工具的响应太大")
	}
	return b, nil
}

// remoteErr 把工具返回的错误包装一下，截断过长的内容。
func remoteErr(tool string, msg []byte) error {
	m := strings.TrimSpace(string(bytes.ToValidUTF8(msg, nil)))
	if r := []rune(m); len(r) > 200 {
		m = string(r[:200]) + "…"
	}
	return fmt.Errorf("%s 返回错误：%s", tool, m)
}
