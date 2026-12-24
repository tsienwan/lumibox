// Package app 组装各个服务。依赖注入只发生在这里，别的包之间不通过全局变量互相引用。
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tsienwan/lumibox/internal/access"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/backup"
	"github.com/tsienwan/lumibox/internal/gateway"
	"github.com/tsienwan/lumibox/internal/linksign"
	"github.com/tsienwan/lumibox/internal/meta"
	"github.com/tsienwan/lumibox/internal/notify"
	"github.com/tsienwan/lumibox/internal/offline"
	"github.com/tsienwan/lumibox/internal/search"
	"github.com/tsienwan/lumibox/internal/secrets"
	"github.com/tsienwan/lumibox/internal/settings"
	"github.com/tsienwan/lumibox/internal/share"
	"github.com/tsienwan/lumibox/internal/store"
	"github.com/tsienwan/lumibox/internal/sysmem"
	"github.com/tsienwan/lumibox/internal/task"
	"github.com/tsienwan/lumibox/internal/transfer"
	"github.com/tsienwan/lumibox/internal/update"
	"github.com/tsienwan/lumibox/internal/vfs"

	// 驱动通过 init 注册。
	_ "github.com/tsienwan/lumibox/internal/drivers/alias"
	_ "github.com/tsienwan/lumibox/internal/drivers/aliyunopen"
	_ "github.com/tsienwan/lumibox/internal/drivers/baidu"
	_ "github.com/tsienwan/lumibox/internal/drivers/cloud189"
	_ "github.com/tsienwan/lumibox/internal/drivers/crypt"
	_ "github.com/tsienwan/lumibox/internal/drivers/dropbox"
	_ "github.com/tsienwan/lumibox/internal/drivers/ftp"
	_ "github.com/tsienwan/lumibox/internal/drivers/googledrive"
	_ "github.com/tsienwan/lumibox/internal/drivers/local"
	_ "github.com/tsienwan/lumibox/internal/drivers/onedrive"
	_ "github.com/tsienwan/lumibox/internal/drivers/pan115"
	_ "github.com/tsienwan/lumibox/internal/drivers/pan123"
	_ "github.com/tsienwan/lumibox/internal/drivers/quark"
	_ "github.com/tsienwan/lumibox/internal/drivers/quarkopen"
	_ "github.com/tsienwan/lumibox/internal/drivers/remote"
	_ "github.com/tsienwan/lumibox/internal/drivers/s3"
	_ "github.com/tsienwan/lumibox/internal/drivers/sftp"
	_ "github.com/tsienwan/lumibox/internal/drivers/smb"
	_ "github.com/tsienwan/lumibox/internal/drivers/webdav"
)

// Config 是启动参数。
type Config struct {
	Listen         string
	DataDir        string
	PublicURL      string
	AltURLs        string // 备用地址：空格或逗号分隔，必须是对外地址的域名或它的子域名
	TrustedProxies string
	MasterKeyFile  string
	Dev            bool
	Version        string
	// UpdateRepo（owner/name）和 UpdateKey（base64 的发布公钥）在发布构建时注入；没有公钥的构建只能检查更新，不能升级。
	UpdateRepo string
	UpdateKey  string
	// UpdateAPI 是发布信息的来源，为空时用 GitHub（测试时指向本机的假发布页）。
	UpdateAPI string
	// ManagedBy 是管理这个实例的部署工具（LUMIBOX_MANAGED_BY）；设了就不自己升级。
	ManagedBy string
}

func dbPath(dataDir string) string { return filepath.Join(dataDir, "lumibox.db") }

// OpenDB 打开数据目录里的数据库。
func OpenDB(dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	return store.Open(dbPath(dataDir))
}

// openRestored 打开数据库。有暂存的还原时，打开之前先替换掉，并返回还要写回凭据库的凭据。
func openRestored(dataDir string, log *slog.Logger) (*sql.DB, []byte, error) {
	swap := backup.Pending(dataDir) // 不是接着上一次没做完的
	restored, err := backup.ApplyDB(dataDir)
	if err != nil {
		return nil, nil, fmt.Errorf("应用还原失败：%w", err)
	}
	if swap {
		store.ClearPending(dbPath(dataDir)) // 库已经换成还原的那份，之前没启动成功的升级和它无关
	}
	db, err := OpenDB(dataDir)
	if err != nil {
		return nil, nil, err
	}
	if restored != nil {
		if err := store.SkipUsedIDs(db, dbPath(dataDir)+".before-restore"); err != nil { // 原来的库可能本来就坏了，不挡着启动
			log.Warn("读不出原来的数据库里编号用到了几号，只好从备份里记着的往后多空出一段", "err", err)
		}
	}
	return db, restored, nil
}

