// 设置页的个人分区：头像、密码、两步验证、Passkey、登录设备、应用密码（WebDAV）、API 令牌（MCP 和 HTTP 接口）、单点登录绑定、语言和主题。
import { Select } from "../components/Select";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { Bot, Camera, CircleAlert, Download, ExternalLink, Fingerprint, History, ImageUp, KeyRound, Laptop, Link2, LoaderCircle, LogOut, Pencil, Plus, ShieldCheck, ShieldOff, Smartphone, Trash2, Unlink, UserRound } from "lucide-react";
import { api, saveBlob, type AppPassword, type MCPToken, type Me, type SessionItem, type User } from "../api";
import { QR } from "../components/QR";
import { languages, langMode, setLang, t, useT, type LangMode } from "../i18n";
import { setTheme, useTheme, type ThemeMode } from "../theme";
import { createCredential, passkeySupported } from "../webauthn";
import { Avatar, Confirm, CopyField, Empty, Modal, SwitchRow, copyText, fmtUnix, toast, toastErr } from "../components/ui";
import { ScopeField } from "../components/ScopeField";
import { allScopes, maxScopes, scopePaths, scopeState, type ScopeState } from "../scopes";
import { loginErrorText } from "./Login";

/** 设置页里属于个人的分区。 */
export type AccountSec = "account" | "security" | "access" | "prefs";

/** 个人分区：账号和头像、登录安全、应用接入、语言和主题。由设置页按分区渲染。 */
export function AccountPane({ sec, user, avatar, recent, onChanged }: { sec: AccountSec; user: User; avatar?: number; recent: boolean; onChanged: () => void }) {
  const [me, setMe] = useState<Me | null>(null);
  const [err, setErr] = useState("");
  const loadMe = useCallback(() => api.me().then((m) => { setMe(m); setErr(""); return m; }), []);
  const reload = useCallback(() => loadMe().then(() => {}, (e) => setErr((e as Error).message)), [loadMe]);
  // 令牌列表和账号信息一起等，不让它读到后才接在卡片下面；读不出来时提示一声，别的照样能用。
  const [tokens, setTokens] = useState<MCPToken[] | null>(null);
  const loadTokens = useCallback(() => api.mcpTokens().then((l) => { setTokens(l ?? []); return l ?? []; }), []);
  const reloadTokens = useCallback(() => { loadTokens().catch((e) => { toastErr(e); setTokens((l) => l ?? []); }); }, [loadTokens]);
  useEffect(() => { if (sec === "security" || sec === "access") reload(); if (sec === "access") reloadTokens(); }, [sec, reload, reloadTokens]);
  if (sec === "account") return <><ProfileCard user={user} avatar={avatar} onChanged={onChanged} /><PasswordCard /><RecentCard on={recent} onChanged={onChanged} /></>;
  if (sec === "prefs") return <PrefsCard />;
  if (err) return <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>;
  if (!me || (sec === "access" && !tokens)) return <section className="glass"><Empty /></section>;
  const linkErr = new URLSearchParams(location.search).get("login_error"); // 绑定单点登录没成功，服务器跳回来时带着原因
  const at = bindElsewhere(me);
  if (sec === "security") return <>
    {linkErr && <div className="note crit" role="alert"><CircleAlert /><span>{loginErrorText(linkErr, t)}{linkErr === "other_address" && at && <> <a style={{ textDecoration: "underline", overflowWrap: "anywhere" }} href={at + "/@settings?s=security"}>{at}</a></>}</span></div>}
    <TotpCard me={me} reload={reload} />
    <PasskeyCard me={me} reload={reload} />
    {(me.providers ?? []).length > 0 && <OidcCard me={me} reload={reload} />}
    <SessionsCard />
  </>;
  return <>
    <AppPasswordCard me={me} reload={reload} load={() => loadMe().then((m) => m.app_passwords ?? [])} />
    <McpCard admin={me.user.role === "admin"} list={tokens ?? []} reload={reloadTokens} load={loadTokens} />
  </>;
}

/** 把选中的图片居中裁成正方形、缩到 256 像素，导出 PNG（服务器还会再重新编码一次）。 */
async function squarePNG(file: File): Promise<Blob> {
  const url = URL.createObjectURL(file);
  try {
    const img = await new Promise<HTMLImageElement>((ok, fail) => {
      const el = new Image();
      el.onload = () => ok(el);
      el.onerror = () => fail(new Error(t("图片读不出来，请换 PNG、JPEG 或 WebP 图片")));
      el.src = url;
    });
    const side = Math.min(img.naturalWidth, img.naturalHeight);
    if (!side) throw new Error(t("图片读不出来，请换 PNG、JPEG 或 WebP 图片"));
    const size = Math.min(256, side);
    const c = document.createElement("canvas");
    c.width = c.height = size;
    const ctx = c.getContext("2d")!;
    ctx.imageSmoothingQuality = "high";
    ctx.drawImage(img, (img.naturalWidth - side) / 2, (img.naturalHeight - side) / 2, side, side, 0, 0, size, size);
    return await new Promise<Blob>((ok, fail) => c.toBlob((b) => (b ? ok(b) : fail(new Error(t("图片处理失败")))), "image/png"));
  } finally {
    URL.revokeObjectURL(url);
  }
}

