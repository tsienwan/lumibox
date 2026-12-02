// Package update 是 Lumibox 的检查更新和自动升级：从 GitHub Releases 取新版本的可执行文件，验签后接力过去。
//
// 信任的根是构建时编译进来的发布公钥：没有它，或者签名对不上，就什么都不换。
// GitHub 账号或下载通道被攻破，也发不出一份能通过验签的升级。
//
// 新版本不覆盖原来的可执行文件（容器里它在只读的镜像层里），而是放进数据目录的 update/ 下，
// 由原来的程序在启动时验签后接力过去（进程号不变，容器不会因此停止）。
// 回滚靠“切换中”标记：新版本启动成功后清掉它；如果下次启动时它还在，说明新版本没起来，就丢掉新版本、继续用原来的。
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRepo 是默认的发布来源（owner/name）。
	DefaultRepo = "tsienwan/lumibox"
	defaultAPI  = "https://api.github.com"
	// HandoffEnv 标记“这个进程是从数据目录里的新版本启动的”，避免接力时套娃。
	HandoffEnv    = "LUMIBOX_HANDOFF"
	maxBinarySize = 256 << 20
	checkEvery    = 6 * time.Hour
)

// ErrNoRelease 表示发布页上还没有任何正式版本。
var ErrNoRelease = errors.New("还没有发布任何版本")

// Config 是更新器需要的全部东西。Repo 和 PubKey 在发布构建时编译进来。
type Config struct {
	Version string
	Repo    string // owner/name；空表示 DefaultRepo
	PubKey  string // base64 的 ed25519 发布公钥
	API     string // 发布信息的来源；空表示 GitHub
	DataDir string
	// Dev 是开发模式：照常下载和验签，但不替换正在运行的程序。
	Dev bool
	// Auto 报告管理员是否选了“自动升级”。
	Auto func() bool
	Log  *slog.Logger
	// Restart 在新版本就位后调用：优雅停下服务，再切换到 path。开发模式下不会调用。
	Restart func(path string)
	// ManagedBy 是部署工具的名字（环境变量 LUMIBOX_MANAGED_BY，比如 Hostower 装的实例是 hostower）。
	// 设了就只检查新版本、不自己升级：版本由部署工具换镜像来更新，两边记的版本才不会对不上。
	ManagedBy string
}

// Status 是给设置页看的状态。
type Status struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	URL       string `json:"url,omitempty"`
	Newer     bool   `json:"newer"`
	CheckedAt int64  `json:"checked_at,omitempty"`
	// CanApply 为假时 Reason 说明为什么这个构建不能自动升级（仍然可以检查更新）。
	CanApply bool   `json:"can_apply"`
	Reason   string `json:"reason,omitempty"`
	// Managed 表示这个实例由部署工具管理（见 Config.ManagedBy），页面上不显示升级方式。
	Managed bool `json:"managed,omitempty"`
	Dev     bool `json:"dev"`
	// State：idle | checking | downloading | restarting
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	// Notice 是上一次操作留下的提示（例如开发模式下没有替换）。
	Notice string `json:"notice,omitempty"`
}

// Updater 检查并应用更新。
type Updater struct {
	cfg    Config
	key    ed25519.PublicKey
	reason string // 不能升级的原因；空表示可以

	mu     sync.Mutex
	st     Status
	asset  string // 最新版本里本平台的可执行文件
	sig    string
	busy   bool
	client *http.Client
}

// AssetName 是发布页上本平台可执行文件的名字；签名是同名加 .sig。
func AssetName() string { return "lumibox_" + runtime.GOOS + "_" + runtime.GOARCH }

