// 解锁：设了密码的目录、空闲锁定的加密库。文件页直接摆着，目录选择器里打开成对话框。
import { useEffect, useState } from "react";
import { Fingerprint, Lock, LockOpen } from "lucide-react";
import { api, type ApiError } from "../api";
import { useT } from "../i18n";
import { getAssertion, passkeySupported } from "../webauthn";
import { Empty } from "./ui";

export function UnlockForm({ path, onUnlocked }: { path: string; onUnlocked: () => void }) {
  const t = useT();
  const [pwd, setPwd] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const submit = async () => {
    setBusy(true); setErr("");
    try { await api.unlock(path, pwd); onUnlocked(); } catch (e) { setErr((e as Error).message); setPwd(""); } finally { setBusy(false); }
  };
  return (
    <div className="lb-empty">
      <Lock />
      <b>{t("这个目录需要密码")}</b>
      <form className="unlock-form" onSubmit={(e) => { e.preventDefault(); if (pwd) submit(); }}>
        <label htmlFor="dir-pwd" className="sr-only">{t("目录密码")}</label>
        <input id="dir-pwd" className="input" type="password" autoComplete="off" value={pwd} onChange={(e) => setPwd(e.target.value)} autoFocus placeholder={t("目录密码")} />
        <button className="btn primary" type="submit" disabled={busy || !pwd}><LockOpen />{t("解锁")}</button>
      </form>
      {err && <span role="alert" style={{ color: "var(--crit)" }}>{err}</span>}
    </div>
  );
}

/** 加密库空闲锁定后的解锁框：用登录密码解锁。 */
export function VaultUnlockForm({ path, onUnlocked }: { path: string; onUnlocked: () => void }) {
  const t = useT();
  // 当前用户能用哪些方式：加了 Passkey（并且浏览器支持）就能用 Passkey；绑定了动态码就输动态码，否则输登录密码。
  const [ways, setWays] = useState<{ totp: boolean; passkey: boolean } | null>(null);
  const [val, setVal] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  useEffect(() => {
    let live = true;
    api.me().then((m) => { if (live) setWays({ totp: m.totp, passkey: (m.passkeys ?? []).length > 0 && passkeySupported() }); })
      .catch(() => { if (live) setWays({ totp: false, passkey: false }); });
    return () => { live = false; };
  }, []);
  const code = !!ways?.totp;
  const run = async (f: () => Promise<unknown>) => {
    setBusy(true); setErr("");
    try { await f(); onUnlocked(); } catch (e) {
      if ((e as ApiError).code !== "aborted") setErr((e as Error).message);
      setVal("");
    } finally { setBusy(false); }
  };
  const submit = () => run(() => api.vaultUnlock(path, code ? { code: val } : { password: val }));
  const passkey = () => run(async () => {
    const b = await api.vaultPasskey();
    const credential = await getAssertion(b.options);
    await api.vaultUnlock(path, { ceremony: b.ceremony, credential });
  });
  if (!ways) return <Empty />; // 用哪种方式问到了再整块画：先画标题的话，按钮和输入框插进来时会把它往上顶
  return (
    <div className="lb-empty vault-lock">
      <Lock />
      <b>{t("加密库已锁定")}</b>
      <span>{t("这个加密库设了空闲自动锁定，验证身份后才能查看。")}</span>
      {ways.passkey && (
        <>
          <button type="button" className="btn primary vault-pk" onClick={passkey} disabled={busy}><Fingerprint />{t("用 Passkey 解锁")}</button>
          <span className="vault-or">{t("或者")}</span>
        </>
      )}
      <form className="unlock-form" onSubmit={(e) => { e.preventDefault(); if (val) submit(); }}>
        <input type="text" name="username" autoComplete="username" hidden readOnly />
        <label htmlFor="vault-pwd" className="sr-only">{code ? t("动态码") : t("登录密码")}</label>
        {code
          ? <input id="vault-pwd" key="code" className="input mono" autoFocus={!ways.passkey} inputMode="numeric" autoComplete="one-time-code" maxLength={8} value={val}
            onChange={(e) => setVal(e.target.value.replace(/\D/g, ""))} placeholder={t("验证器 App 里的 6 位动态码")} />
          : <input id="vault-pwd" key="pwd" className="input" type="password" autoComplete="current-password" value={val}
            onChange={(e) => setVal(e.target.value)} autoFocus={!ways.passkey} placeholder={t("登录密码")} />}
        <button className={"btn" + (ways.passkey ? "" : " primary")} type="submit" disabled={busy || !val}><LockOpen />{t("解锁")}</button>
      </form>
      {err && <span role="alert" style={{ color: "var(--crit)" }}>{err}</span>}
    </div>
  );
}
