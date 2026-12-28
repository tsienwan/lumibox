# Lumibox

[English](README.md) | **简体中文**

**自托管的文件之家。** Lumibox 把本地目录、对象存储和各家网盘挂到同一棵目录树下，在一个地方浏览、预览、分享和搬运所有文件；还可以在任意存储上加一层兼容 rclone 的加密。

![深色主题下的文件列表](docs/images/screenshots/zh-CN/files-dark.jpg)

名字来自 lumi（光）和 box（盒子）：一只发光的盒子。

当前版本为 **v0.8.0**，详见[变更记录](CHANGELOG.md)。项目还很年轻，在通过外部安全审查之前，请放在 HTTPS 后面使用，并定期备份数据目录。

## 0.8 版新功能

**离线下载可以暂停，稍后接着下。** 打开“任务”，在排队或下载中的任务旁点“暂停下载”。暂停后会让出下载名额，重启 Lumibox 也会保持暂停。点“继续下载”就能重新排队。文件开始存入网盘后，任务就不能再暂停了。

[HTTP 接口](docs/api.md) 也支持暂停和继续。使用 aria2、qBittorrent 或 Transmission 时，Lumibox 会接着执行原任务。内置 HTTP 下载会先核对已下载的部分和来源，再尝试续传。

**删除已结束的任务记录**不会删除已存入网盘的文件。如果还有临时文件，Lumibox 会在清理前提醒你。“清空已结束”会保留已暂停的任务。

## 功能

| 方面 | 能做什么 |
| --- | --- |
| 存储 | 本地目录；S3 兼容对象存储，以及 Amazon S3、Cloudflare R2、Backblaze B2、Wasabi、DigitalOcean Spaces、MinIO、阿里云 OSS、腾讯云 COS、七牛云 Kodo、华为云 OBS 的预设；WebDAV、SFTP、FTP、SMB；OneDrive（含世纪互联和 SharePoint）、Google Drive、Dropbox、阿里云盘开放平台、百度网盘、夸克网盘、115、123 云盘、天翼云盘、另一台 OpenList / AList；别名（把几个目录合成一个）。凭据加密保存，保存后不再显示。每个存储可以设自己的图标和颜色、单独的出口代理（http、https、socks5，可以带用户名和密码），可以在存储页显示空间和每月操作次数的用量和额度；夸克网盘（Cookie 方式）在后台保活，失效时提醒管理员 |
| 加密存储 | 套在任意存储上的加密层，兼容 rclone crypt（rclone 能直接读写同一个目录）。文件名和内容在服务器上加密后才写进网盘；新建加密存储时自动生成随机盐，表单上可以一键生成随机长口令。装密文的目录默认不在文件列表里出现；可以设空闲自动锁定，锁上后要用登录密码、动态码或 Passkey 在网页上解锁 |
| 在线预览 | 视频（HLS、字幕、续播、清晰度切换、双击快进快退、加载速度和缓冲显示、详细统计信息、外部播放器；阿里云盘、夸克、115、百度网盘的转码画质）、音频（歌词、封面，关掉预览、换页面接着放）、图片（含 HEIC，列表和网格里显示缩略图；可以看拍摄时间、相机、坐标等信息）、按月份看照片（带时间轴，连同子目录）、电子书和漫画（EPUB、CBZ、CBR）、PDF、Word / Excel、Markdown、代码、文本（自动识别编码，可在线编辑）、压缩包浏览（zip、7z、rar、tar）。视频、长音频、PDF、书和漫画记住看到哪里。加密的文件照样预览，加密的视频也能拖动进度条 |
| 文件管理 | 快速跳转（`Ctrl+K`，直接到目录、文件、页面或设置）、收藏、最近（接着看到一半的、最近打开和新增的）、列表和网格视图、只用键盘操作、全选、右键菜单和详情、拖拽上传文件夹、分片断点续传、跨存储复制和移动（后台任务；剪切或复制后粘贴，也可以拖到文件夹或路径上）、批量重命名、回收站（网盘自带的用网盘的；本地目录、SFTP、FTP、SMB、WebDAV 由 Lumibox 放，默认 30 天后清理；对象存储可以打开）、历史版本（覆盖文件时留下旧的那份，默认 10 份、30 天）、占用分析、找重复文件、解压、压缩成 zip 存进网盘、搜索（中文按子串匹配，按类型、大小、时间、目录筛选）、离线下载（aria2、qBittorrent、Transmission、内置下载） |
| 分享 | 密码、有效期、访问次数上限、是否允许下载和预览；访问记录（什么时候有人打开、下了哪个文件）、二维码；收文件链接：别人不用账号就能往指定目录里上传，看不到里面有什么，可以限制大小、数量和类型 |
| 权限 | 用户和组、按路径的授权规则（取最长前缀，拒绝优先）、存储可以只给指定的组用、目录密码、隐藏规则、说明文件（逐字段继承；在 Lumibox 里给目录改名、移动时跟着走，在网盘自己的客户端里改的跟不上）、访客 |
| 登录 | 两步验证（动态码、恢复码）、Passkey、OIDC 单点登录；登录有效期可以设定，不勾“保持登录”时关掉浏览器就退出；登录凭据定期自动更换；能看到和退出每台登录设备；敏感操作要再验证身份。WebDAV 只能用应用密码、只能走 HTTPS，不会绕过两步验证 |
| 接入 AI 和其他应用 | 内置 MCP 服务和 HTTP 接口：用单独的 API 令牌让 AI 客户端、脚本和其他应用浏览、搜索、读写、整理文件，管理分享和任务。令牌和应用密码可以限定只能访问几个目录（可以在目录树上点选）、只读、有效期 |
| 下载 | 签名链接（独立密钥、默认会过期、可以一次作废）、302 跳转和服务器代理、WebDAV 服务；文件夹或多个文件打包成 zip 下载；校验值（SHA-256、MD5）、复制 curl、wget、aria2c 的下载命令；从网盘取大文件时几个连接同时取，断了从断开处接着取 |
| 运维 | 备份和还原（凭据用备份口令重新加密，换机器也能还原）、定时任务（存储之间单向同步，可以排除、预演，删得太多时先等确认；备份到某个存储并只留最近几份、重建索引）、验签后自我升级（自动或手动）、操作记录（谁在什么时候从网页、API 令牌、AI 客户端或 WebDAV 做了什么，可以筛选，保留多久可以设）、通知（存储连不上和恢复、任务失败、离线下载完成、有人用链接传来了文件、有人连着猜密码；发到 Webhook、Telegram、飞书、邮件，或者直接推送到手机和电脑的浏览器）、限速（下载、上传、后台任务分别设，可以分时段）、流量统计和每月额度、自定义站点名和标志、自定义样式、网页文件在构建时就压好（HTTPS 上用 Brotli，其余用 gzip）、深色和浅色主题、简体中文和英文；手机上是单独的布局（底部标签栏、两列网格），可以装到主屏幕，安卓上能从系统的“分享”菜单直接存进来 |