// New 创建更新器。这个构建不能升级时仍然可以检查更新，Status 里说明原因。
func New(cfg Config) *Updater {
	if cfg.Repo == "" {
		cfg.Repo = DefaultRepo
	}
	if cfg.API == "" {
		cfg.API = defaultAPI
	}
	u := &Updater{cfg: cfg, client: &http.Client{Timeout: 10 * time.Minute}}
	key, err := ParseKey(cfg.PubKey)
	switch {
	case runtime.GOOS == "windows":
		u.reason = "Windows 上不支持自动升级，请手动替换程序"
	case err != nil:
		u.reason = "这个构建没有编译进发布公钥，无法校验新版本（自己编译的版本需要自己升级）"
	case !validVersion(cfg.Version):
		u.reason = "开发版本不参与升级"
	default:
		u.key = key
	}
	if !allowedURL(cfg.API) {
		u.reason = "更新来源必须是 https 地址"
	}
	managed := strings.TrimSpace(cfg.ManagedBy) != ""
	if managed {
		u.reason = ManagedReason(cfg.ManagedBy)
	}
	u.st = Status{Current: cfg.Version, CanApply: u.reason == "", Reason: u.reason, Managed: managed, Dev: cfg.Dev, State: "idle"}
	return u
}

// ManagedReason 是由部署工具管理时页面上的说明。
func ManagedReason(by string) string {
	if strings.EqualFold(strings.TrimSpace(by), "hostower") {
		return "这个实例由 Hostower 管理：在 Hostower 的“应用 → 已安装”里更新，这里只检查新版本。"
	}
	return "这个实例由部署工具管理：请在部署它的地方更新，这里只检查新版本。"
}

// allowedURL：发布信息和下载只能走 https；明文只允许指向本机（测试用）。
func allowedURL(raw string) bool {
	p, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := p.Hostname()
	return p.Scheme == "https" || (p.Scheme == "http" && (h == "127.0.0.1" || h == "localhost" || h == "::1"))
}

// ParseKey 解析 base64 的 ed25519 公钥。
func ParseKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("发布公钥不合法")
	}
	return ed25519.PublicKey(b), nil
}

// Status 返回当前状态。
func (u *Updater) Status() Status {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.st
}

// begin 保证同一时间只有一个检查或升级在跑。
func (u *Updater) begin(state string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !allowedURL(u.cfg.API) {
		return errors.New("更新来源必须是 https 地址")
	}
	if u.busy {
		return errors.New("正在检查或升级，请稍等")
	}
	u.busy, u.st.State, u.st.Error, u.st.Notice = true, state, "", ""
	return nil
}

func (u *Updater) end(err error) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.busy = false
	if u.st.State != "restarting" {
		u.st.State = "idle"
	}
	if err != nil {
		u.st.Error = err.Error()
	}
	return err
}

// Check 去发布页看最新版本。
func (u *Updater) Check(ctx context.Context) error {
	if err := u.begin("checking"); err != nil {
		return err
	}
	return u.end(u.check(ctx))
}

func (u *Updater) check(ctx context.Context) error {
	var rel struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	body, status, err := u.get(ctx, strings.TrimRight(u.cfg.API, "/")+"/repos/"+u.cfg.Repo+"/releases/latest", 1<<20)
	if status == http.StatusNotFound {
		return ErrNoRelease
	}
	if err != nil {
		return fmt.Errorf("读取发布信息失败：%v", err)
	}
	if json.Unmarshal(body, &rel) != nil || !validVersion(rel.TagName) {
		return errors.New("发布信息格式不对")
	}
	asset, sig := "", ""
	for _, a := range rel.Assets {
		switch a.Name {
		case AssetName():
			asset = a.URL
		case AssetName() + ".sig":
			sig = a.URL
		}
	}
	u.mu.Lock()
	u.st.Latest, u.st.URL, u.st.CheckedAt = rel.TagName, rel.HTMLURL, time.Now().UnixMilli()
	u.st.Newer = Newer(rel.TagName, u.cfg.Version)
	u.asset, u.sig = asset, sig
	u.mu.Unlock()
	return nil
}

