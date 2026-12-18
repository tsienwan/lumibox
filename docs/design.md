# Lumibox 设计方案

Lumibox（lumi“光”+ box“盒子”，发光的盒子）是一个自托管的网盘和文件列表程序：把本地磁盘、对象存储、WebDAV 和各家网盘挂到同一棵目录树下，统一浏览、预览、分享和搬运，并且可以在任意存储上套一层加密。

功能参照 OpenList（调研见 [research.md](research.md)），界面和代码风格参照 Hostower。许可证 AGPL-3.0。

> 本文描述 Lumibox 的设计。和设计不一样、或者有限制的地方，见最后一节“实现状态”。

---

## 1. 原则

1. **默认按公网设防。** 所有接口走同一套中间件（来源校验、会话、请求体上限、可信代理）；远端内容（文件名、文本、readme）一律按纯文本渲染，HTML 预览放进 sandbox。
2. **凭据只出现引用。** 网盘 token、AK/SK、加密口令都放进加密的凭据库；配置、日志、接口响应里只有 `ref:<名称>`，读出来用完即弃。
3. **一个判定函数。** “谁能对哪个路径做什么”只由 `access.Decide` 回答。浏览、下载、WebDAV、分享、搜索结果都调用它，不允许有第二套规则。
4. **没有全局变量。** 存储表、缓存、任务管理器都是显式注入的服务对象，便于测试，也避免初始化顺序问题。
5. **单文件部署。** Go 单个二进制（`CGO_ENABLED=0`），前端用 `embed` 打包进去；数据库是内置的 SQLite。
6. **外观只有一套。** 登录页、文件页、管理页、分享页共用同一个 HTML 外壳和同一份设计变量，自定义样式在任何入口都生效。

---

## 2. 技术选型

| 部分 | 选择 | 理由 |
| --- | --- | --- |
| 后端语言 | Go（与 Hostower 同版本） | 单文件、跨平台、流式 IO 方便 |
| HTTP | 标准库 `net/http`（1.22 起的路由） | 和 Hostower 一样，不引入 Web 框架 |
| 数据库 | `modernc.org/sqlite`（纯 Go，带 FTS5） | 不需要 CGO；FTS5 正好用于搜索 |
| 密码学 | `golang.org/x/crypto`（argon2id、nacl/secretbox、scrypt） | 密码哈希和兼容 rclone 的加密层都需要它 |
| S3 | `github.com/minio/minio-go/v7` | 兼容各家 S3 的细节（路径风格、签名 v2/v4、分片）很多，自己写签名风险大；备选是自己写 SigV4，少一个依赖 |
| WebDAV 服务端 | `golang.org/x/net/webdav` | 成熟；锁改成存在数据库里 |
| SFTP 客户端 | `github.com/pkg/sftp` | Hostower 已在用 |
| Passkey / OIDC | `go-webauthn/webauthn`、`coreos/go-oidc` + `x/oauth2` | Hostower 已在用 |
| 前端 | React 19 + TypeScript + Vite + react-router 7 | 和 Hostower 一致 |
| 图标与字体 | lucide-react；Inter、Geist Mono、Noto Sans SC（`@fontsource-variable`） | 和 Hostower 一致，全部自托管 |
| 长列表 | `@tanstack/react-virtual` | 万级目录也不卡 |
| 视频 | artplayer + hls.js（按需加载） | 字幕、记忆进度、画中画都现成 |
| PDF | pdfjs-dist | Hostower 已在用 |
| Markdown | react-markdown + remark-gfm；代码高亮按需加载语言 | 不进首屏 |
| 文本编辑 | CodeMirror 6 | 比 Monaco 小一个数量级；Monaco 的功能对网盘来说过剩 |
| Office | docx-preview、exceljs 自托管打包；PPT 可选接 Collabora / OnlyOffice | 不依赖第三方 CDN |
| HEIC | libheif-js（wasm，按需加载） | 浏览器原生不支持 HEIC |

**不做**的东西：OpenList 近期塞进核心的媒体库、服务器自己转码、Emby 兼容，它们和网盘核心无关。网盘自带的转码清晰度可以播放（见“实现状态”）；给 AI 客户端用的 MCP 服务是单独的入口（同上）。

---

## 3. 模块划分

```
cmd/lumibox/                 命令行入口：serve、admin（重置密码等）、crypt（离线加解密）、backup
internal/
  app/                    组装各服务（依赖注入的唯一位置）
  config/                 启动参数和环境变量（只管监听地址、数据目录这类“启动前就要知道的”）
  store/                  SQLite 连接、只追加的迁移
  secrets/                加密的凭据库（信封加密，主密钥不进数据库）
  settings/               强类型设置：每个模块一个结构体，带版本号
  auth/                   密码（argon2id）、会话、TOTP、恢复码、Passkey、OIDC、应用密码
  access/                 授权规则和唯一的判定函数 Decide
  meta/                   路径元信息：访问控制（密码、隐藏）与展示信息（readme、header）分开存，逐级合并
  vfs/                    挂载树（前缀树）、路径解析、虚拟目录、列表合并
  driver/                 驱动接口、注册表、配置 schema
  drivers/                local、s3、webdav、sftp、ftp、smb、crypt、alias……以及以后的网盘
  cache/                  目录缓存、链接缓存、singleflight
  link/                   签名、302 与代理的决策、Range 服务、限速
  task/                   任务队列（持久化、重试、取消、进度）
  transfer/               跨存储复制和移动、上传任务、解压任务
  offline/                离线下载工具（aria2、qBittorrent、Transmission、HTTP）
  search/                 FTS5 索引
  share/                  分享
  dav/                    WebDAV 服务
  preview/                缩略图、压缩包列目录、文本编码检测
  backup/                 备份与还原
  gateway/                HTTP 路由、中间件、静态资源
  i18n/                   服务端文案
web/                      前端
tools/                    hygiene（仓库卫生检查）、i18n（漏译检查）
```

