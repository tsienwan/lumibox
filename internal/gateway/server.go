// Package gateway 是 HTTP 入口：路由、中间件、静态资源。
// 所有接口都经过同一套中间件：安全响应头、来源校验、会话（或访客）、请求体上限；权限一律由 access 判定。
package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/activity"
	"github.com/tsienwan/lumibox/internal/archive"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/dav"
	"github.com/tsienwan/lumibox/internal/driver"
	"github.com/tsienwan/lumibox/internal/follow"
	"github.com/tsienwan/lumibox/internal/httpsec"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/notify"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/personal"
	"github.com/tsienwan/lumibox/internal/receive"
	"github.com/tsienwan/lumibox/internal/schedule"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/thumb"
	"github.com/tsienwan/lumibox/internal/traffic"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/trash"
	"github.com/tsienwan/lumibox/internal/update"
	"github.com/tsienwan/lumibox/internal/versions"
	"github.com/tsienwan/lumibox/internal/vfs"
)

// Config 是网关的配置。
type Config struct {
	// PublicURL 是对外访问的地址（例如 https://files.example.com），用于来源校验；为空时按请求的 Host 推断。
	PublicURL string
	// AltOrigins 是备用地址（AltOrigins 函数规整过的来源）：也算本站，Passkey 和单点登录在这些地址上照样能用。
	AltOrigins []string
	// TrustedProxies 是可信的反向代理地址段；只有来自它们的请求才看 X-Forwarded-For。
	TrustedProxies []netip.Prefix
	// Dev 是开发模式：额外允许前端开发服务器的来源。
	Dev     bool
	Version string
	DataDir string
}

// Deps 是网关依赖的服务。
type Deps struct {
	DB       *sql.DB
	Auth     *auth.Service
	Access   *access.Engine
	FS       *vfs.Manager
	Settings *settings.Store
	Meta     *meta.Store
	Signer   *linksign.Signer
	Shares   *share.Store
	Receive  *receive.Store // 为空时按数据库自己建一个
	Tasks    *task.Manager
	Transfer *transfer.Service
	Search   *search.Index
	Trash    *trash.Store     // 为空时按数据库和存储自己建一个
	Versions *versions.Store  // 为空时按数据库和存储自己建一个
	Activity *activity.Store  // 为空时按数据库自己建一个
	Traffic  *traffic.Store   // 为空时按数据库自己建一个
	Notify   *notify.Notifier // 为空时自己建一个
	Schedule *schedule.Store  // 为空时按数据库自己建一个
	Personal *personal.Store  // 为空时按数据库自己建一个
	Secrets  *secrets.Store
	Log      *slog.Logger
	Static   fs.FS
	// VideoClient 是代取网盘转码视频用的 HTTP 客户端；为空时用拦截本机和内网地址的客户端（开发模式不拦）。
	VideoClient *http.Client
	// Updater 检查更新和升级；为空表示这个构建不支持。
	Updater *update.Updater
}

// Server 是 HTTP 服务。
type Server struct {
	alt map[string]bool // 备用地址（规整过的来源）
	cfg Config
	Deps
	index []byte
	gz    preFiles // 内嵌的前端文件，构建时已经压缩好
	mux   *http.ServeMux
	dav   *dav.Server

	upMu    sync.Mutex
	uploads map[string]*uploadSession

	claimed  sync.Map        // 收文件链接正在写的文件（全局路径）
	received receivedBatches // 收到的文件攒成一条通知

	videos    videoCache
	videoHTTP *http.Client

	changes changeQueue // 写操作之后更新搜索索引的队列

	zips zipTickets // 打包下载的下载地址

	thumbOnce sync.Once    // 第一次要缩略图时才建缓存
	thumbs    *thumb.Store // 缩略图缓存
	vaults    vaultLocks   // 加密库的解锁状态
	reports   reportStore  // 占用分析、查重、照片视图的结果
	photos    photoJobs    // 正在看的照片视图

	trafficZone atomic.Pointer[time.Location] // 按哪个时区算一天的流量

	proxies proxyNotices // 像是反向代理、却没登记为可信的地址
}

// New 创建 HTTP 服务。Static 为空表示前端还没构建。
func New(cfg Config, d Deps) *Server {
	s := &Server{cfg: cfg, Deps: d, mux: http.NewServeMux(), uploads: map[string]*uploadSession{}, alt: map[string]bool{}}
	for _, o := range cfg.AltOrigins {
		s.alt[o] = true
	}
	if d.Static != nil {
		s.index, _ = fs.ReadFile(d.Static, "index.html")
		s.gz.fsys = d.Static
	}
	s.videoHTTP = d.VideoClient
	if s.videoHTTP == nil {
		s.videoHTTP = offline.SafeClient(cfg.Dev)
	}
	if s.Trash == nil {
		s.Trash = trash.New(d.DB, d.FS, d.Log)
	}
	s.Trash.Days = func() int { return d.Settings.Trash().Days }
	if s.Versions == nil {
		s.Versions = versions.New(d.DB, d.FS, d.Log)
	}
	s.Versions.Policy = d.Settings.Versions
	s.Trash.Purged = s.Versions.Purged
	d.FS.Keeper = s.Versions
	if s.Receive == nil {
		s.Receive = receive.New(d.DB)
	}
	if s.Activity == nil {
		s.Activity = activity.New(d.DB, d.Log)
	}
	s.Activity.Days = func() int { return d.Settings.Activity().Days }
	if s.Traffic == nil {
		s.Traffic = traffic.New(d.DB, d.Log)
	}
	s.applyTrafficZone()
	s.Traffic.Zone = s.trafficZone.Load
	s.Traffic.Flushed = s.checkTraffic
	d.FS.Flow.Count = s.Traffic.Add
	s.Activity.Cleaned = func(before time.Time) {
		if err := s.Shares.CleanLog(before); err != nil {
			s.Log.Warn("清理过期的分享访问记录失败", "err", err)
		}
	}
	if s.Notify == nil {
		s.Notify = notify.New(context.Background(), d.Settings, d.Secrets, cfg.PublicURL, d.Log)
	}
	if s.Schedule == nil {
		s.Schedule = schedule.New(d.DB, d.Log)
	}
	s.Schedule.Start, s.Schedule.OnError = s.startSchedule, s.scheduleFailed
	if s.Personal == nil {
		s.Personal = personal.New(d.DB)
	}
	d.FS.OnMove = s.moving
	s.Trash.Placing = func(from, to string) (func(bool), error) {
		settle, err := s.carrySettings(follow.Move{From: from, To: to})
		return func(placed bool) {
			// 放好了就两边都留着：原来的路径上可能已经是另一个目录了，那里的设置不动。
			if !placed && settle != nil {
				settle(follow.Undone)
			}
		}, err
	}
	d.Auth.OnLocked = s.notifyLocked
	d.Tasks.OnDone = func(t task.Done) {
		s.Schedule.Finish(t)
		s.notifyTask(t)
		s.offlineAdded(t)
	}
	d.Tasks.Register(kindTrash, 1, s.runEmptyTrash)
	d.Tasks.Register(kindBackup, 1, s.runBackup)
	d.Tasks.Register(kindUsage, 2, s.runUsage)
	d.Tasks.Register(kindDups, 1, s.runDups)
	d.Tasks.Register(kindHash, 2, s.runHash)
	d.Tasks.Register(kindCompress, 1, s.runCompress)
	if d.Transfer != nil {
		d.Transfer.RegisterSync(d.Tasks, s.syncer())
	}
	s.dav = &dav.Server{Auth: d.Auth, Access: d.Access, FS: d.FS, Meta: d.Meta, ClientIP: s.clientIP, OnChange: s.changed,
		Record: s.record,
		Failed: func(r *http.Request, name string) { s.loginFailed(r, activity.ViaWebDAV, failApp, name) },
		Remove: func(ctx context.Context, u *auth.User, p string) (bool, error) {
			id, err := s.deletePath(ctx, u, p, false)
			return id != 0, err
		}}
	s.cleanUploads()
	s.applyLoginPolicy()
	s.applyLimits()
	s.routes()
	return s
}

