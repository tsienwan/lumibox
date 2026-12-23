// 新建或修改分享：密码、有效期、访问次数、允许下载和预览。新建后显示链接。
import { useState } from "react";
import { api, shareLink, type Share, type ShareInput } from "../api";
import { useT } from "../i18n";
import { baseName } from "../paths";
import { LinkDone, useExpiryField, usePasswordField } from "./LinkFields";
import { Modal, SwitchRow, toastErr } from "./ui";

/** all：在“全部”里打开的，路径从整个网盘算起。 */
export function ShareDialog({ paths, share, all = false, onClose, onSaved }: { paths: string[]; share?: Share; all?: boolean; onClose: () => void; onSaved?: (s: Share) => void }) {
  const t = useT();
  const editing = !!share;
  const pwd = usePasswordField(editing, !!share?.has_password);
  const expiry = useExpiryField(share?.expires_at);
  const [maxAccess, setMaxAccess] = useState(String(share?.max_access ?? 0));
  const [allowDownload, setAllowDownload] = useState(share?.allow_download ?? true);
  const [allowPreview, setAllowPreview] = useState(share?.allow_preview ?? true);
  const [proxy, setProxy] = useState(share?.proxy ?? true);
  const [remark, setRemark] = useState(share?.remark ?? "");
  const [customId, setCustomId] = useState("");
  const [disabled, setDisabled] = useState(share?.disabled ?? false);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<{ share: Share; password: string } | null>(null);

  const submit = async () => {
    setBusy(true);
    const input: ShareInput = {
      paths: share?.paths ?? paths,
      password: pwd.value, expires_at: expiry.value(), max_access: Math.max(0, Number(maxAccess) || 0),
      allow_download: allowDownload, allow_preview: allowPreview, proxy, remark, disabled,
      ...(!editing && customId.trim() ? { id: customId.trim() } : {}),
    };
    try {
      const s = editing ? await api.updateShare(share!.id, input, all) : await api.createShare(input);
      onSaved?.(s);
      if (editing) onClose();
      else setDone({ share: s, password: pwd.value ?? "" });
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };

  if (done) {
    return <LinkDone title={t("分享已创建")} note={t("任何拿到链接的人都能访问，请只发给需要的人。")} link={shareLink(done.share.id)} name={baseName(done.share.paths[0]) || done.share.id} password={done.password} onClose={onClose} />;
  }

  const target = share?.paths ?? paths;
  return (
    <Modal wide title={editing ? t("修改分享") : t("分享")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || !pwd.ok || !expiry.ok} onClick={submit}>{editing ? t("保存") : t("创建链接")}</button>
    </>}>
      <p className="dim ellipsis" title={target.join("\n")}>{target.length === 1 ? target[0] : t("{n} 项：{first} 等", { n: target.length, first: target[0] })}</p>
      <div className="form-grid">
        {pwd.field}
        {expiry.field}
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