调用方向只有一条：`gateway → (access, vfs, task, share…) → vfs → driver`。驱动不 import 任何上层包；组合驱动（crypt、alias）要访问别的存储时，通过注入的 `Resolver` 接口访问。

---

## 4. 存储驱动接口

### 4.1 接口

```go
package driver

// Driver 是所有驱动必须实现的最小接口：能列目录、能读文件。
type Driver interface {
	Init(ctx context.Context, env Env) error // 读取配置、登录、校验
	Close() error
	List(ctx context.Context, dir Ref) ([]Entry, error)
	Open(ctx context.Context, file Ref, opt OpenOptions) (*Link, error)
}

// Ref 是驱动内部的定位：路径总是有；按 ID 定位的网盘额外带 ID。
type Ref struct {
	Path string
	ID   string
}

type Entry struct {
	Name    string
	Size    int64
	ModTime time.Time
	IsDir   bool
	ID      string            // 按 ID 定位的网盘用
	Hashes  map[string]string // "md5"/"sha1"/"sha256"/驱动私有
	Thumb   string            // 缩略图直链（可选）
}

// Link 二选一：给外部可直接访问的 URL（可 302），或给一个 RangeReader（只能代理）。
type Link struct {
	URL     string
	Header  http.Header   // 访问 URL 时要带的头（代理时用）
	Expires time.Time     // URL 的有效期，决定链接缓存多久
	Reader  RangeReader   // 本地流；与 URL 至少有一个
	Size    int64
	Closer  io.Closer     // 释放底层连接
}

type RangeReader interface {
	ReadRange(ctx context.Context, off, length int64) (io.ReadCloser, error)
}
```

可选能力是一组小接口，用类型断言探测：

```go
type Stater    interface{ Stat(ctx, Ref) (Entry, error) }          // 不列父目录直接取单个对象
type Mkdirer   interface{ Mkdir(ctx, parent Ref, name string) (Entry, error) }
type Renamer   interface{ Rename(ctx, obj Ref, newName string) (Entry, error) }
type Mover     interface{ Move(ctx, obj, dstDir Ref) (Entry, error) }    // 同一存储内
type Copier    interface{ Copy(ctx, obj, dstDir Ref) (Entry, error) }    // 同一存储内
type Remover   interface{ Remove(ctx, obj Ref) error }
type Putter    interface{ Put(ctx, dir Ref, up Upload) (Entry, error) }
type Spacer    interface{ Space(ctx) (used, total int64, err error) }
type Offliner  interface{ AddOffline(ctx, dir Ref, url string) (TaskHandle, error) } // 网盘自带的离线下载
type Archiver  interface{ ListArchive(...); ExtractArchive(...) }                  // 网盘自带的在线解压
```

约定：

- 写操作都返回新对象，缓存据此就地更新，不整个失效。
- 返回 `driver.ErrNotSupported` 表示“请上层兜底”：例如跨目录移动不支持时，上层改成“复制再删除”的任务。
- `Put` 必须做到四件事：响应 `ctx` 取消；通过 `up.Progress` 上报进度；读取时用 `up.Reader`（已经套好限速）；分片并发不超过 `env.Limits.UploadConcurrency`。

### 4.2 静态能力声明

```go
type Info struct {
	Slug        string   // 固定短名，如 "s3"、"onedrive"；存进数据库，永不改
	Name        string   // 显示名（走多语言）
	Category    Category // local / object / protocol / cloud / virtual
	Config      any      // 配置结构体的零值，用来生成表单
	ProxyOnly   bool     // Link 只给 Reader，不能 302
	NoCache     bool     // 目录不缓存（本地、加密层）
	LinkBinding Binding  // 直链绑定客户端 IP / UA，链接缓存要按它们细分
	IDBased     bool     // 按 ID 定位
}
```

上层只看这些声明来决策，**任何地方都不出现 `if slug == "xxx"`**。

### 4.3 配置与凭据

配置是一个带标签的结构体，管理页的表单由它生成：

```go
type S3Config struct {
	Endpoint  string `json:"endpoint"  label:"服务地址" help:"例如 https://s3.example.com" required:"true"`
	Region    string `json:"region"    label:"区域" default:"us-east-1"`
	Bucket    string `json:"bucket"    label:"存储桶" required:"true"`
	Prefix    string `json:"prefix"    label:"根目录"`
	AccessKey string `json:"access_key" label:"Access Key" secret:"true"`
	SecretKey string `json:"secret_key" label:"Secret Key" secret:"true"`
	PathStyle bool   `json:"path_style" label:"路径风格访问"`
	Presign   bool   `json:"presign"   label:"下载时跳转到预签名地址" default:"true"`
}
```

- 标了 `secret:"true"` 的字段不进配置表：保存时写进凭据库，配置里只留 `ref:storage/<存储编号>/<字段>`；接口返回时只给“已设置”或“未设置”。驱动在 `Init` 里调用 `env.Config(&cfg)` 时，凭据字段由运行环境从凭据库取出明文填进去，驱动只把它留在自己的内存里。
- 网盘刷新了 token 时，调用 `env.SaveSecret(ref, value)` 写回；写失败会重试，因为很多网盘的旧 token 一旦换新就失效。
- 配置表带 `schema_version`，配置结构变了用迁移升级，运行时代码只认识当前版本。

