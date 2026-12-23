// Command lumibox 是 Lumibox 的命令行入口。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tsienwan/lumibox/internal/app"
	"github.com/tsienwan/lumibox/internal/auth"
	"github.com/tsienwan/lumibox/internal/update"
	"github.com/tsienwan/lumibox/web"
)

// version 只在构建时用 -ldflags "-X main.version=…" 注入。
var version = "dev"

// updateRepo（owner/name，为空时用 tsienwan/lumibox）和 updateKey（base64 的发布公钥）也在发布构建时注入：
// -ldflags "-X main.updateRepo=… -X main.updateKey=…"。没有公钥的构建只能检查更新，不能升级。
var (
	updateRepo string
	updateKey  string
)

func main() {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		switch os.Args[1] {
		case "serve":
			os.Args = append(os.Args[:1], os.Args[2:]...)
		case "admin":
			os.Exit(admin(os.Args[2:]))
		case "version":
			fmt.Println(version)
			return
		case "healthcheck":
			os.Exit(healthcheck())
		default:
			fmt.Fprintf(os.Stderr, "不认识的命令：%s\n\n用法：\n  lumibox [serve] [参数]\n  lumibox admin reset-password <用户名>\n  lumibox healthcheck\n  lumibox version\n", os.Args[1])
			os.Exit(2)
		}
	}
	var cfg app.Config
	flag.StringVar(&cfg.Listen, "listen", envOr("LUMIBOX_LISTEN", "127.0.0.1:8650"), "监听地址")
	flag.StringVar(&cfg.DataDir, "data", envOr("LUMIBOX_DATA", "data"), "数据目录")
	flag.StringVar(&cfg.PublicURL, "public-url", os.Getenv("LUMIBOX_PUBLIC_URL"), "对外访问的地址，例如 https://files.example.com")
	flag.StringVar(&cfg.AltURLs, "alt-urls", os.Getenv("LUMIBOX_ALT_URLS"), "备用地址（也能打开本站的其他地址），空格或逗号分隔，必须是对外地址的域名或它的子域名，例如 https://cn.files.example.com")
	flag.StringVar(&cfg.TrustedProxies, "trusted-proxies", os.Getenv("LUMIBOX_TRUSTED_PROXIES"), "可信的反向代理地址或地址段，逗号分隔；前面有反向代理就要填，不然所有人会被当成同一个来源")
	flag.BoolVar(&cfg.Dev, "dev", false, "开发模式（只能监听回环地址）")
	flag.Parse()
	cfg.MasterKeyFile = os.Getenv("LUMIBOX_MASTER_KEY_FILE")
	cfg.Version = version
	cfg.UpdateRepo, cfg.UpdateKey, cfg.UpdateAPI = updateRepo, updateKey, os.Getenv("LUMIBOX_UPDATE_API")
	cfg.ManagedBy = os.Getenv("LUMIBOX_MANAGED_BY")
	handoff(cfg)
	if err := app.Run(cfg, web.FS()); err != nil {
		fmt.Fprintln(os.Stderr, "lumibox:", err)
		os.Exit(1)
	}
}

// handoff：数据目录里如果有一份验过签、比自己新的版本，就接力过去，这样容器重启后跑的仍然是升级过的版本。
// 上一次切换没有成功启动（标记还在）时丢掉新版本，继续用自己（回滚）。开发模式不接力。
func handoff(cfg app.Config) {
	if cfg.Dev || os.Getenv(update.HandoffEnv) != "" {
		return
	}
	// 由部署工具管理时只跑镜像里的这一版；以前自己下载的版本丢掉，免得和部署工具记的版本对不上。
	if strings.TrimSpace(cfg.ManagedBy) != "" {
		update.Discard(cfg.DataDir)
		return
	}
	path, v, ok := update.Staged(cfg.DataDir, version, updateKey)
	if !ok {
		return
	}
	fmt.Fprintf(os.Stderr, "lumibox: 切换到数据目录里的新版本 %s\n", v)
	if err := update.MarkPending(cfg.DataDir); err == nil {
		err = update.Exec(path)
		fmt.Fprintln(os.Stderr, "lumibox: 切换失败，继续运行当前版本：", err)
	}
	update.Discard(cfg.DataDir)
}

// healthcheck 请求本机的 /healthz，给容器的健康检查用（镜像里没有 shell 和 curl）。
// 监听在 0.0.0.0 或 [::] 上时改连回环地址。
func healthcheck() int {
	host, port, err := net.SplitHostPort(envOr("LUMIBOX_LISTEN", "127.0.0.1:8650"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "监听地址不对：", err)
		return 1
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "状态码", resp.StatusCode)
		return 1
	}
	return 0
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func admin(args []string) int {
	fs := flag.NewFlagSet("admin", flag.ExitOnError)
	data := fs.String("data", envOr("LUMIBOX_DATA", "data"), "数据目录")
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) != 2 || rest[0] != "reset-password" {
		fmt.Fprintln(os.Stderr, "用法：lumibox admin [-data 目录] reset-password <用户名>\n新密码从标准输入读取一行（不接受命令行参数，避免进 shell 历史）。")
		return 2
	}
	db, err := app.OpenDB(*data)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	fmt.Fprint(os.Stderr, "新密码：")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	pwd := strings.TrimRight(line, "\r\n")
	if err := auth.New(db).SetPassword(rest[1], pwd); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "已重设密码，这个用户的所有登录都已失效。")
	return 0
}
