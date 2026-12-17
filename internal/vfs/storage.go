package vfs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/secrets"
)

// 存储状态。
const (
	StatusOK       = "ok"
	StatusError    = "error"
	StatusDisabled = "disabled"
)

// Mount 是一个已加载的存储。
type Mount struct {
	ID       int64
	Path     string
	Slug     string
	Icon     string // 自定义图标，空表示按存储类型
	Info     driver.Info
	Driver   driver.Driver
	Status   string
	Error    string
	CacheTTL time.Duration
	// Proxy 不为空时，这个存储的出站请求（驱动的接口调用、服务器代取的下载和视频）都经这个代理发出；
	// HTTP 是走这个代理的客户端。
	Proxy *url.URL
	HTTP  *http.Client
}

// StorageView 是存储在管理页上的样子：凭据字段不回显，只报告设置了没有。
type StorageView struct {
	ID         int64          `json:"id"`
	MountPath  string         `json:"mount_path"`
	Driver     string         `json:"driver"`
	Config     map[string]any `json:"config"`
	SecretsSet []string       `json:"secrets_set"`
	Remark     string         `json:"remark"`
	Icon       string         `json:"icon"` // 自定义图标，空表示按存储类型显示
	Order      int            `json:"order"`
	CacheTTL   int            `json:"cache_ttl"`
	Disabled   bool           `json:"disabled"`
	Groups     []int64        `json:"groups"` // 只有这些组能访问；空表示不按组限定
	Quota      Quota          `json:"quota"`
	Proxy      string         `json:"proxy"` // 出口代理，空表示直接连
	Status     string         `json:"status"`
	Error      string         `json:"error,omitempty"`
}

// StorageInput 是管理页提交的存储配置。凭据字段留空表示不修改。
type StorageInput struct {
	MountPath string         `json:"mount_path"`
	Driver    string         `json:"driver"`
	Config    map[string]any `json:"config"`
	Remark    string         `json:"remark"`
	Icon      string         `json:"icon"`
	Order     int            `json:"order"`
	CacheTTL  int            `json:"cache_ttl"`
	Disabled  bool           `json:"disabled"`
	Groups    []int64        `json:"groups"`
	Quota     *Quota         `json:"quota,omitempty"` // 为空表示不修改（例如只换图标时）
	Proxy     *string        `json:"proxy,omitempty"` // 为空表示不修改；空串表示不用代理
}

type storageRow struct {
	id        int64
	mountPath string
	driver    string
	config    string
	remark    string
	icon      string
	order     int
	cacheTTL  int
	disabled  bool
	quota     string
	proxy     string
}

func secretName(id int64, field string) string { return fmt.Sprintf("storage/%d/%s", id, field) }

// ListStorages 返回全部存储（管理页用）。
func (m *Manager) ListStorages() ([]StorageView, error) {
	rows, err := m.loadRows()
	if err != nil {
		return nil, err
	}
	out := make([]StorageView, 0, len(rows))
	for _, r := range rows {
		out = append(out, m.view(r))
	}
	return out, nil
}

func (m *Manager) view(r storageRow) StorageView {
	v := StorageView{ID: r.id, MountPath: r.mountPath, Driver: r.driver, Remark: r.remark, Icon: r.icon, Order: r.order,
		CacheTTL: r.cacheTTL, Disabled: r.disabled, Config: map[string]any{}, SecretsSet: []string{}, Groups: m.storageGroups(r.id), Quota: parseQuota(r.quota), Proxy: r.proxy}
	var cfg map[string]any
	json.Unmarshal([]byte(r.config), &cfg)
	info, ok := driver.Lookup(r.driver)
	secretField := map[string]bool{}
	if ok {
		for _, f := range driver.Fields(info.Config) {
			if f.Secret {
				secretField[f.Name] = true
			}
		}
	}
	for k, val := range cfg {
		if secretField[k] {
			if s, _ := val.(string); strings.HasPrefix(s, secrets.RefPrefix) {
				v.SecretsSet = append(v.SecretsSet, k)
			}
			continue
		}
		v.Config[k] = val
	}
	m.mu.RLock()
	if mt := m.byID[r.id]; mt != nil {
		v.Status, v.Error = mt.status()
	}
	m.mu.RUnlock()
	if r.disabled {
		v.Status = StatusDisabled
	}
	return v
}