### 4.4 驱动的运行环境（Env）

```go
type Env interface {
	Config(dst any) error                           // 反序列化本存储的配置（凭据字段自动从凭据库取出）
	SaveSecret(field string, v string) error        // 写回刷新后的凭据
	HTTP() *http.Client                             // 带 SSRF 防护、超时、UA 的出站客户端
	Resolver() Resolver                             // 组合驱动访问别的存储（加密层、别名用）
	Logger() *slog.Logger                           // 自动带上存储编号；凭据不会出现在这里
	Limits() Limits
}
```

驱动 `Init` 的 panic 会被兜住，存储状态显示为“出错”并附上原因，不影响别的存储。

### 4.5 挂载树

- 存储挂在挂载路径上（例如 `/本地`、`/对象存储/备份`），挂载点存成一棵前缀树，按路径段查找，复杂度和存储数量无关。
- 没挂存储的中间层显示为虚拟目录。父路径也挂了存储时，两者的内容合并显示，同名时挂载点优先。
- 同一路径挂多个后端（OpenList 的 `.balance`）第一版不做。以后要做的话，会带健康检查，写操作固定走主后端。

### 4.6 缓存

- **目录缓存**：键是“存储编号 + 路径”。TTL 按存储设置，也可以按 glob 给某些路径单独设置。并发的同一请求用 singleflight 合并。
- **链接缓存**：有效期由驱动给出的 `Expires` 决定（提前一段时间过期）；`LinkBinding` 声明了绑定 IP 或 UA 的，缓存键会带上对应的值。只给 Reader 的链接不缓存。
- 写操作后就地更新对应目录的缓存。管理页可以对某个存储或某个目录手动刷新。

### 4.7 用量和额度

管理员可以给存储打开“在存储页显示用量”，并设上限（容量、每月 A 类和 B 类操作次数，都可以不设），存储页上用进度条对照显示，超过 75% 变黄、超过 90% 变红，并写出百分比。

- **用量从哪来**：驱动实现了 `UsageReporter` 的用它（目前是填了“用量查询令牌”的 Cloudflare R2：通过 Cloudflare 的 GraphQL 分析接口查整个账户的已用空间、对象数和本月 A 类、B 类操作次数，因为免费额度按账户计算）；否则用 `Spacer` 报告的已用空间和总容量（大多数网盘）；两样都没有的只显示设的上限。
- R2 的已用空间是每个存储桶最近一次统计的和，Cloudflare 大约每小时统计一次；操作次数从本月 1 日（UTC）算起。用量查询令牌只需要“帐户分析：读取”权限，和读写文件用的 S3 密钥分开。
- 查询服务商有成本，结果缓存 10 分钟；存储页上可以手动刷新。只有管理员能看。

### 4.8 出口代理

每个存储可以单独设一个出口代理（`http`、`https`、`socks5`、`socks5h`，比如 `socks5h://192.0.2.10:1080`），可以带用户名和密码，这个存储的出站请求全部经它发出：驱动的接口调用（`driver.Env.HTTP` 给的就是走代理的客户端）、服务器代取的下载（`HTTPRangeReader` 按文件所在的存储选客户端）和转码视频的播放列表与分片。网盘给的播放地址常常绑定取地址时的出口 IP，所以取地址和取分片必须走同一条路。

- 用途：服务器到某个网盘的线路不好（丢包、限速）时，让这个存储从线路更好的另一台机器出去，比如经内网隧道转到另一台服务器上的代理，或者直接用公网上带认证的代理。
- 账号密码当凭据对待：数据库的 `proxy` 只存协议、主机和端口，`proxy_user` 存用户名，密码放进凭据库（`storage/<编号>/proxy/password`）；接口只报告密码设了没有，编辑时留空表示不改，日志和错误信息里不出现。提交的地址里带了账号密码（`socks5h://用户名:密码@主机:端口`）时保存前拆出来。加载存储时才把三样拼成带认证的代理地址交给 HTTP 客户端：HTTP、HTTPS 代理用 `Proxy-Authorization`，SOCKS5 用用户名密码认证。`socks5` 和 `socks5h` 一样由代理解析域名。
- 视频代取经代理时看不到真正连到的地址，所以改为发请求前在本机解析目标主机，解析出本机、内网或保留地址就拒绝（开发模式不拦）；检查的是目标，代理本身在内网或公网都可以。
- 只对走 HTTP 的存储有用；SFTP、FTP、SMB 这类直接连接的协议不受影响，界面上只在对象存储和网盘的表单里显示。

---

## 5. 下载、302 和签名链接

### 5.1 路由

| 路由 | 作用 |
| --- | --- |
| `GET /d/<路径>` | 下载。驱动能给 URL、并且存储没有设置“强制代理”时，302 跳转；否则由服务器代理 |
| `GET /p/<路径>` | 强制代理（预览要读文本、或者客户端不跟随跳转时用） |
| `GET /s/<分享编号>/<路径>` | 分享内的下载，按分享的规则判定 |
| `POST /api/v1/fs/zip` → `GET /api/v1/fs/zip/{id}` | 把几项或整个目录打包成 zip 下载（见 5.4） |
| `GET /t/<路径>?v=<大小>-<修改时间>` | 图片的缩略图（见 5.5） |

