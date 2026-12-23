import { useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";
import { ArrowLeft, Fingerprint, FolderOpen, KeyRound, LogIn, ShieldCheck, TriangleAlert, UserPlus } from "lucide-react";
import { api, type Boot } from "../api";
import { useT } from "../i18n";
import { LangButton, ThemeButton } from "../components/ui";
import { getAssertion, passkeySupported } from "../webauthn";

/** 分栏布局：左边是光晕和中性的欢迎语，右边是表单。没登录的人也看得到这一页，
 *  所以不显示程序的名字、标识和版本，只显示管理员设置的站点名。 */
function Split({ boot, setup, children }: { boot: Boot; setup?: boolean; children: ReactNode }) {
  const t = useT();
  return (
    <div className="auth-split">
      <aside className="auth-art" aria-hidden="true">
        <div className="auth-orb auth-o1" /><div className="auth-orb auth-o2" /><div className="auth-orb auth-o3" />
        <div className="auth-art-big">
          {setup ? (
            <h2>{t("第一次使用")}<br /><span>{t("先创建管理员")}</span></h2>
          ) : (
            <>
              <h2>{t("欢迎回来")}<br /><span>{t("请先验证身份")}</span></h2>
              <p>{boot.site.welcome || t("继续之前，需要确认是你本人。")}</p>
            </>
          )}
        </div>
      </aside>
      <main className="auth-pane">
        <div className="auth-corner"><ThemeButton /></div>
        <div className="auth-card">{children}</div>
        <div className="auth-foot"><LangButton align="center down" named /></div>
      </main>
    </div>
  );
}

function ErrorNote({ text }: { text: string }) {
  return text ? <div className="note crit" role="alert"><TriangleAlert /><span>{text}</span></div> : null;
}

/** 登录后要回到的地址：只接受站内路径。 */
export function redirectTarget(): string {
  const r = new URLSearchParams(location.search).get("redirect") ?? "/";
  return r.startsWith("/") && !r.startsWith("//") ? r : "/";
}

/** 单点登录或绑定失败时服务器带回来的原因：中文句子直接翻译，代码换成说明。 */
export function loginErrorText(code: string, t: (s: string, v?: Record<string, string | number>) => string): string {
  if (/\p{Script=Han}/u.test(code)) return t(code);
  const known: Record<string, string> = {
    state: t("单点登录已过期，请重新开始"),
    expired: t("单点登录已过期，请重新开始"),
    not_bound: t("这个账号还没有绑定。请先用密码登录，在个人设置里绑定，或者请管理员打开自动注册。"),
    taken: t("这个身份已经绑定了别的账号。要绑到这个账号，先用原来的账号登录并解绑。"),
    other_address: t("在现在这个地址上绑不成单点登录，请从对外地址打开本站再绑定。"),
    disabled: t("这个账号已被停用"),
    denied: t("身份提供方拒绝了这次登录"),
  };
  return known[code] ?? t("单点登录没有成功（{code}）", { code });
}

export function Login({ boot, onDone }: { boot: Boot; onDone: () => void }) {
  const t = useT();
  const nav = useNavigate();
  const [name, setName] = useState("");
  const [pwd, setPwd] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState(() => {
    const code = new URLSearchParams(location.search).get("login_error");
    return code ? loginErrorText(code, t) : "";
  });
  // 第二步：绑定了动态码的账号，密码对了之后再输入动态码或恢复码。
  const [ticket, setTicket] = useState("");
  const [code, setCode] = useState("");
  const [recovery, setRecovery] = useState(false);
  // 保持登录：不勾时关掉浏览器就退出。记住上次的选择（只是个偏好，不是凭据）。
  const [remember, setRemember] = useState(() => localStorage.getItem("lb-remember") === "1");
  const pickRemember = (v: boolean) => { setRemember(v); localStorage.setItem("lb-remember", v ? "1" : "0"); };

  const submit = async () => {
    setBusy(true); setErr("");
    try {
      const r = await api.login(name, pwd, remember);
      if (r.ticket && !r.user) { setTicket(r.ticket); setCode(""); setRecovery(false); }
      else onDone();
    } catch (e) { setErr((e as Error).message); setPwd(""); } finally { setBusy(false); }
  };
  const submit2 = async () => {
    setBusy(true); setErr("");
    try { await api.login2fa(ticket, code.trim()); onDone(); } catch (e) { setErr((e as Error).message); setCode(""); } finally { setBusy(false); }
  };
  const passkey = async () => {
    setBusy(true); setErr("");
    try {
      const b = await api.passkeyBegin();
      const cred = await getAssertion(b.options);
      await api.passkeyFinish(b.ceremony, cred, remember);
      onDone();
    } catch (e) { if ((e as { code?: string }).code !== "aborted") setErr((e as Error).message); } finally { setBusy(false); }
  };

  if (ticket) {
    const codeOk = recovery ? code.trim().length >= 6 : /^\d{6}$/.test(code);
    return (
      <Split boot={boot}>
        <div className="col" style={{ gap: 6 }}>
          <h1>{t("两步验证")}</h1>
          <p className="dim">{recovery ? t("输入一个还没用过的恢复码。每个恢复码只能用一次。") : t("打开身份验证器，输入它显示的 6 位动态码。")}</p>
        </div>
        <form className="col" style={{ gap: 14 }} onSubmit={(e) => { e.preventDefault(); if (codeOk) submit2(); }}>
          <div className="field">
            <label htmlFor="code">{recovery ? t("恢复码") : t("动态码")}</label>
            {recovery ? (
              <input id="code" key="rec" className="input mono" autoComplete="off" spellCheck={false} value={code} onChange={(e) => setCode(e.target.value)} autoFocus />
            ) : (
              <input id="code" key="otp" className="input mono otp-input" inputMode="numeric" autoComplete="one-time-code" maxLength={6} pattern="\d{6}"
                value={code} onChange={(e) => { const v = e.target.value.replace(/\D/g, "").slice(0, 6); setCode(v); }} autoFocus placeholder="000000" />
            )}
          </div>
          <button className="btn primary lg block" type="submit" disabled={busy || !codeOk}><ShieldCheck />{t("验证")}</button>
        </form>
        <div className="row" style={{ justifyContent: "space-between" }}>
          <button className="btn ghost sm" onClick={() => { setTicket(""); setPwd(""); setErr(""); }}><ArrowLeft />{t("返回")}</button>
          <button className="btn ghost sm" onClick={() => { setRecovery(!recovery); setCode(""); }}>{recovery ? t("使用动态码") : t("使用恢复码")}</button>
        </div>
        <ErrorNote text={err} />
      </Split>
    );
  }

  const showPasskey = boot.passkey && passkeySupported();
  const oidc = boot.oidc ?? [];
  return (
    <Split boot={boot}>
      <div className="col" style={{ gap: 6 }}>
        <h1>{boot.site.title ? t("登录到 {site}", { site: boot.site.title }) : t("登录")}</h1>
        <p className="dim">{t("用你的账号继续")}</p>
      </div>
      <form className="col" style={{ gap: 14 }} onSubmit={(e) => { e.preventDefault(); submit(); }}>
        <div className="field">
          <label htmlFor="name">{t("用户名")}</label>
          <input id="name" className="input" autoComplete="username webauthn" value={name} onChange={(e) => setName(e.target.value)} autoFocus />
        </div>
        <div className="field">
          <label htmlFor="pwd">{t("密码")}</label>
          <input id="pwd" className="input" type="password" autoComplete="current-password" value={pwd} onChange={(e) => setPwd(e.target.value)} />
        </div>
        <label className="check remember">
          <input type="checkbox" checked={remember} onChange={(e) => pickRemember(e.target.checked)} aria-describedby="remember-hint" />
          <span className="col" style={{ gap: 0 }}>
            <span>{t("保持登录")}</span>
            <span id="remember-hint" className="muted">{t("公用电脑上不要勾选；不勾时关掉浏览器就退出。")}</span>
          </span>
        </label>
        <button className="btn primary lg block" type="submit" disabled={busy || !name.trim() || !pwd}><KeyRound />{t("登录")}</button>
      </form>
      {(showPasskey || oidc.length > 0) && (
        <>
          <div className="auth-or" role="separator"><span>{t("或者")}</span></div>
          <div className="col" style={{ gap: 10 }}>
            {showPasskey && <button className="btn lg block" onClick={passkey} disabled={busy}><Fingerprint />{t("用 Passkey 登录")}</button>}
            {oidc.map((p) => (
              <button key={p.id} className="btn lg block" disabled={busy}
                onClick={() => { location.href = api.oidcStart(p.id, redirectTarget(), remember); }}><LogIn />{t("用 {name} 登录", { name: p.name })}</button>
            ))}
          </div>
        </>
      )}
      {boot.guest && <button className="btn ghost sm" style={{ alignSelf: "center" }} onClick={() => nav(redirectTarget())}><FolderOpen />{t("不登录，直接浏览")}</button>}
      <ErrorNote text={err} />
    </Split>
  );
}

export function Setup({ boot, onDone }: { boot: Boot; onDone: () => void }) {
  const t = useT();
  const [token, setToken] = useState("");
  const [name, setName] = useState("admin");
  const [pwd, setPwd] = useState("");
  const [pwd2, setPwd2] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const mismatch = pwd2 !== "" && pwd !== pwd2;
  // 整行“初始化令牌：xxx”粘进来也行，只取最后一段。
  const tok = token.trim().split(/[\s：:]+/).pop() ?? "";
  const submit = async () => {
    setBusy(true); setErr("");
    try { await api.setup(tok, name, pwd); onDone(); } catch (e) { setErr((e as Error).message); } finally { setBusy(false); }
  };
  return (
    <Split boot={boot} setup>
      <div className="col" style={{ gap: 6 }}>
        <h1>{t("创建管理员")}</h1>
        <p className="dim">{t("这是第一次启动。设置一个管理员账号，之后用它登录。")}</p>
      </div>
      <form className="col" style={{ gap: 14 }} onSubmit={(e) => { e.preventDefault(); submit(); }}>
        <div className="field">
          <label htmlFor="setup-token">{t("初始化令牌")}</label>
          <input id="setup-token" className="input mono" autoComplete="off" spellCheck={false} value={token} onChange={(e) => setToken(e.target.value)} autoFocus />
        </div>
        <div className="field">
          <label htmlFor="name">{t("用户名")}</label>
          <input id="name" className="input" autoComplete="username" value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <div className="field">
          <label htmlFor="pwd">{t("密码")}</label>
          <input id="pwd" className="input" type="password" autoComplete="new-password" value={pwd} onChange={(e) => setPwd(e.target.value)} />
          <span className="hint">{t("至少 8 个字符")}</span>
        </div>
        <div className="field">
          <label htmlFor="pwd2">{t("再输一次密码")}</label>
          <input id="pwd2" className="input" type="password" autoComplete="new-password" value={pwd2} onChange={(e) => setPwd2(e.target.value)} />
          {mismatch && <span className="hint" style={{ color: "var(--crit)" }}>{t("两次输入的密码不一样")}</span>}
        </div>
        <button className="btn primary lg block" type="submit" disabled={busy || !tok || !name.trim() || pwd.length < 8 || pwd !== pwd2}><UserPlus />{t("创建并登录")}</button>
      </form>
      <ErrorNote text={err} />
    </Split>
  );
}
