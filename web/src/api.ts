// 接口封装：失败一律抛出 ApiError，不把错误伪装成正常返回。接口契约见 docs/api.md。
import { t } from "./i18n";

export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string) { super(message); }
}

// ---------- 类型 ----------

export interface User { id: number; name: string; role: "admin" | "user"; root: string; disabled: boolean }
export interface Provider { id: string; name: string }
export interface Boot {
  needs_setup: boolean; site: { title: string; welcome: string; logo?: number };
  guest: boolean; passkey: boolean; oidc: Provider[];
  user?: User; avatar?: number; version?: string; restore_pending?: boolean;
  /** 本人有没有开着“最近”。 */
  recent?: boolean;
  /** 本人的收藏，和 /me/favorites 的一样；服务器没读出来时没有这一项。 */
  favorites?: Favorite[];
  /** 能打开本站的全部地址（对外地址加备用地址），只给管理员。 */
  origins?: string[];
  /** 像是反向代理、却没登记为可信的地址，只给管理员。 */
  untrusted_proxies?: string[];
}
export interface Item {
  name: string; size: number; mtime: string; is_dir: boolean;
  mount?: boolean; virtual?: boolean; status?: string; driver?: string; driver_name?: string; icon?: string; hashes?: Record<string, string>;
  /** 签名查询串，拼成 /d/<路径>?<sign> 就能在外部直接访问 */
  sign?: string;
}
export interface DirMeta { readme?: string; header?: string; sort?: string; view?: string }
/** 一项收藏。locked 时 path 是要先去解锁的目录；denied（没权限了）时是上一次看到的位置。 */
export interface Favorite { id: number; path: string; name: string; is_dir: boolean; state: "ok" | "missing" | "denied" | "locked" }
/** 最近。pos 和 total：视频、音频是秒，分页的文档是页码；total 为 0 表示不知道。 */
export interface ContinueItem { path: string; name: string; pos: number; total: number; at: number }
export interface RecentItem { path: string; name: string; is_dir: boolean; at: number }
/** 差不多同一时间新增到同一个目录里的几项，items 是最近的几个。 */
export interface AddedGroup { dir: string; at: number; from: number; n: number; items: RecentItem[] }
export interface RecentReply { on: boolean; continue: ContinueItem[]; opened: RecentItem[]; added: AddedGroup[] }
export interface ListReply { path: string; items: Item[]; write: boolean; perms?: string[]; meta?: DirMeta; vault?: { path: string; lock_after: number } | null;
  /** 在这里删除会怎样：trash 移到 Lumibox 的回收站，native 进网盘自带的回收站，permanent 不能恢复。 */
  delete?: DeleteMode; trash_days?: number }
export type DeleteMode = "trash" | "native" | "permanent";
/** 回收站里的一项。path 是原来的位置；lost 是不清楚原来在哪里、只给管理员看的。 */
export interface TrashItem { id: number; path: string; name: string; is_dir: boolean; size: number; mtime: number; deleted_at: number; by?: string; lost?: boolean }
export interface Field {
  name: string; label: string; type: "string" | "number" | "bool" | "select" | "text" | "dir" | "dirs";
  default?: string; options?: string[]; required?: boolean; secret?: boolean; help?: string;
  /** 凭据可以随机生成："auto" 新建时预先填好（留空服务器也会生成），"offer" 只给一个生成按钮。 */
  generate?: "auto" | "offer";
}
export interface DriverInfo { slug: string; name: string; category: string; fields: Field[]; trash: TrashKind }
/** 存储的删除方式：move、copy 可以由 Lumibox 放回收站（copy 要整份复制，默认不放），native 自带回收站，none 不支持。 */
export type TrashKind = "none" | "native" | "move" | "copy";
export interface Storage {
  id: number; mount_path: string; driver: string; config: Record<string, unknown>; secrets_set: string[];
  remark: string; icon: string; order: number; cache_ttl: number; disabled: boolean; groups: number[]; quota?: Quota;
  /** 出口代理的地址、用户名；密码不回显，只报告设了没有。 */
  proxy?: string; proxy_user?: string; proxy_password_set?: boolean; status: string; error?: string;
  /** 回收站设置：空表示按存储类型的默认。 */
  trash?: "" | "on" | "off"; trash_kind?: TrashKind;
}
export type StorageInput = Omit<Storage, "id" | "secrets_set" | "status" | "error" | "quota" | "proxy_password_set" | "trash_kind"> & {
  quota?: Quota;
  /** 出口代理的密码：留空表示不修改。 */
  proxy_password?: string;
  /** 本机目录还不存在时替他建好（先收到 dir_missing，用户确认了才带）。 */
  create_dir?: boolean;
};
/** 存储的额度设置。0 表示不设。 */
export interface Quota { show: boolean; capacity: number; class_a: number; class_b: number }
/** 存储的用量；不知道的项为 -1。 */
export interface UsageReport { used: number; total: number; objects: number; class_a: number; class_b: number; scope?: string; supported: boolean; error?: string; at: string }
export interface Site { title: string; welcome: string; custom_css: string }

export interface Passkey { id: string; name: string; created_at: number; last_used: number }
export interface VideoQuality { key: string; label: string; height: number; hls: boolean; url: string }
export interface MCPToken { id: number; name: string; prefix: string; read_only: boolean; paths: string[]; allow_settings: boolean; expires_at: number; created_at: number; last_used: number }
export interface AppPassword { id: number; name: string; prefix: string; read_only: boolean; paths: string[]; created_at: number; last_used: number }
export interface Me {
  user: User; totp: boolean; recovery_left: number; passkeys: Passkey[] | null; app_passwords: AppPassword[] | null;
  oidc_links: string[] | null; providers: Provider[] | null;
  /** 单点登录绑定要从这个地址打开本站才行；服务器看着就是从那里来的，没有这一项。反向代理改写了 Host 时也会有，见 bindElsewhere。 */
  oidc_at?: string;
}

/** 一条操作记录。targets 最多 50 个，n 是实际的个数；detail 按动作解释（新名字、目标目录、失败原因等）。 */
export interface ActivityEvent { id: number; at: number; user_id: number; user: string; via: string; client: string; ip: string; action: string; targets: string[]; n: number; detail: string }

