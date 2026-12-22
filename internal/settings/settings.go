// Package settings 是强类型的设置：每个分区一个结构体，存成一行带版本号的 JSON。
package settings

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// Site 是站点外观的设置。
type Site struct {
	// Title 是站点名。登录页只显示它（默认为空），不出现程序的名字。
	Title string `json:"title"`
	// Welcome 是登录页左侧的欢迎语；为空时显示默认的中性文案。
	Welcome string `json:"welcome"`
	// CustomCSS 对所有页面生效，包括登录页和管理页。
	CustomCSS string `json:"custom_css"`
}

// Guest 是访客（没登录的人）的设置。访客能做什么由授权规则里主体为“访客”的规则决定。
type Guest struct {
	Enabled bool   `json:"enabled"`
	Root    string `json:"root"`
}

// Links 是签名链接的设置。
type Links struct {
	TTLHours int `json:"ttl_hours"`
}

// Login 是登录会话的有效期（分钟）。0 表示不限制。
type Login struct {
	// IdleMinutes：闲置多久自动退出。没勾“保持登录”的会话最多 12 小时。
	IdleMinutes int `json:"idle_minutes"`
	// MaxMinutes：从登录起最多多久必须重新登录。
	MaxMinutes int `json:"max_minutes"`
}

// Tasks 是任务并发数。
type Tasks struct {
	TransferWorkers   int `json:"transfer_workers"`
	OfflineWorkers    int `json:"offline_workers"`
	DecompressWorkers int `json:"decompress_workers"`
}

// Limits 是经过服务器的文件内容的限速，单位 KB/s，0 表示不限。
type Limits struct {
	Download int64 `json:"download"` // 由服务器中转的下载
	Upload   int64 `json:"upload"`
	Task     int64 `json:"task"` // 后台任务
	// 只在每天这段时间里限（“08:00”这样的写法，结束可以早于开始，表示跨过半夜），按 TZ 的时间；都为空表示全天。
	From string `json:"from"`
	To   string `json:"to"`
	TZ   string `json:"tz"`
}

// Traffic 是流量统计的设置。
type Traffic struct {
	QuotaGB int64  `json:"quota_gb"` // 每月额度，0 表示没有
	Count   string `json:"count"`    // 额度怎么算：只算发出去的（out），还是收发都算（both）
	Alert   int    `json:"alert"`    // 用到百分之几时提醒
	TZ      string `json:"tz"`       // 按哪个时区算一天，空表示服务器的时区
}

// 流量额度的算法。
const (
	CountOut  = "out"
	CountBoth = "both"
)

// TrafficNotice 记着这个月的流量提醒发到哪一步了，免得重启之后又发一遍。
type TrafficNotice struct {
	Month string `json:"month"`
	Level int    `json:"level"` // 提醒过的百分比
}

// Window 把时段换成从 0 点算起的分钟数和时区；全天时两个分钟数相等。
func (l Limits) Window() (from, to int, zone *time.Location) {
	a, err1 := time.Parse("15:04", l.From)
	b, err2 := time.Parse("15:04", l.To)
	zone, err3 := time.LoadLocation(l.TZ)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, time.UTC
	}
	return a.Hour()*60 + a.Minute(), b.Hour()*60 + b.Minute(), zone
}

// Index 是搜索索引的设置。
type Index struct {
	AutoSync bool `json:"auto_sync"` // 浏览目录时顺带校正索引
}

// Trash 是回收站的设置。
type Trash struct {
	Days int `json:"days"` // 删除多少天后自动清理，0 表示不自动清理
}

// Versions 是历史版本的设置：覆盖文件时旧的那份留几份、留多久。
type Versions struct {
	Count int `json:"count"` // 每个文件最多留几份，0 表示不留
	Days  int `json:"days"`  // 被覆盖多少天后清理，0 表示不按时间清理
}

// Activity 是操作记录的设置。
type Activity struct {
	Days int `json:"days"` // 保留多少天，0 表示一直留着
}

// Notify 是通知的设置。渠道的凭据在凭据库里。
type Notify struct {
	Lang     string                   `json:"lang"` // 通知用哪种语言写
	Off      []string                 `json:"off"`  // 不要的事件；新增的事件默认会发
	Channels map[string]NotifyChannel `json:"channels"`
}

