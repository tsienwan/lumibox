// 分享和收文件链接共用的两项设置：密码、有效期；和建好之后显示链接的弹窗。
import { useState, type ReactNode } from "react";
import { CircleCheck, Dices, Link2, QrCode } from "lucide-react";
import { useT } from "../i18n";
import { QRDialog } from "./QR";
import { CopyField, Modal, Pills, copyText } from "./ui";

function randomPassword(): string {
  const chars = "abcdefghjkmnpqrstuvwxyz23456789";
  const buf = new Uint32Array(6);
  crypto.getRandomValues(buf);
  return [...buf].map((x) => chars[x % chars.length]).join("");
}

/** 密码：新建时默认不设，修改时默认不动。value 按接口的约定：null 不改，空字符串去掉。 */
export function usePasswordField(editing: boolean, has: boolean): { value: string | null; ok: boolean; field: ReactNode } {
  const t = useT();
  const [mode, setMode] = useState<"keep" | "none" | "set">(editing ? "keep" : "none");
  const [pwd, setPwd] = useState("");
  const field = (
    <div className="field full">
      <span className="label">{t("访问密码")}</span>
      <Pills label={t("访问密码")} value={mode} onChange={setMode} options={[
        ...(editing ? [{ v: "keep" as const, label: has ? t("不修改") : t("保持无密码") }] : []),
        ...(!editing || has ? [{ v: "none" as const, label: t("不设密码") }] : []),
        { v: "set" as const, label: has ? t("设新密码") : t("设置密码") },
      ]} />
      {mode === "set" && (
        <div className="copy-field">
          <input className="input mono" value={pwd} onChange={(e) => setPwd(e.target.value)} aria-label={t("密码")} autoComplete="off" spellCheck={false} />
          <button type="button" className="icon-btn" onClick={() => setPwd(randomPassword())} aria-label={t("随机生成")} title={t("随机生成")}><Dices /></button>
        </div>
      )}
    </div>
  );
  return { value: mode === "set" ? pwd : mode === "none" && has ? "" : null, ok: mode !== "set" || !!pwd, field };
}

/** datetime-local 输入框要的本地时间格式。 */
function toLocalInput(sec: number): string {
  const d = new Date(sec * 1000);
  const p = (x: number) => String(x).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

/** 有效期。at 是已经设好的到期时间（秒，0 表示不限），新建时不传，默认 7 天。 */
export function useExpiryField(at?: number): { value: () => number; ok: boolean; field: ReactNode } {
  const t = useT();
  const [expiry, setExpiry] = useState<"never" | "1" | "7" | "30" | "custom">(at === undefined ? "7" : at ? "custom" : "never");
  const [custom, setCustom] = useState(() => toLocalInput(at || Math.floor(Date.now() / 1000) + 7 * 86400));
  const ms = new Date(custom).getTime();
  // 本来就过期的，不改时间也能保存别的设置。
  const bad = expiry === "custom" && (isNaN(ms) || (ms < Date.now() && custom !== toLocalInput(at || 0)));
  const field = (
    <div className="field full">
      <span className="label">{t("有效期")}</span>
      <Pills label={t("有效期")} value={expiry} onChange={setExpiry} options={[
        { v: "never", label: t("不限") }, { v: "1", label: t("1 天") }, { v: "7", label: t("7 天") }, { v: "30", label: t("30 天") }, { v: "custom", label: t("自定义") },
      ]} />
      {expiry === "custom" && <input className="input" type="datetime-local" value={custom} onChange={(e) => setCustom(e.target.value)} aria-label={t("到期时间")} />}
      {bad && <span className="hint" style={{ color: "var(--crit)" }}>{t("到期时间要晚于现在")}</span>}
    </div>
  );
  return { value: () => (expiry === "never" ? 0 : expiry === "custom" ? Math.floor(ms / 1000) : Math.floor(Date.now() / 1000) + Number(expiry) * 86400), ok: !bad, field };
}

/** 链接建好了：显示链接和密码。 */
/** name 是二维码存成图片时的文件名。 */
export function LinkDone({ title, note, link, name, password, onClose }: { title: string; note: string; link: string; name: string; password: string; onClose: () => void }) {
  const t = useT();
  const [qr, setQR] = useState(false);
  const both = password ? t("链接：{link}", { link }) + "\n" + t("密码：{pwd}", { pwd: password }) : link;
  return (
    <Modal title={title} onClose={onClose} foot={<>
      <button className="btn" onClick={() => copyText(both)}><Link2 />{password ? t("复制链接和密码") : t("复制链接")}</button>
      <button className="btn primary" onClick={onClose}>{t("完成")}</button>
    </>}>
      <div className="note ok"><CircleCheck /><span>{note}</span></div>
      <div className="field"><span className="label">{t("链接")}</span><CopyField value={link} label={t("链接")}><button type="button" className="icon-btn" onClick={() => setQR(true)} aria-label={t("二维码")} title={t("二维码")}><QrCode /></button></CopyField></div>
      {password && <div className="field"><span className="label">{t("密码")}</span><CopyField value={password} label={t("密码")} /></div>}
      {qr && <QRDialog link={link} name={name} locked={!!password} onClose={() => setQR(false)} />}
    </Modal>
  );
}