export type SettingsSection = "guest" | "links" | "login" | "tasks" | "index" | "trash" | "activity" | "versions" | "limits" | "traffic";
/** 一个历史版本。mtime 是这份内容自己的修改时间，at 是被覆盖的时间，都是秒。 */
export interface FileVersion { id: number; size: number; mtime: number; at: number }
/** 历史版本的设置，和每个存储占了多少空间。 */
export interface VersionUsage { count: number; days: number; storages: { mount: string; count: number; bytes: number }[] }
/** 限速，KB/s，0 表示不限；from、to 为空表示全天。 */
export interface TrafficRow { id?: number; name: string; in: number; out: number }
export interface TrafficStats { days: { day: string; in: number; out: number }[]; month: { in: number; out: number }; by: { storages: TrafficRow[]; users: TrafficRow[]; sources: TrafficRow[] }; zone: string }
export interface TrafficQuota { quota_gb: number; count: "out" | "both"; alert: number; tz: string }
export interface Limits { download: number; upload: number; task: number; from: string; to: string; tz: string }
export type Conflict = "skip" | "overwrite" | "rename";
export interface ArchiveEntry { path: string; size: number; mtime: string; is_dir: boolean }
/** 占用分析里 dir 这一层：子目录从大到小；own 是直接放在这一层的文件；top 是整个目录里最大的文件。 */
export interface SpaceReport {
  path: string; dir: string; at: number; indexed: boolean; skipped: number; failed: number;
  size: number; files: number; own: number; own_files: number; more: number;
  dirs: { name: string; size: number; files: number }[];
  top: { path: string; size: number; mtime: number; delete?: DeleteMode }[];
}
/** 找重复文件的结果：每组内容一样；unsure 是大小和别的一样、但没有能比较的校验值的文件数。 */
export interface DupsReport {
  path: string; at: number; indexed: boolean; skipped: number; failed: number; read: boolean; unsure: number; unsure_size: number; more: number;
  groups: { size: number; files: { path: string; mtime: number; delete?: DeleteMode }[] }[];
}
/** 照片或视频里记录的拍摄信息，没有的项不出现。zone 是 Z 时 taken 是世界时，否则是拍摄时当地的钟点。 */
export interface PhotoInfo {
  taken?: string; zone?: string; make?: string; model?: string; lens?: string;
  f_number?: number; exposure?: number; bias?: number; iso?: number; focal?: number; focal_35?: number;
  width?: number; height?: number; gps?: { lat: number; lon: number; alt?: number };
}
/**
 * 照片视图的内容。items 的每一项是 [目录序号, 文件名, 大小, 修改时间, 拍摄时间, 拍摄时间是不是当地的钟点]，看不到的是 0；
 * 带着上次的 gen 去问时没有 items，只有新读到的 taken：[第几项, 拍摄时间, 是不是当地的钟点]。
 */
export interface PhotosReply {
  gen: number; seq: number; scanning: boolean; reading: number; failed?: number; more?: number;
  dirs?: string[]; delete?: (DeleteMode | "")[]; items?: ([number, string, number, number, number, number] | 0)[]; taken?: [number, number, number][];
}
/** 一条搜索结果；mtime 是秒，0 表示不知道。mount 是存储的挂载点，不能改名、移动、删除。 */
export interface SearchHit { path: string; name: string; is_dir: boolean; size: number; mtime: number; sign?: string; mount?: boolean }
/** dirs 是结果所在的每个目录里能做什么；more 表示还有没列出来的。 */
export interface SearchReply { hits: SearchHit[]; more: boolean; dirs: Record<string, { write: boolean; perms: string[]; delete?: DeleteMode }>; trash_days: number; indexed: number }
export interface Tool { slug: string; name: string }

export type TaskState = "waiting" | "running" | "paused" | "succeeded" | "failed" | "canceled";
/** 一个文件已经知道的校验值；task 不为 0 时正在算 */
export interface FileHashes { hashes: Record<string, string>; task: number }
export interface FileLink { name: string; url: string; size: number; hashes?: Record<string, string> }
export interface FileLinks { files: FileLink[]; expires_at: number; skipped: number; name: string }

export interface Task {
  id: number; kind: string; state: TaskState; title: string;
  can_pause?: boolean;
  done_items: number; total_items: number; done_bytes: number; total_bytes: number; speed?: number;
  error?: string; created_at: number; started_at: number; finished_at: number;
  failures?: { path: string; error: string }[] | null;
  creator?: string;
  /** 结束了还占着多少字节的磁盘：没存进网盘的离线下载，重试存好或者删掉任务才清掉。 */
  kept?: number;
}

/** 取消、删除任务的结果：warning 是任务没了、但下载工具里的没删掉时要提醒的话。 */
export interface TaskDone { ok: boolean; warning?: string }

/** 一个分享的访问记录：items 新的在前，days 只有有人来过的日子；keep 是保留天数，0 表示不清理。 */
export interface ShareVisits {
  items: { at: number; ip: string; from: "self" | "lan" | "wan"; action: "open" | "view" | "download"; path?: string }[];
  days: { day: string; visits: number; downloads: number }[]; today: string; keep: number;
}
export interface Share {
  id: string; creator?: string; paths: string[]; has_password: boolean; expires_at: number; max_access: number; accessed: number;
  allow_download: boolean; allow_preview: boolean; proxy: boolean; remark: string; disabled: boolean; created_at: number; valid: boolean;
}
export interface ShareInput {
  id?: string; paths: string[];
  /** 新建：不传或 null 表示不设密码；修改：null 表示不改，空字符串表示去掉 */
  password?: string | null;
  expires_at: number; max_access: number; allow_download: boolean; allow_preview: boolean; proxy: boolean; remark: string; disabled?: boolean;
}
export interface PublicShare {
  id: string; has_password: boolean; unlocked: boolean; expires_at: number; allow_download: boolean; allow_preview: boolean; creator: string; title: string;
}
/** 收文件链接，见 internal/receive。 */
export interface ReceiveInput {
  path: string; title: string; password?: string | null; expires_at: number;
  /** 字节数和个数，0 表示不限 */
  max_size: number; max_files: number; max_total: number; exts: string[]; disabled: boolean;
}
export interface ReceiveLink extends Omit<ReceiveInput, "password"> {
  id: string; creator?: string; has_password: boolean; files: number; bytes: number; last_at: number; created_at: number; valid: boolean; full: boolean;
}
/** 上传的人看到的；没输密码之前只有标题。left_* 没有表示不限。 */
export interface PublicReceive {
  title: string; has_password: boolean; unlocked: boolean; creator?: string; expires_at?: number; max_size?: number; exts?: string[]; full?: boolean; left_files?: number; left_bytes?: number;
}
export interface ShareList { path: string; items: Item[]; readme?: string }

export interface AdminUser { id: number; name: string; role: "admin" | "user"; root: string; disabled: boolean; groups: number[] | null; totp: boolean; passkeys: number; avatar: number; created_at: number }
export interface UserInput { name: string; password: string; role: "admin" | "user"; root: string; disabled: boolean; groups: number[] }
export interface Group { id: number; name: string }
export type SubjectKind = "user" | "group" | "guest" | "everyone";
export interface Rule { id: number; subject_kind: SubjectKind; subject_id: number; path: string; actions: string[]; effect: "allow" | "deny" }
export type RuleInput = Omit<Rule, "id">;