// NotifyChannel 是一个通知渠道里不保密的配置。
type NotifyChannel struct {
	Enabled bool              `json:"enabled"`
	Config  map[string]string `json:"config"`
}

// Muted 报告这种事件是不是关掉了。
func (n Notify) Muted(event string) bool { return slices.Contains(n.Off, event) }

// Offline 是离线下载的设置。各工具的配置另存（凭据进凭据库）。
type Offline struct {
	Default string                     `json:"default"`
	Enabled map[string]bool            `json:"enabled"`
	Configs map[string]json.RawMessage `json:"configs"`
	// TempDir 是本机的临时下载目录（为空时用数据目录下的 offline/）。
	TempDir string `json:"temp_dir"`
	// ToolTempDir 是外部下载工具看到的同一个目录（工具在容器里时路径不同；为空表示相同）。
	ToolTempDir string `json:"tool_temp_dir"`
}

// OIDC 是单点登录提供方列表（client secret 在凭据库里）。
type OIDC struct {
	Providers []OIDCProvider `json:"providers"`
}

// OIDCProvider 见 auth.OIDCProvider；在这里重复定义是为了不让设置依赖认证模块。
type OIDCProvider struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Issuer       string `json:"issuer"`
	ClientID     string `json:"client_id"`
	AutoRegister bool   `json:"auto_register"`
	DefaultGroup int64  `json:"default_group"`
}

const schemaVersion = 1

// 上限：自定义 CSS 最长 64 KiB。
const maxCSS = 64 << 10

// Store 读写设置，并在内存里缓存。
type Store struct {
	db  *sql.DB
	mu  sync.RWMutex
	raw map[string]json.RawMessage
	rev int64

	notifyMu sync.Mutex // 通知设置是读出来改一部分再写回
}

