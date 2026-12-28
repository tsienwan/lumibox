# Lumibox HTTP 接口

所有接口在 `/api/v1` 下，请求和响应都是 JSON（上传除外）。
- 失败时用对应的 HTTP 状态码，响应体是 `{"error":{"code":"…","message":"…"}}`。`message` 是中文，界面显示时翻译。
- 网页用登录后的 HttpOnly cookie；写请求（非 GET/HEAD）必须同源（浏览器会自动带 `Origin`）。
- 标了 **再验证** 的接口，以及管理员的所有写操作，要求这个网页会话最近 10 分钟内验证过身份（登录、`/auth/reauth` 或解锁加密库都算；做完一次就往后顺延）。不满足时返回 403，`code` 为 `reauth_required`，网页会弹出验证框，通过后自动重发原来的请求。用 API 令牌调用的请求不受这条限制。
- 脚本和其他应用用 API 令牌，见下面的“用 API 令牌调用”。
- 列目录（`/fs/list`）、照片视图（`/fs/photos`）、搜索（`/fs/search`）和分享里的列表（`/s/{id}/list`）超过 4 KB 时，请求带了 `Accept-Encoding: gzip` 就用 gzip 压缩（curl 加 `--compressed`）；其他接口不压缩。
- 路径一律是“用户看到的路径”（已经去掉用户根目录），以 `/` 开头。

下文“登录”表示必须登录；“访客可用”表示开启访客后没登录也能用（按访客的授权规则判定）。

## 用 API 令牌调用