## 截图

截图来自演示实例。

| **右键菜单** | **详情** |
| --- | --- |
| ![存储上的右键菜单](docs/images/screenshots/zh-CN/context-menu.jpg) | ![加密存储的详情](docs/images/screenshots/zh-CN/details.jpg) |
| **存储** | **添加存储：按类型分组** |
| ![存储列表](docs/images/screenshots/zh-CN/storages.jpg) | ![按类别分组的存储类型](docs/images/screenshots/zh-CN/storage-types.jpg) |
| **按月份看照片** | **快速跳转** |
| ![照片视图，按拍摄月份分组](docs/images/screenshots/zh-CN/photos-by-month.jpg) | ![按 Ctrl+K 打开的快速跳转](docs/images/screenshots/zh-CN/quick-jump.jpg) |
| **网格视图：图片缩略图** | **播放加密存储里的视频** |
| ![浅色主题下的网格视图](docs/images/screenshots/zh-CN/grid-light.jpg) | ![播放加密保存的视频](docs/images/screenshots/zh-CN/encrypted-video.jpg) |
| **离线下载** | **下载任务管理** |
| ![添加离线下载链接](docs/images/screenshots/zh-CN/offline.jpg) | ![暂停、继续或重试下载，删除已结束的任务记录](docs/images/screenshots/zh-CN/tasks.jpg) |

<p align="center"><img src="docs/images/screenshots/zh-CN/mobile.jpg" alt="手机上的 Lumibox" width="300"></p>

## 快速开始（Docker）

Lumibox 在 GitHub Container Registry 提供 linux/amd64 和 linux/arm64 镜像。想手动控制升级，可以固定使用已发布的版本，标签格式如 `ghcr.io/tsienwan/lumibox:0.8.0`。`0` 和 `latest` 两个标签会跟随最新发布版本。