// New 读取设置。
func New(db *sql.DB) (*Store, error) {
	s := &Store{db: db, raw: map[string]json.RawMessage{}}
	rs, err := db.Query(`SELECT key, value, updated_at FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var k, v string
		var at int64
		rs.Scan(&k, &v, &at)
		s.raw[k] = json.RawMessage(v)
		if k == "site" {
			s.rev = at * int64(time.Second)
		}
	}
	return s, nil
}

// get 把分区解析到 dst（dst 预先填好默认值）。
func (s *Store) get(key string, dst any) {
	s.mu.RLock()
	raw := s.raw[key]
	s.mu.RUnlock()
	if raw != nil {
		json.Unmarshal(raw, dst)
	}
}

func (s *Store) set(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	now := time.Now()
	if _, err := s.db.Exec(`INSERT INTO settings(key, version, value, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET version = excluded.version, value = excluded.value, updated_at = excluded.updated_at`,
		key, schemaVersion, string(b), now.Unix()); err != nil {
		return err
	}
	s.mu.Lock()
	s.raw[key] = b
	if key == "site" {
		s.rev = now.UnixNano()
	}
	s.mu.Unlock()
	return nil
}

// Revision 是站点设置最后一次修改的时间，用作主题样式的缓存版本号。
func (s *Store) Revision() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rev
}

// Site 返回站点设置。
func (s *Store) Site() Site {
	var v Site
	s.get("site", &v)
	return v
}

// SetSite 保存站点设置。
func (s *Store) SetSite(v Site) error {
	v.Title = strings.TrimSpace(v.Title)
	v.Welcome = strings.TrimSpace(v.Welcome)
	if len([]rune(v.Title)) > 60 {
		return errors.New("站点名最长 60 个字")
	}
	if len([]rune(v.Welcome)) > 200 {
		return errors.New("欢迎语最长 200 个字")
	}
	if len(v.CustomCSS) > maxCSS {
		return errors.New("自定义样式最长 64 KB")
	}
	if strings.Contains(strings.ToLower(v.CustomCSS), "</style") {
		return errors.New("自定义样式里不能出现 </style>")
	}
	return s.set("site", v)
}

// Guest 返回访客设置。
func (s *Store) Guest() Guest {
	v := Guest{Root: "/"}
	s.get("guest", &v)
	return v
}

// SetGuest 保存访客设置。
func (s *Store) SetGuest(v Guest) error {
	if strings.Contains(v.Root, "..") {
		return errors.New("根目录不合法")
	}
	v.Root = path.Clean("/" + v.Root)
	return s.set("guest", v)
}

// Links 返回链接设置。
func (s *Store) Links() Links {
	v := Links{TTLHours: 4}
	s.get("links", &v)
	if v.TTLHours <= 0 {
		v.TTLHours = 4
	}
	return v
}

// SetLinks 保存链接设置。
func (s *Store) SetLinks(v Links) error {
	if v.TTLHours < 1 || v.TTLHours > 24*365 {
		return errors.New("有效期要在 1 小时到 1 年之间")
	}
	return s.set("links", v)
}

// Login 返回登录有效期设置；出厂是闲置 7 天退出、最长 30 天。
func (s *Store) Login() Login {
	v := Login{IdleMinutes: 7 * 24 * 60, MaxMinutes: 30 * 24 * 60}
	s.get("login", &v)
	return v
}

// SetLogin 保存登录有效期设置。
func (s *Store) SetLogin(v Login) error {
	const year = 365 * 24 * 60
	if v.IdleMinutes < 0 || v.MaxMinutes < 0 || v.IdleMinutes > 10*year || v.MaxMinutes > 10*year {
		return errors.New("有效期不对")
	}
	if v.IdleMinutes > 0 && v.IdleMinutes < 5 {
		return errors.New("闲置时长最短 5 分钟")
	}
	if v.MaxMinutes > 0 && v.MaxMinutes < 60 {
		return errors.New("最长在线时间最短 1 小时")
	}
	return s.set("login", v)
}

// Tasks 返回任务并发设置。
func (s *Store) Tasks() Tasks {
	v := Tasks{TransferWorkers: 2, OfflineWorkers: 3, DecompressWorkers: 1}
	s.get("tasks", &v)
	return v
}

// SetTasks 保存任务并发设置。
func (s *Store) SetTasks(v Tasks) error {
	for _, n := range []int{v.TransferWorkers, v.OfflineWorkers, v.DecompressWorkers} {
		if n < 1 || n > 32 {
			return errors.New("并发数要在 1 到 32 之间")
		}
	}
	return s.set("tasks", v)
}

// Limits 返回限速设置；出厂不限。
func (s *Store) Limits() Limits {
	var v Limits
	s.get("limits", &v)
	return v
}

// Traffic 返回流量统计的设置；出厂没有额度。
func (s *Store) Traffic() Traffic {
	v := Traffic{Count: CountOut, Alert: 80}
	s.get("traffic", &v)
	return v
}

// SetTraffic 保存流量统计的设置。
func (s *Store) SetTraffic(v Traffic) error {
	if v.QuotaGB < 0 || v.QuotaGB > 1<<20 {
		return errors.New("每月额度要在 0 到 1048576 GB 之间，0 表示没有额度")
	}
	if v.Count != CountOut && v.Count != CountBoth {
		return errors.New("不认识的额度算法")
	}
	if v.Alert < 1 || v.Alert > 100 {
		return errors.New("提醒线要在 1% 到 100% 之间")
	}
	if _, err := time.LoadLocation(v.TZ); err != nil || v.TZ == "Local" {
		return errors.New("不认识的时区")
	}
	return s.set("traffic", v)
}

// TrafficNotice 返回流量提醒发到哪一步了。
func (s *Store) TrafficNotice() (v TrafficNotice) {
	s.get("traffic_notice", &v)
	return v
}

// SetTrafficNotice 记下流量提醒发到哪一步了。
func (s *Store) SetTrafficNotice(v TrafficNotice) error { return s.set("traffic_notice", v) }

// 限速的范围：太小了连一段视频的开头都传不完，网盘也会当成断线。
const (
	minLimit = 16       // KB/s
	maxLimit = 10 << 20 // KB/s，10 GB/s
)

// SetLimits 保存限速设置。
func (s *Store) SetLimits(v Limits) error {
	for _, n := range []int64{v.Download, v.Upload, v.Task} {
		if n != 0 && (n < minLimit || n > maxLimit) {
			return errors.New("限速最低 16 KB/s，0 表示不限")
		}
	}
	if v.From == "" && v.To == "" {
		v.TZ = ""
		return s.set("limits", v)
	}
	for _, at := range []string{v.From, v.To} {
		if _, err := time.Parse("15:04", at); err != nil || len(at) != 5 {
			return errors.New("请填写时段的开始和结束时间")
		}
	}
	if v.From == v.To {
		return errors.New("时段的开始和结束不能是同一个时间；要全天限速就不设时段")
	}
	if _, err := time.LoadLocation(v.TZ); err != nil || v.TZ == "" || v.TZ == "Local" {
		return errors.New("不认识的时区")
	}
	return s.set("limits", v)
}

// Index 返回索引设置。
func (s *Store) Index() Index {
	v := Index{AutoSync: true}
	s.get("index", &v)
	return v
}

// SetIndex 保存索引设置。
func (s *Store) SetIndex(v Index) error { return s.set("index", v) }

// Trash 返回回收站设置；出厂保留 30 天。
func (s *Store) Trash() Trash {
	v := Trash{Days: 30}
	s.get("trash", &v)
	return v
}

// SetTrash 保存回收站设置。
func (s *Store) SetTrash(v Trash) error {
	if v.Days < 0 || v.Days > 3650 {
		return errors.New("保留天数要在 0 到 3650 之间，0 表示不自动清理")
	}
	return s.set("trash", v)
}

// DefaultVersions 是出厂的历史版本设置。
func DefaultVersions() Versions { return Versions{Count: 10, Days: 30} }

// Versions 返回历史版本设置。
func (s *Store) Versions() Versions {
	v := DefaultVersions()
	s.get("versions", &v)
	return v
}

// SetVersions 保存历史版本设置。
func (s *Store) SetVersions(v Versions) error {
	if v.Count < 0 || v.Count > 100 {
		return errors.New("每个文件留的份数要在 0 到 100 之间，0 表示不留")
	}
	if v.Days < 0 || v.Days > 3650 {
		return errors.New("保留天数要在 0 到 3650 之间，0 表示不自动清理")
	}
	return s.set("versions", v)
}

// Activity 返回操作记录设置；出厂保留 180 天。
func (s *Store) Activity() Activity {
	v := Activity{Days: 180}
	s.get("activity", &v)
	return v
}

// SetActivity 保存操作记录设置。
func (s *Store) SetActivity(v Activity) error {
	if v.Days < 0 || v.Days > 3650 {
		return errors.New("保留天数要在 0 到 3650 之间，0 表示不自动清理")
	}
	return s.set("activity", v)
}

// Notify 返回通知设置。
func (s *Store) Notify() Notify {
	v := Notify{Lang: "zh-CN"}
	s.get("notify", &v)
	if v.Channels == nil {
		v.Channels = map[string]NotifyChannel{}
	}
	return v
}

// SetNotify 保存通知的语言和不要的事件，不动渠道。
func (s *Store) SetNotify(lang string, off []string) error {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	v := s.Notify()
	v.Lang, v.Off = lang, off
	return s.set("notify", v)
}

// SetNotifyChannel 保存一个通知渠道；c 为空表示删掉。
func (s *Store) SetNotifyChannel(name string, c *NotifyChannel) error {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	v := s.Notify()
	if c == nil {
		delete(v.Channels, name)
	} else {
		v.Channels[name] = *c
	}
	return s.set("notify", v)
}

// Offline 返回离线下载设置。
func (s *Store) Offline() Offline {
	v := Offline{Default: "http", Enabled: map[string]bool{"http": true}, Configs: map[string]json.RawMessage{}}
	s.get("offline", &v)
	if v.Enabled == nil {
		v.Enabled = map[string]bool{}
	}
	if v.Configs == nil {
		v.Configs = map[string]json.RawMessage{}
	}
	return v
}

// SetOffline 保存离线下载设置。
func (s *Store) SetOffline(v Offline) error {
	if v.TempDir != "" && !strings.HasPrefix(strings.ReplaceAll(v.TempDir, `\`, "/"), "/") && !(len(v.TempDir) > 2 && v.TempDir[1] == ':') {
		return errors.New("临时目录要写绝对路径")
	}
	return s.set("offline", v)
}

// OIDC 返回单点登录设置。
func (s *Store) OIDC() OIDC {
	var v OIDC
	s.get("oidc", &v)
	return v
}

// SetOIDC 保存单点登录设置。
func (s *Store) SetOIDC(v OIDC) error { return s.set("oidc", v) }
