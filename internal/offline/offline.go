// Package offline 是离线下载工具的客户端：aria2、qBittorrent、Transmission，以及内置的 HTTP 下载。
// 工具把文件下到 Lumibox 能读到的本机临时目录，任务系统再把它们搬进网盘。
package offline

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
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
	Downloading State = "downloading"
	Seeding     State = "seeding"
	Done        State = "done"
	Failed      State = "failed"
)

// Status 是任务的当前状态。
type Status struct {
	State State
	Name  string
	Total int64
	Done  int64
	Speed int64  // 字节/秒
	Files []File // 完成后在本机临时目录里的文件（相对 Dir 的路径，用“/”分隔）
	Dir   string // 下载目录（本机路径，Lumibox 能读到）
	Error string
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
	Add(ctx context.Context, src Source, dir string) (handle string, err error)
	Status(ctx context.Context, handle string) (Status, error)
	Remove(ctx context.Context, handle string, deleteFiles bool) error
}

// Info 是工具的静态声明。Config 是配置结构体的零值，标签风格和 internal/driver 一样，设置页据此生成表单。
type Info struct {
	Slug   string
	Name   string // 显示名（中文原文，界面显示时翻译）
	Web    bool   // 下得了普通网址
	BT     bool   // 下得了种子和磁力链
	Config any
	// New 用配置（结构体值或指针）建立客户端。client 用来连外部工具，传 nil 时用默认客户端；
	// 内置 http 工具不用它，而是自己建一个带 SSRF 防护的客户端。
	New func(cfg any, client *http.Client) (Tool, error)
}

// Registry 返回全部工具，顺序固定。
func Registry() []Info {
	return []Info{
		{Slug: "http", Name: "内置下载", Web: true, Config: HTTPConfig{}, New: func(cfg any, _ *http.Client) (Tool, error) {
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

// 公共错误。
var (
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

// magnetHash 从磁力链里取出 BitTorrent v1 的 infohash（40 位小写十六进制）。取不出来时返回空串。
func magnetHash(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return ""
	}
	for _, xt := range u.Query()["xt"] {
		if len(xt) < 9 || !strings.EqualFold(xt[:9], "urn:btih:") {
			continue
		}
		h := xt[9:]
		switch len(h) {
		case 40:
			if b, err := hex.DecodeString(h); err == nil {
				return hex.EncodeToString(b)
			}
		case 32:
			if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(h)); err == nil && len(b) == 20 {
				return hex.EncodeToString(b)
			}
		}
	}
	return ""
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

// removeUnder 删除 dir 里的这些文件（相对路径），再清掉因此变空的子目录。不会删 dir 本身，也不会碰 dir 之外的东西。
func removeUnder(dir string, rels []string) error {
	var firstErr error
	parents := map[string]bool{}
	for _, r := range rels {
		full := filepath.Join(dir, filepath.FromSlash(r))
		if _, ok := relPath(dir, full); !ok {
			continue
		}
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
		for p := filepath.Dir(full); ; p = filepath.Dir(p) {
			if _, ok := relPath(dir, p); !ok {
				break
			}
			parents[p] = true
		}
	}
	// 由深到浅删除空目录；不空的目录 os.Remove 会失败，忽略即可。
	for len(parents) > 0 {
		deepest := ""
		for p := range parents {
			if len(p) > len(deepest) {
				deepest = p
			}
		}
		delete(parents, deepest)
		_ = os.Remove(deepest)
	}
	return firstErr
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
