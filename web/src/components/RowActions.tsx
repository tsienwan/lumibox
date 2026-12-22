// 列表一行右侧的操作：电脑上是一排图标；手机上只留第一个，其余收进“⋯”。
import { useState } from "react";
import { Ellipsis } from "lucide-react";
import { useT } from "../i18n";
import { ContextMenu, useNarrow, type CtxItem } from "./ui";

export function RowActions({ name, items }: { name: string; items: { label: string; icon: React.ReactNode; danger?: boolean; onClick: () => void }[] }) {
  const t = useT();
  const narrow = useNarrow();
  const [menu, setMenu] = useState<{ x: number; y: number } | null>(null);
  const rest: CtxItem[] = items.slice(1);
  return (
    <span className="row row-acts">
      {(narrow ? items.slice(0, 1) : items).map((a) => (
        <button key={a.label} className="icon-btn sm" onClick={a.onClick} aria-label={t("{action}：{name}", { action: a.label, name })} title={a.label}>{a.icon}</button>
      ))}
      {narrow && <button className="icon-btn sm" aria-haspopup="menu" aria-label={t("“{name}”的更多操作", { name })} title={t("更多操作")}
        onClick={(e) => { const r = e.currentTarget.getBoundingClientRect(); setMenu({ x: r.right - 190, y: r.bottom + 4 }); }}><Ellipsis /></button>}
      {menu && <ContextMenu {...menu} label={t("更多操作")} title={name} items={rest} onClose={() => setMenu(null)} />}
    </span>
  );
}