```bash
mkdir -p ~/lumibox && cd ~/lumibox
curl -fsSLO https://raw.githubusercontent.com/tsienwan/lumibox/main/docker-compose.yml
docker compose up -d
docker compose logs lumibox
```

日志里会打印一次性的初始化令牌（`初始化令牌：` 开头的那一行）。打开网页，填入令牌创建管理员。令牌只能用一次，服务重启后失效，重启一下就会打印新的。然后在“存储”里添加存储。从 Hostower 应用市场安装的，上手指南里会直接显示令牌。

- 这份 compose 文件把数据放在 `lumibox-data` 卷里，只监听 `127.0.0.1:8650`。服务器在远端时，先开一条 SSH 隧道：`ssh -L 8650:127.0.0.1:8650 user@your-server`。
- 要访问宿主机上的目录，把它挂进容器（例如 `/srv/files:/mnt/files`），再在“存储”里添加“本地目录”，目录填 `/mnt/files`。也可以填它下面还不存在的一级，例如 `/mnt/files/电影`，确认之后 Lumibox 会建好；没挂进来的位置不建，那里的数据重建容器就没了。
- 镜像里只有静态链接的程序（没有 shell），以 uid 65532 运行，数据放在 `/data`，带健康检查（`lumibox healthcheck`）。

### 用 HTTPS 访问

在 Lumibox 前面放一个提供 TLS 的反向代理，把 compose 文件里的 `LUMIBOX_PUBLIC_URL` 改成对外的地址（例如 `https://files.example.com`），再运行一次 `docker compose up -d`。用 Caddy 的话，整个站点配置就是：

```
files.example.com {
    reverse_proxy 127.0.0.1:8650
}
```

前面有反向代理，就要把它的地址填进 `LUMIBOX_TRUSTED_PROXIES`，再运行一次 `docker compose up -d`（直接运行程序的，重启程序）。不填的话，Lumibox 只看得到代理的地址，所有人会被当成同一个来源：有人连着输错 5 次密码，谁都要等 5 分钟才能登录，操作记录里也分不出是谁。填的是 Lumibox 看到的代理地址：

| 代理在哪里 | 填什么 |
| --- | --- |
| Lumibox 在 Docker 里（用上面的 compose 文件），代理装在宿主机上 | Docker 网桥的地址，例如 `192.0.2.1`。用 `docker network inspect lumibox_default -f '{{range .IPAM.Config}}{{.Gateway}}{{end}}'` 查 |
| 代理在另一个容器里 | 代理容器在共用网络里的地址，例如 `192.0.2.10`。在代理的 compose 文件里用 `ipv4_address` 给它固定一个，免得重建后变了。不要填整个网段：有些环境里访客看起来也是从网桥地址来的，填了网段，谁都能伪造来源，绕过输错密码的限制 |
| 代理和 Lumibox 都直接装在同一台机器上 | `127.0.0.1`（代理用 IPv6 连过来时是 `::1`） |

`lumibox_default` 是 compose 给这个目录建的网络，名字不一样时用 `docker network ls` 看。没填或填错时，日志里和管理员的“设置”页顶上会写出 Lumibox 实际看到的地址，照着填就行。只填自己的反向代理：单纯转发端口、不处理 HTTP 的程序不要填，不然谁都能伪造来源，绕过输错密码的限制。

WebDAV 和 API 令牌（MCP、HTTP 接口）只能通过 HTTPS 使用：不然应用密码、令牌和文件内容都在明文里传，路上谁都能看到、能改。明文 HTTP 上的请求会被拒绝，只有在本机上直接连 Lumibox 的程序例外。反向代理要用 `X-Forwarded-Proto` 告诉 Lumibox 客户端用的是 https（Caddy 默认就会带；nginx 要加 `proxy_set_header X-Forwarded-Proto $scheme;`）。

### 备份

备份整个数据目录：里面有数据库，以及能解开所有凭据的主密钥。想把主密钥和数据分开保管，就自己生成（`openssl rand -base64 32 > master.key`），让 uid 65532 能读，作为 secret 挂进去并设置 `LUMIBOX_MASTER_KEY_FILE`（见 `docker-compose.yml` 里的注释）。“设置 → 备份与还原”会把所有内容导出，凭据用备份口令重新加密，换一台机器也能还原。