export interface MetaField<T> { value: T; self: boolean }
export interface MetaRecord {
  path: string;
  password?: MetaField<string>; hide?: MetaField<string[]>; readme?: MetaField<string>; header?: MetaField<string>;
  sort?: MetaField<string>; view?: MetaField<string>;
}

export interface GuestSettings { enabled: boolean; root: string }
export interface LinkSettings { ttl_hours: number }
/** 定时任务多久一次，见 internal/schedule/when.go。 */
export interface ScheduleWhen { every: "hour" | "day" | "week" | "month"; hours?: number; at?: string; weekday?: number; day?: number; tz: string }
export interface ScheduleParams { paths?: string[]; ignore?: string[]; src?: string; dst?: string; keep?: number; mirror?: boolean; max_delete?: number; exclude?: string[] }
export interface ScheduleInput { kind: "index" | "backup" | "sync"; when: ScheduleWhen; params: ScheduleParams; enabled: boolean; passphrase?: string }
export interface Schedule extends ScheduleInput {
  id: number; next: number; last_at: number; last_task: number; last_state: "" | Task["state"]; last_end: number; last_error: string; last_result: string; skipped_at: number;
  held: number; // 同步停下来等人确认：要删几个文件
}
/** 同步的预演，见 internal/transfer/sync.go。 */
export interface SyncPart { files: number; bytes: number; items: { path: string; dir: boolean; files: number; size: number }[]; more: number }
export interface SyncPreview { add: SyncPart; update: SyncPart; delete: SyncPart; dirs: number; failed: number; errors: { path: string; error: string }[]; why: string; held: boolean; digest: string }
/** 一个通知渠道：凭据只说有没有，host 是接收地址的主机名。 */
export interface NotifyChannel { enabled: boolean; saved: boolean; config: Record<string, string>; secrets_set: string[]; host: string; last?: { at: number; error: string } }
export interface NotifyConfig { lang: string; off: string[]; events: string[]; channels: Record<string, NotifyChannel> }
export interface NotifyInput { enabled: boolean; config: Record<string, string> }
export interface TaskSettings { transfer_workers: number; offline_workers: number; decompress_workers: number }
export interface IndexSettings { auto_sync: boolean }
/** 登录有效期（分钟），0 表示不限制。 */
export interface LoginSettings { idle_minutes: number; max_minutes: number }
/** “登录设备”列表里的一项。 */
export interface SessionItem { id: string; created_at: number; seen_at: number; ip: string; ua: string; persistent: boolean; current: boolean }
/** 再验证身份：登录密码、动态码、Passkey（先 reauthPasskey 拿到 ceremony，浏览器验证后连同 credential 提交）三选一。 */
export interface IdentityProof { password?: string; code?: string; ceremony?: string; credential?: unknown }
/** 检查更新和升级的状态。state：idle 空闲 | checking 检查中 | downloading 下载校验中 | restarting 正在切换到新版本。 */
export interface UpdateStatus {
  current: string; latest?: string; url?: string; newer: boolean; checked_at?: number;
  can_apply: boolean; reason?: string; managed?: boolean; dev: boolean; auto: boolean;
  state: "idle" | "checking" | "downloading" | "restarting"; error?: string; notice?: string;
}
export interface OIDCProvider { id: string; name: string; issuer: string; client_id: string; client_secret: string; auto_register: boolean; default_group: number }
export interface OfflineTool { slug: string; name: string; enabled: boolean; fields: Field[]; config: Record<string, unknown>; secrets_set?: string[] }
export interface OfflineConfig { default: string; temp_dir: string; tool_temp_dir: string; tools: OfflineTool[] }
/** 两个目录不带表示不改，空串表示清空。 */
export interface OfflineInput { default: string; temp_dir?: string; tool_temp_dir?: string; tools: { slug: string; enabled: boolean; config: Record<string, unknown> }[] }

// ---------- 基础 ----------

function errorOf(status: number, data: any, fallback: string): ApiError {
  const e = data?.error;
  return new ApiError(status, e?.code ?? "http", t(e?.message ?? fallback, { status }));
}

// ---------- 再验证身份 ----------
//
// 敏感操作（加 Passkey、开应用密码、管理员改设置等）要求最近验证过身份，服务器不满足时返回 reauth_required。
// 页面上挂一个验证框（见 components/Reauth.tsx），通过 setReauthHandler 登记；接口遇到这个错误就弹出它，
// 验证通过后把原来的请求再发一次，用户不用重做一遍。

type ReauthHandler = () => Promise<boolean>;
let reauthHandler: ReauthHandler | null = null;
let reauthPending: Promise<boolean> | null = null;

/** 登记再验证框；返回 true 表示验证通过。 */
export function setReauthHandler(h: ReauthHandler | null) { reauthHandler = h; }

/** 弹出再验证框（同时有几个请求要验证时只弹一次）。 */
export function askReauth(): Promise<boolean> {
  if (!reauthHandler) return Promise.resolve(false);
  if (!reauthPending) reauthPending = reauthHandler().finally(() => { reauthPending = null; });
  return reauthPending;
}

async function withReauth<T>(send: () => Promise<T>): Promise<T> {
  try {
    return await send();
  } catch (e) {
    if (!(e instanceof ApiError) || e.code !== "reauth_required") throw e;
    if (!(await askReauth())) throw new ApiError(0, "aborted", t("已取消"));
    return send();
  }
}

function call<T>(method: string, url: string, body?: unknown): Promise<T> {
  return withReauth(() => send<T>(method, url, body));
}