鉴权二选一：**有效会话**，或者**有效签名**。两种情况都还要调用 `access.Decide` 判定读权限。签名不会绕过隐藏规则和授权规则。

### 5.2 签名

```
sig = base64url( HMAC-SHA256( key[kid], "v1\n" + 路径 + "\n" + 主体 + "\n" + 过期时间 ) )
URL = /d/<路径>?e=<过期时间>&k=<kid>&s=<sig>&u=<主体>
```

- 签名密钥独立存在凭据库里，**不是**任何人的登录令牌。带密钥编号 `kid`，可以轮换：新签名用新密钥，旧密钥保留到它签过的链接全部过期。
- 主体是用户编号或分享编号。删除用户、关闭分享，对应的链接立刻失效。
- 默认有效期 4 小时，可调。需要长期有效的外链（比如给播放器的 `.strm`），由管理员显式生成。
- 校验使用常量时间比较。

### 5.3 302 还是代理

- 默认 302，省服务器流量。下面几种情况改走代理：网页里的预览（浏览器在本站页面里加载图片、音视频或用 fetch 取内容时，页面的内容安全策略只允许从本站加载，跳到外站会被拦下；按 `Sec-Fetch-Dest` 和 `Sec-Fetch-Site` 判断，只认同源请求，下载和新标签打开照旧 302）；驱动只给 Reader（本地、SFTP、加密层）；存储设了“强制代理”；客户端是 WebDAV 并且存储的 WebDAV 策略是代理；扩展名在“强制代理”名单里（默认 m3u8）。
- 可以给存储配置外部下载代理地址（例如部署在边缘节点上的转发服务）：302 到 `外部地址 + 路径 + 签名`，由外部服务回源校验。
- 代理时统一走 RangeReader 和改写过的 `ServeContent`：支持条件请求和单段、多段 Range；去掉逐跳头；不转发上游的 `Set-Cookie`；302 时加 `Referrer-Policy: no-referrer`。
- 限速分“对客户端”和“对上游网盘”两类，可以按用户和全站分别设置。

### 5.4 打包下载

文件夹和多选的条目可以打包成一个 zip 下载。

- **两步**：先 POST 路径列表，服务器按当前权限把要打包的内容整个走一遍，返回一个 5 分钟内有效的下载地址；浏览器再 GET 它。地址只是存在内存里的一份路径列表，绑定发起的用户（或访客），本身不带任何权限：GET 时用同一个身份重新走一遍、重新判定。这样很长的路径列表不用放进网址，超出上限、没有权限这类错误也能在开始下载之前报给页面。
- **逐项判定**：每一项都调用 `access.Decide`（文件要有读取权限）和 `CanSee`，并按隐藏规则过滤，和列目录、下载单个文件时的判定一致。选中的项本身看不见、被隐藏、不能读，整个请求失败；往下走时，看不见和隐藏的项直接略过，没有下载权限的文件不打进包里。
- **目录密码**：选中项所在的目录和选中的目录本身没解锁时整个请求失败；往下走到的每个目录都核对密码（相当于 `checkTree` 核对子树里每个设了密码的目录），没解锁的整个不打进包里，而不是让整个包失败。没打进包里的项数返回给页面提示。管理员不受目录密码和隐藏规则限制。
- **流式**：边从存储读边写 zip（`archive/zip`），不落临时文件，也不在内存里攒整个包。小于 16 MiB 且不是已压缩格式的文件用 Deflate，其余原样存入（Store），大文件不费 CPU。客户端断开时读写都会出错，随即停止。
- **上限**：一次最多选 1000 项，包里最多 10000 个文件和目录，文件总大小（压缩前）最多 20 GiB；在开始下载之前就核对。
- 个别文件打不开时跳过，在包末尾附上 `未能打包的文件.txt` 列出它们；读到一半出错就中断连接，让浏览器显示下载失败，而不是留下一个缺了内容的包。

### 5.5 缩略图

网格视图和看图时底部的缩略条显示图片的缩略图，不加载原图（手机照片一张就几 MB）。

- **权限**和下载单个文件一样：要能读这个文件，所在目录的密码要已经解锁。
- **来源**：网盘自己给了缩略图的（列表里带着缩略图地址）从网盘取；否则由服务器读原图生成，只认 JPEG、PNG、GIF、WebP、BMP，原图不超过 50 MB、不超过 4000 万像素（先只读图片头核对，防止很小的文件声称有几亿像素）。HEIC、视频暂时没有缩略图，显示图标。
- **生成**：解码、按 EXIF 方向转正、透明处铺白底，先按整数倍块平均缩到目标的两倍左右，再用 Catmull-Rom 缩到长边 320 像素，存成 JPEG。一张 1200 万像素的照片约 0.1 秒。
- **缓存**：存在数据目录的 `cache/thumbs` 下，键由全局路径、大小、修改时间算出，文件改了就换一张；总大小超过 512 MB 时删掉最久没用过的。生成失败的文件 10 分钟内不再重试。地址里带着大小和修改时间，浏览器可以缓存 30 天。
- **不卡**：同时生成的数量不超过 CPU 数（2 到 4 个）；同一张图同时被要几次只生成一次；等这张图的请求都走了（页面滚过去了）就放弃，不占名额。页面上只给进了屏幕、停留了 120 毫秒以上的格子加载缩略图，快速滚动时一闪而过的格子不发请求；加载好之前显示文件图标，好了再淡入。打开大图时先铺上缩略图，原图加载好再替换。

