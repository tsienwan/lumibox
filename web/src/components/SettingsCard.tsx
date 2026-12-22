// 设置页的卡片和保存按钮。
import type { ReactNode } from "react";
import { Save } from "lucide-react";
import { useT } from "../i18n";

export function Card({ title, children, foot }: { title: string; children: ReactNode; foot?: ReactNode }) {
  return (
    <section className="glass" aria-label={title}>
      <div className="card-head"><h2>{title}</h2></div>
      <div className="card-body col" style={{ gap: 18 }}>{children}</div>
      {foot && <div className="card-foot">{foot}</div>}
    </section>
  );
}

export function SaveBtn({ busy, onClick, disabled }: { busy: boolean; onClick: () => void; disabled?: boolean }) {
  const t = useT();
  return <button className="btn primary" onClick={onClick} disabled={busy || disabled}><Save />{t("保存")}</button>;
}