async function send<T>(method: string, url: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(url, {
      method, credentials: "same-origin",
      headers: body !== undefined ? { "Content-Type": "application/json" } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
  } catch {
    throw new ApiError(0, "network", t("连不上服务器"));
  }
  const data = await res.json().catch(() => null);
  if (!res.ok) throw errorOf(res.status, data, "请求失败（{status}）");
  return data as T;
}

/** 预演要比上一阵：服务器一行一个 JSON，先报看过几项，最后一行是结果。 */
async function sendPreview(body: unknown, looked: (n: number) => void, signal: AbortSignal): Promise<SyncPreview> {
  const lost = () => new ApiError(0, "network", t("连不上服务器"));
  const res = await fetch(V + "/admin/schedules/preview", { method: "POST", credentials: "same-origin", signal, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }).catch(() => { throw lost(); });
  if (!res.ok || !res.body) throw errorOf(res.status, await res.json().catch(() => null), "请求失败（{status}）");
  const rd = res.body.pipeThrough(new TextDecoderStream()).getReader();
  for (let buf = ""; ;) {
    const { value, done } = await rd.read().catch(() => { throw lost(); });
    buf += value ?? "";
    const lines = buf.split("\n");
    buf = lines.pop()!;
    for (const l of lines) {
      const v = JSON.parse(l) as { looked?: number; error?: string; result?: SyncPreview };
      if (v.error) throw new ApiError(200, "http", t(v.error));
      if (v.result) return v.result;
      looked(v.looked ?? 0);
    }
    if (done) throw lost();
  }
}

/** 请求体是原始字节（文件、种子、备份）时用。 */
function callRaw<T>(method: string, url: string, body: Blob, extra: Record<string, string> = {}): Promise<T> {
  return withReauth(() => sendRaw<T>(method, url, body, extra));
}

async function sendRaw<T>(method: string, url: string, body: Blob, extra: Record<string, string> = {}): Promise<T> {
  let res: Response;
  try {
    res = await fetch(url, { method, credentials: "same-origin", headers: { "Content-Type": "application/octet-stream", ...extra }, body });
  } catch {
    throw new ApiError(0, "network", t("连不上服务器"));
  }
  const data = await res.json().catch(() => null);
  if (!res.ok) throw errorOf(res.status, data, "请求失败（{status}）");
  return data as T;
}

const q = (p: Record<string, string>) => new URLSearchParams(p).toString();
const V = "/api/v1";

/** 路径的每一段分别编码。 */
export function encPath(path: string): string {
  return path.split("/").filter(Boolean).map(encodeURIComponent).join("/");
}

/** 把用户看到的路径编码进下载地址（靠会话访问）。 */
export function downloadURL(path: string, attach = false): string {
  return "/d/" + encPath(path) + (attach ? "?download=1" : "");
}

/** 带签名的下载地址：有 sign 时拼上，外部播放器等不带 cookie 的地方也能用。 */
export function signedURL(path: string, sign?: string, attach = false): string {
  const qs = [sign, attach ? "download=1" : ""].filter(Boolean).join("&");
  return "/d/" + encPath(path) + (qs ? "?" + qs : "");
}

/** 能生成缩略图的图片（和服务端 thumb.Supported 一致：常见格式、不超过 50 MB）。 */
const thumbExts = new Set(["jpg", "jpeg", "jfif", "png", "gif", "webp", "bmp"]);
export function hasThumb(it: Item): boolean {
  if (it.is_dir || it.size <= 0 || it.size > 50 << 20) return false;
  const i = it.name.lastIndexOf(".");
  return i > 0 && thumbExts.has(it.name.slice(i + 1).toLowerCase());
}

/** 缩略图地址：带上大小和修改时间，文件变了地址就变，浏览器可以长期缓存。 */
export function thumbURL(path: string, it: Item): string {
  return "/t/" + encPath(path) + "?" + q({ v: it.size + "-" + it.mtime });
}

/** 压缩包里的一个文件。 */
export function archiveURL(archive: string, inner: string, attach = false): string {
  return "/ad/" + encPath(archive) + "?" + q({ inner, ...(attach ? { download: "1" } : {}) });
}

/** 漫画压缩包里的图片，一遍依次发来（CBR 之类不能单独取某一页的格式）。 */
export function comicURL(path: string): string {
  return "/ad/" + encPath(path) + "?pages=1";
}

/** 文件的一个历史版本。 */
export function versionURL(path: string, id: number, attach = false): string {
  return "/vd/" + encPath(path) + "?" + q({ v: String(id), ...(attach ? { download: "1" } : {}) });
}

/** 分享里的文件。 */
export function shareFileURL(id: string, path: string, attach = false): string {
  return "/sd/" + encodeURIComponent(id) + "/" + encPath(path) + (attach ? "?download=1" : "");
}

/** 分享的访问地址。 */
export function shareLink(id: string): string {
  return location.origin + "/@s/" + encodeURIComponent(id);
}

/** 收文件链接的地址。 */
export function receiveLink(id: string): string {
  return location.origin + "/@r/" + encodeURIComponent(id);
}

/** 站点标志地址；v 是更新时间，没有设置（0）时返回空串。 */
export function logoURL(v?: number): string {
  return v ? V + "/site/logo?v=" + v.toString(36) : "";
}

/** 头像地址；v 是更新时间，没有头像（0）时返回空串。 */
export function avatarURL(id: number, v?: number): string {
  return v ? V + "/avatars/" + id + "?v=" + v : "";
}

export const api = {
  // ---- 启动和登录 ----
  boot: () => call<Boot>("GET", V + "/boot"),
  setup: (token: string, name: string, password: string) => call<{ user: User }>("POST", V + "/setup", { token, name, password }),
  login: (name: string, password: string, remember: boolean) => call<{ user?: User; ticket?: string }>("POST", V + "/auth/login", { name, password, remember }),
  login2fa: (ticket: string, code: string) => call<{ user: User }>("POST", V + "/auth/login/2fa", { ticket, code }),
  passkeyBegin: () => call<{ ceremony: string; options: any }>("POST", V + "/auth/passkey/begin"),
  passkeyFinish: (ceremony: string, cred: unknown, remember: boolean) =>
    call<{ user: User }>("POST", V + "/auth/passkey/finish?" + q({ ceremony, ...(remember ? { remember: "1" } : {}) }), cred),
  oidcStart: (id: string, redirect: string, remember: boolean) =>
    V + "/auth/oidc/" + encodeURIComponent(id) + "/start?" + q({ redirect, ...(remember ? { remember: "1" } : {}) }),
  logout: () => call<unknown>("POST", V + "/auth/logout"),
  /** 让服务器在令牌用满一段时间后换新的（通过 Set-Cookie）。页面定期调用。 */
  refresh: () => send<unknown>("POST", V + "/auth/refresh"),
  reauth: (by: IdentityProof) => send<unknown>("POST", V + "/auth/reauth", by),
  reauthPasskey: () => send<{ ceremony: string; options: any }>("POST", V + "/auth/reauth/passkey"),
  /** 确认最近验证过身份（没验证过会先弹出验证框）；跳转到别的页面做敏感操作之前用。 */
  ensureSudo: () => call<unknown>("POST", V + "/auth/sudo"),
  sessions: () => call<SessionItem[]>("GET", V + "/me/sessions"),
  revokeSession: (id: string) => call<unknown>("DELETE", V + "/me/sessions/" + encodeURIComponent(id)),
  revokeOtherSessions: () => call<{ revoked: number }>("POST", V + "/me/sessions/revoke-others"),

  // ---- 个人设置 ----
  me: () => call<Me>("GET", V + "/me"),
  setAvatar: (png: Blob) => callRaw<{ avatar: number }>("PUT", V + "/me/avatar", png),
  deleteAvatar: () => call<unknown>("DELETE", V + "/me/avatar"),
  setLogo: (png: Blob) => callRaw<{ logo: number }>("PUT", V + "/admin/site/logo", png),
  deleteLogo: () => call<unknown>("DELETE", V + "/admin/site/logo"),
  changePassword: (old: string, next: string) => call<unknown>("POST", V + "/me/password", { old, new: next }),
  totpBegin: () => call<{ secret: string; uri: string }>("POST", V + "/me/totp/begin"),
  totpFinish: (code: string) => call<{ recovery_codes: string[] }>("POST", V + "/me/totp/finish", { code }),
  totpDisable: (password: string) => call<unknown>("POST", V + "/me/totp/disable", { password }),
  regenRecovery: (password: string) => call<{ recovery_codes: string[] }>("POST", V + "/me/recovery", { password }),
  addPasskeyBegin: () => call<{ ceremony: string; options: any }>("POST", V + "/me/passkeys/begin"),
  addPasskeyFinish: (ceremony: string, name: string, cred: unknown) => call<unknown>("POST", V + "/me/passkeys/finish?" + q({ ceremony, name }), cred),
  deletePasskey: (id: string) => call<unknown>("DELETE", V + "/me/passkeys/" + encodeURIComponent(id)),
  createAppPassword: (name: string, paths: string[], read_only: boolean) => call<{ password: string; item: AppPassword }>("POST", V + "/me/app-passwords", { name, paths, read_only }),
  updateAppPassword: (id: number, name: string, paths: string[], read_only: boolean) => call<{ item: AppPassword }>("PUT", V + "/me/app-passwords/" + id, { name, paths, read_only }),
  deleteAppPassword: (id: number) => call<unknown>("DELETE", V + "/me/app-passwords/" + id),
  mcpTokens: () => call<MCPToken[]>("GET", V + "/me/mcp-tokens"),
  createMCPToken: (b: { name: string; paths: string[]; read_only: boolean; allow_settings: boolean; expires_at: number }) =>
    call<{ token: string; item: MCPToken; endpoint: string }>("POST", V + "/me/mcp-tokens", b),
  /** 不带 expires_at 表示有效期保持不变 */
  updateMCPToken: (id: number, b: { name: string; paths: string[]; read_only: boolean; allow_settings: boolean; expires_at?: number }) =>
    call<{ item: MCPToken }>("PUT", V + "/me/mcp-tokens/" + id, b),
  deleteMCPToken: (id: number) => call<unknown>("DELETE", V + "/me/mcp-tokens/" + id),
  /** here：页面确认自己就在对外地址上，服务器看着不一样是因为反向代理改写了 Host。 */
  oidcLinkURL: (id: string, here: boolean) => V + "/me/oidc/" + encodeURIComponent(id) + "/link" + (here ? "?here=1" : ""),
  oidcUnlink: (id: string) => call<unknown>("DELETE", V + "/me/oidc/" + encodeURIComponent(id)),
  getProgress: (path: string) => call<{ seconds: number | null }>("GET", V + "/me/progress?" + q({ path })),
  setProgress: (path: string, seconds: number, total = 0) => call<unknown>("PUT", V + "/me/progress", { path, seconds, total }),
  recent: () => call<RecentReply>("GET", V + "/me/recent"),
  noteOpened: (path: string) => call<unknown>("POST", V + "/me/recent", { path }),
  removeRecent: (b: { kind: "continue" | "opened"; paths: string[] } | { kind: "added"; dir: string; from: number; at: number }) => call<RecentReply>("POST", V + "/me/recent/remove", b),
  clearRecent: () => call<RecentReply>("DELETE", V + "/me/recent"),
  setRecent: (on: boolean) => call<unknown>("PUT", V + "/me/recent", { on }),
  favorites: () => call<{ items: Favorite[] }>("GET", V + "/me/favorites"),
  addFavorites: (paths: string[]) => call<{ items: Favorite[] }>("POST", V + "/me/favorites", { paths }),
  removeFavorites: (ids: number[]) => call<{ items: Favorite[] }>("POST", V + "/me/favorites/remove", { ids }),
  orderFavorites: (ids: number[]) => call<{ items: Favorite[] }>("PUT", V + "/me/favorites/order", { ids }),

  // ---- 文件 ----
  list: (path: string, refresh = false) => call<ListReply>("GET", V + "/fs/list?" + q({ path, ...(refresh ? { refresh: "1" } : {}) })),
  unlock: (path: string, password: string) => call<unknown>("POST", V + "/fs/unlock", { path, password }),
  /** 解锁加密库：登录密码、动态码、Passkey（先 vaultPasskey 拿到 ceremony，浏览器验证后连同 credential 提交）三选一。 */
  vaultUnlock: (path: string, by: { password?: string; code?: string; ceremony?: string; credential?: unknown }) => call<unknown>("POST", V + "/fs/vault/unlock", { path, ...by }),
  vaultPasskey: () => call<{ ceremony: string; options: any }>("POST", V + "/fs/vault/passkey"),
  vaultLock: (path = "") => call<unknown>("POST", V + "/fs/vault/lock", { path }),
  vaultTouch: (path: string) => call<unknown>("POST", V + "/fs/vault/touch", { path }),
  stat: (path: string) => call<Item>("GET", V + "/fs/stat?" + q({ path })),
  mkdir: (path: string, name: string) => call<Item>("POST", V + "/fs/mkdir", { path, name }),
  rename: (path: string, name: string) => call<Item>("POST", V + "/fs/rename", { path, name }),
  /** permanent 表示不进回收站。failed 里带 trash 的是没能移进回收站、原来的文件没有动。 */
  remove: (paths: string[], permanent = false) => call<{ failed: { path: string; error: string; trash?: boolean }[]; trashed: number[] }>("POST", V + "/fs/remove", { paths, permanent }),
  trash: (name: string, before = 0) => call<{ items: TrashItem[]; next: number; locked: boolean; days: number }>("GET", V + "/fs/trash?" + q({ ...(name ? { q: name } : {}), ...(before ? { before: String(before) } : {}) })),
  restoreTrash: (ids: number[]) => call<{ restored: string[]; failed: { id: number; name: string; error: string }[] }>("POST", V + "/fs/trash/restore", { ids }),
  purgeTrash: (ids: number[]) => call<{ failed: { id: number; name: string; error: string }[] }>("POST", V + "/fs/trash/purge", { ids }),
  emptyTrash: () => call<{ task: number }>("POST", V + "/fs/trash/empty"),
  versions: (path: string) => call<{ items: FileVersion[]; remove: boolean }>("GET", V + "/fs/versions?" + q({ path })),
  restoreVersion: (path: string, id: number) => call<unknown>("POST", V + "/fs/versions/restore", { path, id }),
  removeVersion: (path: string, id: number) => call<unknown>("POST", V + "/fs/versions/remove", { path, id }),
  versionUsage: () => call<VersionUsage>("GET", V + "/admin/versions"),
  copy: (src: string[], dst: string, conflict: Conflict) => call<{ task: number }>("POST", V + "/fs/copy", { src, dst, conflict }),
  move: (src: string[], dst: string, conflict: Conflict) => call<{ task: number }>("POST", V + "/fs/move", { src, dst, conflict }),
  batchRename: (dir: string, pairs: { from: string; to: string }[]) => call<{ task: number }>("POST", V + "/fs/batch-rename", { dir, pairs }),
  videoStreams: (path: string) => call<{ streams: VideoQuality[] }>("GET", V + "/fs/video?" + q({ path })),
  /** 准备打包下载：返回几分钟内有效的下载地址。skipped 是没有下载权限或需要目录密码、没有打进包里的项数。 */
  zip: (paths: string[]) => call<{ url: string; name: string; files: number; size: number; skipped: number }>("POST", V + "/fs/zip", { paths }),
  archive: (path: string) => call<{ entries: ArchiveEntry[] | null }>("GET", V + "/fs/archive?" + q({ path })),
  compress: (paths: string[], dst: string, name: string) => call<{ task: number }>("POST", V + "/fs/compress", { paths, dst, name }),
  decompress: (path: string, dst: string, new_dir: boolean, conflict: Conflict) => call<{ task: number }>("POST", V + "/fs/decompress", { path, dst, new_dir, conflict }),
  search: (params: Record<string, string>) => call<SearchReply>("GET", V + "/fs/search?" + q(params)),
  usage: (path: string, dir: string) => call<{ report: SpaceReport | null; task: number }>("GET", V + "/fs/usage?" + q({ path, dir })),
  usageStart: (path: string, fresh: boolean) => call<{ task: number }>("POST", V + "/fs/usage", { path, fresh }),
  photos: (path: string, o: { gen?: number; seq?: number; refresh?: boolean }) => call<PhotosReply>("GET", V + "/fs/photos?" + q({ path, ...(o.gen ? { gen: String(o.gen), seq: String(o.seq ?? 0) } : {}), ...(o.refresh ? { refresh: "1" } : {}) })),
  photo: (path: string) => call<PhotoInfo>("GET", V + "/fs/photo?" + q({ path })),
  dups: (path: string) => call<{ report: DupsReport | null; task: number }>("GET", V + "/fs/duplicates?" + q({ path })),
  dupsStart: (path: string, read: boolean) => call<{ task: number }>("POST", V + "/fs/duplicates", { path, read }),
  dupsRemove: (path: string, paths: string[], permanent: boolean) => call<{ failed: { path: string; error: string; trash?: boolean }[]; trashed: number[] }>("POST", V + "/fs/duplicates/remove", { path, paths, permanent }),
  offline: (urls: string[], dst: string, tool: string) => call<{ tasks: number[] }>("POST", V + "/fs/offline", { urls, dst, tool }),
  offlineTorrent: (file: File, dst: string, tool: string) => callRaw<{ task: number }>("PUT", V + "/fs/offline/torrent?" + q({ dst, tool, name: file.name }), file),
  offlineTools: () => call<Tool[] | null>("GET", V + "/fs/offline/tools"),

  // ---- 任务 ----
  tasks: (all = false) => call<Task[] | null>("GET", V + "/tasks" + (all ? "?all=1" : "")),
  hashes: (path: string) => call<FileHashes>("GET", V + "/fs/hash?" + q({ path })),
  hash: (path: string) => call<FileHashes>("POST", V + "/fs/hash", { path }),
  links: (paths: string[]) => call<FileLinks>("POST", V + "/fs/links", { paths }),
  task: (id: number) => call<Task>("GET", V + "/tasks/" + id),
  cancelTask: (id: number) => call<TaskDone>("POST", V + "/tasks/" + id + "/cancel"),
  pauseTask: (id: number) => call<TaskDone>("POST", V + "/tasks/" + id + "/pause"),
  resumeTask: (id: number) => call<TaskDone>("POST", V + "/tasks/" + id + "/resume"),
  retryTask: (id: number) => call<unknown>("POST", V + "/tasks/" + id + "/retry"),
  deleteTask: (id: number) => call<TaskDone>("DELETE", V + "/tasks/" + id),
  clearTasks: (all = false) => call<TaskDone>("POST", V + "/tasks/clear" + (all ? "?all=1" : "")),

  // ---- 分享 ----
  shares: (all = false) => call<Share[] | null>("GET", V + "/shares" + (all ? "?all=1" : "")),
  createShare: (s: ShareInput) => call<Share>("POST", V + "/shares", s),
  updateShare: (id: string, s: ShareInput, all = false) => call<Share>("PUT", V + "/shares/" + encodeURIComponent(id) + (all ? "?all=1" : ""), s),
  shareVisits: (id: string) => call<ShareVisits>("GET", V + "/shares/" + encodeURIComponent(id) + "/visits"),
  receiveLinks: (all = false) => call<{ items: ReceiveLink[] }>("GET", V + "/receive-links" + (all ? "?all=1" : "")),
  saveReceive: (id: string, v: ReceiveInput, all = false) => call<ReceiveLink>(id ? "PUT" : "POST", V + "/receive-links" + (id ? "/" + encodeURIComponent(id) : "") + (all ? "?all=1" : ""), v),
  deleteReceive: (id: string) => call<unknown>("DELETE", V + "/receive-links/" + encodeURIComponent(id)),
  publicReceive: (id: string) => call<PublicReceive>("GET", V + "/r/" + encodeURIComponent(id)),
  unlockReceive: (id: string, password: string) => call<unknown>("POST", V + "/r/" + encodeURIComponent(id) + "/unlock", { password }),
  deleteShare: (id: string) => call<unknown>("DELETE", V + "/shares/" + encodeURIComponent(id)),
  publicShare: (id: string) => call<PublicShare>("GET", V + "/s/" + encodeURIComponent(id)),
  unlockShare: (id: string, password: string) => call<unknown>("POST", V + "/s/" + encodeURIComponent(id) + "/unlock", { password }),
  sharePhoto: (id: string, path: string) => call<PhotoInfo>("GET", V + "/s/" + encodeURIComponent(id) + "/photo?" + q({ path })),
  shareList: (id: string, path: string) => call<ShareList>("GET", V + "/s/" + encodeURIComponent(id) + "/list?" + q({ path })),

  // ---- 管理：用户、组、规则 ----
  users: () => call<AdminUser[] | null>("GET", V + "/admin/users"),
  createUser: (u: UserInput) => call<AdminUser>("POST", V + "/admin/users", u),
  updateUser: (id: number, u: UserInput) => call<AdminUser>("PUT", V + "/admin/users/" + id, u),
  deleteUser: (id: number) => call<unknown>("DELETE", V + "/admin/users/" + id),
  groups: () => call<Group[] | null>("GET", V + "/admin/groups"),
  createGroup: (name: string) => call<Group>("POST", V + "/admin/groups", { name }),
  updateGroup: (id: number, name: string) => call<Group>("PUT", V + "/admin/groups/" + id, { name }),
  deleteGroup: (id: number) => call<unknown>("DELETE", V + "/admin/groups/" + id),
  rules: () => call<Rule[] | null>("GET", V + "/admin/rules"),
  createRule: (r: RuleInput) => call<Rule>("POST", V + "/admin/rules", r),
  updateRule: (id: number, r: RuleInput) => call<Rule>("PUT", V + "/admin/rules/" + id, r),
  deleteRule: (id: number) => call<unknown>("DELETE", V + "/admin/rules/" + id),
  actions: () => call<string[] | null>("GET", V + "/admin/actions"),

  // ---- 管理：目录设置 ----
  metas: () => call<MetaRecord[] | null>("GET", V + "/admin/metas"),
  saveMeta: (m: MetaRecord) => call<unknown>("PUT", V + "/admin/metas", m),
  deleteMeta: (path: string) => call<unknown>("DELETE", V + "/admin/metas?" + q({ path })),

  // ---- 管理：存储 ----
  drivers: () => call<DriverInfo[]>("GET", V + "/admin/drivers"),
  storages: () => call<Storage[]>("GET", V + "/admin/storages"),
  storageUsage: (refresh = false) => call<Record<string, UsageReport>>("GET", V + "/admin/storages/usage" + (refresh ? "?refresh=1" : "")),
  createStorage: (s: StorageInput) => call<Storage>("POST", V + "/admin/storages", s),
  updateStorage: (id: number, s: StorageInput) => call<Storage>("PUT", V + "/admin/storages/" + id, s),
  deleteStorage: (id: number) => call<unknown>("DELETE", V + "/admin/storages/" + id),

  // ---- 管理：设置 ----
  site: () => call<Site>("GET", V + "/admin/settings/site"),
  setSite: (s: Site) => call<Site>("PUT", V + "/admin/settings/site", s),
  activity: (f: { q?: string; group?: string; user?: string; before?: number }) =>
    call<{ items: ActivityEvent[]; next: number; days: number }>("GET", V + "/admin/activity?" + q(Object.fromEntries(Object.entries(f).filter(([, v]) => v).map(([k, v]) => [k, String(v)])))),
  traffic: () => call<TrafficStats>("GET", V + "/admin/traffic"),
  getSettings: <T,>(section: SettingsSection) => call<T>("GET", V + "/admin/settings/" + section),
  putSettings: <T,>(section: SettingsSection, v: T) => call<T>("PUT", V + "/admin/settings/" + section, v),
  oidcProviders: () => call<OIDCProvider[] | null>("GET", V + "/admin/oidc"),
  setOIDCProviders: (list: OIDCProvider[]) => call<unknown>("PUT", V + "/admin/oidc", list),
  offlineConfig: () => call<OfflineConfig>("GET", V + "/admin/offline"),
  schedules: () => call<{ items: Schedule[] }>("GET", V + "/admin/schedules"),
  saveSchedule: (id: number, v: ScheduleInput) => call<{ items: Schedule[] }>(id ? "PUT" : "POST", V + "/admin/schedules" + (id ? "/" + id : ""), v),
  deleteSchedule: (id: number) => call<{ items: Schedule[] }>("DELETE", V + "/admin/schedules/" + id),
  runSchedule: (id: number, approve = "") => call<{ items: Schedule[] }>("POST", V + "/admin/schedules/" + id + "/run", { approve }),
  previewSync: (id: number, params: ScheduleParams, looked: (n: number) => void, signal: AbortSignal) => withReauth(() => sendPreview({ id, params }, looked, signal)),
  notifyConfig: () => call<NotifyConfig>("GET", V + "/admin/notify"),
  notifyPushKey: () => call<{ key: string }>("GET", V + "/admin/notify/push-key").then((r) => r.key),
  setNotify: (v: { lang: string; off: string[] }) => call<NotifyConfig>("PUT", V + "/admin/notify", v),
  saveNotifyChannel: (name: string, v: NotifyInput) => call<NotifyConfig>("PUT", V + "/admin/notify/" + name, v),
  removeNotifyChannel: (name: string) => call<NotifyConfig>("DELETE", V + "/admin/notify/" + name),
  testNotifyChannel: (name: string, v: NotifyInput) => call<unknown>("POST", V + "/admin/notify/" + name + "/test", v),
  setOfflineConfig: (c: OfflineInput) => call<unknown>("PUT", V + "/admin/offline", c),
  indexInfo: () => call<{ count: number }>("GET", V + "/admin/index"),
  buildIndex: (paths: string[], ignore: string[], depth: number) => call<{ task: number }>("POST", V + "/admin/index/build", { paths, ignore, depth }),
  clearIndex: () => call<unknown>("POST", V + "/admin/index/clear"),
  revokeLinks: () => call<unknown>("POST", V + "/admin/links/revoke"),
  // 口令放在请求头里，不放在地址里（地址会进反向代理的访问日志）；按 URL 编码，能放中文。
  restore: (file: File, passphrase: string) => callRaw<{ restart_required: boolean }>("POST", V + "/admin/restore", file, { "X-Backup-Passphrase": encodeURIComponent(passphrase) }),
  updateStatus: () => call<UpdateStatus>("GET", V + "/admin/update"),
  setUpdateAuto: (auto: boolean) => call<UpdateStatus>("PUT", V + "/admin/update", { auto }),
  checkUpdate: () => call<UpdateStatus>("POST", V + "/admin/update/check"),
  applyUpdate: () => call<UpdateStatus>("POST", V + "/admin/update/apply"),
};

/** 下载备份：服务器返回 zip，用临时链接交给浏览器保存。 */
export async function downloadBackup(passphrase: string): Promise<void> {
  const res = await withReauth(async () => {
    let res: Response;
    try {
      res = await fetch(V + "/admin/backup", { method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ passphrase }) });
    } catch {
      throw new ApiError(0, "network", t("连不上服务器"));
    }
    if (!res.ok) throw errorOf(res.status, await res.json().catch(() => null), "请求失败（{status}）");
    return res;
  });
  const blob = await res.blob();
  const cd = res.headers.get("Content-Disposition") ?? "";
  const m = /filename\*=UTF-8''([^;]+)|filename="?([^";]+)"?/i.exec(cd);
  const name = m ? decodeURIComponent(m[1] ?? m[2]) : "lumibox-backup.zip";
  saveBlob(blob, name);
}

