# Lumibox HTTP 接口

所有接口在 `/api/v1` 下，请求和响应都是 JSON（上传除外）。
- 失败时用对应的 HTTP 状态码，响应体是 `{"error":{"code":"…","message":"…"}}`。`message` 是中文，界面显示时翻译。
- 写请求（非 GET/HEAD）必须同源（浏览器会自动带 `Origin`）。
- 登录状态放在 HttpOnly cookie 里，前端不用管令牌。
- 路径一律是“用户看到的路径”（已经去掉用户根目录），以 `/` 开头。

下文“登录”表示必须登录；“访客可用”表示开启访客后没登录也能用（按访客的授权规则判定）。

## 启动和登录

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/boot` | `{needs_setup, site:{title,welcome,logo}, guest:bool, passkey:bool, oidc:[{id,name}], user?, version?, restore_pending?}`；`user` 和 `version` 只在登录后出现 |
| GET | `/site/logo?v=` | 站点标志 PNG（不要求登录）；`v` 取 `/boot` 里的 `site.logo`（更新时间），为 0 表示用默认标志、此时返回 404 |
| POST | `/setup` | `{token,name,password}` → `{user}`，同时登录 |
| POST | `/auth/login` | `{name,password}` → `{user}`；绑定了动态码时返回 `{ticket}`（没有 user） |
| POST | `/auth/login/2fa` | `{ticket,code}` → `{user}`；`code` 可以是 6 位动态码或恢复码 |
| POST | `/auth/passkey/begin` | → `{ceremony, options}`（options 交给 `navigator.credentials.get`，即 `options.publicKey`） |
| POST | `/auth/passkey/finish?ceremony=…` | 请求体是凭据的 JSON（`PublicKeyCredential` 序列化） → `{user}` |
| GET | `/auth/oidc/{id}/start?redirect=/路径` | 302 到身份提供方；回来后 302 到 `redirect`，失败时到 `/@login?login_error=原因代码` |
| POST | `/auth/logout` | |

## 个人（登录）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/me` | `{user, totp:bool, recovery_left, passkeys:[{id,name,created_at,last_used}], app_passwords:[{id,name,prefix,read_only,path,created_at,last_used}], oidc_links:[id], providers:[{id,name}]}` |
| POST | `/me/password` | `{old,new}` |
| POST | `/me/totp/begin` | → `{secret, uri}`（`uri` 是 otpauth:// 地址，前端画二维码） |
| POST | `/me/totp/finish` | `{code}` → `{recovery_codes:[…]}` |
| POST | `/me/totp/disable` | `{password}` |
| POST | `/me/recovery` | `{password}` → `{recovery_codes}`（旧的作废） |
| POST | `/me/passkeys/begin` | → `{ceremony, options}`（交给 `navigator.credentials.create`） |
| POST | `/me/passkeys/finish?ceremony=…&name=…` | 请求体是凭据 JSON |
| DELETE | `/me/passkeys/{id}` | |
| POST | `/me/app-passwords` | `{name, path, read_only}` → `{password, item}`（明文只返回这一次；WebDAV 用户名是登录名） |
| DELETE | `/me/app-passwords/{id}` | |
| GET | `/me/mcp-tokens` | → `[{id,name,prefix,read_only,path,allow_settings,expires_at,created_at,last_used}]` |
| POST | `/me/mcp-tokens` | `{name, path, read_only, allow_settings, expires_at}` → `{token, item, endpoint}`（明文只返回这一次；`allow_settings` 只对管理员有效；`expires_at` 为 0 表示不过期） |
| DELETE | `/me/mcp-tokens/{id}` | 吊销 |
| GET | `/me/oidc/{id}/link` | 302 去绑定单点登录账号 |
| DELETE | `/me/oidc/{id}` | 解除绑定 |
| GET | `/me/progress?path=` | → `{seconds}`（没有记录时 `seconds` 为 null） |
| PUT | `/me/progress` | `{path, seconds}` |
| PUT | `/me/avatar` | 请求体是图片（PNG、JPEG、GIF，不超过 1 MiB）→ `{avatar}`（更新时间）。服务器居中裁成 256×256 并重新编码成 PNG |
| DELETE | `/me/avatar` | 移除头像 |
| GET | `/avatars/{id}?v=` | 头像 PNG（要求登录）；`v` 取 `/boot` 或用户列表里的 `avatar`，为 0 表示没有头像 |