---

## 6. 加密存储

### 6.1 定位

加密层是一个**组合驱动 `crypt`**，可以套在任意一个已挂载的存储上：

```
/私密  ──(crypt)──►  存储“对象存储”里的 /vault 目录
```

用户往 `/私密` 里拖文件时，Lumibox 服务器先在本机加密，再上传到底层存储；浏览和下载时透明解密。网盘那边只能看到密文文件名和密文内容。

因为解密发生在服务器上，加密层的下载一定走代理，不能 302。

底层的密文目录（上例的“对象存储”里的 /vault）默认不在文件列表、搜索、WebDAV、MCP、分享和打包下载里列出，管理员也看不到，免得把一堆密文当成普通文件误删误改；
知道路径的人仍然能直接打开它，权限照旧。表单里勾上“在文件列表里显示密文目录”就照常列出。实现上驱动通过 `driver.Backed` 报告这个目录。

### 6.2 格式：兼容 rclone crypt

用同样的口令和盐，rclone 能直接读写 Lumibox 加密过的目录，反过来也一样；以后不想用 Lumibox 了，数据也不会被锁死。

- **密钥派生**：`scrypt(口令, 盐, N=16384, r=8, p=1, 80 字节)`，切成 32 字节内容密钥、32 字节文件名密钥、16 字节文件名 tweak。新建时盐留空，服务器会生成一个随机盐（表单上也会预先填好、明文显示，方便当场记下）；编辑已有存储时留空表示不改，不会换盐。只有更早建的、当时没设盐的存储还在用 rclone 内置的默认盐。表单上口令旁边有“随机生成”按钮。
- **内容**：32 字节文件头（魔数 `RCLONE\x00\x00` + 24 字节随机 nonce），之后每 64 KiB 明文为一块，用 NaCl secretbox（XSalsa20-Poly1305）加密，每块多 16 字节校验；块 nonce 按块号递增。支持按块随机读，所以视频拖动进度条、Range 下载都正常。
- **文件名**有三种模式：
  - `standard`：每一级名字用 AES-256-EME 加密；
  - `obfuscate`：只做简单混淆，防肉眼，不是真加密；
  - `off`：不加密名字，只加后缀。

  目录名是否加密单独开关。名字的编码默认 `base32`（**和 rclone 默认一致**；OpenList 默认是 base64，和 rclone 互通时很容易踩坑），也可以选 base64、base32768。
- **自己实现**，不引入整个 rclone：用 `x/crypto` 的 secretbox 和 scrypt，EME 模式自己写（约 150 行）。用 rclone 公开的测试向量做单元测试，保证兼容。

### 6.3 密钥

- 口令和盐存进凭据库，配置里只有 `ref:storage/<编号>/password`、`ref:storage/<编号>/salt`，管理页永远不回显。
- 派生出的密钥只在加密层驱动的内存里，`Close` 时清零；日志、错误信息、审计都不会出现口令或密钥。
- 命令行 `lumibox crypt decrypt --remote <目录> --out <目录>` 可以离线解密，口令从终端输入或从文件读取，不接受命令行参数（避免进 shell 历史）。
- 凭据库的主密钥默认放在数据目录外的文件里（可以用环境变量指定），备份时会提醒用户单独保管。

### 6.4 空闲自动锁定

加密层可以设“空闲自动锁定（分钟）”，防止人走开时别人在这台电脑上翻看。

- 设了之后，网页上要先验证身份解锁才能看这个加密库，管理员也一样。验证方式：加了 Passkey 的可以用**这个账号名下的 Passkey**（要求用户验证）；绑定了动态码的输**动态码**（同一个码不能用第二次，恢复码不算），这时不再接受登录密码；没绑定动态码的输**登录密码**。失败次数和登录一起限流。解锁只对这个登录会话有效，换个浏览器要重新解锁；解锁状态只在内存里，重启服务后全部锁上。
- 超过设定时间没有访问就锁上：服务器按这个会话最近一次访问加密库的时间判断；页面上有点击、按键、滚动、移动鼠标或正在播放音视频时会定期告诉服务器人还在。页面自己也在倒计时，到时立即收起列表、预览和搜索结果，换成解锁框。文件页上也可以点锁形按钮立即锁上。
- 锁上时，列目录、下载、预览、缩略图、搜索结果、复制移动这些从网页会话发出的操作都会被拒绝（`vault_locked`）。
- **不受影响**：已经开始的上传（分片只在开始时检查）、已经建立的下载和播放连接、后台任务、API 令牌和 MCP（AI 走的是它们）、WebDAV、签名链接。

### 6.5 在线预览和播放

加密层里的文件和普通文件一样可以在线预览：服务器按请求的范围只解密用到的那几块（64 KiB 一块），所以视频拖动进度条、PDF 翻页、图片和 Office 预览、压缩包浏览都正常。HLS 播放列表（.m3u8）里的分片地址会被改写成带签名的 `/d/` 地址，外部播放器没有登录状态也能播放，每个分片同样按需解密。

### 6.6 限制（会在界面上说明）

- 密文没法秒传，也没法用网盘的在线预览、在线解压。
- `standard` 模式下文件名有长度膨胀，有些网盘对名字长度有限制，太长的名字会上传失败并提示原因。
- 底层存储必须支持 Range 读取，否则只能整文件下载。

---

## 7. 用户、权限和元信息

### 7.1 用户与认证