function ProfileCard({ user, avatar, onChanged }: { user: User; avatar?: number; onChanged: () => void }) {
  const t = useT();
  const file = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  const pick = async (f?: File) => {
    if (!f) return;
    setBusy(true);
    try { await api.setAvatar(await squarePNG(f)); toast(t("头像已更新")); onChanged(); }
    catch (e) { toastErr(e); } finally { setBusy(false); if (file.current) file.current.value = ""; }
  };
  const remove = async () => {
    setBusy(true);
    try { await api.deleteAvatar(); toast(t("头像已移除")); onChanged(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <section className="glass" aria-labelledby="h-prof">
      <div className="card-head">
        <UserRound className="card-ic" /><h2 id="h-prof" className="grow">{t("账号")}</h2>
        <button className="btn sm" onClick={async () => { try { await api.logout(); } catch (e) { toastErr(e); return; } location.assign("/@login"); }}><LogOut />{t("退出登录")}</button>
      </div>
      <div className="card-body profile">
        <input ref={file} type="file" accept="image/png,image/jpeg,image/webp,image/gif" hidden onChange={(e) => pick(e.target.files?.[0])} />
        <button type="button" className="profile-avatar" disabled={busy} onClick={() => file.current?.click()} title={avatar ? t("更换头像") : t("上传头像")} aria-label={avatar ? t("更换头像") : t("上传头像")}>
          <Avatar id={user.id} name={user.name} v={avatar} size={64} />
          <span className="profile-cam" aria-hidden="true"><Camera /></span>
        </button>
        <div className="profile-info">
          <b className="profile-name ellipsis">{user.name}</b>
          <div className="profile-meta">
            <span className={"role-tag" + (user.role === "admin" ? " admin" : "")}>{user.role === "admin" ? t("管理员") : t("普通用户")}</span>
            {user.root !== "/" && <span className="muted">{t("根目录")} <span className="mono">{user.root}</span></span>}
          </div>
          <span className="hint">{t("会居中裁成正方形。")}</span>
        </div>
        <div className="profile-acts">
          <button className="btn sm" disabled={busy} onClick={() => file.current?.click()}><ImageUp />{avatar ? t("更换头像") : t("上传头像")}</button>
          {!!avatar && <button className="btn ghost sm" disabled={busy} onClick={remove}><Trash2 />{t("移除")}</button>}
        </div>
      </div>
    </section>
  );
}

function RecentCard({ on, onChanged }: { on: boolean; onChanged: () => void }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const set = async (v: boolean) => {
    setBusy(true);
    try { await api.setRecent(v); onChanged(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <section className="glass" aria-labelledby="h-recent">
      <div className="card-head"><History className="card-ic" /><h2 id="h-recent">{t("最近")}</h2></div>
      <div className="card-body">
        <SwitchRow checked={on} disabled={busy} onChange={set} label={t("记录打开过和新增的文件")} hint={t("显示在“最近”里，只有你自己看得到。关掉后已有的记录一起清掉。")} />
      </div>
    </section>
  );
}

function PasswordCard() {
  const t = useT();
  const [old, setOld] = useState("");
  const [pwd, setPwd] = useState("");
  const [pwd2, setPwd2] = useState("");
  const [busy, setBusy] = useState(false);
  const submit = async () => {
    setBusy(true);
    try { await api.changePassword(old, pwd); toast(t("密码已修改")); setOld(""); setPwd(""); setPwd2(""); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <section className="glass" aria-labelledby="h-pwd">
      <div className="card-head"><KeyRound className="card-ic" /><h2 id="h-pwd">{t("登录密码")}</h2></div>
      <form className="card-body form-grid" onSubmit={(e) => { e.preventDefault(); submit(); }}>
        <input type="text" autoComplete="username" hidden readOnly />
        <div className="field full">
          <label htmlFor="pw-old">{t("当前密码")}</label>
          <input id="pw-old" className="input" type="password" autoComplete="current-password" value={old} onChange={(e) => setOld(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="pw-new">{t("新密码")}</label>
          <input id="pw-new" className="input" type="password" autoComplete="new-password" value={pwd} onChange={(e) => setPwd(e.target.value)} />
          <span className="hint">{t("至少 8 个字符")}</span>
        </div>
        <div className="field">
          <label htmlFor="pw-new2">{t("再输一次新密码")}</label>
          <input id="pw-new2" className="input" type="password" autoComplete="new-password" value={pwd2} onChange={(e) => setPwd2(e.target.value)} />
          {pwd2 && pwd !== pwd2 && <span className="hint" style={{ color: "var(--crit)" }}>{t("两次输入的密码不一样")}</span>}
        </div>
        <div className="full row" style={{ justifyContent: "flex-end" }}>
          <button className="btn primary" type="submit" disabled={busy || !old || pwd.length < 8 || pwd !== pwd2}>{t("修改密码")}</button>
        </div>
      </form>
    </section>
  );
}

function RecoveryCodes({ codes, onClose }: { codes: string[]; onClose: () => void }) {
  const t = useT();
  const text = codes.join("\n");
  return (
    <Modal title={t("恢复码")} onClose={onClose} foot={<>
      <button className="btn" onClick={() => copyText(text)}>{t("复制")}</button>
      <button className="btn" onClick={() => saveBlob(new Blob([text + "\n"], { type: "text/plain" }), "recovery-codes.txt")}><Download />{t("下载 txt")}</button>
      <button className="btn primary" onClick={onClose}>{t("我已保存")}</button>
    </>}>
      <div className="note warn"><CircleAlert /><span>{t("这些恢复码只显示这一次。手机丢了时可以用它们登录，每个只能用一次。请保存在安全的地方。")}</span></div>
      <ol className="codes mono" aria-label={t("恢复码")}>{codes.map((c) => <li key={c}>{c}</li>)}</ol>
    </Modal>
  );
}

function PasswordPrompt({ title, action, danger, onClose, onSubmit }: { title: string; action: string; danger?: boolean; onClose: () => void; onSubmit: (pwd: string) => Promise<void> }) {
  const t = useT();
  const [pwd, setPwd] = useState("");
  const [busy, setBusy] = useState(false);
  const submit = async () => { setBusy(true); try { await onSubmit(pwd); onClose(); } catch (e) { toastErr(e); setPwd(""); } finally { setBusy(false); } };
  return (
    <Modal title={title} onClose={onClose} foot={<>
      <button className={"btn " + (danger ? "danger-solid" : "primary")} disabled={busy || !pwd} onClick={submit}>{action}</button>
    </>}>
      <form className="field" onSubmit={(e) => { e.preventDefault(); if (pwd) submit(); }}>
        <label htmlFor="pp">{t("输入登录密码确认")}</label>
        <input id="pp" className="input" type="password" autoComplete="current-password" value={pwd} onChange={(e) => setPwd(e.target.value)} autoFocus />
      </form>
    </Modal>
  );
}

function TotpCard({ me, reload }: { me: Me; reload: () => void }) {
  const t = useT();
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [codes, setCodes] = useState<string[] | null>(null);
  const [prompt, setPrompt] = useState<"disable" | "regen" | null>(null);
  const begin = async () => { setBusy(true); try { setSetup(await api.totpBegin()); setCode(""); } catch (e) { toastErr(e); } finally { setBusy(false); } };
  const finish = async () => {
    setBusy(true);
    try { const r = await api.totpFinish(code); setSetup(null); setCodes(r.recovery_codes); reload(); toast(t("两步验证已开启")); }
    catch (e) { toastErr(e); setCode(""); } finally { setBusy(false); }
  };
  return (
    <section className="glass" aria-labelledby="h-totp">
      <div className="card-head">
        <ShieldCheck className="card-ic" /><h2 id="h-totp" className="grow">{t("两步验证")}</h2>
        {me.totp ? <span className="badge ok">{t("已开启")}</span> : <span className="badge off">{t("未开启")}</span>}
      </div>
      <div className="card-body col" style={{ gap: 14 }}>
        <p className="dim">{t("登录时除了密码，还要输入身份验证器（如 1Password、Google Authenticator）里的 6 位动态码。")}</p>
        {me.totp ? (
          <>
            <p className="muted">{t("还剩 {n} 个恢复码。", { n: me.recovery_left })}</p>
            <div className="row" style={{ flexWrap: "wrap" }}>
              <button className="btn" onClick={() => setPrompt("regen")}>{t("重新生成恢复码")}</button>
              <button className="btn danger" onClick={() => setPrompt("disable")}><ShieldOff />{t("关闭两步验证")}</button>
            </div>
          </>
        ) : setup ? (
          <div className="totp-setup">
            <QR text={setup.uri} label={t("动态码二维码")} />
            <div className="col" style={{ gap: 12, minWidth: 0, flex: 1 }}>
              <p>{t("1. 用身份验证器扫描二维码。扫不了时手动输入密钥：")}</p>
              <CopyField value={setup.secret} label={t("密钥")} />
              <form className="field" onSubmit={(e) => { e.preventDefault(); if (/^\d{6}$/.test(code)) finish(); }}>
                <label htmlFor="totp-code">{t("2. 输入它显示的 6 位动态码")}</label>
                <div className="row">
                  <input id="totp-code" className="input mono otp-input" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code}
                    onChange={(e) => setCode(e.target.value.replace(/\D/g, "").slice(0, 6))} placeholder="000000" autoFocus />
                  <button className="btn primary" type="submit" disabled={busy || !/^\d{6}$/.test(code)}>{t("开启")}</button>
                </div>
              </form>
              <button className="btn ghost sm" style={{ alignSelf: "flex-start" }} onClick={() => setSetup(null)}>{t("取消")}</button>
            </div>
          </div>
        ) : (
          <div><button className="btn primary" onClick={begin} disabled={busy}><ShieldCheck />{t("开启两步验证")}</button></div>
        )}
      </div>
      {codes && <RecoveryCodes codes={codes} onClose={() => setCodes(null)} />}
      {prompt === "disable" && <PasswordPrompt title={t("关闭两步验证")} action={t("关闭")} danger onClose={() => setPrompt(null)}
        onSubmit={async (pwd) => { await api.totpDisable(pwd); toast(t("两步验证已关闭")); reload(); }} />}
      {prompt === "regen" && <PasswordPrompt title={t("重新生成恢复码")} action={t("生成")} onClose={() => setPrompt(null)}
        onSubmit={async (pwd) => { const r = await api.regenRecovery(pwd); setCodes(r.recovery_codes); reload(); }} />}
    </section>
  );
}

function PasskeyCard({ me, reload }: { me: Me; reload: () => void }) {
  const t = useT();
  const [naming, setNaming] = useState(false);
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState<{ id: string; name: string } | null>(null);
  const list = me.passkeys ?? [];
  const add = async () => {
    setBusy(true);
    try {
      const b = await api.addPasskeyBegin();
      const cred = await createCredential(b.options);
      await api.addPasskeyFinish(b.ceremony, name.trim() || t("Passkey"), cred);
      toast(t("已添加 Passkey")); setNaming(false); setName(""); reload();
    } catch (e) { if ((e as { code?: string }).code !== "aborted") toastErr(e); } finally { setBusy(false); }
  };
  return (
    <section className="glass" aria-labelledby="h-pk">
      <div className="card-head">
        <Fingerprint className="card-ic" /><h2 id="h-pk" className="grow">{t("Passkey")}</h2>
        <button className="btn sm" onClick={() => setNaming(true)} disabled={!passkeySupported()}><Plus />{t("添加")}</button>
      </div>
      <div className="card-body col" style={{ gap: 12 }}>
        <p className="dim">{t("用设备的指纹、面容或安全密钥直接登录，不用输密码。")}</p>
        {!passkeySupported() && <div className="note warn"><CircleAlert /><span>{t("这个浏览器不支持 Passkey，或者页面不是通过 HTTPS 打开的。")}</span></div>}
        {list.length > 0 && (
          <ul className="kv-list" role="list">
            {list.map((p) => (
              <li key={p.id}>
                <div className="col grow" style={{ gap: 0, minWidth: 0 }}>
                  <b className="ellipsis">{p.name}</b>
                  <span className="muted" style={{ fontSize: 12.5 }}>{t("添加于 {a} · 最近使用 {b}", { a: fmtUnix(p.created_at), b: fmtUnix(p.last_used) })}</span>
                </div>
                <button className="icon-btn sm" onClick={() => setDeleting(p)} aria-label={t("删除 {name}", { name: p.name })} title={t("删除")}><Trash2 /></button>
              </li>
            ))}
          </ul>
        )}
      </div>
      {naming && (
        <Modal title={t("添加 Passkey")} onClose={() => setNaming(false)} foot={<>
          <button className="btn primary" onClick={add} disabled={busy}><Fingerprint />{t("继续")}</button>
        </>}>
          <form className="field" onSubmit={(e) => { e.preventDefault(); add(); }}>
            <label htmlFor="pk-name">{t("名称")}</label>
            <input id="pk-name" className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t("例如：工作电脑")} maxLength={60} autoFocus />
            <span className="hint">{t("方便以后认出是哪台设备。")}</span>
          </form>
        </Modal>
      )}
      {deleting && (
        <Confirm title={t("删除 Passkey")} action={t("删除")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deletePasskey(deleting.id); toast(t("已删除")); reload(); }}>
          <p>{t("删除后不能再用“{name}”登录。", { name: deleting.name })}</p>
        </Confirm>
      )}
    </section>
  );
}

// plainConn 报告设置页是不是从明文 HTTP 地址打开的（本机地址除外）。API 令牌和 WebDAV 只在加密连接上被接受（见 httpsec.Encrypted）。
const plainConn = () => location.protocol === "http:" && !["localhost", "127.0.0.1", "[::1]"].includes(location.hostname);

/** 放弃正在等着打开的那个修改窗口。应用密码和 API 令牌两张卡片共用：点“新建”“吊销”和别的“修改”时都先调用它，只认最后点的那一下。 */
let dropEdit = () => {};

/**
 * 点“修改”时先重新读一次，再按读到的打开窗口：这一页可能开了很久，拿当时的内容填窗口，只想改个名字，
 * 一保存就把别处刚收紧的权限又放了回去。waiting 是读得慢、要转圈的那一行：多数时候一下就读到了，不转，免得闪。
 * 等的时候人又去点了别的（见 dropEdit），这次就不打开了：窗口晚到一步，会盖住他正在用的那个，把打了一半的字也接过去。
 */
function useFreshEdit<T extends { id: number }>(load: () => Promise<T[]>, gone: string) {
  const [editing, setEditing] = useState<T | null>(null);
  const [waiting, setWaiting] = useState(0);
  const reading = useRef(0); // 正在读的是哪一行，0 表示没有在读
  const open = useRef<T | null>(null); // 现在开着的是哪一个：保存完要看的是这时候的，不是点“保存”那时候的
  const show = (item: T | null) => { open.current = item; setEditing(item); };
  // item 存好了，只关它自己的窗口。存得慢时，人可能早关掉它、去改另一个了：那个还没存，不能跟着关，提示里也要写明存好的是谁。
  const saved = (item: T, name: string) => {
    const mine = open.current === item;
    if (mine) show(null);
    toast(mine ? t("已保存") : t("已保存“{name}”", { name }));
  };
  const edit = async (id: number) => {
    if (reading.current === id) return;
    dropEdit();
    let live = true;
    reading.current = id;
    const slow = window.setTimeout(() => setWaiting(id), 250);
    const stop = () => { if (live) { live = false; reading.current = 0; window.clearTimeout(slow); setWaiting(0); } };
    dropEdit = stop;
    // 快捷键打开的那些对话框不经过 dropEdit，开着时同样不去盖住。
    const late = () => !live || !!document.querySelector("[aria-modal=true]");
    try {
      const item = (await load()).find((x) => x.id === id);
      if (late()) return;
      if (item) show(item); else toast(gone, "err"); // 别处吊销了；列表已经换成刚读到的
    } catch (e) { if (!late()) toastErr(e); } finally { stop(); }
  };
  useEffect(() => () => dropEdit(), []); // 切到别的分区就不等了
  return { editing, waiting, edit, saved, close: () => show(null) };
}

function AppPasswordCard({ me, reload, load }: { me: Me; reload: () => void; load: () => Promise<AppPassword[]> }) {
  const t = useT();
  const [creating, setCreating] = useState(false);
  const [created, setCreated] = useState<{ password: string; item: AppPassword } | null>(null);
  const { editing, waiting, edit, saved, close } = useFreshEdit(load, t("应用密码不存在"));
  const [deleting, setDeleting] = useState<AppPassword | null>(null);
  const list = me.app_passwords ?? [];
  const dav = location.origin + "/dav/";
  return (
    <section className="glass" aria-labelledby="h-ap">
      <div className="card-head">
        <KeyRound className="card-ic" /><h2 id="h-ap" className="grow">{t("应用密码")}</h2>
        <button className="btn sm" onClick={() => { dropEdit(); setCreating(true); }}><Plus />{t("新建")}</button>
      </div>
      <div className="card-body col" style={{ gap: 12 }}>
        <p className="dim">{t("WebDAV 客户端、挂载工具用应用密码登录，用户名是你的登录名。每个应用单独一个，可以限定目录和只读，随时修改或吊销。登录密码不能用于 WebDAV。")}</p>
        {plainConn() && <div className="note warn"><CircleAlert /><span>{t("现在是明文 HTTP 连接。为了不让应用密码和文件内容在路上被人截获或篡改，WebDAV 只能通过 HTTPS 使用（本机直连除外），明文连接上的请求会被拒绝。请先给 Lumibox 配好 HTTPS，再用 https 地址。")}</span></div>}
        <div className="field"><span className="label">{t("WebDAV 地址")}</span><CopyField value={dav} label={t("WebDAV 地址")} /></div>
        {list.length > 0 && (
          <ul className="kv-list" role="list">
            {list.map((p) => (
              <CredentialRow key={p.id} name={p.name} busy={waiting === p.id} onEdit={() => edit(p.id)} onRevoke={() => { dropEdit(); setDeleting(p); }}
                tags={p.read_only && <span className="badge plain">{t("只读")}</span>}
                meta={[<span className="mono">{p.prefix}…</span>, fmtScopes(p.paths), t("最近使用 {b}", { b: fmtUnix(p.last_used) })]} />
            ))}
          </ul>
        )}
      </div>
      {creating && <AppPasswordDialog onClose={() => setCreating(false)} onCreated={(r) => { setCreating(false); setCreated(r); reload(); }} />}
      {editing && <AppPasswordDialog item={editing} onClose={close} onSaved={(name) => { saved(editing, name); reload(); }} />}
      {created && (
        <Modal title={t("应用密码已创建")} onClose={() => setCreated(null)} foot={<button className="btn primary" onClick={() => setCreated(null)}>{t("我已保存")}</button>}>
          <div className="note warn"><CircleAlert /><span>{t("密码只显示这一次，关掉后不能再查看。")}</span></div>
          <div className="field"><span className="label">{t("WebDAV 地址")}</span><CopyField value={dav} label={t("WebDAV 地址")} /></div>
          <div className="field"><span className="label">{t("用户名")}</span><CopyField value={me.user.name} label={t("用户名")} /></div>
          <div className="field"><span className="label">{t("密码")}</span><CopyField value={created.password} label={t("密码")} /></div>
        </Modal>
      )}
      {deleting && (
        <Confirm title={t("吊销应用密码")} action={t("吊销")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteAppPassword(deleting.id); toast(t("已吊销")); reload(); }}>
          <p>{t("用“{name}”登录的客户端会立即断开。", { name: deleting.name })}</p>
        </Confirm>
      )}
    </section>
  );
}

/** 应用密码、API 令牌列表里的一行。名字长、标签多时往下换行，不截断；meta 里的每一段整段换行，日期不从中间断开。 */
function CredentialRow({ name, tags, meta, busy, onEdit, onRevoke }: { name: string; tags: ReactNode; meta: ReactNode[]; busy: boolean; onEdit: () => void; onRevoke: () => void }) {
  const t = useT();
  return (
    <li>
      <div className="cred grow">
        <span className="cred-name"><b>{name}</b>{tags}</span>
        <span className="cred-meta muted">{meta.map((m, i) => <span key={i}>{m}</span>)}</span>
      </div>
      <span className="rows-acts">
        <button className="icon-btn sm" onClick={onEdit} aria-busy={busy} aria-label={t("修改 {name}", { name })} title={t("修改")}>{busy ? <LoaderCircle className="spin" /> : <Pencil />}</button>
        <button className="icon-btn sm" onClick={onRevoke} aria-label={t("吊销 {name}", { name })} title={t("吊销")}><Trash2 /></button>
      </span>
    </li>
  );
}

/** 列表里显示限定的目录：多了只列前两个，剩下的报个数。一个都没有是管理员改过根目录，原来限定的都不在里面了。 */
function fmtScopes(paths: string[] | null | undefined): string {
  if (!paths?.length) return t("没有能访问的目录");
  return paths.length <= 2 ? paths.join(", ") : t("{a} 等 {n} 个目录", { a: paths.slice(0, 2).join(", "), n: paths.length });
}

/** 应用密码、API 令牌能访问哪些目录。 */
function AccessScope({ id, value, onChange }: { id: string; value: ScopeState; onChange: (v: ScopeState) => void }) {
  const t = useT();
  return <ScopeField id={id} label={t("只能访问的目录")} value={value} onChange={onChange} max={maxScopes} free
    allHint={t("能访问你自己能访问的全部目录。")} someHint={t("还没有选目录，至少选一个。")} rootWhy={t("要能访问全部目录，请选上面的“全部目录”。")} />;
}

/** 修改时一开始选着的目录。一个都没有时（原来限定的都不在现在的根目录里，或者存的内容坏了）这个凭据已经用不了，要重新选，不能当成全部目录。 */
const scopeOf = (item?: { paths: string[] }): ScopeState => (!item ? allScopes : item.paths?.length ? scopeState(item.paths) : { all: false, list: [] });

/** 新建、修改应用密码：给了 item 就是修改它。 */
function AppPasswordDialog({ item, onClose, onCreated, onSaved }: { item?: AppPassword; onClose: () => void; onCreated?: (r: { password: string; item: AppPassword }) => void; onSaved?: (name: string) => void }) {
  const t = useT();
  const [name, setName] = useState(item?.name ?? "");
  const [scope, setScope] = useState(() => scopeOf(item));
  const [ro, setRo] = useState(item?.read_only ?? false);
  const [busy, setBusy] = useState(false);
  const paths = scopePaths(scope);
  const submit = async () => {
    if (!paths) return;
    setBusy(true);
    try {
      if (item) onSaved?.((await api.updateAppPassword(item.id, name.trim(), paths, ro)).item.name);
      else onCreated?.(await api.createAppPassword(name.trim(), paths, ro));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal title={item ? t("修改应用密码") : t("新建应用密码")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || !name.trim() || !paths} onClick={submit}>{item ? t("保存") : t("创建")}</button>
    </>}>
      {item && <p className="dim">{t("保存后马上生效。密码本身不变，用着它的应用不用重新填。")}</p>}
      <div className="field">
        <label htmlFor="ap-n">{t("名称")}</label>
        <input id="ap-n" className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t("例如：手机上的文件管理器")} maxLength={40} autoFocus />
      </div>
      <AccessScope id="ap-p" value={scope} onChange={setScope} />
      <SwitchRow checked={ro} onChange={setRo} label={t("只读")} hint={t("只能浏览和下载，不能上传、修改和删除")} />
    </Modal>
  );
}

function McpCard({ admin, list, reload, load }: { admin: boolean; list: MCPToken[]; reload: () => void; load: () => Promise<MCPToken[]> }) {
  const t = useT();
  const [creating, setCreating] = useState(false);
  const [created, setCreated] = useState<{ token: string; item: MCPToken; endpoint: string } | null>(null);
  const { editing, waiting, edit, saved, close } = useFreshEdit(load, t("API 令牌不存在"));
  const [deleting, setDeleting] = useState<MCPToken | null>(null);
  const endpoint = location.origin + "/mcp";
  const apiBase = location.origin + "/api/v1";
  // 常见 MCP 客户端的配置片段：地址加 Authorization 请求头。
  const snippet = (token: string) =>
    JSON.stringify({ mcpServers: { lumibox: { type: "http", url: endpoint, headers: { Authorization: "Bearer " + token } } } }, null, 2);
  // HTTP 接口的调用示例：列出根目录。
  const curl = (token: string) => `curl -H "Authorization: Bearer ${token}" "${apiBase}/fs/list?path=/"`;
  const now = Date.now() / 1000;
  return (
    <section className="glass" aria-labelledby="h-mcp">
      <div className="card-head">
        <Bot className="card-ic" /><h2 id="h-mcp" className="grow">{t("API 令牌（MCP 和 HTTP 接口）")}</h2>
        <button className="btn sm" onClick={() => { dropEdit(); setCreating(true); }}><Plus />{t("新建")}</button>
      </div>
      <div className="card-body col" style={{ gap: 12 }}>
        <p className="dim">{t("让 AI 客户端（MCP）、脚本和其他应用浏览、搜索、上传下载和整理你的文件。每个应用单独一个令牌，可以限定目录、只读和有效期，随时修改或吊销；权限不会超过你自己的。账号、密码和安全设置只能在网页上改。")}</p>
        {plainConn() && <div className="note warn"><CircleAlert /><span>{t("现在是明文 HTTP 连接。为了不让令牌和文件内容在路上被人截获或篡改，API 令牌只能通过 HTTPS 使用（本机直连除外），明文连接上的请求会被拒绝。请先给 Lumibox 配好 HTTPS，再用 https 地址。")}</span></div>}
        <div className="field"><span className="label">{t("MCP 地址")}</span><CopyField value={endpoint} label={t("MCP 地址")} /></div>
        <div className="field"><span className="label">{t("HTTP 接口地址")}</span><CopyField value={apiBase} label={t("HTTP 接口地址")} /></div>
        {list.length > 0 && (
          <ul className="kv-list" role="list">
            {list.map((p) => (
              <CredentialRow key={p.id} name={p.name} busy={waiting === p.id} onEdit={() => edit(p.id)} onRevoke={() => { dropEdit(); setDeleting(p); }} tags={<>
                {p.read_only && <span className="badge plain">{t("只读")}</span>}
                {p.allow_settings && <span className="badge plain">{t("已允许修改设置")}</span>}
                {p.expires_at > 0 && p.expires_at < now && <span className="badge crit">{t("已过期")}</span>}
              </>} meta={[<span className="mono">lbx_{p.prefix}…</span>, fmtScopes(p.paths),
                p.expires_at > 0 ? t("{time} 到期", { time: fmtUnix(p.expires_at) }) : t("不过期"), t("最近使用 {b}", { b: fmtUnix(p.last_used) })]} />
            ))}
          </ul>
        )}
      </div>
      {creating && <McpTokenDialog admin={admin} onClose={() => setCreating(false)} onCreated={(r) => { setCreating(false); setCreated(r); reload(); }} />}
      {editing && <McpTokenDialog admin={admin} item={editing} onClose={close} onSaved={(name) => { saved(editing, name); reload(); }} />}
      {created && (
        <Modal wide title={t("API 令牌已创建")} onClose={() => setCreated(null)} foot={<button className="btn primary" onClick={() => setCreated(null)}>{t("我已保存")}</button>}>
          <div className="note warn"><CircleAlert /><span>{t("令牌只显示这一次，关掉后不能再查看。")}</span></div>
          <div className="field"><span className="label">{t("MCP 地址")}</span><CopyField value={created.endpoint || endpoint} label={t("MCP 地址")} /></div>
          <div className="field"><span className="label">{t("令牌")}</span><CopyField value={created.token} label={t("令牌")} /></div>
          <div className="field">
            <span className="label">{t("客户端配置示例")}</span>
            <pre className="mcp-snippet mono">{snippet(created.token)}</pre>
            <div className="row"><button className="btn sm" onClick={() => copyText(snippet(created.token))}>{t("复制配置")}</button></div>
            <span className="hint">{t("合并进客户端的 MCP 配置；不同客户端的字段名可能略有不同，地址和 Authorization 请求头是一样的。")}</span>
          </div>
          <div className="field">
            <span className="label">{t("HTTP 接口示例")}</span>
            <pre className="mcp-snippet mono">{curl(created.token)}</pre>
            <div className="row"><button className="btn sm" onClick={() => copyText(curl(created.token))}>{t("复制命令")}</button></div>
            <span className="hint">{t("每个请求带上 Authorization 请求头就行。能调用的接口见")} <a href="https://github.com/tsienwan/lumibox/blob/main/docs/api.md" target="_blank" rel="noopener noreferrer">docs/api.md<ExternalLink style={{ width: 12, height: 12, marginLeft: 3, verticalAlign: -1 }} /></a></span>
          </div>
        </Modal>
      )}
      {deleting && (
        <Confirm title={t("吊销 API 令牌")} action={t("吊销")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteMCPToken(deleting.id); toast(t("已吊销")); reload(); }}>
          <p>{t("用“{name}”连接的应用会立即失去访问权限。", { name: deleting.name })}</p>
        </Confirm>
      )}
    </section>
  );
}

/** 新建、修改 API 令牌：给了 item 就是修改它。 */
function McpTokenDialog({ admin, item, onClose, onCreated, onSaved }: { admin: boolean; item?: MCPToken; onClose: () => void; onCreated?: (r: { token: string; item: MCPToken; endpoint: string }) => void; onSaved?: (name: string) => void }) {
  const t = useT();
  const [name, setName] = useState(item?.name ?? "");
  const [scope, setScope] = useState(() => scopeOf(item));
  const [ro, setRo] = useState(item?.read_only ?? false);
  const [settings, setSettings] = useState(item?.allow_settings ?? false);
  const [days, setDays] = useState(item ? "keep" : "90");
  const [busy, setBusy] = useState(false);
  const paths = scopePaths(scope);
  const submit = async () => {
    if (!paths) return;
    setBusy(true);
    const d = Number(days);
    const expires_at = d > 0 ? Math.floor(Date.now() / 1000) + d * 86400 : 0;
    const b = { name: name.trim(), paths, read_only: ro, allow_settings: admin && settings && !ro };
    try {
      if (item) onSaved?.((await api.updateMCPToken(item.id, days === "keep" ? b : { ...b, expires_at })).item.name);
      else onCreated?.(await api.createMCPToken({ ...b, expires_at }));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const until = item && { time: fmtUnix(item.expires_at) };
  return (
    <Modal title={item ? t("修改 API 令牌") : t("新建 API 令牌")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || !name.trim() || !paths} onClick={submit}>{item ? t("保存") : t("创建")}</button>
    </>}>
      {item && <p className="dim">{t("保存后马上生效，之前签出的下载地址到期才失效。令牌本身不变，用着它的应用不用重新填。")}</p>}
      <div className="field">
        <label htmlFor="mcp-n">{t("名称")}</label>
        <input id="mcp-n" className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t("例如：工作电脑上的 AI 助手、备份脚本")} maxLength={40} autoFocus />
      </div>
      <AccessScope id="mcp-p" value={scope} onChange={setScope} />
      <div className="field">
        <label htmlFor="mcp-d">{t("有效期")}</label>
        <Select id="mcp-d" className="select" value={days} onChange={(e) => setDays(e.target.value)}>
          {item && <option value="keep">{t("保持不变")}</option>}
          <option value="7">{item ? t("从现在起 7 天") : t("7 天")}</option>
          <option value="30">{item ? t("从现在起 30 天") : t("30 天")}</option>
          <option value="90">{item ? t("从现在起 90 天") : t("90 天")}</option>
          <option value="365">{item ? t("从现在起 1 年") : t("1 年")}</option>
          <option value="0">{t("不过期")}</option>
        </Select>
        {item && until && <span className="hint">{!item.expires_at ? t("现在是不过期。") : item.expires_at < Date.now() / 1000 ? t("已在 {time} 过期，选一段时间就能接着用。", until) : t("现在是 {time} 到期。", until)}</span>}
      </div>
      <SwitchRow checked={ro} onChange={setRo} label={t("只读")} hint={t("只能浏览、搜索、读取和下载，不能上传、修改和删除")} />
      {admin && (
        // 打开“只读”时这一行留在原处、关着不能点，说明换成原因：抽走它，窗口里的东西会跟着挪位置
        <SwitchRow checked={settings && !ro} disabled={ro} why={t("只读的令牌不能修改设置，先关掉“只读”。")} onChange={setSettings} label={t("允许修改设置")}
          hint={t("可以读写站点、访客、链接、任务和搜索相关的设置，启用或停用存储，重建索引。不会接触任何凭据。")} />
      )}
    </Modal>
  );
}

/** 绑定单点登录要换到哪个地址打开；现在就在那里时返回空。地址栏里的才是真的：反向代理改写了 Host 时，服务器会以为是从别处来的。 */
function bindElsewhere(me: Me): string {
  return me.oidc_at && new URL(me.oidc_at).host !== location.host ? me.oidc_at : "";
}

function OidcCard({ me, reload }: { me: Me; reload: () => void }) {
  const t = useT();
  const linked = new Set(me.oidc_links ?? []);
  const at = bindElsewhere(me);
  const [moving, setMoving] = useState(false);
  const [unlinking, setUnlinking] = useState<{ id: string; name: string } | null>(null);
  return (
    <section className="glass" aria-labelledby="h-oidc">
      <div className="card-head"><Link2 className="card-ic" /><h2 id="h-oidc">{t("单点登录")}</h2></div>
      <div className="card-body col" style={{ gap: 12 }}>
        <p className="dim">{t("绑定后可以直接用这些账号登录。")}</p>
        <ul className="kv-list" role="list">
          {(me.providers ?? []).map((p) => (
            <li key={p.id}>
              <b className="grow ellipsis">{p.name}</b>
              {linked.has(p.id) ? <>
                <span className="badge ok">{t("已绑定")}</span>
                <button className="btn sm" onClick={() => setUnlinking(p)}><Unlink />{t("解绑")}</button>
              </> : <>
                <span className="badge off">{t("未绑定")}</span>
                <button className="btn sm" onClick={async () => {
                  if (at) { setMoving(true); return; }
                  // 绑定后就能用那个账号登录，跳过去之前先确认最近验证过身份。
                  try { await api.ensureSudo(); location.href = api.oidcLinkURL(p.id, !!me.oidc_at); } catch (e) { if ((e as { code?: string }).code !== "aborted") toastErr(e); }
                }}><Link2 />{t("绑定")}</button>
              </>}
            </li>
          ))}
        </ul>
      </div>
      {moving && (
        <Modal title={t("换个地址再绑定")} onClose={() => setMoving(false)} foot={<>
          <button className="btn" onClick={() => setMoving(false)}>{t("取消")}</button>
          <a className="btn primary" href={at + "/@settings?s=security"}><ExternalLink />{t("去那里绑定")}</a>
        </>}>
          <p style={{ overflowWrap: "anywhere" }}>{t("验证完会回到 {at}，现在的地址不是它，在这里绑不成。请从那里打开本站，登录后在“设置 → 登录安全”里绑定。", { at })}</p>
        </Modal>
      )}
      {unlinking && (
        <Confirm title={t("解除绑定")} action={t("解绑")} danger onClose={() => setUnlinking(null)}
          onConfirm={async () => { await api.oidcUnlink(unlinking.id); toast(t("已解绑")); reload(); }}>
          <p>{t("解绑后不能再用 {name} 登录这个账号。", { name: unlinking.name })}</p>
        </Confirm>
      )}
    </section>
  );
}

/** 从浏览器标识里认出浏览器和系统，认不出时显示“未知设备”。 */
function describeUA(ua: string): { label: string; mobile: boolean } {
  const os = /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Android/.test(ua) ? "Android" : /Windows/.test(ua) ? "Windows"
    : /Mac OS X|Macintosh/.test(ua) ? "macOS" : /CrOS/.test(ua) ? "ChromeOS" : /Linux/.test(ua) ? "Linux" : "";
  const br = /Edg\//.test(ua) ? "Edge" : /OPR\//.test(ua) ? "Opera" : /Firefox\/|FxiOS/.test(ua) ? "Firefox" : /CriOS|Chrome\//.test(ua) ? "Chrome"
    : /Safari\//.test(ua) ? "Safari" : "";
  const label = [br, os].filter(Boolean).join(" · ");
  return { label: label || t("未知设备"), mobile: /iPhone|Android|Mobile/.test(ua) };
}

/** 登录设备：列出这个账号所有还有效的登录，可以单独退出某一台，或者一键退出其他所有设备。 */
function SessionsCard() {
  const t = useT();
  const [list, setList] = useState<SessionItem[] | null>(null);
  const [revoking, setRevoking] = useState<SessionItem | null>(null);
  const [others, setOthers] = useState(false);
  const load = useCallback(() => api.sessions().then(setList, toastErr), []);
  useEffect(() => { load(); }, [load]);
  const hasOthers = (list ?? []).some((s) => !s.current);
  return (
    <section className="glass" aria-labelledby="h-sess">
      <div className="card-head">
        <Laptop className="card-ic" /><h2 id="h-sess" className="grow">{t("登录设备")}</h2>
        <button className="btn sm" disabled={!hasOthers} onClick={() => setOthers(true)}><LogOut />{t("退出其他设备")}</button>
      </div>
      <div className="card-body col" style={{ gap: 12 }}>
        <p className="dim">{t("这个账号现在在这些地方登录着。看到不认识的设备，退出它，并尽快修改密码。")}</p>
        {list === null ? <Empty /> : (
          <ul className="kv-list" role="list">
            {list.map((s) => {
              const d = describeUA(s.ua);
              return (
                <li key={s.id}>
                  {d.mobile ? <Smartphone className="dim" aria-hidden="true" /> : <Laptop className="dim" aria-hidden="true" />}
                  <div className="col grow" style={{ gap: 0, minWidth: 0 }}>
                    <span className="row" style={{ gap: 8 }}>
                      <b className="ellipsis" title={s.ua}>{d.label}</b>
                      {s.current && <span className="badge ok">{t("当前设备")}</span>}
                      {!s.persistent && <span className="badge plain">{t("关掉浏览器即退出")}</span>}
                    </span>
                    <span className="muted" style={{ fontSize: 12.5 }}>
                      {s.ip || t("未知地址")} · {t("登录于 {a} · 最近活动 {b}", { a: fmtUnix(s.created_at), b: fmtUnix(s.seen_at) })}
                    </span>
                  </div>
                  {!s.current && <button className="icon-btn sm" onClick={() => setRevoking(s)} aria-label={t("退出 {name}", { name: d.label })} title={t("退出")}><LogOut /></button>}
                </li>
              );
            })}
          </ul>
        )}
      </div>
      {revoking && (
        <Confirm title={t("退出这台设备")} action={t("退出")} danger onClose={() => setRevoking(null)}
          onConfirm={async () => { await api.revokeSession(revoking.id); toast(t("已退出")); load(); }}>
          <p>{t("“{name}”上的登录会立即失效，要重新登录才能再用。", { name: describeUA(revoking.ua).label })}</p>
        </Confirm>
      )}
      {others && (
        <Confirm title={t("退出其他设备")} action={t("全部退出")} danger onClose={() => setOthers(false)}
          onConfirm={async () => { const r = await api.revokeOtherSessions(); toast(t("已退出 {n} 台设备", { n: r.revoked })); load(); }}>
          <p>{t("除了现在这台，其他设备上的登录都会立即失效。")}</p>
        </Confirm>
      )}
    </section>
  );
}

function PrefsCard() {
  const t = useT();
  const theme = useTheme();
  const lang = langMode();
  return (
    <section className="glass" aria-labelledby="h-pref">
      <div className="card-head"><h2 id="h-pref">{t("语言和主题")}</h2></div>
      <div className="card-body form-grid">
        <div className="field">
          <label htmlFor="pref-lang">{t("语言")}</label>
          <Select id="pref-lang" className="select" value={lang} onChange={(e) => setLang(e.target.value as LangMode)}>
            <option value="system">{t("跟随浏览器")}</option>
            {languages.map((l) => <option key={l.code} value={l.code}>{l.label}</option>)}
          </Select>
        </div>
        <div className="field">
          <label htmlFor="pref-theme">{t("主题")}</label>
          <Select id="pref-theme" className="select" value={theme} onChange={(e) => setTheme(e.target.value as ThemeMode)}>
            <option value="system">{t("跟随系统")}</option>
            <option value="light">{t("浅色")}</option>
            <option value="dark">{t("深色")}</option>
          </Select>
        </div>
        <span className="hint full">{t("只保存在这个浏览器里。")}</span>
      </div>
    </section>
  );
}