在网页的“设置 → 应用接入”里新建令牌（`lbx_` 开头，明文只显示一次）。同一个令牌既能用于 [MCP](#mcp)，也能调用下面标了 **令牌** 的接口：

```sh
curl -H "Authorization: Bearer lbx_…" "https://files.example.com/api/v1/fs/list?path=/"
curl -H "Authorization: Bearer lbx_…" -T 报告.pdf "https://files.example.com/api/v1/fs/upload?dir=/文档&name=报告.pdf"
curl -H "Authorization: Bearer lbx_…" -o 报告.pdf "https://files.example.com/d/文档/报告.pdf"
```

- **只能走 HTTPS**：令牌只在加密连接上被接受——直接的 TLS 连接、反向代理用 `X-Forwarded-Proto: https`（或 `Forwarded` 里的 `proto=https`）说明客户端用的是 https，或者本机回环地址的直连（没有经过代理）。其余情况（包括代理说是 http、经过代理却没说明协议）一律返回 403，`code` 为 `insecure_transport`，令牌不会被校验。MCP 也一样。Caddy 默认会带上这个头；nginx 要加 `proxy_set_header X-Forwarded-Proto $scheme;`。令牌如果已经在明文连接上发出过，请吊销后重建。
- 带令牌的响应都带 `Cache-Control: no-store`，中间的代理和缓存不会留副本。
- 带了 `Authorization: Bearer` 的请求只按令牌认证：不看 cookie，也不做来源校验。令牌无效、过期或已吊销时返回 401，认证失败太多次，或者服务器正忙时，会暂时返回 429（`rate_limited`），稍后再试。
- 令牌的限制和用户自己的授权规则同时生效：只能访问令牌限定的目录（可以有多个；它们的上级目录只看得到通往它们的那几条路），只读令牌只能用 GET、HEAD、`POST /fs/unlock`、`POST /fs/zip` 和 `POST /fs/links`。管理员的令牌也受这些限制。有一个路径在范围外的分享和任务，令牌看不到、改不了也删不掉，HTTP 接口和 MCP 都一样；说不清涉及哪些目录的任务（清空回收站、备份、重建全部索引）也不给限定了目录的令牌看。
- **令牌** 标记之外的接口（登录、个人设置、两步验证、Passkey、令牌和应用密码管理、用户和组、授权规则、存储、备份还原、升级等）一律返回 403，`code` 为 `token_not_allowed`，只能在网页上操作。
- 标了 **设置令牌** 的接口只接受管理员勾了“允许修改设置”的令牌（新建和修改令牌时都能勾）。
- 范围外的分享不会出现在列表里，也不能修改和删除。
- 设了访问密码的目录照常要先 `POST /fs/unlock`，响应里的 cookie 要在之后的请求里带上。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/token` | **令牌**。→ `{user:{id,name,role}, paths, read_only, rename_inside, offline_place, offline_receipt}`。返回令牌所属账号、限定目录、只读状态。对应值为 1 时，`rename_inside` 表示批量改名支持 `inside`，`offline_place` 表示离线下载支持 `place`，`offline_receipt` 表示支持下载回执。缺少某项时按不支持处理 |

## 启动和登录

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/boot` | `{needs_setup, site:{title,welcome,logo}, guest:bool, passkey:bool, oidc:[{id,name}], user?, version?, recent?, favorites?, restore_pending?, origins?, untrusted_proxies?}`；`user`、`version`、`recent`（本人有没有开着“最近”）和 `favorites`（同 `/me/favorites` 的 `items`）只在登录后出现，`origins`（对外地址和备用地址）和 `untrusted_proxies`（像是反向代理、却不在可信名单里的地址，有才出现）只给管理员 |
| GET | `/site/logo?v=` | 站点标志 PNG（不要求登录）；`v` 取 `/boot` 里的 `site.logo`（更新时间），为 0 表示用默认标志、此时返回 404 |
| POST | `/setup` | `{token,name,password}` → `{user}`，同时登录 |
| POST | `/auth/login` | `{name,password,remember}` → `{user}`；绑定了动态码时返回 `{ticket}`（没有 user）。`remember` 是“保持登录”：不勾时 cookie 不带有效期，关掉浏览器就退出，闲置时长最多 12 小时 |
| POST | `/auth/login/2fa` | `{ticket,code}` → `{user}`；`code` 可以是 6 位动态码或恢复码 |
| POST | `/auth/passkey/begin` | → `{ceremony, options}`（options 交给 `navigator.credentials.get`，即 `options.publicKey`） |
| POST | `/auth/passkey/finish?ceremony=…&remember=1` | 请求体是凭据的 JSON（`PublicKeyCredential` 序列化） → `{user}`；`remember=1` 表示保持登录 |
| GET | `/auth/oidc/{id}/start?redirect=/路径&remember=1` | 302 到身份提供方；回来后 302 到 `redirect`，失败时到 `/@login?login_error=原因代码`（浏览器里已经登录着时到 `/@settings?s=security&login_error=原因代码`）。发起时写一个 cookie，要在同一个浏览器里走完 |
| POST | `/auth/logout` | |
| POST | `/auth/refresh` | 登录。会话令牌用满 12 小时就换一个新的，通过 `Set-Cookie` 交回；网页定期调用。旧令牌只在之后 2 分钟内还认，过了这段时间还有人拿旧令牌来，整个会话作废（返回 401），两边都要重新登录 |
| POST | `/auth/reauth` | 登录。再验证身份，三选一：`{password}` 登录密码（绑定了动态码的账号不接受）；`{code}` 动态码；`{ceremony, credential}` Passkey（先调 `/auth/reauth/passkey`） |
| POST | `/auth/reauth/passkey` | 登录。→ `{ceremony, options}`，只认这个账号名下的 Passkey |
| POST | `/auth/sudo` | 登录，**再验证**。只检查最近验证过身份没有；网页跳转去绑定单点登录之前先调它 |

## 个人（登录）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/me` | `{user, totp:bool, recovery_left, passkeys:[{id,name,created_at,last_used}], app_passwords:[{id,name,prefix,read_only,path,created_at,last_used}], oidc_links:[id], providers:[{id,name}], oidc_at?}`。`oidc_at` 是绑定单点登录要从哪个地址打开本站，这个请求就是从那里来的时候没有这一项 |
| POST | `/me/password` | `{old,new}`。旧密码连着错 5 次后暂停 5 分钟，返回 429 |
| POST | `/me/totp/begin` | **再验证**。→ `{secret, uri}`（`uri` 是 otpauth:// 地址，前端画二维码） |
| POST | `/me/totp/finish` | `{code}` → `{recovery_codes:[…]}` |
| POST | `/me/totp/disable` | `{password}` |
| POST | `/me/recovery` | `{password}` → `{recovery_codes}`（旧的作废） |
| POST | `/me/passkeys/begin` | **再验证**。→ `{ceremony, options}`（交给 `navigator.credentials.create`） |
| POST | `/me/passkeys/finish?ceremony=…&name=…` | 请求体是凭据 JSON |
| DELETE | `/me/passkeys/{id}` | **再验证** |
| POST | `/me/app-passwords` | **再验证**。`{name, paths, read_only}` → `{password, item}`（明文只返回这一次；WebDAV 用户名是登录名；`paths` 见下面的说明） |
| PUT | `/me/app-passwords/{id}` | **再验证**。`{name, paths, read_only}` → `{item}`：整份替换，密码本身不变，下一个请求就按新的权限 |
| DELETE | `/me/app-passwords/{id}` | |
| GET | `/me/mcp-tokens` | API 令牌列表（接口沿用 MCP 的名字）→ `[{id,name,prefix,read_only,paths,allow_settings,expires_at,created_at,last_used}]` |
| POST | `/me/mcp-tokens` | **再验证**。`{name, paths, read_only, allow_settings, expires_at}` → `{token, item, endpoint}`（明文只返回这一次；`paths` 见下面的说明；`allow_settings` 只对管理员有效；`expires_at` 为 0 表示不过期） |
| PUT | `/me/mcp-tokens/{id}` | **再验证**。`{name, paths, read_only, allow_settings, expires_at?}` → `{item}`：整份替换，令牌本身不变，下一个请求（MCP 和 HTTP 接口）就按新的权限；`expires_at` 不传表示保持不变，过期的令牌重新给一个时间就能接着用。之前用它签出的下载地址仍然到期才失效 |
| DELETE | `/me/mcp-tokens/{id}` | 吊销（立即失效，MCP 和 HTTP 接口都不能再用） |
| GET | `/me/oidc/{id}/link` | 302 去绑定单点登录账号；最近没验证过身份时 302 回设置页。不是从回调所在的地址打开的绑不成，302 回设置页，原因代码是 `other_address`；反向代理改写了 `Host`、浏览器其实就在那个地址上时，带上 `?here=1`。回来时要在同一个浏览器里、仍然登录着这个账号；这个身份已经绑定了别的账号时不改，原因代码是 `taken` |
| DELETE | `/me/oidc/{id}` | 解除绑定 |
| GET | `/me/sessions` | 登录设备 → `[{id, created_at, seen_at, ip, ua, persistent, current}]`，最近用过的在前；`id` 是会话的固定编号（不是令牌） |
| DELETE | `/me/sessions/{id}` | 让这个设备退出 |
| POST | `/me/sessions/revoke-others` | 除当前设备外全部退出 → `{revoked}` |
| GET | `/me/progress?path=` | → `{seconds}`（没有记录时 `seconds` 为 null） |
| PUT | `/me/progress` | `{path, seconds, total?}`：看到哪里了。视频、音频是秒，分页的文档和漫画是页码；`seconds` 为 0 表示看完了，去掉记录 |
| GET | `/me/recent` | 最近 → `{on, continue:[{path,name,pos,total,at}], opened:[{path,name,is_dir,at}], added:[{dir,at,from,n,items:[{path,name,is_dir,at}]}]}`。`added` 按目录合成一条，`n` 是几项，`items` 是最近的几个，`from`、`at` 是最早和最近一项的时间；`on` 为 false 表示本人关掉了 |
| POST | `/me/recent` | `{path}` 记下打开了一个文件；关掉了“最近”时不记 |
| POST | `/me/recent/remove` | `{kind:"continue"或"opened", paths:[…]}`，或 `{kind:"added", dir, from, at}` 去掉一条 → 同 GET |
| DELETE | `/me/recent` | 全部清除，连同看到哪里了 → 同 GET |
| PUT | `/me/recent` | `{on}` 打开或关掉；关掉时已有的记录清掉，看到哪里了留着 |
| GET | `/me/favorites` | 收藏 → `{items:[{id,path,name,is_dir,state}]}`，按本人排的顺序。`state`：`ok`；`missing` 原来的位置没有了；`denied` 没有权限，`path` 是上一次看到的位置；`locked` 在锁着的加密库或没输过密码的目录里，`path` 是要去解锁的那个目录 |
| POST | `/me/favorites` | `{paths:[…]}` 加到最后面（已经收藏的不动；一共最多 200 项）→ 同上 |
| POST | `/me/favorites/remove` | `{ids:[…]}` → 同上 |
| PUT | `/me/favorites/order` | `{ids:[…]}` 按这个顺序排，没提到的排在后面 → 同上 |
| PUT | `/me/avatar` | 请求体是图片（PNG、JPEG、GIF，不超过 1 MiB、2400 万像素）→ `{avatar}`（更新时间）。服务器居中裁成 256×256 并重新编码成 PNG |
| DELETE | `/me/avatar` | 移除头像 |
| GET | `/manifest` | 装到主屏幕用的应用说明（要求登录，用 Cookie）：站点名、图标、启动画面颜色和系统分享的登记 |
| GET | `/avatars/{id}?v=` | 头像 PNG（要求登录）；`v` 取 `/boot` 或用户列表里的 `avatar`，为 0 表示没有头像 |

应用密码和 API 令牌的 `paths` 是能访问的目录（按用户看到的路径，以 `/` 开头），最多 20 个，每个最长 4096 字节（连同用户根目录一起算），超过返回 400；新建时不填表示用户能访问的全部目录。修改是整份替换，`paths` 和 `read_only` 都必须填，漏了返回 400，不会当成全部目录或者可写；`allow_settings` 不填按不允许。只读的令牌不能同时允许修改设置，两个都传时按只读算。修改别人的或不存在的返回 404。保存时去掉重复的和被别的目录包含的（填了 `/a` 就不必再填 `/a/b`，`/photos` 不包含 `/photos2`），按字典序排好后返回；包含 `/` 时只剩 `/`。管理员改了用户的根目录以后，存着的目录不跟着变，能访问的始终是两者的交集：返回的 `paths` 只有根目录里面的部分，盖住整个根目录的显示成 `/`，在根目录外面的不列（一个都不在里面时是空的，这个凭据暂时什么都打不开）；修改时原样交回来，就是不动目录。

## 文件（访客可用）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/fs/list?path=&refresh=1` | **令牌**。`{path, items, write, perms, meta:{readme,header,sort,view}, delete, trash_days}`。`delete` 说明在这里删除会怎样：`trash` 移到 Lumibox 的回收站（保留 `trash_days` 天，0 表示不清理），`native` 进网盘自带的回收站，`permanent` 不能恢复。`items[i]` 是 `{name,size,mtime,is_dir,mount?,virtual?,status?,driver?,driver_name?,icon?,sign?}`（挂载点带上存储类型的短名 `driver`、中文显示名 `driver_name` 和自定义图标 `icon`），`sign` 是签名查询串，拼成 `/d/<路径>?<sign>` 就能在外部播放器等地方直接访问。`perms` 是当前目录上的动作列表（`write`、`rename`、`delete`、`share`、`offline`、`archive`、`copy`、`move`…）。目录有密码且没解锁时返回 403，`code` 为 `password_required` |
| POST | `/fs/unlock` | **令牌**。`{path, password}`：解锁有密码的目录（发一个只对该目录有效的 cookie）。密码不对返回 403，错得太多返回 429 |
| POST | `/fs/vault/unlock` | 解锁设了空闲自动锁定的加密库（只对这个登录会话有效），三选一：`{path, password}` 登录密码（绑定了动态码的账号不接受）；`{path, code}` 动态码；`{path, ceremony, credential}` Passkey（先调 `/fs/vault/passkey`）。API 令牌不受这种锁定限制，不需要调用 |
| POST | `/fs/vault/passkey` | 开始用 Passkey 解锁：返回 `{ceremony, options}`，只认当前用户名下的 Passkey；还没有 Passkey 时返回 400 |
| POST | `/fs/vault/lock` | `{path}`：立即锁上；`path` 为空时锁上这个会话打开的所有加密库 |
| POST | `/fs/vault/touch` | `{path}`：页面上有操作时续期；已经锁上时返回 403，`code` 为 `vault_locked` |
| GET | `/fs/stat?path=` | **令牌**。单个对象，形状同 `items[i]` |
| POST | `/fs/mkdir` | **令牌**。`{path, name}` |
| POST | `/fs/rename` | **令牌**。`{path, name}` |
| POST | `/fs/remove` | **令牌**。`{paths, permanent?}` → `{failed:[{path,error,trash?}], trashed:[编号]}`。能放回收站的先移进回收站，`trashed` 是它们在回收站里的编号；`permanent` 为真时不放。`failed` 里带 `trash` 的是没能移进回收站、原来的文件没有动 |
| GET | `/fs/trash?q=&before=` | **令牌**。登录用户。回收站，从新到旧每页 100 项：`{items:[{id,path,name,is_dir,size,mtime,deleted_at,by?,lost?}], next, locked, days}`。`path` 是原来的位置，目录的 `size` 是 -1，`by` 只给管理员；`next` 不为 0 时作为下一页的 `before`；`locked` 表示还有要先输入目录密码或解锁加密库才能看到的 |
| POST | `/fs/trash/restore` | **令牌**。登录用户。`{ids}` → `{restored:[恢复后的路径], failed:[{id,name,error}]}` |
| POST | `/fs/trash/purge`、`/fs/trash/empty` | 登录用户。彻底删除：`{ids}` → `{failed}`；清空自己看得到的全部，返回 `{task}` |
| GET | `/fs/versions?path=` | 登录用户。一个文件的历史版本，从新到旧：`{items:[{id,size,mtime,at}], remove}`。`mtime` 是那份内容自己的修改时间，`at` 是被覆盖的时间，都是 Unix 秒；`remove` 表示能换回和删除。要有查看和写入权限 |
| POST | `/fs/versions/restore`、`/fs/versions/remove` | 登录用户。`{path, id}`。换回一个版本（现在的内容也留成一个版本）；彻底删除一个版本。要有查看、写入和删除权限 |
| PUT | `/fs/upload?dir=&name=&overwrite=1&mtime=毫秒` | **令牌**。请求体是文件内容（流式上传） |
| POST | `/fs/upload/init` | **令牌**。分片上传：`{dir,name,size,mtime,overwrite}` → `{id, chunk_size, received:[分片序号]}`；同一目录同名同大小的未完成会话会被续上 |
| PUT | `/fs/upload/{id}/{index}` | **令牌**。上传第 index 个分片（从 0 开始，除最后一片外大小等于 chunk_size） |
| POST | `/fs/upload/{id}/complete` | **令牌**。→ 文件信息 |
| DELETE | `/fs/upload/{id}` | **令牌**。放弃 |
| POST | `/fs/copy` | **令牌**。`{src:[路径], dst, conflict:"skip"|"overwrite"|"rename"}` → `{task}` |
| POST | `/fs/move` | **令牌**。同上。来源也要能读取。同一存储内交给驱动；跨存储时逐个文件复制后删除源文件，失败或因同名被跳过的文件留在原处，源目录只在全部搬完后删除 |
| POST | `/fs/batch-rename` | **令牌**。`{dir, pairs:[{from,to,inside?:[{from,to}]}]}` → `{task}`，连同 `inside` 一次最多 10000 项。`pairs` 里的 `from`、`to` 是 `dir` 下面的名字。文件夹可以带 `inside`，把里面的文件和子文件夹一起改名。`inside` 里的 `from` 是相对这个文件夹的原路径，`to` 是同一层的新名字。外层的 `from`、`to` 相同就只改里面。每一对单独处理，失败时尽量撤回，没能撤回的看任务详情 |
| GET | `/fs/video?path=` | 网盘转码好的清晰度 → `{streams:[{key,label,height,hls,url}]}`，按高度从高到低；存储不支持时是空列表。`url` 是下面的播放地址 |
| GET | `/fs/video/play?path=&key=` | 某个清晰度：HLS 时返回改写过的播放列表，整段视频时跳到代取地址 |
| GET | `/fs/video/seg?…` | 代取播放列表里的分片、密钥、子播放列表。地址由服务器生成并签名（绑定请求者、文件、清晰度、上游地址、有效期），不能自己拼；上游内容一律按音视频或二进制返回 |
| GET | `/fs/archive?path=` | **令牌**。压缩包目录 → `{entries:[{path,size,mtime,is_dir}]}`。最多 10 万项、256 层，超过时 400 `bad_target`；有密码、解开要用太多内存的也是。同时打开的压缩包太多、等了 30 秒内存还不够时 429 `rate_limited`，读包里的文件和漫画（`/ad/`）也一样 |
| POST | `/fs/compress` | **令牌**。`{paths:[路径], dst, name}` → `{task}`。压缩成 zip 存到 `dst`；`name` 没有 `.zip` 时补上，同名的加编号 |
| POST | `/fs/decompress` | **令牌**。`{path, dst, new_dir, conflict}` → `{task}` |
| GET | `/fs/search?q=&scope=/路径` | **令牌**。可以加条件：`type`（逗号隔开的 image、video、audio、doc、book、archive、other、dir）、`min`（含）和 `max`（不含）是字节数、`after`（含）和 `before`（不含）是秒级时间戳、`sort`（time、size、name，不写是按相关度）、`limit`（最多 300）。`q` 和条件至少给一个。→ `{hits:[{path,name,is_dir,size,mtime,sign,mount}], more, dirs:{目录:{write,perms,delete}}, trash_days, indexed}`；`mtime` 是秒（0 表示不知道），`more` 表示没列完，`dirs` 是结果所在的每个目录里能做什么 |
| GET | `/fs/photo?path=` | 一张照片或一段视频里记录的拍摄信息：`{taken, zone, make, model, lens, f_number, exposure, bias, iso, focal, focal_35, width, height, gps:{lat,lon,alt}}`，没有的项不出现，认不出格式时是 `{}`。`taken` 是当地的钟点（`2006-01-02T15:04:05`），`zone` 为 `Z` 时是世界时。权限和下载一样；访客拿不到 `gps` |
| GET | `/fs/photos?path=&refresh=` | 登录用户。照片视图：目录和它的子目录里的图片和视频，`{gen, seq, scanning, reading, at, failed, more, dirs, delete, items}`。`items` 每项是 `[目录序号, 文件名, 大小, 修改时间, 拍摄时间, 拍摄时间是不是当地的钟点]`（现在看不到的是 `0`），`delete` 是每个目录的删除方式，`reading` 是还有几个没读拍摄时间。内容还没出来时没有 `items`。`refresh=1` 重新列一遍 |
| GET | `/fs/photos?path=&gen=&seq=` | 带着上次的 `gen` 和 `seq` 来问：内容没换时只给新读到的 `taken`：`[[第几项, 拍摄时间, 是不是当地的钟点]]` |
| POST | `/fs/usage` | 登录用户。占用分析：`{path, fresh}` → `{task}`。`fresh` 为真时不用搜索索引，逐个目录重新读。同一个目录正在统计时返回那个任务 |
| GET | `/fs/usage?path=&dir=` | 登录用户。上次的结果里 `dir`（不带就是 `path`）这一层：`{report, task}`。没有结果时 `report` 为 null，正在统计时 `task` 不为 0。`report`：`{path, dir, at, indexed, skipped, failed, size, files, own, own_files, dirs:[{name,size,files}], more, top:[{path,size,mtime,delete?}]}`；`own` 是直接放在这一层的文件，`more` 是没列出来的更小的子目录个数，`top` 是整个 `path` 里最大的 100 个文件，`delete` 是删除方式，不能删的没有 |
| GET | `/fs/hash?path=` | 登录用户。一个文件已经知道的校验值：`{hashes, task}`，`task` 不为 0 时正在算 |
| POST | `/fs/hash` | 登录用户。算 SHA-256 和 MD5：`{path}` → 同上。小文件算完才返回，大文件返回任务编号 |
| POST | `/fs/duplicates` | 登录用户。找重复文件：`{path, read}` → `{task}`。`read` 为真时，没有能比较的校验值的文件也从存储里读出来比 |
| GET | `/fs/duplicates?path=` | 登录用户。上次的结果：`{report, task}`，没有结果时 `report` 为 null。`report`：`{path, at, indexed, skipped, failed, read, unsure, unsure_size, more, groups:[{size, files:[{path,mtime,delete?}]}]}`；`unsure` 是大小和别的一样、但没有能比较的校验值的文件数，`unsure_size` 是全读一遍最多要读多少，`more` 是没列出来的组数 |
| POST | `/fs/duplicates/remove` | 登录用户。删除结果里多余的文件：`{path, paths, permanent?}`，返回和 `/fs/remove` 一样。每一组至少要留一个；要留下的那一份不在了，或者要删的在查找之后改过的，不删并记在 `failed` 里 |
| POST | `/fs/offline` | **令牌**。`{urls:[…], dst, tool, place?}` → `{tasks:[id]}`（磁力链、http(s) 地址）。`tool` 是下载工具的 `slug`，照它的来；留空时按链接自动选：先用默认的，它下不了这种链接就换成另一个启用了的，都不行时返回 400，说明要启用什么。以 `.torrent` 结尾的地址 BT 工具也能下；种子的地址不是这样结尾时要指明 `tool`，不然当成普通网址。有一个链接不行就都不提交。`place` 是命名规则，见下面，带上它时一次只能有一个链接 |
| PUT | `/fs/offline/torrent?dst=&tool=&name=&place=` | **令牌**。请求体是 .torrent 文件 → `{task}`。`tool` 留空时同样自动选；`place` 是编码后的 JSON，内容和上面一样 |
| GET | `/fs/offline/tools` | **令牌**。启用了的离线下载工具 `[{slug,name,default}]` |
| GET | `/fs/offline/receipt?dst=` | **令牌**。请求头带上提交时的 `Idempotency-Key`，找回 `{task,created_at}`。可选参数 `dst` 是提交时用户看到的实际目标目录，包含作品文件夹。不返回下载地址、文件内容或任务参数 |

**离线下载回执**。客户端需要在断线后确认任务是否已创建时，先检查 `GET /token` 的 `offline_receipt`。每次新选择生成 16 个随机字节，编码为 32 位小写十六进制字符串，提交前保存。单个链接的 `POST /fs/offline` 和单个种子的 `PUT /fs/offline/torrent` 都可以把它放在请求头 `Idempotency-Key` 中。前者返回 `{tasks:[id],created_at}`，后者返回 `{task:id,created_at}`，时间为任务创建时的 Unix 秒数。不带这个头时保持原有响应，每次提交各建任务。

- 断线后在同一个实例、同一账号下带原请求头查询回执。可换用同账号的有效令牌，当前仍须对目标目录有离线下载和写入权限。查询返回 404 表示没有找到可见的回执，原请求可能仍在途中。不要仅凭 404 换一个编号重发。旧版服务、切换账号或实例、恢复较早备份时，先人工核对任务。
- 需要接着整理文件时，建议把原请求的 `dst` 编码后随查询传入。Lumibox 会用当前账号的根目录解析该路径，如果与原任务的全局目标不同，返回 404。省略 `dst` 时仍检查原目标的权限，但不核对用户路径是否指向原处。
- 在支持回执的同一数据库中，同一账号带原编号和相同参数重发，得到原任务及原创建时间。目标按全局路径核对，链接、种子内容和名称、所选工具及命名规则都参与比较。请求编号在两条接口间共用。参数不同返回 409（`idempotency_conflict`）。编号为空、重复传头、格式不对或带编号提交多个链接返回 400。
- 清除任务后请求编号仍保留。只有收到 410 且错误码为 `receipt_gone`，才能确认原任务记录已清除。这不能证明下载工具中的任务或已存的文件也已删除。404（`not_found`）不表示已清除。要重试失败或取消的任务，请用 `POST /tasks/{id}/retry`。回执防止重复创建 Lumibox 任务，不能保证外部下载器或存储只执行一次。MCP 的 `offline_download` 不使用此请求头。

**对象存储上的批量改名**。外层文件夹也改名、整棵目录都在同一个 S3 存储上时，Lumibox 把 `inside` 里的改名合在一起，每个文件只复制一遍。通过可写别名或加密层访问同一个 S3 存储也一样。大文件可能分段复制。外层文件夹不改名时会逐项处理，文件和它所在的子文件夹都改名时，同一文件可能复制多次。

中断后接着改时，如果新位置已有同名文件，Lumibox 会核对大小和 ETag。分段复制或服务端加密可能使相同内容的 ETag 不同。无法确认时两边的文件都会保留，请核对后再试。

**离线下载的命名规则 `place`**：不带时原样存进 `dst`。带上时，`dst` 写作品自己的文件夹（例如 `/影视/雾港来信 (2021)`，没有会自动建），下完存进去时直接是标准的名字：

```json
{"urls": ["magnet:?xt=urn:btih:…"], "dst": "/影视/群星渡口 (2023)",
 "place": {"kind": "series", "name": "群星渡口", "season": 1, "label": "2160p"}}
```

| 字段 | 说明 |
| --- | --- |
| `kind` | `movie` 电影，`series` 剧集，`comic` 漫画，`novel` 小说，`item` 其他 |
| `name` | 电影写“片名 (年份)”，剧集写片名，漫画和小说写书名（不带作者），其他写想叫的名字。不能带斜杠，最多 200 字节 |
| `author` | 只用在漫画、小说上，最多 40 字节。整本一个文件时叫“书名 (作者)” |
| `keep` | 为 `true` 时里面的文件都保持原名，只去掉种子最外面那层文件夹。`item` 不能写 |
| `season`、`season_to` | 用在剧集上，0 到 99（0 是特别篇）。只写 `season` 就是这一季；两个都写是多季包，每个文件看它自己写的季，没写的保持原名；都不写时也这样 |
| `episode`、`episode_to` | 用在剧集上，0 到 9999，里面只有一个视频时才用；`episode_to` 是双集的后一集。不写就从文件名里认 |
| `label` | 清晰度，例如 `2160p`，和已有的撞名时加在名字后面。不写就从文件名里认。漫画、小说不用它 |

漫画、小说没有另外的数字字段：`season`、`season_to` 是第几卷，`episode`、`episode_to` 是第几话（第几章），都是 0 到 9999 的整数。第 7.5 话写不进来，不写就从文件名里认。例如一套十二卷的漫画：

```json
{"urls": ["magnet:?xt=urn:btih:…"], "dst": "/漫画/星港漫游 (林某)",
 "place": {"kind": "comic", "name": "星港漫游", "author": "林某", "season": 1, "season_to": 12}}
```

- `movie`：最大的视频叫 `片名 (年份).mkv`。有两个差不多大的（上下集、装着两部）说不准，都保持原名。
- `series`：认得出第几集的叫 `Season 01/片名 S01E02.mkv`，双集是 `S01E01-E02`；认不出的、番外和特辑保持原名。
- `item`：单个文件改叫这个名字，几个文件放进这个名字的文件夹。
- `comic`、`novel`：认得出的叫 `书名 Vol.01.cbz`、`书名 Ch.001.zip`、`书名 Vol.02 Ch.007.5.pdf`，几卷放在一个文件里的叫 `书名 Vol.01-03.cbz`；整本一个文件的叫 `书名 (作者).epub`，几种格式各留各的。漫画里直接装着图片的文件夹算一话，只改文件夹的名字；没有文件夹、直接一堆图片的，放进一层文件夹。
  - 都放在 `dst` 下面这一层，不留子文件夹：认不出第几卷第几话的保持原名，前面接上原来文件夹的名字。小说旁边的使用说明一类的 `.txt` 放进 `Other/`，插图留在原来的文件夹里。
  - 只写着数字的（`05.cbz`）要写了 `season`、`season_to`（或 `episode`、`episode_to`）才知道是卷还是话。里面只有一个能改名的，以写的卷和话为准。
  - 番外、特典、外传、另一部作品的、分不清谁是谁的，都保持原名。
  - 撞名时整个名字加 ` (2)`，图片文件夹整个换名字；格式不同的不算撞名。
- 电影和剧集：种子最外面那层文件夹去掉；同名的字幕、外挂音轨跟着视频改；小的花絮、样片放进 `Other/`；其余文件保持原名。原盘（`BDMV`、`VIDEO_TS`）里一个都不改。
- 已经有同一部、同一集时存成 `片名 (年份) - 2160p.mkv`，还重名就再加 ` (2)`，不覆盖、不跳过。
- 写得不对时返回 400，一个任务都不建。任务的标题是 `离线下载 <name>`。

## 下载

| 路径 | 说明 |
| --- | --- |
| `GET /d/<路径>` | **令牌**。用会话或签名（`?e=&k=&u=&s=`，用限定了目录的令牌签的还有 `l=`，都不能改）访问；能跳转的 302 到直链，否则由服务器代理（支持 Range）。`?download=1` 强制下载 |
| `GET /p/<路径>` | **令牌**。同上，但总是由服务器代理（预览文本时用） |
| `GET /ad/<压缩包路径>?inner=<包内路径>` | **令牌**。读出压缩包里的一个文件 |
| `GET /ad/<漫画路径>?pages=1` | **令牌**。漫画压缩包（`.cbz`、`.cbr`、`.cb7`、`.cbt`）里的图片和 `ComicInfo.xml` 依次发来，每一项是：名字的字节数（4 字节，大端）、名字、内容的字节数（8 字节，大端）、内容。中途读不下去时断开连接 |
| `GET /t/<路径>?v=<大小>-<修改时间>` | **令牌**。图片的缩略图（JPEG，长边 320 像素），权限和 `/d/` 一样。不能生成缩略图的文件返回 415，`code` 为 `unsupported` |
| `POST /api/v1/fs/links` | **令牌**。给选中的文件和文件夹里的每个文件签下载地址：`{paths:[路径]}`（最多 1000 项）→ `{files:[{name, url, size, hashes?}], expires_at, skipped, name}`。`files[].name` 是相对路径，`url` 到 `expires_at` 为止不用登录就能下载。核对规则和 `/fs/zip` 一样，没有总大小的上限 |
| `POST /api/v1/fs/zip` | **令牌**。打包下载的第一步：`{paths:[路径]}`（最多 1000 项）→ `{url, name, files, size, skipped}`。服务器按当前权限把要打包的内容走一遍：选中的项本身看不见、被隐藏、不能读，或者它所在的目录、它自己（目录时）设了密码没解锁，整个请求失败（403，没解锁时 `code` 为 `password_required`）；往下走时，隐藏的和看不见的项直接略过，没有下载权限的文件和没解锁的密码目录不打进包里，计入 `skipped`。超过 10000 个文件和目录，或者文件总大小超过 20 GiB 时返回 413，`code` 为 `too_large`。`url` 5 分钟内有效，只给同一个用户（或访客）用 |
| `GET /api/v1/fs/zip/{id}` | **令牌**。打包下载的第二步：用同一个身份重新判定一遍，然后边读边写 zip（`application/zip`，作为附件下载）。目录在包里以 `/` 结尾；小于 16 MiB 且不是已压缩格式的文件用 Deflate 压缩，其余原样存入。个别文件打不开时跳过，并在包末尾附上 `未能打包的文件.txt`；读到一半出错或客户端断开时中断连接 |
| `GET /vd/<路径>?v=<版本编号>` | 文件的一个历史版本，权限和 `/fs/versions` 一样，总是由服务器代理（支持 Range）。`?download=1` 强制下载 |
| `GET /sd/<分享编号>/<分享内路径>` | 分享里的下载；`download=1` 当作附件，`thumb=1` 是图片的缩略图 |
| `/dav/…` | WebDAV（用户名 + 应用密码）。和 API 令牌一样只能走 HTTPS：明文连接上一律返回 403，并且不要求认证（客户端不会弹框让人把密码填进明文连接） |

## 任务（登录）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/tasks?all=1` | **令牌**。自己的任务，管理员加 `all=1` 看全部。返回 `[{id,kind,state,can_pause?,title,done_items,total_items,done_bytes,total_bytes,speed,error,created_at,started_at,finished_at,kept?}]`。`kept` 是留在临时目录里的字节数。`state` 可为 waiting / running / paused / succeeded / failed / canceled。`kind` 包括 copy / move / rename / decompress / offline / index / usage / duplicates / hash |
| GET | `/tasks/{id}` | **令牌**。同上，多一个 `failures:[{path,error}]` |
| POST | `/tasks/{id}/pause` | **令牌**。暂停排队或下载中的离线任务，成功返回 `{ok:true}`。只在 `kind=offline` 且 `can_pause=true` 时显示暂停按钮。文件开始存入网盘后无法暂停。已暂停的任务再次暂停仍返回成功 |
| POST | `/tasks/{id}/resume` | **令牌**。继续 `state=paused` 的离线任务，成功返回 `{ok:true}`。任务重新排队，有空位后开始下载。已排队或运行中的任务不会重复创建 |
| POST | `/tasks/{id}/cancel` / `/tasks/{id}/retry` | **令牌**。取消的返回和下面删除的一样。可以取消已暂停的任务。运行中的离线下载会在后台取消。下载工具里的任务没清掉时，已取消的任务会在 `error` 里说明。失败后重试会尽量沿用已有进度。取消后重试会先清理旧任务，再重新下载。取消前已经存好的文件会按实际存入的路径读取核对。内容相同的跳过，缺失的补回，同名但内容不同的另存。核对失败会保留下好的文件供重试 |
| DELETE | `/tasks/{id}` | **令牌**。删除已结束的任务 → `{ok, warning?}`。离线下载的，下载工具里的那个和没存进网盘的文件一起删；任务删掉了、下载工具里的没删掉（例如连不上）时带 `warning`，是给人看的一句话，这时要自己去下载工具里删 |
| POST | `/tasks/clear` | **令牌**。清掉自己已结束的任务（管理员加 `?all=1`）；限定了目录的令牌只清掉它看得到的。返回同上 |

暂停和继续都要求目标目录在令牌范围内，并具备离线下载和写入权限。两个请求都无需请求体。下载器未及时确认时，重新查询 `GET /tasks/{id}` 核实状态。已暂停的任务不占下载名额，重启后仍保持暂停，也不会被清空。若要删除它的记录，先取消，等状态变为 `canceled` 后再删除。删除记录不会删除已存入网盘的文件。

aria2、qBittorrent 和 Transmission 会尝试继续原下载任务。内置 HTTP 下载会核验本地断点、已下载的内容和来源版本。来源需要支持分段读取，并提供强 ETag 或可用于校验的 Last-Modified。断点不可用、文件变化或对方忽略范围请求时，会从头下载。

## 分享

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/shares?all=1` | **令牌**。自己的分享（管理员加 `all=1` 看全部，这时 `paths` 从整个网盘算起，不加时从自己的根目录算起）：`[{id,creator,paths,has_password,expires_at,max_access,accessed,allow_download,allow_preview,proxy,remark,disabled,created_at,valid}]` |
| POST | `/shares` | **令牌**。`{id?, paths, password?, expires_at, max_access, allow_download, allow_preview, proxy, remark}` → 分享；`password` 不传或为 null 表示不设 |
| GET | `/shares/{id}/visits` | **令牌**。访问记录，只有创建的人和管理员能看 → `{items:[{at,ip,from,action,path}], days:[{day,visits,downloads}], today, keep}`；`from` 是 self（本机）、lan（局域网）、wan（外网），`action` 是 open、view、download，`path` 是分享内的路径；`days` 只有有人来过的日子，`keep` 是保留天数（0 表示不清理） |
| PUT | `/shares/{id}?all=1` | **令牌**。同上；`password` 为 null 表示不修改，空字符串表示去掉。`all=1` 和列表里的一样：把“全部”里看到的存回去时要加上。`paths` 照列表里的原样交回来就是不动；管理员改过根目录、已经在自己根目录外面的返回 403 |
| DELETE | `/shares/{id}` | **令牌**。|
| GET | `/s/{id}` | 公开：`{id, has_password, unlocked, expires_at, allow_download, allow_preview, creator, title}`，失效时 404 |
| POST | `/s/{id}/unlock` | 公开：`{password}` |
| GET | `/s/{id}/list?path=` | 公开：`{path, items, readme}`，`items` 同文件列表，没有 `sign` |
| GET | `/s/{id}/photo?path=` | 公开：分享里一张照片的拍摄信息，同 `/fs/photo`，没有坐标 |
| GET | `/receive-links?all=1` | 自己的收文件链接（管理员加 `all=1` 看全部，这时 `path` 从整个网盘算起）：`{items:[{id, creator, path, title, has_password, expires_at, max_size, max_files, max_total, exts, files, bytes, last_at, disabled, created_at, valid, full}]}`。大小是字节数，0 表示不限；`files` 和 `bytes` 是一共收了多少 |
| POST | `/receive-links` | `{path, title, password?, expires_at, max_size, max_files, max_total, exts, disabled}`；需要这个目录的分享和写入权限 |
| PUT / DELETE | `/receive-links/{id}?all=1` | 修改（`password` 为 null 表示不改，空字符串表示去掉）或删除。`all=1` 和列表里的一样：把“全部”里看到的存回去时要加上 |
| GET | `/r/{id}` | 公开：`{title, has_password, unlocked, creator, expires_at, max_size, exts, full, left_files?, left_bytes?}`，没输密码时只有前三项；失效时 404 |
| POST | `/r/{id}/unlock` | 公开：`{password}` |
| POST | `/r/{id}/uploads` | 公开：`{name, size, mtime, visitor}` → `{id, chunk_size, received}`。`visitor` 是浏览器自己生成的随机串（16～64 个字符），相同的才能接着传；`bad_type`、`too_large`、`full`、`rate_limited` 表示不收的原因 |
| PUT / POST / DELETE | `/r/{id}/uploads/{up}/{index}`、`…/{up}/complete`、`…/{up}` | 公开：传一片、提交、放弃，同分片上传。提交成功只返回 `{ok:true}`，不说存成了什么名字 |

## 管理（管理员）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET/POST | `/admin/users` | 列表 `[{id,name,role,root,disabled,groups,totp,passkeys,created_at}]`；新建 `{name,password,role,root,disabled,groups}` |
| PUT/DELETE | `/admin/users/{id}` | 修改（`password` 为空表示不改）/ 删除 |
| GET/POST | `/admin/groups` | `[{id,name}]`；新建 `{name}` |
| PUT/DELETE | `/admin/groups/{id}` | |
| GET/POST | `/admin/rules` | `[{id,subject_kind,subject_id,path,actions,effect}]`；`subject_kind`：user / group / guest / everyone；`effect`：allow / deny；`actions` 见 `/admin/actions` |
| PUT/DELETE | `/admin/rules/{id}` | |
| GET | `/admin/actions` | 全部动作名 |
| GET/PUT | `/admin/metas` | 列表；保存一条 `{path, password?:{value,self}, hide?:{value:[正则],self}, readme?:{value,self}, header?:{value,self}, sort?:{value,self}, view?:{value,self}}`（`password.value` 为空表示保留原密码） |
| DELETE | `/admin/metas?path=` | |
| GET | `/admin/storages/usage?refresh=1` | 设了显示用量的存储的用量，按存储编号：`{used,total,objects,class_a,class_b,scope?,supported,error?,at}`，不知道的项为 -1。结果缓存 10 分钟，`refresh=1` 强制重新查 |
| GET/POST/PUT/DELETE | `/admin/storages`、`/admin/drivers` | 见 v0.1。存储多了 `quota`（`{show,capacity,class_a,class_b}`，0 表示不设）；修改时不带 `quota` 表示不改。存储多了 `proxy`（出口代理的地址，例如 `socks5h://192.0.2.10:1080`，空表示直接连；只认 http、https、socks5、socks5h）；修改时不带 `proxy` 表示不改，传空串表示不用代理（用户名和密码一起清掉）。代理要认证时带 `proxy_user` 和 `proxy_password`：不带表示不改，`proxy_user` 传空串表示不用认证，`proxy_password` 传空串也表示不改；账号密码也可以直接写进地址（`socks5h://用户名:密码@主机:端口`，特殊字符按 URL 编码），保存时拆开存，地址里的优先。响应里只有 `proxy`（不含账号密码）、`proxy_user` 和 `proxy_password_set`，密码存在凭据库里，不回显。存储多了 `groups`（组编号列表）：非空时只有这些组的成员和管理员能访问这个存储，权限规则也放不开；空表示只看规则。被存储引用的组不能删除。`trash` 是回收站设置：空表示按存储类型的默认，`on` 打开，`off` 关掉，修改时不带表示不改；响应里的 `trash_kind` 说明删除方式（`native` 自带回收站，`move`、`copy` 可以由 Lumibox 放，`none` 不支持）。`icon` 是自定义图标：空表示按存储类型显示，否则写成“图标名”或“图标名/颜色名”（小写字母、数字和连字符，比如 `photo`、`folder/green`），图标名也可以是某个存储类型的短名；目录列表里的挂载点也带这个字段。新建存储、改了本地目录的路径时，目录还不存在就返回 409 `dir_missing`，什么都不保存；确认要新建的，带上 `create_dir: true` 再提交一次。不能代建的（上一级也不存在、在容器自己的文件系统或内存里、没有权限）返回 400 并说明原因 |
| GET/PUT | `/admin/settings/{section}` | **设置令牌**。`site`：`{title,welcome,custom_css}`；`guest`：`{enabled,root}`；`links`：`{ttl_hours}`；`tasks`：`{transfer_workers,offline_workers,decompress_workers}`；`index`：`{auto_sync}`；`trash`：`{days}`（回收站保留天数，0 表示不自动清理）；`activity`：`{days}`（操作记录保留天数，0 表示一直保留）；`versions`：`{count, days}`（每个文件留几份历史版本、留多少天；`count` 为 0 表示不留，`days` 为 0 表示不按时间清理）；`traffic`：`{quota_gb,count,alert,tz}`，每月流量额度（0 是没有）、额度只算发出（`out`）还是收发都算（`both`）、用到百分之几时提醒、按哪个时区算一天；`limits`：`{download, upload, task, from, to, tz}`（限速，单位 KB/s，0 表示不限，最低 16；`from`、`to` 是 `08:00` 这样的写法，都为空表示全天；马上生效）；`login`：`{idle_minutes, max_minutes}`（登录有效期，闲置多久退出、从登录起最多多久必须重新登录，0 表示不限制；出厂是 7 天和 30 天） |
| GET / POST | `/admin/schedules` | 定时任务。返回 `{items:[{id, kind, when, params, enabled, next, last_at, last_task, last_state, last_end, last_error, last_result, skipped_at, held}]}`（`held` 是同步停下来等人确认的有几个文件）。新建：`{kind, when, params, enabled, passphrase}`。`when`：`{every, tz}` 加上 `hours`（`hour`：1、2、3、4、6、8、12）、`at`（`day` / `week` / `month`，例如 `03:00`）、`weekday`（`week`，0 是星期日）、`day`（`month`）。`kind` 和 `params`：`index` `{paths, ignore}`；`backup` `{dst, keep}`，口令放在 `passphrase`，不返回；`sync` `{src, dst, mirror, max_delete, exclude}`，`exclude` 是排除规则，一项一条。目录都是从整个网盘算起的路径；`backup`、`sync` 的目录要在保存的人的根目录里，他也要有权限 |
| PUT / DELETE | `/admin/schedules/{id}` | 修改（内容和新建一样，`passphrase` 为空表示不改）或删除 |
| POST | `/admin/schedules/{id}/run` | 立即运行一次；上一次还没结束时返回 409。`{approve}` 可选：同步停下来等确认时，交回预演给的 `digest`，要删的还是那一份就删 |
| POST | `/admin/schedules/preview` | 预演一次同步，不动任何文件。`{id, params}`，`id` 是正在改的定时任务，新建时是 0。返回一行一个 JSON：先是若干行 `{looked}`（看过几项），最后一行是 `{error}` 或者 `{result:{add, update, delete, dirs, failed, errors, why, held, digest}}`；`add`、`update`、`delete` 是 `{files, bytes, items:[{path,dir,files,size}], more}`，`why` 是这次为什么不删多出来的，`held` 表示同意之后就能删 |
| GET / PUT | `/admin/notify` | 通知设置：`{lang, off, events, channels}`。`lang` 是通知用的语言（`zh-CN` / `en`），`off` 是不要的事件；`events` 列出全部事件：`storage`、`task`、`offline`、`receive`、`login`、`traffic`。`channels` 按渠道名给出 `{enabled, saved, config, secrets_set, host, last}`，凭据不回显，`last` 是最近一次发送的时间和错误。PUT 只改 `lang` 和 `off` |
| PUT / DELETE | `/admin/notify/{channel}` | 保存或移除一个渠道，`{enabled, config}`。`webhook`：`url`、`auth`；`telegram`：`token`、`chat_id`；`feishu`：`url`、`secret`；`email`：`host`、`port`、`security`（`tls` / `starttls` / `none`）、`user`、`password`、`from`、`to`；一台设备的推送 `push-<指纹>`：`device`（显示的名字）、`endpoint`、`p256dh`、`auth`，指纹是推送地址 SHA-256 的前 8 个字节（十六进制），`config.gone` 是 `1` 表示推送服务说已经失效。凭据留空表示不改，换了接收地址的要重新填 |
| GET | `/admin/notify/push-key` | 浏览器打开推送时要的公钥（VAPID）：`{key}` |
| POST | `/admin/notify/{channel}/test` | 用给出的配置（留空的凭据用已保存的）立即发一条测试通知，不保存。Webhook 收到的是 `{event, title, text, site, link, time}`，填了 `auth` 时放在 `Authorization` 请求头里；返回 2xx 算送到 |
| GET | `/admin/traffic` | 经过服务器的流量：`{days:[{day,in,out}], month:{in,out}, by:{storages,users,sources}, zone}`。`days` 是近 30 天，`by` 是本月分开的合计 `{id,name,in,out}`，`name` 为空表示已经删掉（`id` 为 0 是访客）；`sources` 的 `name` 是 `web`、`api`、`webdav`、`share`、`task` |
| GET | `/admin/versions` | 历史版本的设置和占用：`{count, days, storages:[{mount,count,bytes}]}` |
| GET | `/admin/activity?q=&group=&user=&before=` | 操作记录，从新到旧每页 100 条：`{items:[{id,at,user_id,user,via,client,ip,action,targets,n,detail}], next, days}`。`group` 是类别（`auth`、`file`、`share`、`user`、`storage`、`setting`、`task`），也就是 `action` 点号前面的部分；`user` 是用户编号，0 表示没有账号的；`q` 在路径、名字、说明、用户名和 IP 里找。`via`：`web` / `token` / `mcp` / `webdav` / `share` / `system`；`targets` 最多 50 个，`n` 是实际的个数。`auth.token_update`、`auth.app_update` 的 `detail` 是一段 JSON，只写改过的几项：`name` 是新名字，`paths`、`expires_at` 是 `[改之前, 改之后]`，`read_only`、`allow_settings` 是改之后的值。`next` 不为 0 时传给 `before` 取下一页 |
| PUT | `/admin/site/logo` | 请求体是图片（PNG、JPEG、GIF，不超过 1 MiB）→ `{logo}`（更新时间）。服务器按比例缩放到 256×256 以内、居中放在透明底上，重新编码成 PNG |
| DELETE | `/admin/site/logo` | 恢复默认标志 |
| GET/PUT | `/admin/oidc` | `[{id,name,issuer,client_id,client_secret,auto_register,default_group}]`（`client_secret` 不回显，保存时为空表示不改） |
| GET/PUT | `/admin/offline` | `{default, temp_dir, tool_temp_dir, tools:[{slug,name,enabled,fields:[表单字段],config}]}`；保存 `{default, temp_dir, tool_temp_dir, tools:[{slug,enabled,config}]}`（凭据字段为空表示不改）。`temp_dir` 是本机的临时下载目录，要写绝对路径，空表示用数据目录下的 `offline/`；`tool_temp_dir` 是外部工具看到的同一个目录，空表示两边路径一样。`default` 是启用了的工具的 `slug`，空表示不指定，按链接自动选。`default`、`temp_dir`、`tool_temp_dir` 不带表示不改，传空串表示清空 |
| GET | `/admin/index` | **设置令牌**。`{count}` |
| POST | `/admin/index/build` | **设置令牌**。`{paths, ignore, depth}` → `{task}` |
| POST | `/admin/index/clear` | |
| POST | `/admin/links/revoke` | **设置令牌**。作废所有已签发的签名链接 |
| POST | `/admin/backup` | `{passphrase}` → zip 文件下载 |
| POST | `/admin/restore` | 请求体是备份文件，口令放在 `X-Backup-Passphrase` 请求头里（URL 编码），不放在地址里 → `{restart_required:true}` |
| GET | `/admin/update` | 检查更新和升级的状态 `{current, latest, url, newer, checked_at, can_apply, reason, dev, auto, state, error, notice}`。`state`：`idle` / `checking` / `downloading` / `restarting`；`can_apply` 为假时 `reason` 说明原因（仍然可以检查更新）；`auto` 为真表示自动升级 |
| PUT | `/admin/update` | `{auto}`：选自动升级（`true`）或手动升级（`false`，默认）→ 同上。这个构建不能升级时不能选自动升级 |
| POST | `/admin/update/check` | 立即去 GitHub Releases 检查最新版本 → 同上；失败时返回 502 和原因 |
| POST | `/admin/update/apply` | 开始升级（202）：在后台下载本平台的程序和签名、校验通过后切换过去，页面轮询 `/admin/update` 看进度。正在检查或升级时返回 409 |

## 健康检查

`GET /healthz`（不在 `/api/v1` 下，不需要登录）返回 `ok`，给容器和负载均衡用。

## MCP

`POST /mcp`，JSON-RPC 2.0，按 MCP 的 Streamable HTTP 传输（只用单次 JSON 响应，不开 SSE）。

- 只认 `Authorization: Bearer lbx_…` 里的 API 令牌；登录密码、会话 cookie、应用密码都不行。和 HTTP 接口一样只能走 HTTPS（见“用 API 令牌调用”）。带了别的站点的 `Origin` 会被拒绝。
- 支持的协议版本：`2025-11-25`、`2025-06-18`、`2025-03-26`、`2024-11-05`。
- 方法：`initialize`、`ping`、`tools/list`、`tools/call`；通知（没有 `id` 的消息）返回 202。
- 令牌的限制（目录、只读、能否改设置）和用户自己的授权规则同时生效；`tools/list` 只列出这个令牌能用的工具。

| 工具 | 说明 |
| --- | --- |
| `list_directory` | 列目录 |
| `get_info` | 文件或目录的信息 |
| `search` | 搜索（用索引） |
| `read_file` | 读取文件，最多 1 MiB；文本按 UTF-8 返回，其余返回 base64 |
| `get_download_link` | 签名下载链接，不用登录就能下载 |
| `create_directory` / `write_file` / `rename` / `copy` / `move` / `delete` | 写操作；`write_file` 最多 32 MiB，内容可以是文本或 base64 |
| `offline_download` | 离线下载 |
| `list_shares` / `create_share` / `delete_share` | 分享 |
| `list_tasks` / `get_task` / `cancel_task` | 后台任务 |
| `get_settings` / `update_settings` | 站点、访客、链接、任务、搜索的设置（只合并传入的字段）；需要管理员令牌并允许修改设置 |
| `list_storages` / `set_storage_enabled` | 查看存储、启用或停用；同上 |
| `build_search_index` / `revoke_all_links` | 重建搜索索引、作废全部签名链接；同上 |

