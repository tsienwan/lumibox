// 选一个目录：可以直接输入路径，也可以展开目录树点选。
import { useState } from "react";
import { FolderOpen } from "lucide-react";
import { useT } from "../i18n";
import { DirPicker } from "../pages/files/dialogs";

export function DirField({ id, label, value, onChange, hint, required }: { id: string; label: string; value: string; onChange: (p: string) => void; hint?: string; required?: boolean }) {
  const t = useT();
  const [picking, setPicking] = useState(false);
  return (
    <div className="field scope-field full">
      <label htmlFor={id}>{label}{required && <span className="req">*</span>}</label>
      <div className="row" style={{ gap: 8 }}>
        <input id={id} className="input mono grow" value={value} onChange={(e) => onChange(e.target.value)} placeholder="/" spellCheck={false} autoComplete="off" />
        <button type="button" className="btn" aria-expanded={picking} aria-controls={id + "-tree"} onClick={() => setPicking((v) => !v)}><FolderOpen />{picking ? t("收起") : t("选择")}</button>
      </div>
      {picking && <div id={id + "-tree"}><DirPicker value={value} initial={value || "/"} onChange={onChange} /></div>}
      {hint && <span className="hint">{hint}</span>}
    </div>
  );
}
