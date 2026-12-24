// 设置：个人分区（每个人都有）和站点分区（只有管理员）。左边是分区列表，右边是卡片；窄屏时分区列表变成横向胶囊。
import { Select } from "../components/Select";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import {
  ArchiveRestore, Bell, Bot, CircleAlert, Clock, CircleArrowUp, CircleCheck, ExternalLink, LoaderCircle, RefreshCw, CloudDownload, Database, Eye, FileArchive, Gauge, Globe, History, ImageUp, Languages, Link2, ListChecks, LogIn, Palette, Plus, RotateCcw, Search, ShieldCheck, Trash2, UploadCloud, UserRound, X,
} from "lucide-react";
import {
  api, downloadBackup, type Field, type GuestSettings, type IndexSettings, type LinkSettings, type LoginSettings, type OIDCProvider, type OfflineConfig, type Site, type TaskSettings, type UpdateStatus,
} from "../api";
import { t, useT } from "../i18n";
import { Confirm, CopyField, Empty, PageHead, Pills, SiteLogo, SwitchRow, fmtSize, fmtTime, toast, toastErr } from "../components/ui";
import { taskToast } from "./files/dialogs";
import { DirField } from "../components/DirField";
import { IndexScope, IndexSkip } from "../components/IndexScope";
import { allScopes, scopePaths } from "../scopes";
import { AccountPane, type AccountSec } from "./Account";
import { NotifySection } from "./Notify";
import { VersionsSection } from "./Versions";
import { TrafficSection } from "./Traffic";
import { Card, SaveBtn } from "../components/SettingsCard";
import type { Boot } from "../api";

type SiteSec = "site" | "look" | "guest" | "login" | "links" | "tasks" | "oidc" | "offline" | "notify" | "index" | "versions" | "traffic" | "backup" | "update";
type Sec = AccountSec | SiteSec;

/** 全部分区：左边的列表用，快速跳转也从这里取。 */
export function settingsSections(t: ReturnType<typeof useT>, admin: boolean) {
  const mine: { v: AccountSec; label: string; icon: ReactNode }[] = [
    { v: "account", label: t("账号"), icon: <UserRound /> },
    { v: "security", label: t("登录安全"), icon: <ShieldCheck /> },
    { v: "access", label: t("应用接入"), icon: <Bot /> },
    { v: "prefs", label: t("语言和主题"), icon: <Languages /> },
  ];
  const site: { v: SiteSec; label: string; icon: ReactNode }[] = admin ? [
    { v: "site", label: t("站点"), icon: <Globe /> },
    { v: "look", label: t("外观"), icon: <Palette /> },
    { v: "guest", label: t("访客"), icon: <Eye /> },
    { v: "login", label: t("登录有效期"), icon: <Clock /> },
    { v: "links", label: t("链接"), icon: <Link2 /> },
    { v: "tasks", label: t("任务并发"), icon: <ListChecks /> },
    { v: "oidc", label: t("单点登录"), icon: <LogIn /> },
    { v: "offline", label: t("离线下载"), icon: <CloudDownload /> },
    { v: "notify", label: t("通知"), icon: <Bell /> },
    { v: "index", label: t("搜索索引"), icon: <Search /> },
    { v: "versions", label: t("历史版本"), icon: <History /> },
    { v: "traffic", label: t("流量和限速"), icon: <Gauge /> },
    { v: "backup", label: t("备份与还原"), icon: <ArchiveRestore /> },
    { v: "update", label: t("更新"), icon: <CircleArrowUp /> },
  ] : [];
  return { mine, site };
}

export function Settings({ boot, onSaved }: { boot: Boot; onSaved: () => void }) {
  const t = useT();
  const [params, setParams] = useSearchParams();
  const user = boot.user!;
  const admin = user.role === "admin";
  const { mine, site } = settingsSections(t, admin);
  const all: { v: Sec }[] = [...mine, ...site];
  const cur = (all.find((s) => s.v === params.get("s"))?.v ?? "account") as Sec;
  const go = (s: Sec) => setParams(s === "account" ? {} : { s }, { replace: true });
  // 手机上分区是横着滑的一条：让选中的那一项滑到看得见的地方。
  const nav = useRef<HTMLElement>(null);
  useEffect(() => {
    const bar = nav.current, on = bar?.querySelector<HTMLElement>(".on");
    if (bar && on) bar.scrollLeft += on.getBoundingClientRect().left - bar.getBoundingClientRect().left - (bar.clientWidth - on.offsetWidth) / 2;
  }, [cur]);
  const tab = (s: { v: Sec; label: string; icon: ReactNode }) => (
    <button key={s.v} className={"settings-tab" + (cur === s.v ? " on" : "")} aria-current={cur === s.v ? "page" : undefined} onClick={() => go(s.v)}>
      {s.icon}<span>{s.label}</span>
    </button>
  );
  return (
    <>
      <PageHead title={t("设置")} sub={admin ? t("个人账号和偏好，以及整个站点的设置") : t("个人账号、登录安全和偏好")} />
      <div className="lb-content">
        {admin && boot.restore_pending && <div className="note warn" style={{ marginBottom: 14 }}><CircleAlert /><span>{t("已上传备份，重启后才会还原。")}</span></div>}
        {admin && boot.untrusted_proxies && <div className="note warn" style={{ marginBottom: 14 }}><CircleAlert /><span>
          {t("经 {ip} 来的人现在都被当成同一个来源：有人连着输错几次密码，所有人都会暂时登录不了，操作记录里也分不出是谁。如果那是你自己的反向代理，把这个地址加进 LUMIBOX_TRUSTED_PROXIES 再重启；如果只是转发端口，不要加。", { ip: boot.untrusted_proxies.join(t("、")) })}
        </span></div>}
        <div className="settings-layout">
          <nav className="settings-nav" ref={nav} aria-label={t("设置分区")}>
            <div className="settings-group" role="presentation">{t("个人")}</div>
            {mine.map(tab)}
            {site.length > 0 && <div className="settings-group" role="presentation">{t("站点")}</div>}
            {site.map(tab)}
          </nav>
          <div className="stack" style={{ minWidth: 0 }}>
            {(cur === "account" || cur === "security" || cur === "access" || cur === "prefs") && <AccountPane sec={cur} user={user} avatar={boot.avatar} recent={!!boot.recent} onChanged={onSaved} />}
            {(cur === "site" || cur === "look") && <SiteSection look={cur === "look"} logo={boot.site.logo} onSaved={onSaved} />}
            {cur === "guest" && <GuestSection onSaved={onSaved} />}
            {cur === "login" && <LoginSection />}
            {cur === "links" && <LinksSection />}
            {cur === "tasks" && <TasksSection />}
            {cur === "oidc" && <OidcSection origins={boot.origins ?? [location.origin]} onSaved={onSaved} />}
            {cur === "offline" && <OfflineSection />}
            {cur === "notify" && <NotifySection />}
            {cur === "index" && <IndexSection />}
            {cur === "versions" && <VersionsSection />}
            {cur === "traffic" && <TrafficSection />}
            {cur === "backup" && <BackupSection />}
            {cur === "update" && <UpdateSection />}
          </div>
        </div>
      </div>
    </>
  );
}