func (m *Manager) loadRows() ([]storageRow, error) {
	rs, err := m.db.Query(`SELECT id, mount_path, driver, config, remark, icon, sort_order, cache_ttl, disabled, quota, proxy FROM storages ORDER BY sort_order, mount_path`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []storageRow
	for rs.Next() {
		var r storageRow
		var dis int
		if err := rs.Scan(&r.id, &r.mountPath, &r.driver, &r.config, &r.remark, &r.icon, &r.order, &r.cacheTTL, &dis, &r.quota, &r.proxy); err != nil {
			return nil, err
		}
		r.disabled = dis != 0
		out = append(out, r)
	}
	return out, rs.Err()
}

func (m *Manager) loadRow(id int64) (storageRow, error) {
	var r storageRow
	var dis int
	err := m.db.QueryRow(`SELECT id, mount_path, driver, config, remark, icon, sort_order, cache_ttl, disabled, quota, proxy FROM storages WHERE id = ?`, id).
		Scan(&r.id, &r.mountPath, &r.driver, &r.config, &r.remark, &r.icon, &r.order, &r.cacheTTL, &dis, &r.quota, &r.proxy)
	if errors.Is(err, sql.ErrNoRows) {
		return r, errors.New("存储不存在")
	}
	r.disabled = dis != 0
	return r, err
}

// validMountPath 检查挂载路径。
// iconPattern 是自定义图标的写法：图标名，可以再加“/颜色名”，比如 photo、folder/green。
// 服务器不认图标库，只限制写法；界面不认识的名字按存储类型显示。
var iconPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}(/[a-z]{1,16})?$`)

func validIcon(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || iconPattern.MatchString(s) {
		return s, nil
	}
	return "", errors.New("图标格式不对")
}

func validMountPath(p string) (string, error) {
	p = Clean(p)
	if p == "/" {
		return p, nil
	}
	for _, s := range strings.Split(strings.Trim(p, "/"), "/") {
		if s == "" || s == "." || s == ".." || strings.ContainsRune(s, 0) {
			return "", errors.New("挂载路径不合法")
		}
	}
	if len(p) > 512 {
		return "", errors.New("挂载路径太长")
	}
	return p, nil
}

// prepareConfig 校验配置并把凭据写进凭据库；返回要存进数据库的配置 JSON。
// old 是原来的配置（新建时为空），用来保留没有修改的凭据。
func (m *Manager) prepareConfig(id int64, info driver.Info, in, old map[string]any) (string, error) {
	out := map[string]any{}
	for _, f := range driver.Fields(info.Config) {
		val, given := in[f.Name]
		if f.Secret {
			s, _ := val.(string)
			name := secretName(id, f.Name)
			if s == "" && old == nil && f.Generate == "auto" {
				// 只在新建时生成。已有的存储留空表示不改，不能换掉它（加密存储换了盐就解不开原来的数据）。
				s = rand.Text()
			}
			switch {
			case s != "":
				if err := m.secrets.Put(name, []byte(s)); err != nil {
					return "", err
				}
				out[f.Name] = secrets.Ref(name)
			case old != nil && old[f.Name] == secrets.Ref(name) && m.secrets.Has(name):
				out[f.Name] = old[f.Name]
			case f.Required:
				return "", fmt.Errorf("请填写“%s”", f.Label)
			}
			continue
		}
		if !given || val == nil {
			if f.Default != "" {
				val = driver.Defaults(info.Config)[f.Name]
			} else if f.Required {
				return "", fmt.Errorf("请填写“%s”", f.Label)
			} else {
				continue
			}
		}
		switch f.Type {
		case "bool":
			b, ok := val.(bool)
			if !ok {
				return "", fmt.Errorf("“%s”应该是开或关", f.Label)
			}
			out[f.Name] = b
		case "number":
			switch n := val.(type) {
			case float64:
				out[f.Name] = n
			case string:
				x, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
				if err != nil {
					return "", fmt.Errorf("“%s”应该是数字", f.Label)
				}
				out[f.Name] = x
			default:
				return "", fmt.Errorf("“%s”应该是数字", f.Label)
			}
		default:
			s, ok := val.(string)
			if !ok {
				return "", fmt.Errorf("“%s”应该是文字", f.Label)
			}
			s = strings.TrimSpace(s)
			if s == "" && f.Required {
				return "", fmt.Errorf("请填写“%s”", f.Label)
			}
			if len(f.Options) > 0 && s != "" && !contains(f.Options, s) {
				return "", fmt.Errorf("“%s”的值不在可选范围内", f.Label)
			}
			out[f.Name] = s
		}
	}
	b, err := json.Marshal(out)
	return string(b), err
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// CreateStorage 新建存储并立即加载。
func (m *Manager) CreateStorage(ctx context.Context, in StorageInput) (StorageView, error) {
	info, ok := driver.Lookup(in.Driver)
	if !ok {
		return StorageView{}, errors.New("不认识的存储类型")
	}
	mp, err := validMountPath(in.MountPath)
	if err != nil {
		return StorageView{}, err
	}
	icon, err := validIcon(in.Icon)
	if err != nil {
		return StorageView{}, err
	}
	if in.CacheTTL < 0 {
		in.CacheTTL = 0
	}
	now := time.Now().Unix()
	quota := ""
	if in.Quota != nil {
		quota = quotaJSON(*in.Quota)
	}
	proxy := ""
	if in.Proxy != nil {
		if proxy, err = validProxy(*in.Proxy); err != nil {
			return StorageView{}, err
		}
	}
	res, err := m.db.Exec(`INSERT INTO storages(mount_path, driver, config, remark, icon, sort_order, cache_ttl, disabled, quota, proxy, created_at, updated_at)
		VALUES (?, ?, '{}', ?, ?, ?, ?, ?, ?, ?, ?, ?)`, mp, in.Driver, in.Remark, icon, in.Order, in.CacheTTL, b2i(in.Disabled), quota, proxy, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return StorageView{}, errors.New("这个挂载路径已经有存储了")
		}
		return StorageView{}, err
	}
	id, _ := res.LastInsertId()
	cfg, err := m.prepareConfig(id, info, in.Config, nil)
	if err != nil {
		m.db.Exec(`DELETE FROM storages WHERE id = ?`, id)
		m.secrets.DeletePrefix(fmt.Sprintf("storage/%d/", id))
		return StorageView{}, err
	}
	if _, err := m.db.Exec(`UPDATE storages SET config = ? WHERE id = ?`, cfg, id); err != nil {
		return StorageView{}, err
	}
	if err := m.setStorageGroups(id, in.Groups); err != nil {
		m.db.Exec(`DELETE FROM storages WHERE id = ?`, id)
		m.secrets.DeletePrefix(fmt.Sprintf("storage/%d/", id))
		return StorageView{}, err
	}
	m.Reload(ctx)
	r, err := m.loadRow(id)
	if err != nil {
		return StorageView{}, err
	}
	return m.view(r), nil
}

// UpdateStorage 修改存储并重新加载。
func (m *Manager) UpdateStorage(ctx context.Context, id int64, in StorageInput) (StorageView, error) {
	old, err := m.loadRow(id)
	if err != nil {
		return StorageView{}, err
	}
	if in.Driver != "" && in.Driver != old.driver {
		return StorageView{}, errors.New("不能修改存储类型，请新建一个")
	}
	info, ok := driver.Lookup(old.driver)
	if !ok {
		return StorageView{}, errors.New("不认识的存储类型")
	}
	mp, err := validMountPath(in.MountPath)
	if err != nil {
		return StorageView{}, err
	}
	icon, err := validIcon(in.Icon)
	if err != nil {
		return StorageView{}, err
	}
	var oldCfg map[string]any
	json.Unmarshal([]byte(old.config), &oldCfg)
	cfg, err := m.prepareConfig(id, info, in.Config, oldCfg)
	if err != nil {
		return StorageView{}, err
	}
	if in.CacheTTL < 0 {
		in.CacheTTL = 0
	}
	quota := old.quota
	if in.Quota != nil {
		quota = quotaJSON(*in.Quota)
	}
	proxy := old.proxy
	if in.Proxy != nil {
		if proxy, err = validProxy(*in.Proxy); err != nil {
			return StorageView{}, err
		}
	}
	_, err = m.db.Exec(`UPDATE storages SET mount_path = ?, config = ?, remark = ?, icon = ?, sort_order = ?, cache_ttl = ?, disabled = ?, quota = ?, proxy = ?, updated_at = ? WHERE id = ?`,
		mp, cfg, in.Remark, icon, in.Order, in.CacheTTL, b2i(in.Disabled), quota, proxy, time.Now().Unix(), id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return StorageView{}, errors.New("这个挂载路径已经有存储了")
		}
		return StorageView{}, err
	}
	if err := m.setStorageGroups(id, in.Groups); err != nil {
		return StorageView{}, err
	}
	m.Reload(ctx)
	r, err := m.loadRow(id)
	if err != nil {
		return StorageView{}, err
	}
	return m.view(r), nil
}

// DeleteStorage 删除存储和它的凭据。不会删除存储里的文件。
func (m *Manager) DeleteStorage(ctx context.Context, id int64) error {
	res, err := m.db.Exec(`DELETE FROM storages WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("存储不存在")
	}
	if err := m.secrets.DeletePrefix(fmt.Sprintf("storage/%d/", id)); err != nil {
		return err
	}
	m.Reload(ctx)
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- 驱动运行环境 ----

