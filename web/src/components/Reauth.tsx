// 再验证身份的弹框：敏感操作（加 Passkey、开应用密码、管理员改设置等）在最近没验证过身份时弹出，
// 验证通过后由 api.ts 把原来的请求再发一次。方式和加密库解锁一样：有 Passkey 可以用 Passkey；
// 绑定了动态码就输动态码，否则输登录密码。
import { useEffect, useState } from "react";
import { Fingerprint, ShieldCheck } from "lucide-react";
import { api, setReauthHandler, type ApiError } from "../api";
import { useT } from "../i18n";
import { getAssertion, passkeySupported } from "../webauthn";
import { Modal } from "./ui";

export function ReauthHost() {
  const [pending, setPending] = useState<((ok: boolean) => void) | null>(null);
  useEffect(() => {
    setReauthHandler(() => new Promise<boolean>((resolve) => setPending(() => resolve)));
    return () => setReauthHandler(null);
  }, []);
  if (!pending) return null;
  const done = (ok: boolean) => { setPending(null); pending(ok); };
  return <ReauthDialog onDone={done} />;
}

function ReauthDialog({ onDone }: { onDone: (ok: boolean) => void }) {
  const t = useT();
  const [ways, setWays] = useState<{ totp: boolean; passkey: boolean } | null>(null);
  const [val, setVal] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  // 先问清楚用哪种方式再弹出来：弹框是居中的，按钮和输入框后插进来会上下撑开。问得慢（超过一秒）就先弹出来，免得点了没反应。
  const [slow, setSlow] = useState(false);
  useEffect(() => { const id = window.setTimeout(() => setSlow(true), 1000); return () => window.clearTimeout(id); }, []);
  useEffect(() => {
    let live = true;
    api.me().then((m) => { if (live) setWays({ totp: m.totp, passkey: (m.passkeys ?? []).length > 0 && passkeySupported() }); })
      .catch(() => { if (live) setWays({ totp: false, passkey: false }); });
    return () => { live = false; };
  }, []);
  const code = !!ways?.totp;
  const run = async (f: () => Promise<unknown>) => {
    setBusy(true); setErr("");
    try { await f(); onDone(true); } catch (e) {
      if ((e as ApiError).code !== "aborted") setErr((e as Error).message);
      setVal("");
    } finally { setBusy(false); }
  };
  const submit = () => run(() => api.reauth(code ? { code: val } : { password: val }));
  const passkey = () => run(async () => {
    const b = await api.reauthPasskey();
    const credential = await getAssertion(b.options);
    await api.reauth({ ceremony: b.ceremony, credential });
  });
  if (!ways && !slow) return null;
  return (
    <Modal title={t("验证身份")} onClose={() => onDone(false)} foot={ways && <>
      <button className="btn" type="button" onClick={() => onDone(false)}>{t("取消")}</button>
      <button className={"btn" + (ways.passkey ? "" : " primary")} type="submit" form="reauth-form" disabled={busy || !val}><ShieldCheck />{t("验证")}</button>
    </>}>
      <p className="dim">{t("这个操作比较敏感，请先确认是你本人。验证后 10 分钟内再做这类操作不用重复验证。")}</p>
      {ways?.passkey && (
        <>
          <button type="button" className="btn primary block" onClick={passkey} disabled={busy}><Fingerprint />{t("用 Passkey 验证")}</button>
          <div className="auth-or" role="separator"><span>{t("或者")}</span></div>
        </>
      )}
      {ways && (
        <form id="reauth-form" className="field" onSubmit={(e) => { e.preventDefault(); if (val) submit(); }}>
          <input type="text" name="username" autoComplete="username" hidden readOnly />
          <label htmlFor="reauth-val">{code ? t("动态码") : t("登录密码")}</label>
          {code
            ? <input id="reauth-val" key="code" className="input mono" autoFocus={!ways.passkey} inputMode="numeric" autoComplete="one-time-code" maxLength={8} value={val}
              onChange={(e) => setVal(e.target.value.replace(/\D/g, ""))} placeholder={t("验证器 App 里的 6 位动态码")} />
            : <input id="reauth-val" key="pwd" className="input" type="password" autoComplete="current-password" value={val}
              onChange={(e) => setVal(e.target.value)} autoFocus={!ways.passkey} />}
        </form>
      )}
      {err && <span role="alert" style={{ color: "var(--crit)" }}>{err}</span>}
    </Modal>
  );
}
