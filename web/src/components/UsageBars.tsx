import { RefreshCw } from "lucide-react";
import type { Quota, UsageReport } from "../api";
import { currentLang, useT } from "../i18n";
import { fmtSize } from "./ui";

/** 次数：一万以内写全，再大用当前语言的简写（100 万、1M），避免一长串零。 */
function fmtCount(n: number): string {
  if (n < 10_000) return n.toLocaleString(currentLang());
  return new Intl.NumberFormat(currentLang(), { notation: "compact", maximumFractionDigits: 1 }).format(n);
}

function fmtPct(p: number): string {
  return p === 0 ? "0%" : p < 0.1 ? "<0.1%" : (p >= 10 ? p.toFixed(0) : p.toFixed(1)) + "%";
}

/**
 * 一个存储的用量：每一项（空间、本月 A 类和 B 类操作）是一块，块里上面是名称和百分比，
 * 中间是用量和上限，下面是进度条。超过 75% 黄色、超过 90% 红色，百分比同时写出来，不只靠颜色。
 * 还没查到时按上限先画出一样的格子，查到后只换数字，下面的卡片不会被推下去。busy 表示正在查。
 */
export function UsageBars({ quota, usage, busy, onRefresh }: { quota: Quota; usage?: UsageReport; busy?: boolean; onRefresh?: () => void }) {
  const t = useT();
  const used = usage?.used ?? -1, a = usage?.class_a ?? -1, b = usage?.class_b ?? -1;
  const rows: { label: string; used: number; limit: number; fmt: (n: number) => string }[] = [];
  const cap = quota.capacity > 0 ? quota.capacity : usage?.total ?? -1;
  if (!usage || used >= 0 || quota.capacity > 0) rows.push({ label: t("空间"), used, limit: cap, fmt: fmtSize });
  if (a >= 0 || quota.class_a > 0) rows.push({ label: t("A 类操作（本月）"), used: a, limit: quota.class_a, fmt: fmtCount });
  if (b >= 0 || quota.class_b > 0) rows.push({ label: t("B 类操作（本月）"), used: b, limit: quota.class_b, fmt: fmtCount });
  const time = usage ? new Date(usage.at).toLocaleTimeString(currentLang(), { hour: "2-digit", minute: "2-digit" }) : "";
  const meta = usage && [
    usage.objects >= 0 ? t("{n} 个对象", { n: fmtCount(usage.objects) }) : "",
    usage.scope ? t(usage.scope) : "",
    t("更新于 {time}", { time }),
  ].filter(Boolean).join(" · ");
  return (
    <div className="usage">
      {rows.length > 0 && (
        <div className="usage-grid">
          {rows.map((r) => {
            const known = r.used >= 0;
            const pct = known && r.limit > 0 ? Math.min(100, (r.used / r.limit) * 100) : -1;
            const level = pct >= 90 ? "crit" : pct >= 75 ? "warn" : "ok";
            return (
              <div className={"usage-tile " + level} key={r.label}>
                <div className="usage-top">
                  <span className="usage-label">{r.label}</span>
                  {pct >= 0 && <span className="usage-pct">{fmtPct(pct)}</span>}
                </div>
                <div className="usage-val">
                  <b>{known ? r.fmt(r.used) : !usage && busy ? "…" : t("未知")}</b>
                  {r.limit > 0 && <span> / {r.fmt(r.limit)}</span>}
                </div>
                <span className="usage-bar" role={pct >= 0 ? "meter" : undefined} aria-label={r.label}
                  aria-valuemin={pct >= 0 ? 0 : undefined} aria-valuemax={pct >= 0 ? r.limit : undefined} aria-valuenow={pct >= 0 ? r.used : undefined}>
                  {pct >= 0 && <span className="usage-fill" style={{ width: Math.max(pct, r.used > 0 ? 1.5 : 0) + "%" }} />}
                </span>
              </div>
            );
          })}
        </div>
      )}
      <div className="usage-foot">
        {!usage ? <span>{busy && t("正在查询用量…")}</span>
          : usage.error ? <span className="err">{t(usage.error)}</span>
          : !usage.supported ? <span>{t("这个存储不报告用量，只显示你设的上限。")}</span>
            : <span>{meta}</span>}
        {onRefresh && <button type="button" className="icon-btn xs bare" onClick={() => { if (!busy) onRefresh(); }} aria-busy={busy} aria-label={t("刷新用量")} title={t("刷新用量")}><RefreshCw className={busy ? "spin" : undefined} /></button>}
      </div>
    </div>
  );
}