/** 把一段内容交给浏览器保存成文件。 */
export function saveBlob(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url; a.download = name;
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 30_000);
}

// ---------- 上传 ----------

/** 小于这个大小用流式 PUT，否则用分片上传。 */
export const CHUNK_THRESHOLD = 16 * 1024 * 1024;

export interface UploadHandle {
  promise: Promise<Item>;
  /** 停下来。cancel 为真时还会放弃服务器上的分片会话；为假时保留，下次同名同大小上传会续传。 */
  abort: (cancel?: boolean) => void;
  /** 分片上传才能暂停后续传。 */
  resumable: boolean;
}

interface XhrResult { status: number; data: any }

function xhrSend(method: string, url: string, body: Blob | null, onProgress: (loaded: number) => void, json?: unknown): { promise: Promise<XhrResult>; abort: () => void } {
  const xhr = new XMLHttpRequest();
  const promise = new Promise<XhrResult>((resolve, reject) => {
    xhr.open(method, url);
    xhr.withCredentials = true;
    xhr.upload.onprogress = (e) => onProgress(e.loaded);
    xhr.onload = () => {
      let data: any = null;
      try { data = JSON.parse(xhr.responseText); } catch { /* 忽略 */ }
      resolve({ status: xhr.status, data });
    };
    xhr.onerror = () => reject(new ApiError(0, "network", t("连不上服务器")));
    xhr.onabort = () => reject(new ApiError(0, "aborted", t("已取消")));
    if (json !== undefined) { xhr.setRequestHeader("Content-Type", "application/json"); xhr.send(JSON.stringify(json)); }
    else xhr.send(body);
  });
  return { promise, abort: () => xhr.abort() };
}

