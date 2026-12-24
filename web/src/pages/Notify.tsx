// 设置 → 站点 → 通知：几种渠道各设各的，下面选哪些事要通知。凭据不回显，留空表示不改。
import { useEffect, useState, type ReactNode } from "react";
import { Mail, MessagesSquare, Pencil, Send, Trash2, Webhook } from "lucide-react";
import { api, type NotifyChannel, type NotifyConfig } from "../api";
import { useT } from "../i18n";
import { thisDeviceSoon } from "../push";
import { Card, SaveBtn } from "../components/SettingsCard";
import { Select } from "../components/Select";
import { DevicesCard } from "./Devices";
import { Confirm, Empty, Modal, Pills, SwitchRow, fmtUnix, toast, toastErr } from "../components/ui";

type T = (s: string, vars?: Record<string, string | number>) => string;

interface FieldDef { name: string; label: string; secret?: boolean; required?: boolean; hint?: string; full?: boolean; placeholder?: string; number?: boolean }
interface ChannelDef { name: string; icon: ReactNode; about: string; fields: FieldDef[] }

const channels = (t: T): Record<string, ChannelDef> => ({
  webhook: { name: "Webhook", icon: <Webhook />, about: t("把通知用 JSON 发到你自己的地址"), fields: [
    { name: "url", label: t("地址"), secret: true, required: true, full: true, placeholder: "https://hooks.example.com/…" },
    { name: "auth", label: t("Authorization 请求头"), secret: true, full: true, hint: t("对方要验证身份时才填，例如 Bearer 加令牌。换地址时要一起重新填。") },
  ] },
  telegram: { name: "Telegram", icon: <Send />, about: t("由你的 Telegram 机器人发给你"), fields: [
    { name: "token", label: "Bot Token", secret: true, required: true, full: true, hint: t("找 @BotFather 新建机器人时拿到的那一串。") },
    { name: "chat_id", label: "Chat ID", required: true, full: true, hint: t("发给谁：你自己的数字 ID，或者群组、频道的 ID。要先给机器人发过一条消息。") },
  ] },
  feishu: { name: t("飞书"), icon: <MessagesSquare />, about: t("发到飞书群里的自定义机器人"), fields: [
    { name: "url", label: t("机器人的 Webhook 地址"), secret: true, required: true, full: true, placeholder: "https://open.feishu.cn/open-apis/bot/v2/hook/…" },
    { name: "secret", label: t("签名密钥"), secret: true, full: true, hint: t("机器人的安全设置里开了“签名校验”才填。换地址时要一起重新填。") },
  ] },
  email: { name: t("邮件"), icon: <Mail />, about: t("用你自己的邮箱账号发出去"), fields: [
    { name: "host", label: t("SMTP 服务器"), required: true, placeholder: "smtp.example.com" },
    { name: "port", label: t("端口"), required: true, number: true },
    { name: "security", label: t("加密") },
    { name: "user", label: t("用户名") },
    { name: "password", label: t("密码或授权码"), secret: true, full: true, hint: t("很多邮箱要单独生成一个授权码，不能用登录密码。") },
    { name: "from", label: t("发件人"), required: true, placeholder: "lumibox@example.com" },
    { name: "to", label: t("收件人"), required: true, placeholder: "me@example.com", hint: t("多个用逗号隔开。") },
  ] },
});

const events = (t: T): Record<string, { label: string; hint?: string }> => ({
  storage: { label: t("存储连不上和恢复"), hint: t("每 10 分钟看一次各个存储的根目录，连着两次不行才通知。") },
  task: { label: t("任务失败"), hint: t("复制、移动、解压、离线下载这些后台任务没有做成。") },
  offline: { label: t("离线下载完成") },
  receive: { label: t("有人用链接传来了文件"), hint: t("接连传来的合成一条，一分钟没有新的就发。") },
  login: { label: t("有人连着猜密码"), hint: t("同一个地址连着 5 次没有通过验证。") },
  traffic: { label: t("本月流量快用完了"), hint: t("在“流量和限速”里填了每月额度才会有，到提醒线和用完时各一次。") },
});