- 密码用 argon2id；会话存在数据库里，用 HttpOnly + SameSite cookie，重启不掉线。
- 两步验证：TOTP（记录最近一次使用的时间片防重放）、10 个一次性恢复码、Passkey。
- 单点登录：通用 OIDC，可以同时配置多个提供方（GitHub 这类不支持 OIDC 的用 OAuth2 适配）。可以只允许已有账号绑定，也可以允许自动注册（自动注册的用户使用默认组的权限）。
- WebDAV 等非网页客户端用**应用密码**：在“设置 → 应用接入”里生成，可以单独限定路径和只读，随时吊销。登录密码永远不能用于 WebDAV，因此开了两步验证也没有旁路。
- 登录限流按真实客户端 IP 计；只信任显式配置的反向代理地址。登录成功不清零这个 IP 的失败次数，免得有一个账号的人借自己的成功登录不停地猜别人的密码。

### 7.2 授权规则

不用全局权限位，改用一张规则表：

```
主体（用户 / 组 / 访客）  ×  路径前缀  ×  动作集合  ×  允许或拒绝
```

动作：`list`、`read`、`write`（上传、新建）、`rename`、`move`、`copy`、`delete`、`share`、`offline`、`archive`、`webdav`。

- 判定：在适用于该主体的规则里，取**路径前缀最长**的规则；同样长度时“拒绝”优先。没有任何规则命中就拒绝。
- 用户有一个根目录（相当于 OpenList 的 base path），所有路径先拼上根目录再判定，`..` 越界直接拒绝。
- 管理员不受规则限制，但所有判定仍然走 `Decide`，只是管理员走一条固定的允许分支，方便以后审计。

### 7.3 元信息

元信息按路径设置，分两类，分开存：

| 类别 | 字段 | 作用 |
| --- | --- | --- |
| 访问 | 访问密码、隐藏规则 | 参与访问判定 |
| 展示 | readme、header、默认排序、默认视图 | 只影响显示 |

**逐字段继承**：每个字段从当前目录往上找，取最近一个**设置了这个字段**的祖先。子目录只设 readme 时，父目录的密码照样生效（这正是 OpenList 最容易误配的地方）。每个字段可以单独选“只作用于本目录”。

- 隐藏规则用 Go 的 RE2 正则（线性时间，不会 ReDoS），保存时就编译校验。
- 目录密码解锁后，服务器发一个只对该目录有效的短期 cookie，不把密码放进 URL，也不在浏览器里保存明文。
- 一次作用到整棵子树的操作（复制、移动、解压、分享、改名、删除）要核对子树里每个设了密码的目录，没解锁的就拒绝；管理员不受目录密码限制。WebDAV 和 MCP 没有输入目录密码的地方，非管理员在那里看不到设了密码的目录。
- 子树里有单独限制的地方时（某个子目录被规则拒绝、挂载点只给部分分组、或者某个用户、令牌的根目录在更深处），这个目录不能整个改名、移动或删除，免得顺带改动别人看不到或不该碰的内容；复制和跨目录移动改为逐项判定，没权限的条目记为失败。

---

## 8. 分享

- 分享一个或多个路径，可以设密码、有效期、访问次数上限，以及是否允许下载、是否允许预览。
- 分享编号用 `crypto/rand` 生成；创建者有权限时可以自定义编号。
- 每次访问都重新校验：分享未过期、创建者仍有分享权限、分享的路径仍在创建者当前的根目录内；分享目录里的每一层也按创建者当前的读取权限判定，创建者看不到的子目录和文件，访问分享的人也看不到。
- 访问次数对每个公开接口（打开、列目录、预览、下载）都计数，同一个 IP 30 分钟内只算一次。
- 分享里的下载默认走代理，避免暴露网盘直链（可按分享关闭）。

---

## 9. 任务系统

- 一张 `tasks` 表，**一行一个任务**：类型、状态、创建者编号、参数、进度、检查点、错误、重试次数。状态有等待、运行、暂停、成功、失败、已取消。
- 每类任务一个 worker 池，并发数可以在设置里改，立即生效。
- 任务执行时**按创建者当前的权限重新判定**，不保存权限快照。
- 跨存储**复制目录是一个任务**，内部按游标遍历并定期写检查点，不会像 OpenList 那样展开成上万个任务。重启后从检查点继续。
- 跨存储**移动** = 复制全部成功后再删源；有任何失败时保留源文件，并列出失败的条目。
- 冲突策略：覆盖、跳过、重命名（`名字 (1).ext`）、按大小和时间判断是否相同。
- 批量重命名也是任务：前端先算出预览，后端逐条执行，失败的条目单独列出。

## 10. 离线下载

```go
type Tool interface {
	Slug() string
	Ready(ctx) error
	Add(ctx, src Source, tmpDir string) (handle string, err error) // src 可以是 URL、磁力链、种子文件
	Status(ctx, handle string) (Status, error)
	Remove(ctx, handle string, deleteFiles bool) error
}
```

- 内置 HTTP 下载（出站请求过 SSRF 防护）；外接 aria2（JSON-RPC）、qBittorrent（Web API）、Transmission（RPC）。种子和磁力链交给后两者或 aria2。
- 流程：工具下载到临时目录 → 转存任务上传到目标存储 → 按“删除策略”清理临时文件。做种时长是工具自己的设置，转存不必等做种结束。
- 网盘自带的离线下载（115、PikPak、迅雷等）走驱动的 `Offliner` 能力：目标就在该网盘时直接下到目标目录。

## 11. 搜索