type env struct {
	m      *Manager
	id     int64
	info   driver.Info
	config string
	log    *slog.Logger
	http   *http.Client // 存储设了出口代理时用它
}

func (e *env) Config(dst any) error {
	raw := map[string]any{}
	for k, v := range driver.Defaults(e.info.Config) {
		raw[k] = v
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(e.config), &saved); err != nil {
		return errors.New("存储配置已损坏")
	}
	for k, v := range saved {
		raw[k] = v
	}
	for _, f := range driver.Fields(e.info.Config) {
		if !f.Secret {
			continue
		}
		s, _ := raw[f.Name].(string)
		name, ok := secrets.RefName(s)
		if !ok {
			raw[f.Name] = ""
			continue
		}
		plain, err := e.m.secrets.Get(name)
		if err != nil {
			return fmt.Errorf("读取“%s”失败：%w", f.Label, err)
		}
		raw[f.Name] = string(plain)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	if reflect.TypeOf(dst).Kind() != reflect.Pointer {
		return errors.New("Config 需要指针")
	}
	return json.Unmarshal(b, dst)
}

func (e *env) SaveSecret(field, value string) error {
	isSecret := false
	for _, f := range driver.Fields(e.info.Config) {
		if f.Name == field && f.Secret {
			isSecret = true
		}
	}
	if !isSecret {
		return errors.New("只能写回凭据字段")
	}
	return e.m.secrets.Put(secretName(e.id, field), []byte(value))
}

func (e *env) HTTP() *http.Client {
	if e.http != nil {
		return e.http
	}
	return e.m.http
}
func (e *env) Logger() *slog.Logger  { return e.log }
func (e *env) Limits() driver.Limits { return driver.Limits{UploadConcurrency: 3} }

// validProxy 检查出口代理地址：只认 http、https、socks5、socks5h，要有主机和端口，不能带账号密码
// （配置不是凭据库，放不了密码；代理请放在内网或只对本机开放）。返回规范化后的地址，空串表示不用代理。
func validProxy(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("出口代理的地址格式不对")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", errors.New("出口代理只支持 http、https、socks5 和 socks5h")
	}
	if u.User != nil {
		return "", errors.New("出口代理不能带账号密码，请用只在内网开放的代理")
	}
	if u.Hostname() == "" || u.Port() == "" {
		return "", errors.New("出口代理要写明主机和端口，例如 socks5://192.0.2.10:1080")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("出口代理的地址只要协议、主机和端口")
	}
	return u.Scheme + "://" + u.Host, nil
}

