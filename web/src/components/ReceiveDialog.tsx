// 新建或修改收文件链接：没有账号的人打开链接就能往这个目录里上传。
import { useState } from "react";
import { api, receiveLink, type ReceiveInput, type ReceiveLink } from "../api";
import { useT } from "../i18n";
import { baseName } from "../paths";
import { DirField } from "./DirField";
import { Presets, type Preset } from "./Presets";
import { LinkDone, useExpiryField, usePasswordField } from "./LinkFields";
import { Modal, SwitchRow, toast, toastErr } from "./ui";

const GB = 1024 ** 3;
/** 输入框里的数：空表示不限，写错了返回 NaN。 */
const num = (v: string): number => (v.trim() === "" ? 0 : Number(v) > 0 ? Number(v) : NaN);
const gb = (n: number | undefined, fallback: string) => (n === undefined ? fallback : n ? String(+(n / GB).toFixed(3)) : "");

const splitExts = (s: string): string[] => s.split(/[\s,，、;；]+/).filter(Boolean);
/** 常见类型的扩展名。 */
const extPresets = (t: ReturnType<typeof useT>): Preset[] => [
  { label: t("图片"), items: ["jpg", "jpeg", "png", "gif", "webp", "heic"] },
  { label: t("视频"), items: ["mp4", "mov", "mkv", "avi", "webm"] },
  { label: t("音频"), items: ["mp3", "m4a", "wav", "flac", "aac", "ogg"] },
  { label: t("文档"), items: ["pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "md"] },
  { label: t("压缩包"), items: ["zip", "rar", "7z", "tar", "gz"] },
];

/** all：在“全部”里打开的，路径从整个网盘算起。 */
export function ReceiveDialog({ path = "", link, all = false, onClose, onSaved }: { path?: string; link?: ReceiveLink; all?: boolean; onClose: () => void; onSaved?: () => void }) {
  const t = useT();
  const [dir, setDir] = useState(link?.path ?? path);
  const [title, setTitle] = useState(link?.title ?? "");
  const pwd = usePasswordField(!!link, !!link?.has_password);
  const expiry = useExpiryField(link?.expires_at);
  const [maxSize, setMaxSize] = useState(gb(link?.max_size, "2"));
  const [maxTotal, setMaxTotal] = useState(gb(link?.max_total, "20"));
  const [maxFiles, setMaxFiles] = useState(link ? (link.max_files ? String(link.max_files) : "") : "200");
  const [exts, setExts] = useState((link?.exts ?? []).join(", "));
  const [enabled, setEnabled] = useState(!link?.disabled);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<{ link: string; password: string; name: string } | null>(null);

  const bad = !dir.trim().startsWith("/") || !pwd.ok || !expiry.ok || [maxSize, maxTotal, maxFiles].some((v) => isNaN(num(v))) || !Number.isInteger(num(maxFiles));
  const submit = async () => {
    setBusy(true);
    const input: ReceiveInput = {
      path: dir.trim(), title: title.trim(), password: pwd.value, expires_at: expiry.value(), disabled: !enabled,
      max_size: Math.round(num(maxSize) * GB), max_total: Math.round(num(maxTotal) * GB), max_files: num(maxFiles),
      exts: splitExts(exts),
    };
    try {
      const l = await api.saveReceive(link?.id ?? "", input, all);
      onSaved?.();
      if (link) { toast(t("已保存")); onClose(); } else setDone({ link: receiveLink(l.id), password: pwd.value ?? "", name: l.title || baseName(l.path) || l.id });
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };

  if (done) {
    return <LinkDone title={t("收文件链接已创建")} note={t("任何拿到链接的人都能往这个目录里上传，请只发给需要的人。")} link={done.link} name={done.name} password={done.password} onClose={onClose} />;
  }
  const unit = (id: string, label: string, v: string, set: (v: string) => void, u: string) => (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <div className="inline-num"><input id={id} className="input" type="number" min={0} step="any" value={v} onChange={(e) => set(e.target.value)} placeholder={t("不限")} /><span>{u}</span></div>
    </div>
  );
  return (
    <Modal wide title={link ? t("修改收文件链接") : t("新建收文件链接")} onClose={onClose} foot={
      <button className="btn primary" disabled={busy || bad} onClick={submit}>{link ? t("保存") : t("创建链接")}</button>
    }>
      <form className="form-grid" onSubmit={(e) => { e.preventDefault(); if (!busy && !bad) submit(); }}>
        <DirField id="rv-dir" label={t("存到")} value={dir} onChange={setDir} required global={all} hint={t("别人只能往里传，看不到里面有什么。同名的会自动改名，不会覆盖。")} />
        <div className="field full">
          <label htmlFor="rv-title">{t("标题")}</label>
          <input id="rv-title" className="input" value={title} onChange={(e) => setTitle(e.target.value)} maxLength={100} placeholder={t("上传的人会看到，例如：聚会照片")} />
        </div>
        {pwd.field}
        {expiry.field}
        {unit("rv-size", t("单个文件最大"), maxSize, setMaxSize, "GB")}
        {unit("rv-total", t("一共最多收"), maxTotal, setMaxTotal, "GB")}
        {unit("rv-files", t("最多收几个文件"), maxFiles, setMaxFiles, t("个"))}
        <div className="field full">
          <label htmlFor="rv-exts">{t("只收这些类型")}</label>
          <Presets options={extPresets(t)} list={splitExts(exts)} onChange={(l) => setExts(l.join(", "))} />
          <input id="rv-exts" className="input" value={exts} onChange={(e) => setExts(e.target.value)} spellCheck={false} placeholder={t("不限，或者写 jpg, png, pdf")} />
        </div>
        {link && <div className="full"><SwitchRow checked={enabled} onChange={setEnabled} label={t("启用")} /></div>}
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}