const sessionCookie = "lumibox_session"

// ---- 路由 ----

func (s *Server) routes() {
	m := s.mux
	// 公开
	m.HandleFunc("GET /api/v1/boot", s.api(s.handleBoot, anyone))
	m.HandleFunc("POST /api/v1/setup", s.api(s.logged("auth.setup", s.handleSetup), anyone))
	m.HandleFunc("POST /api/v1/auth/login", s.api(s.logged("auth.login", s.handleLogin), anyone))
	m.HandleFunc("POST /api/v1/auth/login/2fa", s.api(s.logged("auth.login", s.handleLogin2FA), anyone))
	m.HandleFunc("POST /api/v1/auth/passkey/begin", s.api(s.handlePasskeyBegin, anyone))
	m.HandleFunc("POST /api/v1/auth/passkey/finish", s.api(s.logged("auth.login", s.handlePasskeyFinish), anyone))
	m.HandleFunc("GET /api/v1/auth/oidc/{id}/start", s.api(s.handleOIDCStart, anyone))
	m.HandleFunc("GET /api/v1/auth/oidc/callback", s.api(s.logged("auth.login", s.handleOIDCCallback), anyone))
	m.HandleFunc("POST /api/v1/auth/logout", s.api(s.logged("auth.logout", s.handleLogout), anyone))
	m.HandleFunc("POST /api/v1/auth/refresh", s.api(s.handleRefresh, loggedIn))
	m.HandleFunc("POST /api/v1/auth/reauth", s.api(s.handleReauth, loggedIn))
	m.HandleFunc("POST /api/v1/auth/reauth/passkey", s.api(s.handleReauthPasskey, loggedIn))
	m.HandleFunc("POST /api/v1/auth/sudo", s.api(s.sudo(s.handleSudoCheck), loggedIn))
	m.HandleFunc("GET /theme.css", s.handleThemeCSS)

	// 个人设置
	m.HandleFunc("GET /api/v1/me", s.api(s.handleMe, loggedIn))
	m.HandleFunc("POST /api/v1/me/password", s.api(s.logged("auth.password", s.handleMyPassword), loggedIn))
	m.HandleFunc("POST /api/v1/me/totp/begin", s.api(s.sudo(s.handleTOTPBegin), loggedIn))
	m.HandleFunc("POST /api/v1/me/totp/finish", s.api(s.logged("auth.totp_on", s.handleTOTPFinish), loggedIn))
	m.HandleFunc("POST /api/v1/me/totp/disable", s.api(s.logged("auth.totp_off", s.handleTOTPDisable), loggedIn))
	m.HandleFunc("POST /api/v1/me/recovery", s.api(s.logged("auth.recovery", s.handleRecovery), loggedIn))
	m.HandleFunc("POST /api/v1/me/passkeys/begin", s.api(s.sudo(s.handleMyPasskeyBegin), loggedIn))
	m.HandleFunc("POST /api/v1/me/passkeys/finish", s.api(s.logged("auth.passkey_add", s.handleMyPasskeyFinish), loggedIn))
	m.HandleFunc("DELETE /api/v1/me/passkeys/{id}", s.api(s.sudo(s.logged("auth.passkey_remove", s.handleMyPasskeyDelete)), loggedIn))
	m.HandleFunc("POST /api/v1/me/app-passwords", s.api(s.sudo(s.logged("auth.app_add", s.handleAppPasswordCreate)), loggedIn))
	m.HandleFunc("PUT /api/v1/me/app-passwords/{id}", s.api(s.sudo(s.logged("auth.app_update", s.handleAppPasswordUpdate)), loggedIn))
	m.HandleFunc("DELETE /api/v1/me/app-passwords/{id}", s.api(s.logged("auth.app_remove", s.handleAppPasswordDelete), loggedIn))
	m.HandleFunc("GET /api/v1/me/oidc/{id}/link", s.api(s.handleOIDCLink, loggedIn))
	m.HandleFunc("DELETE /api/v1/me/oidc/{id}", s.api(s.logged("auth.oidc_unlink", s.handleOIDCUnlink), loggedIn))
	m.HandleFunc("GET /api/v1/me/sessions", s.api(s.handleSessions, loggedIn))
	m.HandleFunc("DELETE /api/v1/me/sessions/{id}", s.api(s.logged("auth.session_revoke", s.handleSessionRevoke), loggedIn))
	m.HandleFunc("POST /api/v1/me/sessions/revoke-others", s.api(s.logged("auth.session_revoke", s.handleSessionRevokeOthers), loggedIn))
	m.HandleFunc("GET /api/v1/me/progress", s.api(s.handleGetProgress, loggedIn))
	m.HandleFunc("PUT /api/v1/me/progress", s.api(s.handleSetProgress, loggedIn))
	m.HandleFunc("GET /api/v1/me/recent", s.api(s.handleRecent, loggedIn))
	m.HandleFunc("POST /api/v1/me/recent", s.api(s.handleOpened, loggedIn))
	m.HandleFunc("POST /api/v1/me/recent/remove", s.api(s.handleRecentRemove, loggedIn))
	m.HandleFunc("PUT /api/v1/me/recent", s.api(s.handleRecentSet, loggedIn))
	m.HandleFunc("DELETE /api/v1/me/recent", s.api(s.handleRecentClear, loggedIn))
	m.HandleFunc("GET /api/v1/me/favorites", s.api(s.handleFavorites, loggedIn))
	m.HandleFunc("POST /api/v1/me/favorites", s.api(s.handleFavoriteAdd, loggedIn))
	m.HandleFunc("POST /api/v1/me/favorites/remove", s.api(s.handleFavoriteRemove, loggedIn))
	m.HandleFunc("PUT /api/v1/me/favorites/order", s.api(s.handleFavoriteOrder, loggedIn))
	m.HandleFunc("PUT /api/v1/me/avatar", s.api(s.handleAvatarSet, loggedIn))
	m.HandleFunc("DELETE /api/v1/me/avatar", s.api(s.handleAvatarDelete, loggedIn))
	m.HandleFunc("GET /api/v1/avatars/{id}", s.api(s.handleAvatarGet, loggedIn))
	m.HandleFunc("GET /api/v1/manifest", s.api(s.handleManifest, loggedIn))
	m.HandleFunc("GET /api/v1/site/logo", s.api(s.handleLogoGet, anyone))
	m.HandleFunc("PUT /api/v1/admin/site/logo", s.api(s.logged("setting.save", s.handleLogoSet), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/site/logo", s.api(s.logged("setting.save", s.handleLogoDelete), adminOnly))

	// 文件
	m.HandleFunc("GET /api/v1/fs/list", s.apiT(s.handleList, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/unlock", s.apiT(s.handleUnlock, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/vault/unlock", s.api(s.handleVaultUnlock, loggedIn))
	m.HandleFunc("POST /api/v1/fs/vault/passkey", s.api(s.handleVaultPasskey, loggedIn))
	m.HandleFunc("POST /api/v1/fs/vault/lock", s.api(s.handleVaultLock, viewer))
	m.HandleFunc("POST /api/v1/fs/vault/touch", s.api(s.handleVaultTouch, viewer))
	m.HandleFunc("GET /api/v1/fs/stat", s.apiT(s.handleStat, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/mkdir", s.apiT(s.logged("file.mkdir", s.handleMkdir), viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/rename", s.apiT(s.logged("file.rename", s.handleRename), viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/remove", s.apiT(s.logged("file.delete", s.handleRemove), viewer, withToken))
	m.HandleFunc("GET /api/v1/fs/trash", s.apiT(s.handleTrash, loggedIn, withToken))
	m.HandleFunc("POST /api/v1/fs/trash/restore", s.apiT(s.logged("file.restore", s.handleTrashRestore), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/fs/trash/purge", s.api(s.logged("file.purge", s.handleTrashPurge), loggedIn))
	m.HandleFunc("POST /api/v1/fs/trash/empty", s.api(s.logged("file.empty", s.handleTrashEmpty), loggedIn))
	m.HandleFunc("GET /api/v1/fs/versions", s.apiT(s.handleVersions, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/versions/restore", s.apiT(s.logged("file.version_restore", s.handleVersionRestore), viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/versions/remove", s.api(s.logged("file.version_remove", s.handleVersionRemove), viewer))
	m.HandleFunc("PUT /api/v1/fs/upload", s.apiT(s.logged("file.upload", s.handleUpload), viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/upload/init", s.apiT(s.handleUploadInit, viewer, withToken))
	m.HandleFunc("PUT /api/v1/fs/upload/{id}/{index}", s.apiT(s.handleUploadChunk, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/upload/{id}/complete", s.apiT(s.logged("file.upload", s.handleUploadComplete), viewer, withToken))
	m.HandleFunc("DELETE /api/v1/fs/upload/{id}", s.apiT(s.handleUploadAbort, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/copy", s.apiT(s.logged("file.copy", s.handleCopy), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/fs/move", s.apiT(s.logged("file.move", s.handleMove), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/fs/batch-rename", s.apiT(s.logged("file.rename", s.handleBatchRename), loggedIn, withToken))
	m.HandleFunc("GET /api/v1/fs/archive", s.apiT(s.handleArchiveList, viewer, withToken))
	m.HandleFunc("POST /api/v1/fs/zip", s.apiT(s.handleZipPrepare, viewer, withToken))
	m.HandleFunc("GET /api/v1/fs/zip/{id}", s.apiT(s.handleZipDownload, viewer, withToken))
	m.HandleFunc("GET /api/v1/fs/video", s.api(s.handleVideoStreams, viewer))
	m.HandleFunc("GET /api/v1/fs/video/play", s.api(s.handleVideoPlay, viewer))
	m.HandleFunc("GET /api/v1/fs/video/seg", s.api(s.handleVideoSeg, viewer))
	m.HandleFunc("POST /api/v1/fs/compress", s.apiT(s.logged("file.compress", s.handleCompress), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/fs/decompress", s.apiT(s.logged("file.extract", s.handleDecompress), loggedIn, withToken))
	m.HandleFunc("GET /api/v1/fs/search", s.apiT(s.handleSearch, viewer, withToken))
	m.HandleFunc("GET /api/v1/fs/photos", s.api(s.handlePhotos, loggedIn))
	m.HandleFunc("GET /api/v1/fs/photo", s.api(s.handlePhoto, viewer))
	m.HandleFunc("GET /api/v1/fs/usage", s.api(s.handleUsage, loggedIn))
	m.HandleFunc("POST /api/v1/fs/usage", s.api(s.handleUsageStart, loggedIn))
	m.HandleFunc("GET /api/v1/fs/hash", s.api(s.handleHashes, loggedIn))
	m.HandleFunc("POST /api/v1/fs/hash", s.api(s.handleHashStart, loggedIn))
	m.HandleFunc("POST /api/v1/fs/links", s.apiT(s.handleLinks, viewer, withToken))
	m.HandleFunc("GET /api/v1/fs/duplicates", s.api(s.handleDups, loggedIn))
	m.HandleFunc("POST /api/v1/fs/duplicates", s.api(s.handleDupsStart, loggedIn))
	m.HandleFunc("POST /api/v1/fs/duplicates/remove", s.api(s.logged("file.delete", s.handleDupsRemove), loggedIn))
	m.HandleFunc("POST /api/v1/fs/offline", s.apiT(s.logged("file.offline", s.handleOffline), loggedIn, withToken))
	m.HandleFunc("PUT /api/v1/fs/offline/torrent", s.apiT(s.logged("file.offline", s.handleOfflineTorrent), loggedIn, withToken))
	m.HandleFunc("GET /api/v1/fs/offline/tools", s.apiT(s.handleOfflineTools, loggedIn, withToken))
	m.HandleFunc("GET /api/v1/fs/offline/receipt", s.apiT(s.handleOfflineReceipt, loggedIn, withToken))
	for _, method := range []string{"GET", "HEAD"} {
		m.HandleFunc(method+" /d/{path...}", s.apiT(s.handleDownload(false), signedOrViewer, withToken))
		m.HandleFunc(method+" /p/{path...}", s.apiT(s.handleDownload(true), signedOrViewer, withToken))
		m.HandleFunc(method+" /ad/{path...}", s.apiT(s.handleArchiveEntry, signedOrViewer, withToken))
		m.HandleFunc(method+" /vd/{path...}", s.apiT(s.handleVersionFile, viewer, withToken))
		m.HandleFunc(method+" /t/{path...}", s.apiT(s.handleThumb, signedOrViewer, withToken))
		m.HandleFunc(method+" /sd/{id}/{path...}", s.api(s.handleShareDownload, anyone))
	}

	// 任务
	m.HandleFunc("GET /api/v1/tasks", s.apiT(s.handleTasks, loggedIn, withToken))
	m.HandleFunc("GET /api/v1/tasks/{id}", s.apiT(s.handleTask, loggedIn, withToken))
	m.HandleFunc("POST /api/v1/tasks/{id}/cancel", s.apiT(s.logged("task.cancel", s.handleTaskCancel), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/tasks/{id}/pause", s.apiT(s.logged("task.pause", s.handleTaskPause), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/tasks/{id}/resume", s.apiT(s.logged("task.resume", s.handleTaskResume), loggedIn, withToken))
	m.HandleFunc("POST /api/v1/tasks/{id}/retry", s.apiT(s.logged("task.retry", s.handleTaskRetry), loggedIn, withToken))
	m.HandleFunc("DELETE /api/v1/tasks/{id}", s.apiT(s.handleTaskDelete, loggedIn, withToken))
	m.HandleFunc("POST /api/v1/tasks/clear", s.apiT(s.handleTaskClear, loggedIn, withToken))

	// 分享
	m.HandleFunc("GET /api/v1/shares", s.apiT(s.handleShares, loggedIn, withToken))
	m.HandleFunc("POST /api/v1/shares", s.apiT(s.logged("share.create", s.handleShareCreate), loggedIn, withToken))
	m.HandleFunc("GET /api/v1/shares/{id}/visits", s.apiT(s.handleShareVisits, loggedIn, withToken))
	m.HandleFunc("PUT /api/v1/shares/{id}", s.apiT(s.logged("share.update", s.handleShareUpdate), loggedIn, withToken))
	m.HandleFunc("DELETE /api/v1/shares/{id}", s.apiT(s.logged("share.delete", s.handleShareDelete), loggedIn, withToken))
	m.HandleFunc("GET /api/v1/s/{id}", s.api(s.handleShareInfo, anyone))
	m.HandleFunc("POST /api/v1/s/{id}/unlock", s.api(s.handleShareUnlock, anyone))
	m.HandleFunc("GET /api/v1/s/{id}/list", s.api(s.handleShareList, anyone))
	m.HandleFunc("GET /api/v1/s/{id}/photo", s.api(s.handleSharePhoto, anyone))

	// 收文件链接
	m.HandleFunc("GET /api/v1/receive-links", s.api(s.handleReceiveLinks, loggedIn))
	m.HandleFunc("POST /api/v1/receive-links", s.api(s.logged("share.receive_create", s.handleReceiveCreate), loggedIn))
	m.HandleFunc("PUT /api/v1/receive-links/{id}", s.api(s.logged("share.receive_update", s.handleReceiveUpdate), loggedIn))
	m.HandleFunc("DELETE /api/v1/receive-links/{id}", s.api(s.logged("share.receive_delete", s.handleReceiveDelete), loggedIn))
	m.HandleFunc("GET /api/v1/r/{id}", s.api(s.handleReceiveInfo, anyone))
	m.HandleFunc("POST /api/v1/r/{id}/unlock", s.api(s.handleReceiveUnlock, anyone))
	m.HandleFunc("POST /api/v1/r/{id}/uploads", s.api(s.handleReceiveInit, anyone))
	m.HandleFunc("PUT /api/v1/r/{id}/uploads/{up}/{index}", s.api(s.handleReceiveChunk, anyone))
	m.HandleFunc("POST /api/v1/r/{id}/uploads/{up}/complete", s.api(s.logged("file.receive", s.handleReceiveComplete), anyone))
	m.HandleFunc("DELETE /api/v1/r/{id}/uploads/{up}", s.api(s.handleReceiveAbort, anyone))

	// 管理
	m.HandleFunc("GET /api/v1/admin/users", s.api(s.handleUsers, adminOnly))
	m.HandleFunc("POST /api/v1/admin/users", s.api(s.logged("user.create", s.handleUserSave), adminOnly))
	m.HandleFunc("PUT /api/v1/admin/users/{id}", s.api(s.logged("user.update", s.handleUserSave), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/users/{id}", s.api(s.logged("user.delete", s.handleUserDelete), adminOnly))
	m.HandleFunc("GET /api/v1/admin/groups", s.api(s.handleGroups, adminOnly))
	m.HandleFunc("POST /api/v1/admin/groups", s.api(s.logged("user.group_save", s.handleGroupSave), adminOnly))
	m.HandleFunc("PUT /api/v1/admin/groups/{id}", s.api(s.logged("user.group_save", s.handleGroupSave), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/groups/{id}", s.api(s.logged("user.group_delete", s.handleGroupDelete), adminOnly))
	m.HandleFunc("GET /api/v1/admin/rules", s.api(s.handleRules, adminOnly))
	m.HandleFunc("POST /api/v1/admin/rules", s.api(s.logged("user.rule_save", s.handleRuleSave), adminOnly))
	m.HandleFunc("PUT /api/v1/admin/rules/{id}", s.api(s.logged("user.rule_save", s.handleRuleSave), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/rules/{id}", s.api(s.logged("user.rule_delete", s.handleRuleDelete), adminOnly))
	m.HandleFunc("GET /api/v1/admin/activity", s.api(s.handleActivity, adminOnly))
	m.HandleFunc("GET /api/v1/admin/actions", s.api(s.handleActions, adminOnly))
	m.HandleFunc("GET /api/v1/admin/metas", s.api(s.handleMetas, adminOnly))
	m.HandleFunc("PUT /api/v1/admin/metas", s.api(s.logged("user.meta_save", s.handleMetaSave), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/metas", s.api(s.logged("user.meta_delete", s.handleMetaDelete), adminOnly))
	m.HandleFunc("GET /api/v1/admin/drivers", s.api(s.handleDrivers, adminOnly))
	m.HandleFunc("GET /api/v1/admin/storages", s.api(s.handleStorages, adminOnly))
	m.HandleFunc("GET /api/v1/admin/storages/usage", s.api(s.handleStorageUsage, adminOnly))
	m.HandleFunc("POST /api/v1/admin/storages", s.api(s.logged("storage.create", s.handleCreateStorage), adminOnly))
	m.HandleFunc("PUT /api/v1/admin/storages/{id}", s.api(s.logged("storage.update", s.handleUpdateStorage), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/storages/{id}", s.api(s.logged("storage.delete", s.handleDeleteStorage), adminOnly))
	m.HandleFunc("GET /api/v1/admin/settings/{section}", s.apiT(s.handleGetSection, adminOnly, settingsToken))
	m.HandleFunc("PUT /api/v1/admin/settings/{section}", s.apiT(s.logged("setting.save", s.handleSetSection), adminOnly, settingsToken))
	m.HandleFunc("GET /api/v1/admin/traffic", s.api(s.handleTraffic, adminOnly))
	m.HandleFunc("GET /api/v1/admin/versions", s.api(s.handleVersionUsage, adminOnly))
	m.HandleFunc("GET /api/v1/admin/schedules", s.api(s.handleSchedules, adminOnly))
	m.HandleFunc("POST /api/v1/admin/schedules", s.api(s.logged("setting.schedule", s.handleSaveSchedule), adminOnly))
	m.HandleFunc("POST /api/v1/admin/schedules/preview", s.api(s.handlePreviewSync, adminOnly))
	m.HandleFunc("PUT /api/v1/admin/schedules/{id}", s.api(s.logged("setting.schedule", s.handleSaveSchedule), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/schedules/{id}", s.api(s.logged("setting.schedule_delete", s.handleDeleteSchedule), adminOnly))
	m.HandleFunc("POST /api/v1/admin/schedules/{id}/run", s.api(s.logged("setting.schedule_run", s.handleRunSchedule), adminOnly))
	m.HandleFunc("GET /api/v1/admin/notify", s.api(s.handleGetNotify, adminOnly))
	m.HandleFunc("GET /api/v1/admin/notify/push-key", s.api(s.handlePushKey, adminOnly))
	m.HandleFunc("PUT /api/v1/admin/notify", s.api(s.logged("setting.save", s.handleSetNotify), adminOnly))
	m.HandleFunc("PUT /api/v1/admin/notify/{channel}", s.api(s.logged("setting.save", s.handleSaveNotifyChannel), adminOnly))
	m.HandleFunc("DELETE /api/v1/admin/notify/{channel}", s.api(s.logged("setting.save", s.handleDeleteNotifyChannel), adminOnly))
	m.HandleFunc("POST /api/v1/admin/notify/{channel}/test", s.api(s.handleTestNotify, adminOnly))
	m.HandleFunc("GET /api/v1/admin/oidc", s.api(s.handleGetOIDC, adminOnly))
	m.HandleFunc("PUT /api/v1/admin/oidc", s.api(s.logged("setting.save", s.handleSetOIDC), adminOnly))
	m.HandleFunc("GET /api/v1/admin/offline", s.api(s.handleGetOffline, adminOnly))
	m.HandleFunc("PUT /api/v1/admin/offline", s.api(s.logged("setting.save", s.handleSetOffline), adminOnly))
	m.HandleFunc("GET /api/v1/admin/index", s.apiT(s.handleIndexInfo, adminOnly, settingsToken))
	m.HandleFunc("POST /api/v1/admin/index/build", s.apiT(s.logged("setting.index_build", s.handleIndexBuild), adminOnly, settingsToken))
	m.HandleFunc("POST /api/v1/admin/index/clear", s.api(s.logged("setting.index_clear", s.handleIndexClear), adminOnly))
	m.HandleFunc("POST /api/v1/admin/links/revoke", s.apiT(s.logged("setting.revoke_links", s.handleRevokeLinks), adminOnly, settingsToken))
	m.HandleFunc("POST /api/v1/admin/backup", s.api(s.logged("setting.backup", s.handleBackup), adminOnly))
	m.HandleFunc("POST /api/v1/admin/restore", s.api(s.logged("setting.restore", s.handleRestore), adminOnly))
	m.HandleFunc("GET /api/v1/admin/update", s.api(s.handleUpdateStatus, adminOnly))
	m.HandleFunc("PUT /api/v1/admin/update", s.api(s.logged("setting.save", s.handleUpdateSet), adminOnly))
	m.HandleFunc("POST /api/v1/admin/update/check", s.api(s.handleUpdateCheck, adminOnly))
	m.HandleFunc("POST /api/v1/admin/update/apply", s.api(s.logged("setting.upgrade", s.handleUpdateApply), adminOnly))

	m.HandleFunc("GET /api/v1/me/mcp-tokens", s.api(s.handleMCPTokens, loggedIn))
	m.HandleFunc("POST /api/v1/me/mcp-tokens", s.api(s.sudo(s.logged("auth.token_add", s.handleMCPTokenCreate)), loggedIn))
	m.HandleFunc("PUT /api/v1/me/mcp-tokens/{id}", s.api(s.sudo(s.logged("auth.token_update", s.handleMCPTokenUpdate)), loggedIn))
	m.HandleFunc("DELETE /api/v1/me/mcp-tokens/{id}", s.api(s.logged("auth.token_remove", s.handleMCPTokenDelete), loggedIn))
	m.HandleFunc("GET /api/v1/token", s.apiT(s.handleTokenInfo, loggedIn, withToken))
	m.HandleFunc("/mcp", s.handleMCP)
	// 健康检查：给 Docker、反向代理用，不需要登录，只说明进程在运行。
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	m.Handle(dav.Prefix+"/", s.dav)
	m.Handle(dav.Prefix, http.RedirectHandler(dav.Prefix+"/", http.StatusMovedPermanently))
	m.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "接口不存在")
	})
	m.HandleFunc("/", s.handleStatic)
}

// 页面的内容安全策略：只允许本站资源；不加载任何第三方 CDN。wasm（HEIC 解码、PDF）需要 wasm-unsafe-eval。
const pageCSP = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; worker-src 'self' blob:; img-src 'self' data: blob:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; font-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'self'; object-src 'none'"

// ServeHTTP 加上全站通用的安全响应头。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.noticeProxy(r)
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	if isFilePath(r.URL.Path) {
		// 先按最严的来，处理函数再按自己发的内容放宽：以后加的文件地址忘了设，也不会让用户的网页在本站身份下运行。
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	} else {
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", pageCSP)
	}
	s.mux.ServeHTTP(w, r)
}

// isFilePath 报告是不是用户文件的地址（它们有自己的沙箱策略，并且允许被本站页面嵌入预览）。
func isFilePath(p string) bool {
	if p == "/mcp" || p == "/healthz" {
		return true
	}
	for _, pre := range []string{"/d/", "/p/", "/ad/", "/vd/", "/sd/", dav.Prefix + "/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// ---- 中间件 ----

type guard int

const (
	anyone         guard = iota // 谁都可以（u 可能为空）
	viewer                      // 登录用户，或者开启访客时的访客
	signedOrViewer              // 同上，另外接受签名链接（由处理函数自己校验签名）
	loggedIn                    // 必须登录
	adminOnly                   // 必须是管理员
)

type handler func(w http.ResponseWriter, r *http.Request, u *auth.User) error

// tokenUse 说明一个接口能不能用 API 令牌（Authorization: Bearer lbx_…）调用。
type tokenUse int

const (
	noToken       tokenUse = iota // 只能在网页上用（账号、安全、用户和存储管理等）
	withToken                     // 任何 API 令牌都能调用（只读令牌只能用读的方法）
	settingsToken                 // 只有勾了“允许管理设置”的管理员令牌能调用
)

// api 套上来源校验、请求体上限、会话和权限检查，并统一处理错误。只接受网页登录。
func (s *Server) api(h handler, g guard) http.HandlerFunc { return s.apiT(h, g, noToken) }

// apiT 同 api，另外按 tk 接受 API 令牌。带令牌的请求不看 cookie，也不做来源校验（浏览器不会替别的网站带上这个头），
// 身份是带上令牌限制的用户（只能访问令牌限定的目录，只读令牌只能浏览和读取，由 access.Decide 统一判定）。
func (s *Server) apiT(h handler, g guard, tk tokenUse) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			u, status, code, msg := s.tokenUser(r, tok, tk)
			if u == nil {
				if status == http.StatusUnauthorized {
					w.Header().Set("WWW-Authenticate", `Bearer realm="lumibox", error="invalid_token"`)
				}
				writeErr(w, status, code, msg)
				return
			}
			if !isUploadPath(r) {
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			}
			// 带令牌的响应不让中间的代理和缓存留副本（下载等处理函数需要时会自己改）。
			w.Header().Set("Cache-Control", "no-store")
			if g == adminOnly && !u.IsAdmin() {
				writeErr(w, http.StatusForbidden, "forbidden", "需要管理员权限")
				return
			}
			if err := h(w, r, u); err != nil {
				s.fail(w, r, err)
			}
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.sameOrigin(r) {
			writeErr(w, http.StatusForbidden, "bad_origin", "请求来源不对")
			return
		}
		if !isUploadPath(r) {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		var u *auth.User
		if c, err := r.Cookie(sessionCookie); err == nil {
			var info *auth.SessionInfo
			var err error
			u, info, err = s.Auth.Session(c.Value)
			if errors.Is(err, auth.ErrSessionReused) {
				s.Log.Warn("有人拿已经换掉的登录凭据来访问，已作废这个会话", "ip", s.clientIP(r))
				http.SetCookie(w, s.cookie(r, "", -time.Second))
				writeErr(w, http.StatusUnauthorized, "unauthorized", err.Error())
				return
			}
			r = withSession(r, info)
		}
		if u == nil && (g == viewer || g == signedOrViewer) {
			if gs := s.Settings.Guest(); gs.Enabled {
				u = auth.Guest(gs.Root)
			}
		}
		switch {
		case g == viewer && u == nil, g >= loggedIn && (u == nil || u.IsGuest()):
			writeErr(w, http.StatusUnauthorized, "unauthorized", "没有登录或登录已过期")
			return
		case g == adminOnly && !u.IsAdmin():
			writeErr(w, http.StatusForbidden, "forbidden", "需要管理员权限")
			return
		}
		// 管理员在网页上改东西（用户、存储、规则、设置……）都要最近验证过身份。
		do := h
		if g == adminOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
			do = s.sudo(h)
		}
		if err := do(w, r, u); err != nil {
			s.fail(w, r, err)
		}
	}
}

// tokenUser 校验 API 令牌，返回带上令牌限制的用户；失败时 u 为空，并给出状态码和错误。
func (s *Server) tokenUser(r *http.Request, tok string, tk tokenUse) (u *auth.User, status int, code, msg string) {
	if tk == noToken {
		return nil, http.StatusForbidden, "token_not_allowed", "API 令牌不能调用这个接口，请在网页上操作"
	}
	// 明文连接上的令牌不校验、直接拒绝：不能让调用方以为能用，接着把令牌和文件内容都在明文里传。
	if !httpsec.Encrypted(r) {
		return nil, http.StatusForbidden, "insecure_transport", insecureTransportMsg
	}
	cred, err := s.Auth.CheckMCPToken(r.Context(), tok, s.clientIP(r))
	if err != nil {
		if !errors.Is(err, auth.ErrMCPToken) { // 被限速，或者没核对成：不是令牌不对
			return nil, http.StatusTooManyRequests, "rate_limited", err.Error()
		}
		s.noteFailed(r, nil, activity.ViaToken, failToken)
		return nil, http.StatusUnauthorized, "unauthorized", err.Error()
	}
	if tk == settingsToken && !(cred.AllowSettings && cred.User.IsAdmin() && !cred.ReadOnly) { // 和 mcpTool.allowed 一致
		return nil, http.StatusForbidden, "forbidden", "这个 API 令牌不能管理设置"
	}
	readMethod := r.Method == http.MethodGet || r.Method == http.MethodHead ||
		(r.Method == http.MethodPost && (r.URL.Path == "/api/v1/fs/unlock" || r.URL.Path == "/api/v1/fs/zip" || r.URL.Path == "/api/v1/fs/links"))
	if cred.ReadOnly && !readMethod {
		return nil, http.StatusForbidden, "forbidden", "这个 API 令牌是只读的"
	}
	return cred.Limited(), 0, "", ""
}

func isUploadPath(r *http.Request) bool {
	p := r.URL.Path
	return (r.Method == http.MethodPut && (strings.HasPrefix(p, "/api/v1/fs/upload") || strings.HasPrefix(p, "/api/v1/fs/offline/torrent") || strings.HasPrefix(p, "/api/v1/r/"))) ||
		(r.Method == http.MethodPost && p == "/api/v1/admin/restore")
}

// sameOrigin 校验写请求的来源：必须来自本站（或配置的对外地址、开发服务器）。
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return r.Header.Get("Sec-Fetch-Site") == "same-origin"
	}
	o, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if s.cfg.PublicURL != "" {
		if p, err := url.Parse(s.cfg.PublicURL); err == nil && strings.EqualFold(p.Scheme+"://"+p.Host, o.Scheme+"://"+o.Host) {
			return true
		}
	}
	if s.alt[normOrigin(o)] {
		return true
	}
	if s.cfg.Dev && (o.Host == "localhost:5173" || o.Host == "127.0.0.1:5173") {
		return true
	}
	return strings.EqualFold(o.Host, r.Host)
}

// origin 返回本站的访问地址（WebAuthn、单点登录回调用）。
// 从备用地址来的请求，访问地址是那个备用地址，但 host（Passkey 的 RP ID）仍然是对外地址的域名，
// 所以同一把 Passkey 在每个地址上都能用。
func (s *Server) origin(r *http.Request) (origin, host string) {
	if s.cfg.PublicURL != "" {
		if p, err := url.Parse(s.cfg.PublicURL); err == nil {
			if alt := s.altOrigin(r); alt != "" {
				return alt, p.Host
			}
			return p.Scheme + "://" + p.Host, p.Host
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if o := r.Header.Get("Origin"); o != "" && s.sameOrigin(r) {
		if p, err := url.Parse(o); err == nil {
			return p.Scheme + "://" + p.Host, p.Host
		}
	}
	return scheme + "://" + r.Host, r.Host
}

// clientIP 返回真实客户端地址：只有直连方是可信代理时才看 X-Forwarded-For，并从右往左取第一个不可信的地址。
// 有的代理（比如 HAProxy）另起一行写，不和对方自己带来的那行合并：几行要按先后接起来看，只看第一行就信了对方编的地址。
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !s.trusted(addr) {
		return host
	}
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		a, err := forwardedAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			break
		}
		if !s.trusted(a) {
			return a.String()
		}
	}
	return host
}

// forwardedAddr 认出 X-Forwarded-For 里的一项。有的代理连端口一起写：203.0.113.9:4567、[2001:db8::1]:443。
func forwardedAddr(v string) (netip.Addr, error) {
	if ap, err := netip.ParseAddrPort(v); err == nil {
		return ap.Addr(), nil
	}
	if in, ok := strings.CutPrefix(v, "["); ok {
		v = strings.TrimSuffix(in, "]")
	}
	return netip.ParseAddr(v)
}

func (s *Server) trusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// secure 报告 Cookie 要不要带 Secure：对外地址是 https，或者这个请求本身是 https（直接 TLS，或反向代理说明是 https）。
// 以前只看 TLS 和对外地址，经 TLS 反向代理访问、又没配对外地址时，登录 Cookie 不带 Secure。
func (s *Server) secure(r *http.Request) bool {
	return httpsec.HTTPS(r) || strings.HasPrefix(s.cfg.PublicURL, "https://")
}

// ---- 响应 ----

type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(msg string) error { return &apiError{http.StatusBadRequest, "bad_request", msg} }

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &ae):
		writeErr(w, ae.status, ae.code, ae.msg)
	case errors.As(err, &mbe):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "请求太大")
	case errors.Is(err, access.ErrDenied):
		writeErr(w, http.StatusForbidden, "forbidden", "没有权限")
	case errors.Is(err, linksign.ErrBadSignature):
		writeErr(w, http.StatusForbidden, "bad_signature", err.Error())
	case errors.Is(err, driver.ErrNotFound), errors.Is(err, share.ErrNotFound), errors.Is(err, receive.ErrNotFound), errors.Is(err, task.ErrNotFound), errors.Is(err, versions.ErrNotFound),
		errors.Is(err, auth.ErrNoMCPToken), errors.Is(err, auth.ErrNoAppPassword):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, driver.ErrExists), errors.Is(err, share.ErrIDTaken):
		writeErr(w, http.StatusConflict, "exists", err.Error())
	case errors.Is(err, receive.ErrFull):
		writeErr(w, http.StatusConflict, "full", err.Error())
	case errors.Is(err, receive.ErrBadLimit), errors.Is(err, receive.ErrBadExt), errors.Is(err, receive.ErrTitle):
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, driver.ErrNotSupported):
		writeErr(w, http.StatusNotImplemented, "not_supported", err.Error())
	case errors.Is(err, vfs.ErrMountPoint), errors.Is(err, vfs.ErrVirtual), errors.Is(err, vfs.ErrTrashName), errors.Is(err, share.ErrBadID), errors.Is(err, archive.ErrUnsupported), errors.Is(err, archive.ErrEncrypted),
		errors.Is(err, archive.ErrTooMany), errors.Is(err, archive.ErrMemory):
		writeErr(w, http.StatusBadRequest, "bad_target", err.Error())
	case errors.Is(err, vfs.ErrBroken):
		writeErr(w, http.StatusBadGateway, "storage_error", err.Error())
	case errors.Is(err, auth.ErrRateLimit), errors.Is(err, auth.ErrBusy), errors.Is(err, archive.ErrBusy):
		writeErr(w, http.StatusTooManyRequests, "rate_limited", err.Error())
	case errors.Is(err, auth.ErrBadLogin), errors.Is(err, auth.ErrBadSetup), errors.Is(err, auth.ErrBadCode), errors.Is(err, auth.ErrTicket),
		errors.Is(err, auth.ErrVerification), errors.Is(err, auth.ErrCeremony):
		writeErr(w, http.StatusUnauthorized, "bad_login", err.Error())
	case errors.Is(err, auth.ErrSetupDone), errors.Is(err, auth.ErrNameTaken), errors.Is(err, meta.ErrPasswords), errors.Is(err, access.ErrTooMany):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, auth.ErrBadName), errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrNoPasskey), errors.Is(err, auth.ErrTOTPPending):
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		if r.Context().Err() != nil {
			return // 客户端已经断开
		}
		s.Log.Warn("请求失败", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusBadGateway, "upstream", err.Error())
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	return json.NewEncoder(w).Encode(v)
}

// gzipFrom 是内容超过多少字节才压缩：再小的省不下多少，一个来回就到了。
const gzipFrom = 4 << 10

// writeJSONz 同 writeJSON，内容多、对方又支持时用 gzip 压缩。只给列目录、照片视图、搜索、分享列表这几个用：
// 几千项的列表重复度很高，手机网络上能少等很多。带密码、令牌、密钥的回复不要用它，压缩后的长度会透露内容。
// 列表里有签名链接，所以别的网站发起的请求（把人带到这个地址上时会带着登录身份）也不压。
func writeJSONz(w http.ResponseWriter, r *http.Request, v any) error {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		return err
	}
	b, h := buf.Bytes(), w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Add("Vary", "Accept-Encoding")
	site := r.Header.Get("Sec-Fetch-Site")
	if len(b) > gzipFrom && acceptsGzip(r) && (site == "" || site == "same-origin") {
		b = gzipBytes(b, gzip.BestSpeed)
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Length", strconv.Itoa(len(b)))
	_, err := w.Write(b)
	return err
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return err
		}
		return badRequest("请求格式不对")
	}
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("编号不对")
	}
	return id, nil
}

// ---- 静态资源和外观 ----

// handleThemeCSS 返回站点的自定义样式。所有页面（登录、文件、管理、分享）都通过同一个外壳引用它，
// 所以直接打开任何一个地址都会套用自定义样式。
func (s *Server) handleThemeCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	if r.URL.Query().Get("v") == "" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	io.WriteString(w, s.Settings.Site().CustomCSS)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	// 手机系统分享来的文件本该由浏览器里的 service worker 接住；它不在时会发到这里，不收，让页面说明一下。
	if r.Method == http.MethodPost && r.URL.Path == shareInPath {
		http.Redirect(w, r, shareInPath, http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.Static == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "前端还没有构建：在 web 目录运行 npm run build，或者用开发模式访问前端开发服务器。\n")
		return
	}
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if p != "" && p != "index.html" {
		if st, err := fs.Stat(s.Static, p); err == nil && !st.IsDir() {
			if strings.HasPrefix(p, "assets/") {
				// 文件名带内容哈希，内容变了地址就变，可以一直缓存。
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else if p == "sw.js" {
				w.Header().Set("Cache-Control", "no-cache") // 收推送、接手机分享的后台脚本，换版本要马上更新
			} else {
				// 图标这类不带哈希的文件：缓存一天，换版本后最多晚一天更新。
				w.Header().Set("Cache-Control", "public, max-age=86400")
			}
			if s.gz.serve(w, r, p) {
				return
			}
			http.ServeFileFS(w, r, s.Static, p)
			return
		}
		// 构建产物目录里不存在的资源直接 404；其余路径（目录名里可能带点）都回退到页面。
		if strings.HasPrefix(p, "assets/") {
			http.NotFound(w, r)
			return
		}
	}
	s.serveIndex(w, r)
}

// serveIndex 返回唯一的页面外壳：注入站点名和自定义样式的链接（带版本号，改了设置立即生效）。
// 页面外壳每次按设置现拼，没法在构建时压好，按需现压（只有几 KB）。
func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	site := s.Settings.Site()
	page := s.index
	link := `<link rel="stylesheet" href="/theme.css?v=` + strconv.FormatInt(s.Settings.Revision(), 36) + `">`
	page = bytes.Replace(page, []byte("</head>"), []byte(link+"</head>"), 1)
	if site.Title != "" {
		page = bytes.Replace(page, []byte("<title>Lumibox</title>"), []byte("<title>"+html.EscapeString(site.Title)+"</title>"), 1)
	}
	// 设了站点标志就用它做浏览器标签的图标。
	if v := s.Settings.LogoVersion(); v > 0 {
		page = bytes.Replace(page, []byte(`<link rel="icon" type="image/svg+xml" href="/favicon.svg" />`),
			[]byte(`<link rel="icon" type="image/png" href="/api/v1/site/logo?v=`+strconv.FormatInt(v, 36)+`" />`), 1)
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Add("Vary", "Accept-Encoding")
	if acceptsGzip(r) {
		writeGzipped(w, r, "text/html; charset=utf-8", gzipBytes(page, gzip.DefaultCompression))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(page)
}

// cookie 生成会话 cookie。
func (s *Server) cookie(r *http.Request, value string, maxAge time.Duration) *http.Cookie {
	return &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: s.secure(r),
		SameSite: http.SameSiteLaxMode, MaxAge: int(maxAge.Seconds()),
	}
}

// changed 在写操作之后调用：更新搜索索引。交给固定几个后台协程按顺序处理（见 changeQueue），
// 以前每次写操作都起一个不限时的协程去查存储，在慢网盘上一次删上千项会同时发出上千个远程请求。
func (s *Server) changed(global string) {
	if s.Search == nil {
		return
	}
	s.changes.push(global, false, s.indexOne)
}

// changedTree 同 changed，目录连同下面的内容一起更新（整个目录从回收站恢复之后）。
func (s *Server) changedTree(global string) {
	if s.Search != nil {
		s.changes.push(global, true, s.indexOne)
	}
}