## 文件（访客可用）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/fs/list?path=&refresh=1` | `{path, items, write, perms, meta:{readme,header,sort,view}}`。`items[i]` 是 `{name,size,mtime,is_dir,mount?,virtual?,status?,driver?,driver_name?,icon?,sign?}`（挂载点带上存储类型的短名 `driver`、中文显示名 `driver_name` 和自定义图标 `icon`），`sign` 是签名查询串，拼成 `/d/<路径>?<sign>` 就能在外部播放器等地方直接访问。`perms` 是当前目录上的动作列表（`write`、`rename`、`delete`、`share`、`offline`、`archive`、`copy`、`move`…）。目录有密码且没解锁时返回 403，`code` 为 `password_required` |
| POST | `/fs/unlock` | `{path, password}`：解锁有密码的目录（发一个只对该目录有效的 cookie） |
| GET | `/fs/stat?path=` | 单个对象，形状同 `items[i]` |
| POST | `/fs/mkdir` | `{path, name}` |
| POST | `/fs/rename` | `{path, name}` |
| POST | `/fs/remove` | `{paths}` → `{failed:[{path,error}]}` |
| PUT | `/fs/upload?dir=&name=&overwrite=1&mtime=毫秒` | 请求体是文件内容（流式上传） |
| POST | `/fs/upload/init` | 分片上传：`{dir,name,size,mtime,overwrite}` → `{id, chunk_size, received:[分片序号]}`；同一目录同名同大小的未完成会话会被续上 |
| PUT | `/fs/upload/{id}/{index}` | 上传第 index 个分片（从 0 开始，除最后一片外大小等于 chunk_size） |
| POST | `/fs/upload/{id}/complete` | → 文件信息 |
| DELETE | `/fs/upload/{id}` | 放弃 |
| POST | `/fs/copy` | `{src:[路径], dst, conflict:"skip"|"overwrite"|"rename"}` → `{task}` |
| POST | `/fs/move` | 同上。同一存储内交给驱动；跨存储时逐个文件复制后删除源文件，失败或因同名被跳过的文件留在原处，源目录只在全部搬完后删除 |
| POST | `/fs/batch-rename` | `{dir, pairs:[{from,to}]}` → `{task}` |
| GET | `/fs/video?path=` | 网盘转码好的清晰度 → `{streams:[{key,label,height,hls,url}]}`，按高度从高到低；存储不支持时是空列表。`url` 是下面的播放地址 |
| GET | `/fs/video/play?path=&key=` | 某个清晰度：HLS 时返回改写过的播放列表，整段视频时跳到代取地址 |
| GET | `/fs/video/seg?…` | 代取播放列表里的分片、密钥、子播放列表。地址由服务器生成并签名（绑定请求者、文件、清晰度、上游地址、有效期），不能自己拼；上游内容一律按音视频或二进制返回 |
| GET | `/fs/archive?path=` | 压缩包目录 → `{entries:[{path,size,mtime,is_dir}]}` |
| POST | `/fs/decompress` | `{path, dst, new_dir, conflict}` → `{task}` |
| GET | `/fs/search?q=&scope=/路径` | → `{hits:[{path,name,is_dir,size,mtime}], indexed}` |
| POST | `/fs/offline` | `{urls:[…], dst, tool}` → `{tasks:[id]}`（磁力链、http(s) 地址） |
| PUT | `/fs/offline/torrent?dst=&tool=&name=` | 请求体是 .torrent 文件 → `{task}` |
| GET | `/fs/offline/tools` | 可用的离线下载工具 `[{slug,name}]` |

## 下载

| 路径 | 说明 |
| --- | --- |
| `GET /d/<路径>` | 用会话或签名（`?e=&k=&u=&s=`）访问；能跳转的 302 到直链，否则由服务器代理（支持 Range）。`?download=1` 强制下载 |
| `GET /p/<路径>` | 同上，但总是由服务器代理（预览文本时用） |
| `GET /ad/<压缩包路径>?inner=<包内路径>` | 读出压缩包里的一个文件 |
| `GET /sd/<分享编号>/<分享内路径>` | 分享里的下载 |
| `/dav/…` | WebDAV（用户名 + 应用密码） |

## 任务（登录）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/tasks?all=1` | 自己的任务；管理员加 `all=1` 看全部。`[{id,kind,state,title,done_items,total_items,done_bytes,total_bytes,speed,error,created_at,started_at,finished_at}]`。`state`：waiting / running / succeeded / failed / canceled；`kind`：copy / move / rename / decompress / offline / index |
| GET | `/tasks/{id}` | 同上，多一个 `failures:[{path,error}]` |
| POST | `/tasks/{id}/cancel` / `/tasks/{id}/retry` | |
| DELETE | `/tasks/{id}` | 删除已结束的任务 |
| POST | `/tasks/clear` | 清掉自己已结束的任务（管理员加 `?all=1`） |