/** 上传一个文件。小文件流式 PUT，大文件分片（3 个并发，失败的分片重试 3 次，同一文件再传时跳过已收到的分片）。
 *  onProgress 收到的是已经传上去的总字节数。 */
export function upload(dir: string, file: File, onProgress: (loaded: number) => void, overwrite = false, name = file.name): UploadHandle {
  if (file.size < CHUNK_THRESHOLD) return uploadStream(dir, file, onProgress, overwrite, name);
  return uploadChunked(V + "/fs/upload/init", V + "/fs/upload/", { dir, name, size: file.size, mtime: file.lastModified, overwrite }, file, onProgress);
}

/** 往收文件链接里传一个文件，都走分片：断了能接着传，也不会把半截的文件写进目录。 */
export function uploadTo(link: string, file: File, onProgress: (loaded: number) => void): UploadHandle {
  const base = V + "/r/" + encodeURIComponent(link) + "/uploads";
  return uploadChunked(base, base + "/", { name: file.name, size: file.size, mtime: file.lastModified, visitor: visitor() }, file, onProgress);
}

let visitorID = "";
/** 这个浏览器的随机编号：刷新页面后用它接着传自己没传完的文件。 */
function visitor(): string {
  const key = "lb-visitor";
  try { visitorID ||= localStorage.getItem(key) ?? ""; } catch { /* 忽略 */ }
  if (!visitorID) {
    visitorID = [...crypto.getRandomValues(new Uint8Array(16))].map((x) => x.toString(16).padStart(2, "0")).join("");
    try { localStorage.setItem(key, visitorID); } catch { /* 忽略 */ }
  }
  return visitorID;
}