/** 读一个设置分区，返回 [值, 修改, 保存中, 保存]。 */
function useSection<T>(load: () => Promise<T>, store: (v: T) => Promise<T | unknown>, after?: () => void) {
  const t = useT();
  const [v, setV] = useState<T | null>(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => { load().then(setV, toastErr); }, []); // 只在打开分区时读一次
  const save = async () => {
    if (!v) return;
    setBusy(true);
    try {
      const r = await store(v);
      if (r && typeof r === "object" && !Array.isArray(r)) setV(r as T);
      toast(t("已保存")); after?.();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return [v, setV, busy, save] as const;
}

/** 把选的图片等比缩到边长不超过 512 的 PNG 再上传（服务器还会再缩一次、重新编码）。 */
async function fitPNG(file: File, max = 512): Promise<Blob> {
  const url = URL.createObjectURL(file);
  try {
    const img = await new Promise<HTMLImageElement>((ok, fail) => {
      const el = new Image();
      el.onload = () => ok(el);
      el.onerror = () => fail(new Error(t("图片读不出来，请换 PNG、JPEG 或 WebP 图片")));
      el.src = url;
    });
    const w0 = img.naturalWidth, h0 = img.naturalHeight;
    if (!w0 || !h0) throw new Error(t("图片读不出来，请换 PNG、JPEG 或 WebP 图片"));
    const k = Math.min(1, max / Math.max(w0, h0));
    const c = document.createElement("canvas");
    c.width = Math.max(1, Math.round(w0 * k));
    c.height = Math.max(1, Math.round(h0 * k));
    const ctx = c.getContext("2d")!;
    ctx.imageSmoothingQuality = "high";
    ctx.drawImage(img, 0, 0, c.width, c.height);
    return await new Promise<Blob>((ok, fail) => c.toBlob((b) => (b ? ok(b) : fail(new Error(t("图片处理失败")))), "image/png"));
  } finally {
    URL.revokeObjectURL(url);
  }
}

/** 站点标志：上传、更换、恢复默认。改完通知外层重新取 boot，侧栏和标签图标跟着变。 */
function LogoField({ logo, onChanged }: { logo?: number; onChanged: () => void }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const pick = async (f?: File) => {
    if (!f) return;
    setBusy(true);
    try { await api.setLogo(await fitPNG(f)); toast(t("站点标志已更新")); onChanged(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const reset = async () => {
    setBusy(true);
    try { await api.deleteLogo(); toast(t("已恢复默认标志")); onChanged(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <div className="field">
      <span className="label">{t("站点标志")}</span>
      <div className="logo-field">
        <span className="logo-prev light"><SiteLogo v={logo} size={44} /></span>
        <span className="logo-prev dark"><SiteLogo v={logo} size={44} /></span>
        <span className="logo-text">
          <b>{logo ? t("自定义标志") : t("默认标志")}</b>
          <span className="hint">{t("显示在侧栏左上角和浏览器标签上。建议用正方形、背景透明的 PNG；不是正方形的图片会等比缩小放在中间。")}</span>
        </span>
        <span className="logo-acts">
          <label className={"btn sm" + (busy ? " disabled" : "")}>
            <input type="file" accept="image/png,image/jpeg,image/webp,image/gif" className="sr-only" disabled={busy}
              onChange={(e) => { pick(e.target.files?.[0]); e.target.value = ""; }} />
            <ImageUp />{logo ? t("更换") : t("上传")}
          </label>
          {!!logo && <button type="button" className="btn ghost sm" disabled={busy} onClick={reset}><RotateCcw />{t("恢复默认")}</button>}
        </span>
      </div>
    </div>
  );
}

function SiteSection({ look, logo, onSaved }: { look: boolean; logo?: number; onSaved: () => void }) {
  const t = useT();
  const [site, setSite, busy, save] = useSection<Site>(api.site, api.setSite, () => {
    // 自定义样式由服务器写进页面外壳；保存后换一个带新版本号的链接，立即生效。
    const link = document.querySelector<HTMLLinkElement>('link[href^="/theme.css"]');
    if (link) link.href = "/theme.css?v=" + Date.now().toString(36);
    onSaved();
  });
  if (!site) return <section className="glass"><Empty /></section>;
  if (look) return (
    <Card title={t("外观")} foot={<SaveBtn busy={busy} onClick={save} />}>
      <div className="field">
        <label htmlFor="css">{t("自定义样式（CSS）")}</label>
        <textarea id="css" className="textarea mono" style={{ minHeight: 260 }} spellCheck={false} value={site.custom_css}
          onChange={(e) => setSite({ ...site, custom_css: e.target.value })}
          placeholder={":root {\n  --orb-1: #ff7ab6;\n  --primary: #e0457b;\n}"} />
        <span className="hint">{t("对所有页面生效，包括登录页和管理页。可以覆盖设计变量（--bg、--glass、--primary、--orb-1 等）和以 .lb- 开头的元素。")}</span>
      </div>
    </Card>
  );
  return (
    <Card title={t("站点")} foot={<SaveBtn busy={busy} onClick={save} />}>
      <LogoField logo={logo} onChanged={onSaved} />
      <div className="field">
        <label htmlFor="title">{t("站点名")}</label>
        <input id="title" className="input" value={site.title} maxLength={60} onChange={(e) => setSite({ ...site, title: e.target.value })} placeholder="Lumibox" />
        <span className="hint">{t("显示在侧栏左上角、登录页和浏览器标签上。留空时侧栏显示 Lumibox，登录页什么都不显示，不透露这是什么程序。")}</span>
      </div>
      <div className="field">
        <label htmlFor="welcome">{t("登录页欢迎语")}</label>
        <input id="welcome" className="input" value={site.welcome} maxLength={200} onChange={(e) => setSite({ ...site, welcome: e.target.value })} placeholder={t("继续之前，需要确认是你本人。")} />
      </div>
    </Card>
  );
}

function GuestSection({ onSaved }: { onSaved: () => void }) {
  const t = useT();
  const [g, setG, busy, save] = useSection<GuestSettings>(() => api.getSettings<GuestSettings>("guest"), (v) => api.putSettings("guest", v), onSaved);
  if (!g) return <section className="glass"><Empty /></section>;
  return (
    <Card title={t("访客")} foot={<SaveBtn busy={busy} onClick={save} disabled={!g.root.startsWith("/")} />}>
      <SwitchRow checked={g.enabled} onChange={(v) => setG({ ...g, enabled: v })} label={t("允许不登录访问")}
        hint={t("开启后，没登录的人也能打开文件页。能看到什么、能做什么，由“权限”里针对“访客”的规则决定。")} />
      <DirField id="g-root" label={t("访客的根目录")} value={g.root} onChange={(root) => setG({ ...g, root })} disabled={!g.enabled} free global />
    </Card>
  );
}

/** 时长（分钟）的显示：整年、整天、整小时的分别写成年、天、小时。0 是不限制。 */
function fmtMinutes(m: number): string {
  if (m === 0) return t("不限制");
  // 英文要分单复数，1 单独写。
  const y = 365 * 24 * 60, d = 24 * 60;
  if (m === y) return t("1 年");
  if (m % y === 0) return t("{n} 年", { n: m / y });
  if (m === d) return t("1 天");
  if (m % d === 0) return t("{n} 天", { n: m / d });
  if (m === 60) return t("1 小时");
  if (m % 60 === 0) return t("{n} 小时", { n: m / 60 });
  return t("{n} 分钟", { n: m });
}

const idleChoices = [60, 12 * 60, 24 * 60, 7 * 24 * 60, 30 * 24 * 60, 90 * 24 * 60, 0];
const maxChoices = [24 * 60, 7 * 24 * 60, 30 * 24 * 60, 90 * 24 * 60, 365 * 24 * 60, 0];

function LoginSection() {
  const t = useT();
  const [v, setV, busy, save] = useSection<LoginSettings>(() => api.getSettings<LoginSettings>("login"), (x) => api.putSettings("login", x));
  if (!v) return <section className="glass"><Empty /></section>;
  // 用接口设过不在列表里的值时，也把它列出来，免得一打开就被改掉。
  const opts = (list: number[], cur: number) => (list.includes(cur) ? list : [...list, cur]).map((m) => <option key={m} value={m}>{fmtMinutes(m)}</option>);
  const forever = v.idle_minutes === 0 && v.max_minutes === 0;
  return (
    <Card title={t("登录有效期")} foot={<SaveBtn busy={busy} onClick={save} />}>
      <div className="field">
        <label htmlFor="lg-idle">{t("闲置多久自动退出")}</label>
        <Select id="lg-idle" className="select" value={v.idle_minutes} onChange={(e) => setV({ ...v, idle_minutes: Number(e.target.value) })}>{opts(idleChoices, v.idle_minutes)}</Select>
        <span className="hint">{t("这么久没打开过就要重新登录。登录时没勾“保持登录”的，关掉浏览器就退出，闲置时长也最多 12 小时。")}</span>
      </div>
      <div className="field">
        <label htmlFor="lg-max">{t("最长多久必须重新登录")}</label>
        <Select id="lg-max" className="select" value={v.max_minutes} onChange={(e) => setV({ ...v, max_minutes: Number(e.target.value) })}>{opts(maxChoices, v.max_minutes)}</Select>
        <span className="hint">{t("从登录那一刻算起，到时间就算一直在用也要重新登录。")}</span>
      </div>
      {forever && <div className="note warn"><CircleAlert /><span>{t("两项都不限制时，勾了“保持登录”的设备会一直在线。登录凭据每 12 小时自动更换，旧凭据被别人拿去用会让这次登录立即作废；仍然建议定期在“登录设备”里检查，退出不认识的设备。")}</span></div>}
      <p className="dim">{t("改动对已经登录的设备立即生效。加 Passkey、开应用密码或 API 令牌、管理员改设置这类敏感操作，距离上次验证身份超过 10 分钟时会要求再验证一次。")}</p>
    </Card>
  );
}

function LinksSection() {
  const t = useT();
  const [l, setL, busy, save] = useSection<LinkSettings>(() => api.getSettings<LinkSettings>("links"), (v) => api.putSettings("links", v));
  const [revoking, setRevoking] = useState(false);
  if (!l) return <section className="glass"><Empty /></section>;
  return (
    <>
      <Card title={t("签名链接")} foot={<SaveBtn busy={busy} onClick={save} />}>
        <div className="field">
          <label htmlFor="l-ttl">{t("有效期（小时）")}</label>
          <input id="l-ttl" className="input" type="number" min={1} value={l.ttl_hours} onChange={(e) => setL({ ...l, ttl_hours: Number(e.target.value) || 0 })} />
          <span className="hint">{t("文件列表里给每个文件签发的直接访问链接（外部播放器、复制链接）多久后失效。")}</span>
        </div>
      </Card>
      <Card title={t("作废全部链接")}>
        <p className="dim">{t("怀疑链接泄露时使用。已经发出去的签名链接全部立即失效，分享链接不受影响。")}</p>
        <div><button className="btn danger" onClick={() => setRevoking(true)}>{t("作废全部签名链接")}</button></div>
      </Card>
      {revoking && <Confirm title={t("作废全部签名链接")} action={t("作废")} danger onClose={() => setRevoking(false)}
        onConfirm={async () => { await api.revokeLinks(); toast(t("已作废")); }}><p>{t("正在外部播放器里播放的内容会中断。")}</p></Confirm>}
    </>
  );
}

function TasksSection() {
  const t = useT();
  const [v, setV, busy, save] = useSection<TaskSettings>(() => api.getSettings<TaskSettings>("tasks"), (x) => api.putSettings("tasks", x));
  if (!v) return <section className="glass"><Empty /></section>;
  const num = (k: keyof TaskSettings, label: string) => (
    <div className="field">
      <label htmlFor={"ts-" + k}>{label}</label>
      <input id={"ts-" + k} className="input" type="number" min={1} max={32} value={v[k]} onChange={(e) => setV({ ...v, [k]: Math.max(1, Number(e.target.value) || 1) })} />
    </div>
  );
  return (
    <Card title={t("任务并发")} foot={<SaveBtn busy={busy} onClick={save} />}>
      <p className="dim">{t("每类任务同时运行几个。改了立即生效。")}</p>
      <div className="form-grid">
        {num("transfer_workers", t("复制和移动"))}
        {num("offline_workers", t("离线下载"))}
        {num("decompress_workers", t("解压"))}
      </div>
    </Card>
  );
}

function OidcSection({ origins, onSaved }: { origins: string[]; onSaved: () => void }) {
  const t = useT();
  const [list, setList] = useState<OIDCProvider[] | null>(null);
  const [groups, setGroups] = useState<{ id: number; name: string }[]>([]);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    // 组名一起等：“自动注册的用户加入”里不会先空着、再变成组名。组读不出来时照样能改别的。
    const names = api.groups().then((g) => setGroups(g ?? []), () => undefined);
    Promise.all([api.oidcProviders(), names]).then(([l]) => setList((l ?? []).map((p) => ({ ...p, client_secret: "" }))), toastErr);
  }, []);
  if (!list) return <section className="glass"><Empty /></section>;
  const upd = (i: number, p: Partial<OIDCProvider>) => setList(list.map((x, j) => (j === i ? { ...x, ...p } : x)));
  const save = async () => {
    setBusy(true);
    try { await api.setOIDCProviders(list); toast(t("已保存")); onSaved(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const bad = list.some((p) => !/^[a-z0-9_-]+$/i.test(p.id) || !p.name.trim() || !p.issuer.trim() || !p.client_id.trim()) || new Set(list.map((p) => p.id)).size !== list.length;
  return (
    <Card title={t("单点登录提供方")} foot={<>
      <button className="btn" onClick={() => setList([...list, { id: "", name: "", issuer: "", client_id: "", client_secret: "", auto_register: false, default_group: 0 }])}><Plus />{t("添加提供方")}</button>
      <span className="grow" />
      <SaveBtn busy={busy} onClick={save} disabled={bad} />
    </>}>
      <div className="col" style={{ gap: 6 }}>
        <p className="dim">{origins.length > 1 ? t("支持标准 OIDC。每个地址都能登录，要把这些回调地址都登记到身份提供方：") : t("支持标准 OIDC。把这个回调地址登记到身份提供方：")}</p>
        {origins.map((o) => <CopyField key={o} value={o + "/api/v1/auth/oidc/callback"} label={t("回调地址")} />)}
      </div>
      {list.length === 0 && <p className="muted">{t("还没有提供方。")}</p>}
      {list.map((p, i) => (
        <fieldset key={i} className="sub-card">
          <legend className="sr-only">{p.name || t("提供方 {n}", { n: i + 1 })}</legend>
          <div className="form-grid">
            <div className="field">
              <label htmlFor={`o-id-${i}`}>{t("编号")}<span className="req">*</span></label>
              <input id={`o-id-${i}`} className="input mono" value={p.id} onChange={(e) => upd(i, { id: e.target.value })} spellCheck={false} placeholder="example" />
              <span className="hint">{t("只能用字母、数字、- 和 _，出现在回调地址里")}</span>
            </div>
            <div className="field">
              <label htmlFor={`o-n-${i}`}>{t("按钮上的名字")}<span className="req">*</span></label>
              <input id={`o-n-${i}`} className="input" value={p.name} onChange={(e) => upd(i, { name: e.target.value })} />
            </div>
            <div className="field full">
              <label htmlFor={`o-iss-${i}`}>{t("Issuer 地址")}<span className="req">*</span></label>
              <input id={`o-iss-${i}`} className="input mono" value={p.issuer} onChange={(e) => upd(i, { issuer: e.target.value })} spellCheck={false} placeholder="https://id.example.com" />
            </div>
            <div className="field">
              <label htmlFor={`o-cid-${i}`}>{t("Client ID")}<span className="req">*</span></label>
              <input id={`o-cid-${i}`} className="input mono" value={p.client_id} onChange={(e) => upd(i, { client_id: e.target.value })} spellCheck={false} />
            </div>
            <div className="field">
              <label htmlFor={`o-cs-${i}`}>{t("Client Secret")}</label>
              <input id={`o-cs-${i}`} className="input mono" type="password" autoComplete="new-password" value={p.client_secret} onChange={(e) => upd(i, { client_secret: e.target.value })} placeholder={t("留空表示不修改")} />
            </div>
            <div className="field">
              <label htmlFor={`o-g-${i}`}>{t("自动注册的用户加入")}</label>
              <Select id={`o-g-${i}`} className="select" value={p.default_group} onChange={(e) => upd(i, { default_group: Number(e.target.value) })} disabled={!p.auto_register}>
                <option value={0}>{t("不加入任何组")}</option>
                {groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
              </Select>
            </div>
            <div style={{ alignSelf: "end", paddingBottom: 8 }}>
              <SwitchRow checked={p.auto_register} onChange={(v) => upd(i, { auto_register: v })} label={t("自动注册")} />
            </div>
          </div>
          <div className="row" style={{ justifyContent: "flex-end" }}>
            <button className="btn sm danger" onClick={() => setList(list.filter((_, j) => j !== i))}><Trash2 />{t("移除")}</button>
          </div>
        </fieldset>
      ))}
    </Card>
  );
}

/** 按字段描述生成表单（和存储的表单一样）。 */
function FieldInput({ f, value, onChange, prefix }: { f: Field; value: unknown; onChange: (v: unknown) => void; prefix: string }) {
  const t = useT();
  const id = prefix + f.name;
  if (f.type === "bool") return <div className="full"><SwitchRow checked={!!value} onChange={onChange} label={t(f.label)} hint={f.help ? t(f.help) : undefined} /></div>;
  return (
    <div className={"field" + (f.type === "text" || f.help ? " full" : "")}>
      <label htmlFor={id}>{t(f.label)}{f.required && <span className="req">*</span>}</label>
      {f.options ? (
        <Select id={id} className="select" value={String(value ?? "")} onChange={(e) => onChange(e.target.value)}>
          {f.options.map((o) => <option key={o} value={o}>{o}</option>)}
        </Select>
      ) : f.type === "text" ? (
        <textarea id={id} className="textarea mono" value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <input id={id} className={"input" + (f.secret ? " mono" : "")} type={f.secret ? "password" : f.type === "number" ? "number" : "text"}
          autoComplete={f.secret ? "new-password" : "off"} spellCheck={false} placeholder={f.secret ? t("留空表示不修改") : ""}
          value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} />
      )}
      {f.help && <span className="hint">{t(f.help)}</span>}
    </div>
  );
}

function OfflineSection() {
  const t = useT();
  const [cfg, setCfg] = useState<OfflineConfig | null>(null);
  // 服务器上现在的两个目录。用接口配过才显示；没改过的保存时不带，别处刚改的不会被这一页盖回去。
  const [dirs, setDirs] = useState({ temp_dir: "", tool_temp_dir: "" });
  const [shown, setShown] = useState({ temp_dir: false, tool_temp_dir: false });
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    api.offlineConfig().then((c) => {
      setDirs({ temp_dir: c.temp_dir, tool_temp_dir: c.tool_temp_dir });
      setShown({ temp_dir: !!c.temp_dir, tool_temp_dir: !!c.tool_temp_dir });
      // 凭据不回显：密码类字段一律从空开始，留空表示不改。
      setCfg({ ...c, tools: (c.tools ?? []).map((tl) => {
        const config: Record<string, unknown> = {};
        for (const f of tl.fields ?? []) config[f.name] = f.secret ? "" : tl.config?.[f.name] ?? (f.type === "bool" ? f.default === "true" : f.default ?? "");
        return { ...tl, config };
      }) });
    }, toastErr);
  }, []);
  if (!cfg) return <section className="glass"><Empty /></section>;
  const enabled = cfg.tools.filter((x) => x.enabled);
  const def = enabled.some((x) => x.slug === cfg.default) ? cfg.default : ""; // 默认的那个被关掉了，就等于不指定
  const upd = (slug: string, p: Partial<OfflineConfig["tools"][number]>) => setCfg({ ...cfg, tools: cfg.tools.map((x) => (x.slug === slug ? { ...x, ...p } : x)) });
  const save = async () => {
    setBusy(true);
    try {
      await api.setOfflineConfig({
        default: def,
        temp_dir: cfg.temp_dir === dirs.temp_dir ? undefined : cfg.temp_dir,
        tool_temp_dir: cfg.tool_temp_dir === dirs.tool_temp_dir ? undefined : cfg.tool_temp_dir,
        tools: cfg.tools.map((tl) => {
          const config: Record<string, unknown> = {};
          for (const f of tl.fields ?? []) { const v = tl.config[f.name]; config[f.name] = f.type === "number" ? (v === "" ? undefined : Number(v)) : v; }
          return { slug: tl.slug, enabled: tl.enabled, config };
        }),
      });
      setDirs({ temp_dir: cfg.temp_dir, tool_temp_dir: cfg.tool_temp_dir });
      toast(t("已保存"));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const dir = (k: keyof typeof dirs, label: string, hint: string) => shown[k] && (
    <div className="field">
      <label htmlFor={"off-" + k}>{label}</label>
      <input id={"off-" + k} className="input mono" value={cfg[k]} onChange={(e) => setCfg({ ...cfg, [k]: e.target.value })} spellCheck={false} autoComplete="off" />
      <span className="hint">{hint}</span>
    </div>
  );
  return (
    <Card title={t("离线下载工具")} foot={<SaveBtn busy={busy} onClick={save} />}>
      <div className="field">
        <label htmlFor="off-def">{t("默认工具")}</label>
        <Select id="off-def" className="select" value={def} onChange={(e) => setCfg({ ...cfg, default: e.target.value })}>
          <option value="">{t("不指定")}</option>
          {enabled.map((x) => <option key={x.slug} value={x.slug}>{t(x.name)}</option>)}
        </Select>
        <span className="hint">{t("添加下载时没指定工具就先用它。它下不了的，例如内置下载遇到磁力链，换成下面另一个启用了的工具。")}</span>
      </div>
      {(shown.temp_dir || shown.tool_temp_dir) && (
        <div className="form-grid">
          {dir("temp_dir", t("临时目录"), t("下载时先放在这里，存进网盘后清掉。留空就用数据目录下的 offline。"))}
          {dir("tool_temp_dir", t("工具看到的目录"), t("外部工具在另一个容器里时，临时目录在它那边的路径。留空表示和 Lumibox 这边一样。"))}
        </div>
      )}
      {cfg.tools.map((tl) => (
        <fieldset key={tl.slug} className={"sub-card" + (tl.enabled ? "" : " off")}>
          <legend className="sr-only">{t(tl.name)}</legend>
          <SwitchRow checked={tl.enabled} onChange={(v) => upd(tl.slug, { enabled: v })} label={<b>{t(tl.name)}</b>} hint={offlineHint(t, tl.slug)} />
          {tl.enabled && (tl.fields ?? []).length > 0 && (
            <div className="form-grid" style={{ marginTop: 14 }}>
              {(tl.fields ?? []).map((f) => (
                <FieldInput key={f.name} f={f} prefix={"off-" + tl.slug + "-"} value={tl.config[f.name]} onChange={(v) => upd(tl.slug, { config: { ...tl.config, [f.name]: v } })} />
              ))}
            </div>
          )}
        </fieldset>
      ))}
      <span className="hint">{t("交给外部工具时由那个工具自己连网，Lumibox 不拦内网地址；要限制，请在运行它的机器或容器上限制网络。")}</span>
    </Card>
  );
}

/** 离线下载工具的一句话说明（名字本身已经是工具名，不再重复显示编号）。 */
function offlineHint(t: ReturnType<typeof useT>, slug: string): string {
  switch (slug) {
    case "http": return t("服务器直接下载 HTTP / HTTPS 链接，不用另装软件");
    case "aria2": return t("交给 aria2 下载，支持 HTTP、FTP、BT 和磁力链接");
    case "qbittorrent": return t("交给 qBittorrent 下载种子和磁力链接");
    case "transmission": return t("交给 Transmission 下载种子和磁力链接");
    default: return "";
  }
}

function IndexSection() {
  const t = useT();
  const nav = useNavigate();
  const [count, setCount] = useState<number | null>(null);
  const [s, setS, busy, save] = useSection<IndexSettings>(() => api.getSettings<IndexSettings>("index"), (v) => api.putSettings("index", v));
  const [scope, setScope] = useState(allScopes);
  const [ignore, setIgnore] = useState<string[]>([]);
  const paths = scopePaths(scope);
  const [depth, setDepth] = useState(0);
  const [building, setBuilding] = useState(false);
  const [clearing, setClearing] = useState(false);
  const reloadCount = () => api.indexInfo().then((r) => setCount(r.count), toastErr);
  useEffect(() => { reloadCount(); }, []);
  const build = async () => {
    if (!paths) return;
    setBuilding(true);
    try { await api.buildIndex(paths, ignore, depth); taskToast(() => nav("/@tasks")); } catch (e) { toastErr(e); } finally { setBuilding(false); }
  };
  if (!s) return <section className="glass"><Empty /></section>; // 和别的分区一样等设置读到再画，不让开关和“保存”后插进来
  return (
    <>
      <Card title={t("搜索索引")} foot={<SaveBtn busy={busy} onClick={save} />}>
        <div className="stat-row">
          <Database aria-hidden="true" />
          <div className="col" style={{ gap: 0 }}><span className="muted" style={{ fontSize: 12.5 }}>{t("已索引的条目")}</span><b className="num" style={{ fontSize: 22 }}>{count ?? "…"}</b></div>
          <span className="grow" />
          <button className="btn danger" onClick={() => setClearing(true)} disabled={!count}><Trash2 />{t("清空索引")}</button>
        </div>
        <SwitchRow checked={s.auto_sync} onChange={(v) => setS({ ...s, auto_sync: v })} label={t("浏览目录时顺带更新索引")} hint={t("有人打开目录时，用列表结果校正这一层的索引。")} />
      </Card>
      <Card title={t("建立索引")} foot={<button className="btn primary" onClick={build} disabled={building || !paths}><Search />{t("开始建立")}</button>}>
        <div className="form-grid">
          <IndexScope id="ix-p" value={scope} onChange={setScope} />
          <IndexSkip id="ix-i" list={ignore} onChange={setIgnore} />
          <div className="field">
            <label htmlFor="ix-d">{t("最大深度")}</label>
            <input id="ix-d" className="input" type="number" min={0} value={depth} onChange={(e) => setDepth(Math.max(0, Number(e.target.value) || 0))} />
            <span className="hint">{t("0 表示不限")}</span>
          </div>
        </div>
      </Card>
      {clearing && <Confirm title={t("清空索引")} action={t("清空")} danger onClose={() => setClearing(false)}
        onConfirm={async () => { await api.clearIndex(); toast(t("已清空")); reloadCount(); }}><p>{t("清空后搜索没有结果，直到重新建立索引。文件本身不受影响。")}</p></Confirm>}
    </>
  );
}

/** 选备份文件：没选时是可点击、可拖放的区域，选了之后显示文件名和大小，可以更换或去掉。 */
function BackupPicker({ file, onChange }: { file: File | null; onChange: (f: File | null) => void }) {
  const t = useT();
  const [over, setOver] = useState(false);
  const input = (
    <input type="file" accept=".zip,application/zip" className="sr-only" aria-label={t("备份文件")}
      onChange={(e) => { onChange(e.target.files?.[0] ?? null); e.target.value = ""; }} />
  );
  if (file) {
    return (
      <div className="pick-file">
        <span className="pick-ic"><FileArchive /></span>
        <span className="pick-name">
          <b className="ellipsis" title={file.name}>{file.name}</b>
          <span className="muted">{fmtSize(file.size)}</span>
        </span>
        <label className="btn sm">{input}{t("更换")}</label>
        <button className="icon-btn sm bare" onClick={() => onChange(null)} aria-label={t("移除")} title={t("移除")}><X /></button>
      </div>
    );
  }
  return (
    <label className={"pick-drop" + (over ? " over" : "")}
      onDragOver={(e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); setOver(true); } }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => { e.preventDefault(); setOver(false); const f = e.dataTransfer.files[0]; if (f) onChange(f); }}>
      {input}
      <span className="pick-ic"><UploadCloud /></span>
      <span className="pick-name">
        <b>{t("选择备份文件")}</b>
        <span className="muted">{t("点这里选择，或把文件拖进来。是“下载备份”得到的 .zip 文件")}</span>
      </span>
    </label>
  );
}

function BackupSection() {
  const t = useT();
  const [pass, setPass] = useState("");
  const [busy, setBusy] = useState(false);
  const [file, setFile] = useState<File | null>(null);
  const [rpass, setRpass] = useState("");
  const [restoring, setRestoring] = useState(false);
  const [done, setDone] = useState(false);
  const backup = async () => {
    setBusy(true);
    try { await downloadBackup(pass); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <>
      <Card title={t("备份")} foot={<button className="btn primary" onClick={backup} disabled={busy || pass.length < 8}>{t("下载备份")}</button>}>
        <p className="dim">{t("备份包含数据库（用户、存储、分享、设置等）。保存的凭据会用这里输入的口令重新加密后放进备份，所以换一台机器也能还原。")}</p>
        <div className="field">
          <label htmlFor="bk-p">{t("备份口令")}</label>
          <input id="bk-p" className="input" type="password" autoComplete="new-password" value={pass} onChange={(e) => setPass(e.target.value)} />
          <span className="hint">{t("至少 8 个字符。还原时要用到，请记住。")}</span>
        </div>
      </Card>
      <Card title={t("还原")} foot={<button className="btn danger" onClick={() => setRestoring(true)} disabled={!file || !rpass}>{t("上传并还原")}</button>}>
        {done && <div className="note warn" role="status"><CircleAlert /><span>{t("备份已上传，重启 Lumibox 之后才会还原。")}</span></div>}
        <div className="field">
          <span className="label">{t("备份文件")}</span>
          <BackupPicker file={file} onChange={setFile} />
        </div>
        <div className="field">
          <label htmlFor="rs-p">{t("备份口令")}</label>
          <input id="rs-p" className="input" type="password" autoComplete="off" value={rpass} onChange={(e) => setRpass(e.target.value)} />
        </div>
      </Card>
      {restoring && file && <Confirm title={t("还原备份")} action={t("还原")} danger onClose={() => setRestoring(false)}
        onConfirm={async () => { const r = await api.restore(file, rpass); setDone(!!r.restart_required); toast(t("备份已上传，需要重启才会生效")); }}>
        <p>{t("重启后，当前的用户、存储、分享和设置会被备份里的内容替换。")}</p>
      </Confirm>}
    </>
  );
}

/** 检查更新和升级：显示当前和最新版本，选自动升级或手动升级；手动时有新版本就提示，并给“立即升级”。 */
function UpdateSection() {
  const t = useT();
  const [st, setSt] = useState<UpdateStatus | null>(null);
  const [saving, setSaving] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [lost, setLost] = useState(false); // 切换新版本时服务暂时连不上
  useEffect(() => { api.updateStatus().then(setSt, toastErr); }, []);
  const busy = !!st && st.state !== "idle";
  // 检查、下载或切换时轮询状态；切换后服务会短暂停下，等它用新版本回来再刷新页面（新版本的前端也跟着换）。
  useEffect(() => {
    if (!busy || !st) return;
    const from = st.current;
    const id = window.setInterval(async () => {
      try {
        const n = await api.updateStatus();
        setLost(false);
        if (n.current !== from) {
          toast(t("已升级到 {v}", { v: n.current }));
          window.setTimeout(() => window.location.reload(), 800);
        }
        setSt(n);
      } catch {
        setLost(true);
      }
    }, 1500);
    return () => window.clearInterval(id);
  }, [busy, st?.current]);
  if (!st) return <section className="glass"><Empty /></section>;
  const check = async () => {
    setSt({ ...st, state: "checking", error: "", notice: "" });
    try { const n = await api.checkUpdate(); setSt(n); if (!n.newer) toast(t("已是最新版本")); }
    catch (e) { toastErr(e); api.updateStatus().then(setSt, () => undefined); }
  };
  const setAuto = async (auto: boolean) => {
    setSaving(true);
    try { setSt(await api.setUpdateAuto(auto)); toast(t("已保存")); } catch (e) { toastErr(e); } finally { setSaving(false); }
  };
  const stateText = st.state === "checking" ? t("正在检查更新…") : st.state === "downloading" ? t("正在下载并校验新版本…") : st.state === "restarting" ? t("正在切换到新版本，服务会短暂停止…") : "";
  return (
    <>
      <Card title={t("更新")} foot={<>
        {st.newer && st.can_apply && !st.auto && <button className="btn primary" onClick={() => setConfirming(true)} disabled={busy}><CircleArrowUp />{t("立即升级")}</button>}
        <button className={"btn" + (st.newer && st.can_apply && !st.auto ? "" : " primary")} onClick={check} disabled={busy}>{st.state === "checking" ? <LoaderCircle className="spin" /> : <RefreshCw />}{t("检查更新")}</button>
      </>}>
        <ul className="kv-list">
          <li><span className="grow muted">{t("当前版本")}</span><b className="mono">{st.current}</b></li>
          <li><span className="grow muted">{t("最新版本")}</span><b className="mono">{st.latest ?? "—"}</b></li>
          <li><span className="grow muted">{t("上次检查")}</span><span>{st.checked_at ? fmtTime(new Date(st.checked_at).toISOString()) : t("还没有检查过")}</span></li>
        </ul>
        {busy && <div className="note" role="status"><LoaderCircle className="spin" /><span>{lost ? t("正在等待服务重新启动…") : stateText}</span></div>}
        {!busy && st.error && <div className="note crit" role="alert"><CircleAlert /><span>{t(st.error)}</span></div>}
        {!busy && st.notice && <div className="note ok" role="status"><CircleCheck /><span>{t(st.notice)}</span></div>}
        {!busy && !st.error && st.newer && (
          <div className="note warn" role="status"><CircleArrowUp />
            <span className="grow">
              {st.auto && st.can_apply ? t("发现新版本 {v}，会在下一次定时检查时自动升级。", { v: st.latest ?? "" }) : t("发现新版本 {v}。", { v: st.latest ?? "" })}
              {st.url && <> <a href={st.url} target="_blank" rel="noopener noreferrer">{t("查看更新说明")}<ExternalLink style={{ width: 12, height: 12, marginLeft: 3, verticalAlign: -1 }} /></a></>}
            </span>
          </div>
        )}
        {!busy && !st.error && !st.newer && st.latest && <div className="note ok" role="status"><CircleCheck /><span>{t("已是最新版本")}</span></div>}
        {st.managed && st.reason && <div className="note"><CircleAlert /><span>{t(st.reason)}</span></div>}
      </Card>
      {!st.managed && <Card title={t("升级方式")}>
        <Pills label={t("升级方式")} value={st.auto ? "auto" : "manual"} onChange={(v) => { if (!saving) setAuto(v === "auto"); }}
          options={[{ v: "manual", label: t("手动升级") }, { v: "auto", label: t("自动升级") }]} />
        <p className="dim" style={{ margin: 0 }}>{st.auto
          ? t("每 6 小时检查一次，发现新版本就下载、校验签名后自动切换过去，服务会短暂重启。")
          : t("每 6 小时检查一次，发现新版本只在这里提示，由管理员点“立即升级”。")}</p>
        <p className="dim" style={{ margin: 0 }}>{t("新版本必须通过发布签名校验才会使用；切换后如果新版本没能启动，下次启动时自动退回原来的版本。")}</p>
        {!st.can_apply && st.reason && <div className="note warn"><CircleAlert /><span>{t(st.reason)}</span></div>}
        {st.dev && <div className="note"><CircleAlert /><span>{t("开发模式下只会下载和校验新版本，不会替换正在运行的程序。")}</span></div>}
      </Card>}
      {confirming && <Confirm title={t("立即升级")} action={t("升级")} onClose={() => setConfirming(false)}
        onConfirm={async () => { setSt(await api.applyUpdate()); }}>
        <p>{t("将下载 {v}，校验签名后切换过去。切换时服务会短暂重启，正在进行的上传、下载和任务会中断。", { v: st.latest ?? "" })}</p>
      </Confirm>}
    </>
  );
}