// Run 启动服务，直到收到退出信号。
func Run(cfg Config, static fs.FS) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)
	sysmem.Protect()
	if cfg.Dev {
		if err := loopbackOnly(cfg.Listen); err != nil {
			return err
		}
	}
	proxies, err := parsePrefixes(cfg.TrustedProxies)
	if err != nil {
		return err
	}
	altOrigins, err := gateway.AltOrigins(cfg.PublicURL, cfg.AltURLs)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("创建数据目录失败：%w", err)
	}
	// 外部下载工具会单独挂这个子目录，目录不在时它们启动不了，所以不等第一次下载才建。建不了只影响离线下载，不拦着启动。
	if err := os.MkdirAll(offline.DefaultDir(cfg.DataDir), 0o755); err != nil {
		log.Warn("建不了离线下载目录，离线下载暂时用不了", "err", err)
	}
	db, restored, err := openRestored(cfg.DataDir, log)
	if err != nil {
		return err
	}
	defer db.Close()
	// 搜索用的只读连接。还原和升级结构在这之前都做完了。
	ro, err := store.OpenRead(dbPath(cfg.DataDir))
	if err != nil {
		return err
	}
	defer ro.Close() // 比上面的 db 先关

	key, keyPath, auto, err := secrets.LoadOrCreateKey(cfg.MasterKeyFile, cfg.DataDir)
	if err != nil {
		return err
	}
	sec, err := secrets.New(db, key, keyPath, auto)
	if err != nil {
		return err
	}
	if restored != nil {
		if err := backup.ApplySecrets(cfg.DataDir, restored, sec); err != nil {
			return fmt.Errorf("还原凭据失败：%w", err)
		}
		log.Warn("已从备份还原；原来的数据库保存在 lumibox.db.before-restore")
	}
	if auto {
		log.Warn("主密钥是自动生成的，和数据库放在同一个目录里。建议把它移到别处，并用 LUMIBOX_MASTER_KEY_FILE 指定", "path", keyPath)
	}
	st, err := settings.New(db)
	if err != nil {
		return err
	}
	au := auth.New(db)
	au.SetSecrets(sec)
	acc, err := access.New(db)
	if err != nil {
		return err
	}
	metas, err := meta.New(db)
	if err != nil {
		return err
	}
	signer, err := linksign.New(sec)
	if err != nil {
		return err
	}
	fsys := vfs.New(db, sec, log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fsys.Reload(ctx)

	tasks := task.New(ctx, db, log)
	idx := search.New(db, ro, fsys)
	xfer := &transfer.Service{FS: fsys, Access: acc, Users: au}
	// 检查更新和升级：新版本就位后优雅停下服务，再原地切换到数据目录里的新版本。
	restartTo := make(chan string, 1)
	updater := update.New(update.Config{
		Version: cfg.Version, Repo: cfg.UpdateRepo, PubKey: cfg.UpdateKey, API: cfg.UpdateAPI, DataDir: cfg.DataDir, Dev: cfg.Dev, Log: log, ManagedBy: cfg.ManagedBy,
		Auto: func() bool { return st.Update().Auto },
		Restart: func(path string) {
			select {
			case restartTo <- path:
			default:
			}
			stop()
		},
	})
	go updater.Run(ctx)
	notes := notify.New(ctx, st, sec, cfg.PublicURL, log)
	srv := gateway.New(gateway.Config{PublicURL: cfg.PublicURL, AltOrigins: altOrigins, TrustedProxies: proxies, Dev: cfg.Dev, Version: cfg.Version, DataDir: cfg.DataDir},
		gateway.Deps{DB: db, Auth: au, Access: acc, FS: fsys, Settings: st, Meta: metas, Signer: signer, Shares: share.New(db),
			Tasks: tasks, Transfer: xfer, Search: idx, Secrets: sec, Log: log, Static: static, Updater: updater, Notify: notes})
	go srv.Trash.Run(ctx)
	go srv.Versions.Run(ctx)
	defer srv.Traffic.Flush() // 比关数据库早
	go srv.Activity.Run(ctx)
	go srv.WatchStorages(ctx)
	go srv.Schedule.Run(ctx)
	tc := st.Tasks()
	xfer.Register(tasks, tc.TransferWorkers)
	xfer.RegisterDecompress(tasks, tc.DecompressWorkers)
	xfer.RegisterOffline(tasks, tc.OfflineWorkers, srv.OfflineTool)
	idx.Register(tasks)
	gateway.OnTasksChanged = func(t settings.Tasks) {
		tasks.SetWorkers(transfer.KindCopy, t.TransferWorkers)
		tasks.SetWorkers(transfer.KindMove, t.TransferWorkers)
		tasks.SetWorkers(transfer.KindDecompress, t.DecompressWorkers)
		tasks.SetWorkers(transfer.KindOffline, t.OfflineWorkers)
	}

	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	if au.NeedsSetup() {
		tok := au.NewSetupToken()
		fmt.Fprintf(os.Stderr, "\n  还没有管理员账号。打开网页，用下面的令牌创建管理员（只能用一次，重启后失效）：\n\n    初始化令牌：%s\n\n", tok)
	}
	// 能走到这里说明这个版本起得来：上一次切换算成功，升级前的快照只是留着备用。
	update.MarkHealthy(cfg.DataDir)
	store.ClearPending(dbPath(cfg.DataDir))
	log.Info("已启动", "addr", ln.Addr().String(), "version", cfg.Version, "dev", cfg.Dev)
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("正在退出")
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}
	select {
	case path := <-restartTo:
		log.Info("新版本就位，切换过去")
		srv.Traffic.Flush()
		ro.Close()
		db.Close()
		if err := update.MarkPending(cfg.DataDir); err != nil {
			return err
		}
		// 成功时不返回：进程原地换成新版本。
		err := update.Exec(path)
		update.Discard(cfg.DataDir)
		return fmt.Errorf("切换到新版本失败：%v", err)
	default:
	}
	return nil
}

// loopbackOnly 确保开发模式只在回环地址上监听。
func loopbackOnly(listen string) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if host == "localhost" {
		return nil
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return errors.New("开发模式只能监听回环地址（127.0.0.1 或 ::1）")
	}
	return nil
}

func parsePrefixes(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			a, err := netip.ParseAddr(part)
			if err != nil {
				return nil, fmt.Errorf("可信代理地址不对：%s", part)
			}
			part = a.String() + "/" + fmt.Sprint(a.BitLen())
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("可信代理地址段不对：%s", part)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}