## 分享

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/shares?all=1` | 自己的分享（管理员加 `all=1`）：`[{id,creator,paths,has_password,expires_at,max_access,accessed,allow_download,allow_preview,proxy,remark,disabled,created_at,valid}]` |
| POST | `/shares` | `{id?, paths, password?, expires_at, max_access, allow_download, allow_preview, proxy, remark}` → 分享；`password` 不传或为 null 表示不设 |
| PUT | `/shares/{id}` | 同上；`password` 为 null 表示不修改，空字符串表示去掉 |
| DELETE | `/shares/{id}` | |
| GET | `/s/{id}` | 公开：`{id, has_password, unlocked, expires_at, allow_download, allow_preview, creator, title}`，失效时 404 |
| POST | `/s/{id}/unlock` | 公开：`{password}` |
| GET | `/s/{id}/list?path=` | 公开：`{path, items, readme}`，`items` 同文件列表，没有 `sign` |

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
| GET/POST/PUT/DELETE | `/admin/storages`、`/admin/drivers` | 见 v0.1。存储多了 `groups`（组编号列表）：非空时只有这些组的成员和管理员能访问这个存储，权限规则也放不开；空表示只看规则。被存储引用的组不能删除。`icon` 是自定义图标：空表示按存储类型显示，否则写成“图标名”或“图标名/颜色名”（小写字母、数字和连字符，比如 `photo`、`folder/green`），图标名也可以是某个存储类型的短名；目录列表里的挂载点也带这个字段 |
| GET/PUT | `/admin/settings/{section}` | `site`：`{title,welcome,custom_css}`；`guest`：`{enabled,root}`；`links`：`{ttl_hours}`；`tasks`：`{transfer_workers,offline_workers,decompress_workers}`；`index`：`{auto_sync}` |
| PUT | `/admin/site/logo` | 请求体是图片（PNG、JPEG、GIF，不超过 1 MiB）→ `{logo}`（更新时间）。服务器按比例缩放到 256×256 以内、居中放在透明底上，重新编码成 PNG |
| DELETE | `/admin/site/logo` | 恢复默认标志 |
| GET/PUT | `/admin/oidc` | `[{id,name,issuer,client_id,client_secret,auto_register,default_group}]`（`client_secret` 不回显，保存时为空表示不改） |
| GET/PUT | `/admin/offline` | `{default, tools:[{slug,name,enabled,fields:[表单字段],config}]}`；保存 `{default, tools:[{slug,enabled,config}]}`（凭据字段为空表示不改） |
| GET | `/admin/index` | `{count}` |
| POST | `/admin/index/build` | `{paths, ignore, depth}` → `{task}` |
| POST | `/admin/index/clear` | |
| POST | `/admin/links/revoke` | 作废所有已签发的签名链接 |
| POST | `/admin/backup` | `{passphrase}` → zip 文件下载 |
| POST | `/admin/restore?passphrase=` | 请求体是备份文件 → `{restart_required:true}` |
| GET | `/admin/update` | 检查更新和升级的状态 `{current, latest, url, newer, checked_at, can_apply, reason, dev, auto, state, error, notice}`。`state`：`idle` / `checking` / `downloading` / `restarting`；`can_apply` 为假时 `reason` 说明原因（仍然可以检查更新）；`auto` 为真表示自动升级 |
| PUT | `/admin/update` | `{auto}`：选自动升级（`true`）或手动升级（`false`，默认）→ 同上。这个构建不能升级时不能选自动升级 |
| POST | `/admin/update/check` | 立即去 GitHub Releases 检查最新版本 → 同上；失败时返回 502 和原因 |
| POST | `/admin/update/apply` | 开始升级（202）：在后台下载本平台的程序和签名、校验通过后切换过去，页面轮询 `/admin/update` 看进度。正在检查或升级时返回 409 |

## 健康检查

`GET /healthz`（不在 `/api/v1` 下，不需要登录）返回 `ok`，给容器和负载均衡用。

## MCP

`POST /mcp`，JSON-RPC 2.0，按 MCP 的 Streamable HTTP 传输（只用单次 JSON 响应，不开 SSE）。

- 只认 `Authorization: Bearer lbx_…` 里的 MCP 令牌；登录密码、会话 cookie、应用密码都不行。带了别的站点的 `Origin` 会被拒绝。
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