- 用 SQLite FTS5 建索引（文件名、路径、大小、修改时间、所属存储）。
- 索引的来源：后台定时遍历（可以按存储设置开关、深度和忽略路径）；Lumibox 自己的写操作立即更新；浏览目录时顺带校正。
- 查询结果按 `access.Decide` 过滤。判定前先按用户根目录和授权规则的前缀批量过滤，不逐条去查元信息。

## 12. WebDAV 服务

- 挂在 `/dav`，用应用密码认证，权限仍由 `access.Decide` 判定（动作 `webdav` 加对应的读写动作）。
- 只在加密连接上提供（`httpsec.Encrypted`：TLS、代理说明是 https、或本机回环直连）。Basic 认证每个请求都带着密码，明文连接上会被截获；所以明文请求在要密码之前就拒绝，免得客户端弹框让人把密码填进明文连接。
- 锁存进数据库，重启不丢。
- 下载按存储的 WebDAV 策略决定 302 还是代理，默认代理（很多客户端不跟随跳转）。

## 13. 在线预览

前端有一张**预览器注册表**，和 OpenList 的思路一样：

```ts
interface Previewer {
  key: string;
  match: (f: FileInfo) => boolean;   // 按扩展名、MIME、存储类型判断
  priority: number;
  load: () => Promise<{ default: React.ComponentType<PreviewProps> }>; // 懒加载
  inArchive?: boolean;               // 压缩包里能不能用
}
```

多个预览器都匹配时，按优先级取第一个，用户可以切换，选择记在 URL 里。“下载”页永远兜底。管理员可以按扩展名加 iframe 预览和“用外部程序打开”（模板变量会做 URL 编码）。

| 类型 | 做法 |
| --- | --- |
| 视频 | artplayer + hls.js：自动关联同名字幕（srt、vtt、ass）、续播（进度存服务端，换设备也能接着看）、上一集、下一集、倍速；外部播放器链接（PotPlayer、VLC、IINA、Infuse） |
| 音频 | 自写播放器：目录即播放列表、同名 lrc 歌词、封面、MediaSession 媒体控制 |
| 图片 | 自写查看器：缩放、旋转、左右切换、目录图集；HEIC 用 libheif wasm 在浏览器里解码 |
| PDF | pdfjs-dist |
| Office | docx、xlsx 在浏览器里渲染；pptx 和更高保真需要接 Collabora / OnlyOffice（可选） |
| Markdown | react-markdown + GFM；公式、mermaid 按需加载；相对路径的图片改写成本站链接 |
| 代码、文本 | 自动检测编码（UTF-8、GBK、Big5……）并可手动切换；代码高亮按需加载语言；有写权限时可以在线编辑（CodeMirror） |
| 压缩包 | 服务端列目录（zip、tar、7z、rar），包内文件可以继续预览；可以解压到存储（任务） |
| HTML | 放进 `sandbox` iframe，不允许脚本访问本站 |

全部依赖自托管，不从任何 CDN 加载。

## 14. 备份和还原

- 备份文件是一个压缩包：`manifest.json`（格式版本、Lumibox 版本、时间）加一份数据库快照（`VACUUM INTO`）。
- 凭据用备份时输入的口令重新加密后放进备份，所以换一台机器、换一个主密钥也能恢复。
- 可以在网页上下载，也可以用 `lumibox backup` 命令定时备份到某个存储。
- 还原前先校验格式版本，再走正常的数据库迁移。

## 15. 外观

### 15.1 一个外壳、一套变量

- 所有路由（登录、文件、管理、分享）返回**同一份** `index.html`。服务器在里面加上 `<link rel="stylesheet" href="/theme.css?v=<哈希>">`：主题和自定义样式由服务器拼好，首屏就生效，不会闪烁，直接打开设置页也一样。
- **自定义样式的公开接口**是设计变量（`--bg`、`--glass`、`--accent`、`--radius`……）和一组稳定的语义 class（`.lb-file-row`、`.lb-sidebar` 等），写进文档。不使用哈希 class。
- **自定义 CSS 和自定义 JS 是两个设置**：CSS 对所有页面生效，包括管理页；JS 默认关闭，开启后也只在文件页和分享页运行，不在管理页和登录页运行（防止自定义脚本拿到管理权限）。

### 15.2 视觉（参照 Hostower）

- 深色主题和 Hostower 一样是中性的：纯黑底、深灰面板、蓝色强调色；背景不铺彩色光晕，只在角落留一团很淡的微光，头像、进度条、文件图标保留少量颜色作点缀；浅色主题保留柔和的光晕和毛玻璃。设计变量的体系沿用 Hostower `web/src/styles.css`；字体顺序同 Hostower 的 `--sans`（Inter、Noto Sans SC 等，等宽字体用 Geist Mono）。
- **登录页**分栏：左边是深色流动光晕加毛玻璃，配一句中性的欢迎语；右边是表单。登录页**不出现 Lumibox 的名字和标识**，只显示管理员设置的站点名（默认为空），不透露背后是什么系统。
- **主界面**：左侧栏（存储、分享、任务、管理）加顶栏（面包屑、搜索、视图切换、主题、用户）。内容区是玻璃质感的卡片和列表；按钮、输入框统一；工具栏用圆形图标按钮。管理页在同一个外壳里，不是另一套布局。
- **标识**：一只玻璃质感的立方盒，盖缝透出一圈光（对应名字里的 lumi 和 box），只在登录后的界面和关于页出现。
- 颜色只表达状态；状态不只靠颜色表达；保留可见的焦点框；列表可以完全用键盘操作。

