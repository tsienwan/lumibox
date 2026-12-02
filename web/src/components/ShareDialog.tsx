// 新建或修改分享：密码、有效期、访问次数、允许下载和预览。新建后显示链接。
import { useState } from "react";
import { CircleCheck, Dices, Link2 } from "lucide-react";
import { api, shareLink, type Share, type ShareInput } from "../api";
import { useT } from "../i18n";
import { CopyField, Modal, Pills, SwitchRow, copyText, toastErr } from "./ui";

type Expiry = "never" | "1" | "7" | "30" | "custom";

function randomPassword(): string {
  const chars = "abcdefghjkmnpqrstuvwxyz23456789";
  const buf = new Uint32Array(6);
  crypto.getRandomValues(buf);
  return [...buf].map((x) => chars[x % chars.length]).join("");
}

/** datetime-local 输入框要的本地时间格式。 */
function toLocalInput(sec: number): string {
  const d = new Date(sec * 1000);
  const p = (x: number) => String(x).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

export function ShareDialog({ paths, share, onClose, onSaved }: { paths: string[]; share?: Share; onClose: () => void; onSaved?: (s: Share) => void }) {
  const t = useT();
  const editing = !!share;
  // 修改时密码默认不动；新建时默认不设。
  const [pwdMode, setPwdMode] = useState<"keep" | "none" | "set">(editing ? "keep" : "none");
  const [pwd, setPwd] = useState("");
  const [expiry, setExpiry] = useState<Expiry>(share ? (share.expires_at ? "custom" : "never") : "7");
  const [custom, setCustom] = useState(() => toLocalInput(share?.expires_at || Math.floor(Date.now() / 1000) + 7 * 86400));
  const [maxAccess, setMaxAccess] = useState(String(share?.max_access ?? 0));
  const [allowDownload, setAllowDownload] = useState(share?.allow_download ?? true);
  const [allowPreview, setAllowPreview] = useState(share?.allow_preview ?? true);
  const [proxy, setProxy] = useState(share?.proxy ?? true);
  const [remark, setRemark] = useState(share?.remark ?? "");
  const [customId, setCustomId] = useState("");
  const [disabled, setDisabled] = useState(share?.disabled ?? false);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<{ share: Share; password: string } | null>(null);

  const expiresAt = (): number => {
    if (expiry === "never") return 0;
    if (expiry === "custom") { const ms = new Date(custom).getTime(); return isNaN(ms) ? 0 : Math.floor(ms / 1000); }
    return Math.floor(Date.now() / 1000) + Number(expiry) * 86400;
  };
  const badCustom = expiry === "custom" && (isNaN(new Date(custom).getTime()) || new Date(custom).getTime() < Date.now());

  const submit = async () => {
    setBusy(true);
    const input: ShareInput = {
      paths: share?.paths ?? paths,
      password: pwdMode === "set" ? pwd : pwdMode === "none" ? (editing && share?.has_password ? "" : null) : null,
      expires_at: expiresAt(), max_access: Math.max(0, Number(maxAccess) || 0),
      allow_download: allowDownload, allow_preview: allowPreview, proxy, remark, disabled,
      ...(!editing && customId.trim() ? { id: customId.trim() } : {}),
    };
    try {
      const s = editing ? await api.updateShare(share!.id, input) : await api.createShare(input);
      onSaved?.(s);
      if (editing) onClose();
      else setDone({ share: s, password: pwdMode === "set" ? pwd : "" });
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };

  if (done) {
    const link = shareLink(done.share.id);
    const both = done.password ? t("链接：{link}", { link }) + "\n" + t("密码：{pwd}", { pwd: done.password }) : link;
    return (
      <Modal title={t("分享已创建")} onClose={onClose} foot={<>
        <button className="btn" onClick={() => copyText(both)}><Link2 />{done.password ? t("复制链接和密码") : t("复制链接")}</button>
        <button className="btn primary" onClick={onClose}>{t("完成")}</button>
      </>}>
        <div className="note ok"><CircleCheck /><span>{t("任何拿到链接的人都能访问，请只发给需要的人。")}</span></div>
        <div className="field"><span className="label">{t("链接")}</span><CopyField value={link} label={t("链接")} /></div>
        {done.password && <div className="field"><span className="label">{t("密码")}</span><CopyField value={done.password} label={t("密码")} /></div>}
      </Modal>
    );
  }

  const target = share?.paths ?? paths;
  return (
    <Modal wide title={editing ? t("修改分享") : t("分享")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || badCustom || (pwdMode === "set" && !pwd)} onClick={submit}>{editing ? t("保存") : t("创建链接")}</button>
    </>}>
      <p className="dim ellipsis" title={target.join("\n")}>{target.length === 1 ? target[0] : t("{n} 项：{first} 等", { n: target.length, first: target[0] })}</p>
      <div className="form-grid">
        <div className="field full">
          <span className="label">{t("访问密码")}</span>
          <Pills label={t("访问密码")} value={pwdMode} onChange={setPwdMode} options={[
            ...(editing ? [{ v: "keep" as const, label: share?.has_password ? t("不修改") : t("保持无密码") }] : []),
            { v: "none" as const, label: t("不设密码") },
            { v: "set" as const, label: editing && share?.has_password ? t("设新密码") : t("设置密码") },
          ]} />
          {pwdMode === "set" && (
            <div className="copy-field">
              <input className="input mono" value={pwd} onChange={(e) => setPwd(e.target.value)} aria-label={t("密码")} autoComplete="off" spellCheck={false} />
              <button type="button" className="icon-btn" onClick={() => setPwd(randomPassword())} aria-label={t("随机生成")} title={t("随机生成")}><Dices /></button>
            </div>
          )}
        </div>
        <div className="field full">
          <span className="label">{t("有效期")}</span>
          <Pills label={t("有效期")} value={expiry} onChange={setExpiry} options={[
            { v: "never", label: t("不限") }, { v: "1", label: t("1 天") }, { v: "7", label: t("7 天") }, { v: "30", label: t("30 天") }, { v: "custom", label: t("自定义") },
          ]} />
          {expiry === "custom" && <input className="input" type="datetime-local" value={custom} onChange={(e) => setCustom(e.target.value)} aria-label={t("到期时间")} />}
          {badCustom && <span className="hint" style={{ color: "var(--crit)" }}>{t("到期时间要晚于现在")}</span>}
        </div>
        <div className="field">
          <label htmlFor="sh-max">{t("访问次数上限")}</label>
          <input id="sh-max" className="input" type="number" min={0} value={maxAccess} onChange={(e) => setMaxAccess(e.target.value)} />
          <span className="hint">{t("0 表示不限")}{share ? " · " + t("已访问 {n} 次", { n: share.accessed }) : ""}</span>
        </div>
        <div className="field">
          <label htmlFor="sh-rk">{t("备注")}</label>
          <input id="sh-rk" className="input" value={remark} onChange={(e) => setRemark(e.target.value)} maxLength={200} />
        </div>
        {!editing && (
          <div className="field full">
            <label htmlFor="sh-id">{t("自定义编号（可选）")}</label>
            <input id="sh-id" className="input mono" value={customId} onChange={(e) => setCustomId(e.target.value)} spellCheck={false} placeholder={t("留空时随机生成")} />
          </div>
        )}
        <div className="full col" style={{ gap: 12 }}>
          <SwitchRow checked={allowPreview} onChange={setAllowPreview} label={t("允许在线预览")} />
          <SwitchRow checked={allowDownload} onChange={setAllowDownload} label={t("允许下载")} />
          <SwitchRow checked={proxy} onChange={setProxy} label={t("下载走服务器代理")} hint={t("不把网盘的直链暴露给访问者")} />
          {editing && <SwitchRow checked={!disabled} onChange={(v) => setDisabled(!v)} label={t("启用")} />}
        </div>
      </div>
    </Modal>
  );
}