const empty: Record<string, Record<string, string>> = { email: { port: "465", security: "tls" } };

export function NotifySection() {
  const t = useT();
  const [cfg, setCfg] = useState<NotifyConfig | null>(null);
  const [draft, setDraft] = useState<{ lang: string; off: string[] }>({ lang: "zh-CN", off: [] });
  const [busy, setBusy] = useState(false);
  const [edit, setEdit] = useState("");
  const put = (c: NotifyConfig) => { setCfg(c); setDraft({ lang: c.lang, off: c.off }); };
  const [here, setHere] = useState("");
  useEffect(() => { Promise.all([api.notifyConfig(), thisDeviceSoon()]).then(([c, h]) => { setHere(h); put(c); }, toastErr); }, []);
  if (!cfg) return <section className="glass"><Empty /></section>;
  const defs = channels(t), evs = events(t);
  const save = async () => {
    setBusy(true);
    try { put(await api.setNotify(draft)); toast(t("已保存")); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  // 开关只改这一个渠道，别处没保存的改动不动。
  const toggle = async (name: string, enabled: boolean) => {
    setBusy(true);
    try { setCfg(await api.saveNotifyChannel(name, { enabled, config: cfg.channels[name].config })); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const status = (name: string, c: NotifyChannel) => {
    if (!c.saved) return defs[name].about;
    if (c.enabled && c.last?.error) return t("{time} 没有发出去：{err}", { time: fmtUnix(c.last.at), err: t(c.last.error) });
    const to = c.host || c.config.to || c.config.chat_id;
    const sent = c.enabled && c.last ? t("上次发送 {time}", { time: fmtUnix(c.last.at) }) : "";
    return [c.enabled ? "" : t("已关闭"), t("发到 {to}", { to }), sent].filter(Boolean).join(" · ");
  };
  return (
    <>
      <DevicesCard cfg={cfg} first={here} onChange={setCfg} />
      <section className="glass" aria-label={t("通知渠道")}>
        <div className="card-head"><h2>{t("通知渠道")}</h2></div>
        <ul className="rows" role="list">
          {Object.entries(defs).map(([name, d]) => {
            const c = cfg.channels[name];
            return (
              <li key={name} className="rows-item channel">
                <span className={"rows-ic line" + (c.enabled && c.last?.error ? " crit" : "")} aria-hidden="true">{d.icon}</span>
                <div className="rows-main"><b>{d.name}</b><span className="muted">{status(name, c)}</span></div>
                <div className="rows-acts">
                  {c.saved ? <>
                    <button className="icon-btn sm" onClick={() => setEdit(name)} aria-label={t("修改 {name}", { name: d.name })} title={t("修改")}><Pencil /></button>
                    <input type="checkbox" className="switch" checked={c.enabled} disabled={busy} onChange={(e) => toggle(name, e.target.checked)} aria-label={t("启用 {name}", { name: d.name })} />
                  </> : <button className="btn sm" onClick={() => setEdit(name)}>{t("设置")}</button>}
                </div>
              </li>
            );
          })}
        </ul>
      </section>
      <Card title={t("通知内容")} foot={<SaveBtn busy={busy} onClick={save} />}>
        {cfg.events.map((k) => evs[k] && (
          <SwitchRow key={k} checked={!draft.off.includes(k)} label={evs[k].label} hint={evs[k].hint}
            onChange={(on) => setDraft({ ...draft, off: on ? draft.off.filter((x) => x !== k) : [...draft.off, k] })} />
        ))}
        <div className="field">
          <span className="label">{t("通知用的语言")}</span>
          <Pills value={draft.lang} options={[{ v: "zh-CN", label: "简体中文" }, { v: "en", label: "English" }]} onChange={(lang) => setDraft({ ...draft, lang })} label={t("通知用的语言")} />
        </div>
      </Card>
      {edit && <ChannelDialog key={edit} name={edit} def={defs[edit]} ch={cfg.channels[edit]} onClose={() => setEdit("")} onSaved={setCfg} />}
    </>
  );
}

function ChannelDialog({ name, def, ch, onClose, onSaved }: { name: string; def: ChannelDef; ch: NotifyChannel; onClose: () => void; onSaved: (c: NotifyConfig) => void }) {
  const t = useT();
  const [v, setV] = useState<Record<string, string>>(() => Object.fromEntries(def.fields.map((f) => [f.name, f.secret ? "" : ch.config[f.name] || empty[name]?.[f.name] || ""])));
  const [busy, setBusy] = useState<"" | "test" | "save">("");
  const [removing, setRemoving] = useState(false);
  // 换了接收的地方，存着的凭据就不能接着用，要重新填。
  const moved = name === "email" ? v.host.trim() !== ch.config.host || !v.user.trim() : !!v.url?.trim();
  const kept = (f: FieldDef) => !!f.secret && ch.secrets_set.includes(f.name) && (!moved || f.name === "url");
  const needs = (f: FieldDef) => f.required || (f.name === "password" && !!v.user?.trim());
  const bad = def.fields.some((f) => needs(f) && !v[f.name].trim() && !kept(f));
  const run = async (kind: "test" | "save") => {
    setBusy(kind);
    try {
      if (kind === "test") { await api.testNotifyChannel(name, { enabled: true, config: v }); toast(t("已发送，去看看收到没有")); }
      else { onSaved(await api.saveNotifyChannel(name, { enabled: !ch.saved || ch.enabled, config: v })); toast(t("已保存")); onClose(); return; }
    } catch (e) { toastErr(e); }
    setBusy("");
  };
  if (removing) {
    return <Confirm title={t("移除 {name}", { name: def.name })} action={t("移除")} danger onClose={() => setRemoving(false)}
      onConfirm={async () => { onSaved(await api.removeNotifyChannel(name)); toast(t("已移除")); onClose(); }}><p>{t("存着的凭据会一起删掉，以后要用得重新填。")}</p></Confirm>;
  }
  return (
    <Modal title={def.name} onClose={onClose} foot={<>
      {ch.saved && <button className="btn danger" disabled={!!busy} onClick={() => setRemoving(true)}><Trash2 />{t("移除")}</button>}
      <span className="grow" />
      <button className="btn" disabled={!!busy || bad} onClick={() => run("test")}>{busy === "test" ? t("正在发送…") : t("发送测试")}</button>
      <button className="btn primary" disabled={!!busy || bad} onClick={() => run("save")}>{t("保存")}</button>
    </>}>
      <form className="form-grid" onSubmit={(e) => { e.preventDefault(); if (!bad && !busy) run("save"); }}>
        {def.fields.map((f) => {
          const id = "nt-" + f.name;
          if (f.name === "password" && !v.user.trim()) return null; // 不登录就不用密码
          return (
            <div key={f.name} className={"field" + (f.full ? " full" : "")}>
              <label htmlFor={id}>{f.label}{needs(f) && <span className="req">*</span>}</label>
              {f.name === "security" ? (
                <Select id={id} value={v.security} onChange={(e) => setV({ ...v, security: e.target.value, port: { tls: "465", starttls: "587", none: "25" }[e.target.value] ?? v.port })}>
                  <option value="tls">TLS</option><option value="starttls">STARTTLS</option><option value="none">{t("不加密")}</option>
                </Select>
              ) : (
                <input id={id} className={"input" + (f.secret ? " mono" : "")} type={f.secret ? "password" : f.number ? "number" : "text"} autoComplete={f.secret ? "new-password" : "off"} spellCheck={false}
                  placeholder={kept(f) ? t("已保存，留空不改") : f.placeholder} value={v[f.name]} onChange={(e) => setV({ ...v, [f.name]: e.target.value })} />
              )}
              {f.hint && <span className="hint">{f.hint}</span>}
            </div>
          );
        })}
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}
