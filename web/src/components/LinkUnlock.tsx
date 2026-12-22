// 链接设了密码时的解锁卡片，分享页和收文件页共用。
import { useState } from "react";
import { CircleAlert, Lock, LockOpen } from "lucide-react";
import { useT } from "../i18n";

export function LinkUnlock({ title, hint, action, unlock, onDone }: { title: string; hint: string; action: string; unlock: (pwd: string) => Promise<unknown>; onDone: () => void }) {
  const t = useT();
  const [pwd, setPwd] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const submit = async () => {
    setBusy(true); setErr("");
    try { await unlock(pwd); onDone(); } catch (e) { setErr((e as Error).message); setPwd(""); } finally { setBusy(false); }
  };
  return (
    <section className="glass share-card share-lock">
      <span className="lock-ic" aria-hidden="true"><Lock /></span>
      <h1>{title || t("需要密码")}</h1>
      <p className="dim">{hint}</p>
      <form className="col" style={{ gap: 12, width: "100%" }} onSubmit={(e) => { e.preventDefault(); if (pwd) submit(); }}>
        <label htmlFor="sh-pwd" className="sr-only">{t("密码")}</label>
        <input id="sh-pwd" className="input" type="password" autoComplete="off" value={pwd} onChange={(e) => setPwd(e.target.value)} placeholder={t("密码")} autoFocus />
        <button className="btn primary lg block" type="submit" disabled={busy || !pwd}><LockOpen />{action}</button>
      </form>
      {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
    </section>
  );
}