// newHTTPClient 是驱动共用的出站客户端：连接和响应头有超时，响应体不限时（大文件要传很久）。
// proxy 不为空时所有请求都经它发出（存储单独设的出口代理），否则按环境变量里的代理。
func newHTTPClient(proxy ...*url.URL) *http.Client {
	pf := http.ProxyFromEnvironment
	if len(proxy) > 0 && proxy[0] != nil {
		pf = http.ProxyURL(proxy[0])
	}
	tr := &http.Transport{
		Proxy:                 pf,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr}
}

// SetStorageDisabled 只切换存储的启用状态，不改动其他配置和凭据。
func (m *Manager) SetStorageDisabled(ctx context.Context, id int64, disabled bool) (StorageView, error) {
	res, err := m.db.Exec(`UPDATE storages SET disabled = ?, updated_at = ? WHERE id = ?`, b2i(disabled), time.Now().Unix(), id)
	if err != nil {
		return StorageView{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return StorageView{}, errors.New("存储不存在")
	}
	m.Reload(ctx)
	r, err := m.loadRow(id)
	if err != nil {
		return StorageView{}, err
	}
	return m.view(r), nil
}

// storageGroups 返回能访问这个存储的组；读不到时当作不限定。
func (m *Manager) storageGroups(id int64) []int64 {
	out := []int64{}
	rs, err := m.db.Query(`SELECT group_id FROM storage_groups WHERE storage_id = ? ORDER BY group_id`, id)
	if err != nil {
		return out
	}
	defer rs.Close()
	for rs.Next() {
		var g int64
		if rs.Scan(&g) == nil {
			out = append(out, g)
		}
	}
	return out
}

// setStorageGroups 整体替换能访问这个存储的组。
func (m *Manager) setStorageGroups(id int64, groups []int64) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM storage_groups WHERE storage_id = ?`, id); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, g := range groups {
		if g <= 0 || seen[g] {
			continue
		}
		seen[g] = true
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM groups WHERE id = ?`, g).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return errors.New("选择的组不存在")
		}
		if _, err := tx.Exec(`INSERT INTO storage_groups(storage_id, group_id) VALUES (?, ?)`, id, g); err != nil {
			return err
		}
	}
	return tx.Commit()
}