### 15.3 多语言

和 Hostower 一样，“原文即键”：代码里写 `t("中文原文")`，词典放在 `web/src/locales/<语言>/`，并用 `tools/i18n` 检查漏译。目前支持简体中文和英文，机制上可以随时加语言。

---

## 16. 接口风格

- REST + JSON，前缀 `/api/v1`。错误用正确的 HTTP 状态码，响应体是 `{"error":{"code":"…","message":"…"}}`。
- 写接口一律校验 `Origin`；请求体有上限（上传接口单独处理）。
- 前端的请求封装会抛出带类型的错误，不把错误伪装成正常返回。

---

## 17. 实现状态

和上文设计不一样、或者有限制的地方：

- **WebDAV 锁**存在内存里（设计写的是数据库），重启后锁会丢失。
- **PPT 高保真预览**：没有接 Collabora / OnlyOffice，pptx 和 xls 只提供下载并说明原因。
- **挂另一个 Lumibox**：还没有对应的远程挂载驱动，远程挂载目前只支持 OpenList / AList。
- **压缩包**：有密码的压缩包暂不支持在线浏览和解压。
- **网盘驱动**：OneDrive（含世纪互联、SharePoint）、Google Drive、Dropbox、OpenList / AList、阿里云盘开放平台、百度网盘、夸克网盘（开放平台和网页 Cookie 两种；Cookie 方式每半小时在后台访问一次夸克保活，续期后的 Cookie 写回凭据库；Cookie 失效时存储显示为出错（`driver.Health`），管理员打开面板时侧栏“存储”上显示出错个数并弹一次提示）、115 开放平台、123 云盘开放平台、天翼云盘。只对模拟服务器测试过，没有对真实账号验证；夸克开放平台的令牌刷新接口是推断的。各网盘的分享链接版、TV 版还没有做。
- **对象存储预设**：Amazon S3、Cloudflare R2、Backblaze B2、Wasabi、DigitalOcean Spaces、MinIO、阿里云 OSS、腾讯云 COS、七牛云 Kodo、华为云 OBS，底下是同一个 S3 驱动，只按服务商规则生成服务地址。
- **标识**：Lumibox 的图标是一只玻璃质感的立方盒，盖缝透出一圈光：名字来自 lumi（光）和 box（盒子），就是“发光的盒子”。各存储的品牌图标都按同一规格重新制作成 48×48 的 SVG（透明底、只有图形、长边铺满后居中，显示时占方块边长的 58%），依据是 Simple Icons、各家发布的矢量标志，没有公开矢量图的照官方应用图标重画，随程序打包。
- **内置 HTTP 离线下载**的任务进度只在内存里，重启后会从头重新下载。连续 2 分钟收不到数据就中止并报错，不会一直挂着占用下载名额。
- **MCP 和 HTTP 接口**：`/mcp` 提供 Streamable HTTP 的 MCP 服务，用单独的 API 令牌（`lbx_` 开头，只存哈希）认证，令牌可以限定目录、只读、有效期，管理员令牌可以允许改设置。只返回单次 JSON 响应，不支持 SSE 推送和 MCP 的 OAuth 授权流程。同一个令牌也能调用 `/api/v1` 里逐个开放的接口（文件、上传下载、搜索、分享、任务、离线下载，设置令牌还能改设置）：网关把它换成带限制的用户（`auth.User.Limit`），目录和只读的限制在 `access.Engine.Decide` 里统一判定，管理员的令牌也一样；没开放的接口一律拒绝令牌，账号和安全相关的操作只能在网页上做。令牌只在加密连接上被接受（TLS、代理说明是 https、或本机回环直连），明文连接上的令牌不校验、直接拒绝，免得调用方以为能用，接着把令牌和文件内容都在明文里传。
- **OIDC**：用模拟身份提供方验证过绑定、登录和自动注册（PKCE、nonce、state）。用 OIDC 登录不再要求本地的两步验证，多因素交给身份提供方。Issuer 必须是 https，只有本机地址可以用 http。
- **跨存储移动**：逐个文件“复制成功后删源”，中途失败或取消时已搬走的不会重复、没搬的还在原处；因同名按“跳过”处理的文件留在原处，源目录也不删，并在任务里说明。文件页可以剪切 / 复制后到另一个目录（包括另一个存储）粘贴，或者把文件拖到文件夹、路径上，都会先确认目标和同名时的处理方式。
- **清晰度切换**：多码率的 HLS 可以选自动或固定一档。阿里云盘开放平台、夸克、115 开放平台、百度网盘实现了转码播放接口（`driver.VideoStreamer`），播放器在原画之外列出各档转码；播放列表和分片由服务器带着驱动要求的请求头代取，浏览器拿不到 Cookie 和令牌。这四个接口按公开资料实现，只对模拟服务器测试过；百度非会员要先等片头广告时长（最多等 30 秒），1080P 只对会员开放。分享页和压缩包里的视频没有转码清晰度。代取分片时服务器会并行预取后面 3 个分片放在内存里（同时最多 3 个连接，总共最多 128 MB、放 3 分钟；上游 12 秒没有新数据就断开重试），服务器到网盘的单个连接很慢时播放也能跟上；预取的分片取用前照常校验签名和权限。
- **容器**：`Dockerfile` 构建只含静态程序的镜像（scratch，uid 65532，`/data` 卷，`lumibox healthcheck` 健康检查），`docker-compose.yml` 是示例。