function uploadStream(dir: string, file: File | Blob, onProgress: (loaded: number) => void, overwrite: boolean, name: string): UploadHandle {
  const mtime = file instanceof File ? String(file.lastModified) : String(Date.now());
  const x = xhrSend("PUT", V + "/fs/upload?" + q({ dir, name, mtime, ...(overwrite ? { overwrite: "1" } : {}) }), file, onProgress);
  const promise = x.promise.then(({ status, data }) => {
    if (status >= 200 && status < 300) return data as Item;
    throw errorOf(status, data, "上传失败");
  });
  return { promise, abort: () => x.abort(), resumable: false };
}

/** 分片上传。initURL 开始一个会话（body 是请求体），base 加会话编号是这个会话的地址。 */
function uploadChunked(initURL: string, base: string, body: unknown, file: File, onProgress: (loaded: number) => void): UploadHandle {
  let stopped = false;
  let cancel = false;
  let sessionId = "";
  const url = () => base + encodeURIComponent(sessionId);
  const giveUp = () => { call<unknown>("DELETE", url()).catch(() => { /* 会话本来就会过期 */ }); };
  const inflight = new Set<() => void>();

  const run = async (): Promise<Item> => {
    const init = await call<{ id: string; chunk_size: number; received: number[] | null }>("POST", initURL, body);
    sessionId = init.id;
    if (stopped) throw new ApiError(0, "aborted", t("已取消"));
    const cs = init.chunk_size;
    const count = Math.max(1, Math.ceil(file.size / cs));
    const have = new Set(init.received ?? []);
    const sizeOf = (i: number) => Math.min(cs, file.size - i * cs);
    let done = 0;
    for (const i of have) if (i < count) done += sizeOf(i);
    const live = new Map<number, number>();
    const report = () => { let s = done; live.forEach((v) => { s += v; }); onProgress(Math.min(file.size, s)); };
    report();
    const queue: number[] = [];
    for (let i = 0; i < count; i++) if (!have.has(i)) queue.push(i);

    const sendOne = async (i: number) => {
      const blob = file.slice(i * cs, i * cs + sizeOf(i));
      for (let attempt = 0; ; attempt++) {
        if (stopped) throw new ApiError(0, "aborted", t("已取消"));
        const x = xhrSend("PUT", url() + "/" + i, blob, (l) => { live.set(i, l); report(); });
        inflight.add(x.abort);
        try {
          const r = await x.promise;
          if (r.status >= 200 && r.status < 300) { live.delete(i); done += blob.size; report(); return; }
          const err = errorOf(r.status, r.data, "上传失败");
          // 4xx（除了超时和限流）重试也没用，直接失败。
          if (r.status >= 400 && r.status < 500 && r.status !== 408 && r.status !== 429) throw err;
          if (attempt >= 3) throw err;
        } catch (e) {
          if (stopped || (e instanceof ApiError && e.code !== "network") || attempt >= 3) { live.delete(i); throw e; }
        } finally {
          inflight.delete(x.abort);
        }
        live.delete(i); report();
        await new Promise((r) => setTimeout(r, 800 * (attempt + 1)));
      }
    };
    const worker = async () => {
      for (let i = queue.shift(); i !== undefined; i = queue.shift()) await sendOne(i);
    };
    try {
      await Promise.all([worker(), worker(), worker()]);
    } catch (e) {
      stopped = true;
      inflight.forEach((f) => f());
      throw e;
    }
    return call<Item>("POST", url() + "/complete");
  };

  const promise = run().catch((e) => {
    if (cancel && sessionId) giveUp();
    throw e;
  });
  return {
    promise,
    abort: (c = true) => {
      cancel = c;
      if (stopped) { if (c && sessionId) giveUp(); return; }
      stopped = true;
      inflight.forEach((f) => f());
    },
    resumable: true,
  };
}

/** 覆盖保存一段内容（文本编辑），走流式上传。 */
export async function saveContent(path: string, content: Blob): Promise<void> {
  const i = path.lastIndexOf("/");
  const dir = i <= 0 ? "/" : path.slice(0, i);
  await uploadStream(dir, content, () => { /* 不显示进度 */ }, true, path.slice(i + 1)).promise;
}