func (u *Updater) get(ctx context.Context, link string, limit int64) ([]byte, int, error) {
	if !allowedURL(link) {
		return nil, 0, errors.New("下载地址必须是 https")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", link, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "lumibox-updater")
	req.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("服务器返回 %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(b)) > limit {
		return nil, resp.StatusCode, errors.New("文件太大")
	}
	return b, resp.StatusCode, nil
}

// Apply 下载最新版本、验签、放进数据目录，然后请求重启切换过去。
func (u *Updater) Apply(ctx context.Context) error {
	if err := u.begin("downloading"); err != nil {
		return err
	}
	return u.end(u.apply(ctx))
}

// Start 在后台升级：先同步占住状态（正在忙时直接报错），再在后台下载、验签、切换。
// 下载可能要一会儿，而且成功之后进程会被换掉，所以页面靠轮询状态看进度。
func (u *Updater) Start(timeout time.Duration) error {
	if err := u.begin("downloading"); err != nil {
		return err
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := u.end(u.apply(ctx)); err != nil {
			u.logWarn("升级失败", "err", err)
		}
	}()
	return nil
}

func (u *Updater) apply(ctx context.Context) error {
	if u.reason != "" {
		return errors.New(u.reason)
	}
	if err := u.check(ctx); err != nil {
		return err
	}
	u.mu.Lock()
	latest, asset, sig, isNewer := u.st.Latest, u.asset, u.sig, u.st.Newer
	u.mu.Unlock()
	if !isNewer {
		return nil
	}
	if asset == "" || sig == "" {
		return fmt.Errorf("%s 的发布里没有本平台的程序和签名", latest)
	}
	bin, _, err := u.get(ctx, asset, maxBinarySize)
	if err != nil {
		return fmt.Errorf("下载新版本失败：%v", err)
	}
	sigText, _, err := u.get(ctx, sig, 4096)
	if err != nil {
		return fmt.Errorf("下载签名失败：%v", err)
	}
	if err := Verify(u.key, bin, sigText); err != nil {
		u.logWarn("升级被拒绝：签名验证失败", "version", latest)
		return err
	}
	path, err := stage(u.cfg.DataDir, bin, sigText)
	if err != nil {
		return fmt.Errorf("保存新版本失败：%v", err)
	}
	// 签名只证明“这是发布过的文件”，还要确认它就是发布页上说的那个版本，防止拿旧版本冒充新版本。
	got, err := binaryVersion(path)
	if err != nil {
		Discard(u.cfg.DataDir)
		return fmt.Errorf("新版本无法运行（数据目录是否禁止执行？）：%v", err)
	}
	if !sameVersion(got, latest) || !Newer(got, u.cfg.Version) {
		Discard(u.cfg.DataDir)
		return fmt.Errorf("下载到的是 %s，不是发布页上的 %s", got, latest)
	}
	if u.cfg.Dev {
		// 开发模式：流程走完，但不替换自己。
		Discard(u.cfg.DataDir)
		u.set(func(s *Status) {
			s.Notice = "开发模式：新版本已下载并通过校验，但不会替换正在运行的程序"
		})
		return nil
	}
	if u.cfg.Log != nil {
		u.cfg.Log.Info("新版本已就位，准备切换", "from", u.cfg.Version, "to", latest, "sha256", sum(bin))
	}
	u.set(func(s *Status) { s.State = "restarting" })
	if u.cfg.Restart != nil {
		u.cfg.Restart(path)
	}
	return nil
}

func (u *Updater) set(f func(*Status)) {
	u.mu.Lock()
	f(&u.st)
	u.mu.Unlock()
}

func (u *Updater) logWarn(msg string, args ...any) {
	if u.cfg.Log != nil {
		u.cfg.Log.Warn(msg, args...)
	}
}

// Run 定期检查；管理员选了“自动升级”就直接升级。开发模式下不定期检查。
func (u *Updater) Run(ctx context.Context) {
	if u.cfg.Dev {
		return
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		var err error
		if u.reason == "" && u.cfg.Auto != nil && u.cfg.Auto() {
			err = u.Apply(ctx)
		} else {
			err = u.Check(ctx)
		}
		if err != nil && !errors.Is(err, ErrNoRelease) && ctx.Err() == nil {
			u.logWarn("检查更新失败", "err", err)
		}
		timer.Reset(checkEvery)
	}
}

// ---------- 签名 ----------

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// signedMessage 是被签名的内容：带用途前缀的文件摘要。
func signedMessage(bin []byte) []byte { return []byte("lumibox-release-v1\n" + sum(bin)) }

// Sign 给一个发布文件签名，返回 base64 文本（发布工具用）。
func Sign(priv ed25519.PrivateKey, bin []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, signedMessage(bin)))
}