忘了密码：`docker compose exec -T lumibox lumibox admin reset-password <用户名>`，从标准输入读新密码。

## 直接运行程序

从[发布页](https://github.com/tsienwan/lumibox/releases)下载本平台的 `lumibox_<系统>_<架构>`（Linux 和 macOS 有 amd64、arm64，Windows 有 amd64），然后：

```bash
chmod +x lumibox_linux_amd64
./lumibox_linux_amd64 -listen 127.0.0.1:8650 -data ./data
```

| 参数 | 环境变量 | 说明 |
| --- | --- | --- |
| `-listen` | `LUMIBOX_LISTEN` | 监听地址，默认 `127.0.0.1:8650` |
| `-data` | `LUMIBOX_DATA` | 数据目录，默认 `data` |
| `-public-url` | `LUMIBOX_PUBLIC_URL` | 对外地址，例如 `https://files.example.com`，用于来源校验和安全 Cookie |
| `-alt-urls` | `LUMIBOX_ALT_URLS` | 备用地址：也能打开本站的其他地址（比如经另一台机器中转的 `https://cn.files.example.com`），空格或逗号分隔，最多 10 个。必须是 https，并且是对外地址的域名或它的子域名，所以 Passkey 在这些地址上照样能用。用了单点登录的话，要在身份提供方那里把每个地址的回调地址都加上；复制出来的分享链接用的是你当时所在的地址 |
| `-trusted-proxies` | `LUMIBOX_TRUSTED_PROXIES` | 信任的反向代理地址或网段，逗号分隔；只采信它们的 `X-Forwarded-For`。前面有反向代理就要填，见[用 HTTPS 访问](#用-https-访问) |
| | `LUMIBOX_MANAGED_BY` | 管理这个实例的部署工具（Hostower 装的是 `hostower`）。设了以后 Lumibox 只检查新版本，升级交给部署工具 |
| | `LUMIBOX_MASTER_KEY_FILE` | 凭据库主密钥文件。不设置时自动生成在数据目录里，建议移到别处 |
| | `GOMEMLIMIT` | 内存用到多少时开始抓紧回收，例如 `900MiB`。不设置时是容器内存限额（没有限额时是机器内存）的四分之三 |

发布页上的 `SHA256SUMS` 列出了每个文件的校验值。忘了密码：`lumibox admin -data ./data reset-password <用户名>`。

## 升级

“设置 → 更新”显示当前版本和发布页上的最新版本，有“检查更新”按钮，并且可以选择升级方式：

- **手动升级**（默认）：每 6 小时检查一次，有新版本只在这里提示，管理员点“立即升级”才开始。
- **自动升级**：每 6 小时检查一次，有新版本就自动升级。

升级时下载发布页上本平台的程序和它的签名（`.sig`），用构建时编译进来的发布公钥校验签名，再确认程序自己报告的版本就是发布页上的版本，都通过后才放进数据目录的 `update/` 下，优雅停下服务、原地切换过去。原来的程序文件不会被改动：以后每次启动时，原来的程序会重新校验新版本再接力过去，所以容器重建后仍然是升级过的版本。如果新版本没能启动，下次启动时会丢掉它、继续用原来的版本。数据目录要允许执行程序（不能用 `noexec` 挂载）。

新版本要改数据库结构时，会先把数据库原样存一份到数据目录的 `snapshots/` 里（留最近 3 份，换镜像升级也一样），存不下就不升级。如果新版本改了结构却没能启动成功，退回旧版本（v0.2.0 或更新）时会自动换回这份快照，没启动起来的那份改名成 `lumibox.db.failed-…` 留着。新版本已经正常运行过之后再退回旧版本，不会自动恢复，因为快照里没有之后的改动：想退回去就停掉服务，删掉 `lumibox.db`、`lumibox.db-wal`、`lumibox.db-shm`（先另存一份），把 `snapshots/` 里升级前的那份复制成 `lumibox.db` 再启动。

只有官方发布的构建能自我升级（Linux 和 macOS）。自己编译的版本、开发版和 Windows 版能检查更新，但要手动替换。升级后，已经打开的页面请强制刷新（`Ctrl+F5`）。

## 接入 AI 客户端和其他应用（MCP、HTTP 接口）

在“设置 → 应用接入”里给每个应用新建一个令牌，可以限定只能访问一个或几个目录、只读和有效期；建好以后随时能改这些（令牌不变，不用在应用里重新填），也能随时吊销。令牌的权限不会超过创建它的用户；账号、密码、两步验证、用户和存储管理只能在网页上操作，令牌碰不到。为了不让令牌和文件内容在路上被人截获或篡改，令牌只能通过 HTTPS 使用（见上面的“用 HTTPS 访问”），明文连接上的请求会被拒绝；只有在本机上直接连 Lumibox 的程序例外。

同一个令牌有两种用法：

- **MCP**：Lumibox 自带一个 MCP 服务（Streamable HTTP），地址是 `https://你的地址/mcp`。
- **HTTP 接口**：每个请求带上 `Authorization: Bearer lbx_…`，就能调用文件、上传下载、搜索、分享、任务、离线下载等接口，适合脚本、自动化工具和别的应用。能调用哪些接口见 [docs/api.md](docs/api.md)。

```sh
curl -H "Authorization: Bearer lbx_…" "https://files.example.com/api/v1/fs/list?path=/"
```

MCP 客户端的配置：

```json
{
  "mcpServers": {
    "lumibox": {
      "type": "http",
      "url": "https://files.example.com/mcp",
      "headers": { "Authorization": "Bearer lbx_…" }
    }
  }
}
```

提供的工具：浏览、查看信息、搜索、读取文件（1 MiB 以内）、获取下载链接；新建目录、写入文件（32 MiB 以内）、重命名、复制、移动、删除、离线下载；管理分享和任务。管理员在令牌上勾选“允许修改设置”后，还可以读写站点、访客、链接、任务和搜索相关的设置，启用或停用存储，重建搜索索引、作废全部签名链接。任何工具都碰不到凭据，普通用户的令牌不能访问设了访问密码的目录。

## 文档

| 文档 | 内容 |
| --- | --- |
| [docs/api.md](docs/api.md) | HTTP 接口 |
| [docs/design.md](docs/design.md) | 设计：存储驱动、下载和签名链接、加密、权限、任务、预览，以及有限制的地方 |
| [CHANGELOG.md](CHANGELOG.md) | 变更记录 |
| [SECURITY.md](SECURITY.md) | 如何私下报告安全问题 |
| [AGENTS.md](AGENTS.md) | 项目规则，人和 AI 编码助手都要遵守 |

## 开发

```bash
cd web && npm ci && npm run build && cd ..   # 构建前端（会编译进程序）
go run ./cmd/lumibox -dev                    # 开发模式，只能监听本机
go test ./...
go run ./tools/hygiene                       # 仓库卫生：密钥、非保留 IP、非示例域名
go run ./tools/i18n                          # 漏译检查
node tools/release/check.mjs                 # 核对版本与变更记录
cd web && npm run dev                        # 前端热更新
```

用 `git config core.hooksPath .githooks` 打开提交前检查。构建只需要 Go 和 Node，`CGO_ENABLED=0` 可以构建。项目规则（安全约束、兼容、仓库卫生、多语言、版本）写在 [AGENTS.md](AGENTS.md)；`CLAUDE.md` 给 Claude Code 引入同一份规则。

发布时推一个 `vX.Y.Z` 标签：[发布流程](.github/workflows/release.yml)会构建各平台程序、用发布私钥签名、连同 `SHA256SUMS` 发布，并推送多架构镜像。

## 已知限制

- 网盘驱动（OneDrive、Google Drive、Dropbox、阿里云盘、百度、夸克、115、123 云盘、天翼云盘）只对模拟服务器测试过，没有对真实账号验证。
- WebDAV 锁存在内存里，重启后会丢。
- 暂停或重启后，如果来源支持分段读取、文件没有变化，内置 HTTP 下载可以从已核验的断点继续。缺少可用断点或无法确认文件版本时，会从头下载。
- 有密码的压缩包不能在线浏览和解压；PPT 只能下载。
- 服务端只输出中文原文，界面在显示时翻译。

## 许可证

[AGPL-3.0-only](LICENSE)。功能参照 [OpenList](https://github.com/OpenListTeam/OpenList)，与它没有隶属关系。

界面里各存储服务的图标只用来标明是哪家服务，商标归各自所有者：都按同一规格重新制作成 SVG，依据是 [Simple Icons](https://simpleicons.org)（CC0）、各家发布的矢量标志（包括 AWS Architecture Icons 和 Wikimedia Commons 上的官方标志），没有公开矢量图的照官方应用图标重画。
