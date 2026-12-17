import { RefreshCw } from "lucide-react";
import type { Quota, UsageReport } from "../api";
import { useT } from "../i18n";
import { fmtSize } from "./ui";

const fmtCount = (n: number) => n.toLocaleString();

/** 一个存储的用量条：空间、本月 A 类和 B 类操作。超过 75% 变黄、超过 90% 变红，同时写出百分比。 */
export function UsageBars({ quota, usage, onRefresh }: { quota: Quota; usage?: UsageReport; onRefresh?: () => void }) {
  const t = useT();
  if (!usage) return <div className="usage muted">{t("正在查询用量…")}</div>;
  const rows: { label: string; used: number; limit: number; fmt: (n: number) => string }[] = [];
  const cap = quota.capacity > 0 ? quota.capacity : usage.total;
  if (usage.used >= 0 || quota.capacity > 0) rows.push({ label: t("空间"), used: usage.used, limit: cap, fmt: fmtSize });
  if (usage.class_a >= 0 || quota.class_a > 0) rows.push({ label: t("A 类操作（本月）"), used: usage.class_a, limit: quota.class_a, fmt: fmtCount });
  if (usage.class_b >= 0 || quota.class_b > 0) rows.push({ label: t("B 类操作（本月）"), used: usage.class_b, limit: quota.class_b, fmt: fmtCount });
  const time = new Date(usage.at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return (
    <div className="usage">
      {rows.map((r) => {
        const known = r.used >= 0;
        const pct = known && r.limit > 0 ? Math.min(100, (r.used / r.limit) * 100) : 0;
        const level = pct >= 90 ? "crit" : pct >= 75 ? "warn" : "ok";
        return (
          <div className="usage-row" key={r.label}>
            <span className="usage-label">{r.label}</span>
            {r.limit > 0 && known ? (
              <span className="usage-bar" role="meter" aria-label={r.label} aria-valuemin={0} aria-valuemax={r.limit} aria-valuenow={r.used}>
                <span className={"usage-fill " + level} style={{ width: pct + "%" }} />
              </span>
            ) : <span className="usage-bar empty" />}
            <span className={"usage-num" + (level !== "ok" ? " " + level : "")}>
              {known ? r.fmt(r.used) : t("未知")}{r.limit > 0 && <> / {r.fmt(r.limit)}{known && <b> · {pct >= 10 ? pct.toFixed(0) : pct.toFixed(1)}%</b>}</>}
            </span>
          </div>
        );
      })}
      <div className="usage-foot">
        {usage.error ? <span className="err">{t(usage.error)}</span>
          : !usage.supported ? <span>{t("这个存储不报告用量，只显示你设的上限。")}</span>
            : <span>{usage.objects >= 0 && t("{n} 个对象", { n: fmtCount(usage.objects) }) + " · "}{usage.scope && t(usage.scope) + " · "}{t("更新于 {time}", { time })}</span>}
        {onRefresh && <button type="button" className="icon-btn xs" onClick={onRefresh} aria-label={t("刷新用量")} title={t("刷新用量")}><RefreshCw /></button>}
      </div>
    </div>
  );
}