// Verify 检查签名。
func Verify(key ed25519.PublicKey, bin, sigText []byte) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, signedMessage(bin), sig) {
		return errors.New("签名验证失败：这不是用发布私钥签过的文件")
	}
	return nil
}

// ---------- 版本号 ----------

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || strconv.Itoa(n) != p {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// validVersion：只认 v1.2.3（或 1.2.3）这种正式版本；带后缀的预发布和开发版本都不算。
func validVersion(v string) bool { _, ok := parseVersion(v); return ok }

// Newer 报告 a 是否比 b 新。任何一个不是正式版本号时都是 false。
func Newer(a, b string) bool {
	x, ok1 := parseVersion(a)
	y, ok2 := parseVersion(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

// sameVersion 报告两个正式版本号是否相同（有没有前缀 v 都算）。
func sameVersion(a, b string) bool {
	x, ok1 := parseVersion(a)
	y, ok2 := parseVersion(b)
	return ok1 && ok2 && x == y
}

// ---------- 数据目录里的新版本 ----------

func dir(dataDir string) string         { return filepath.Join(dataDir, "update") }
func stagedPath(dataDir string) string  { return filepath.Join(dir(dataDir), "lumibox") }
func sigPath(dataDir string) string     { return filepath.Join(dir(dataDir), "lumibox.sig") }
func pendingPath(dataDir string) string { return filepath.Join(dir(dataDir), "pending") }

// stage 把验过签的新版本写进数据目录（先写临时文件再改名）。
func stage(dataDir string, bin, sig []byte) (string, error) {
	if err := os.MkdirAll(dir(dataDir), 0o700); err != nil {
		return "", err
	}
	tmp := stagedPath(dataDir) + ".tmp"
	if err := os.WriteFile(tmp, bin, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(sigPath(dataDir), sig, 0o600); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, stagedPath(dataDir)); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return stagedPath(dataDir), nil
}

// Discard 丢掉数据目录里的新版本（回滚到原来的程序）。
func Discard(dataDir string) {
	os.Remove(stagedPath(dataDir))
	os.Remove(sigPath(dataDir))
	os.Remove(pendingPath(dataDir))
}

// binaryVersion 运行“<文件> version”取它的版本号。只对验过签的文件调用。
func binaryVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = append(os.Environ(), HandoffEnv+"=1")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) != 1 {
		return "", errors.New("版本输出格式不对")
	}
	return f[0], nil
}

// MarkPending 记下“正要切换到新版本”。新版本启动成功后会清掉它；
// 如果下次从原来的程序启动时它还在，说明新版本没起来，就放弃这次升级。
func MarkPending(dataDir string) error {
	return os.WriteFile(pendingPath(dataDir), []byte(time.Now().UTC().Format(time.RFC3339)), 0o600)
}

// MarkHealthy 在服务成功监听之后调用：这次切换算成功。
func MarkHealthy(dataDir string) { os.Remove(pendingPath(dataDir)) }

// Staged 检查数据目录里有没有一份可以接力的新版本：签名对、版本比当前新、上次切换没有失败。
// 不合格的直接删掉（回滚）。返回它的路径和版本。
func Staged(dataDir, current, pubKey string) (path, version string, ok bool) {
	p := stagedPath(dataDir)
	bin, err := os.ReadFile(p)
	if err != nil {
		return "", "", false
	}
	key, kerr := ParseKey(pubKey)
	sig, serr := os.ReadFile(sigPath(dataDir))
	if kerr != nil || serr != nil || Verify(key, bin, sig) != nil {
		Discard(dataDir)
		return "", "", false
	}
	if _, err := os.Stat(pendingPath(dataDir)); err == nil {
		// 上一次切换过去之后没有成功启动。
		Discard(dataDir)
		return "", "", false
	}
	v, err := binaryVersion(p)
	if err != nil || !Newer(v, current) {
		Discard(dataDir)
		return "", "", false
	}
	return p, v, true
}
