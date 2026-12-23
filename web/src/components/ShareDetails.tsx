// 分享详情：有没有人来过、看了还是下了什么、每天多少次。
import { useCallback, useEffect, useState } from "react";
import { CircleAlert, DoorOpen, Download, Eye, Pencil, QrCode } from "lucide-react";
import { api, shareLink, type Share, type ShareVisits } from "../api";
import { useT } from "../i18n";
import { baseName, parentOf } from "../paths";
import { QRDialog } from "./QR";
import { CopyField, Empty, Modal, fmtUnix, useNarrow } from "./ui";

const SPAN = 30;

export function ShareDetails({ share, status, onEdit, onClose }: { share: Share; status: React.ReactNode; onEdit: () => void; onClose: () => void }) {
  const t = useT();
  const narrow = useNarrow();
  const [data, setData] = useState<ShareVisits | null>(null);
  const [err, setErr] = useState("");
  const [qr, setQR] = useState(false);
  const load = useCallback(() => { api.shareVisits(share.id).then((v) => { setData(v); setErr(""); }, (e) => setErr((e as Error).message)); }, [share.id]);
  useEffect(load, [load]);
  const from = { self: t("本机"), lan: t("局域网"), wan: t("外网") };
  const name = baseName(share.paths[0]) || "/";
  const link = shareLink(share.id);
  const facts = [
    share.has_password ? t("有密码") : "", share.expires_at ? t("{time} 到期", { time: fmtUnix(share.expires_at) }) : t("长期有效"),
    share.max_access ? t("来过 {n} 人次，最多 {max}", { n: share.accessed, max: share.max_access }) : t("来过 {n} 人次", { n: share.accessed }), share.remark,
  ].filter(Boolean).join(" · ");
  return (
    <Modal title={t("分享详情")} wide onClose={onClose} foot={<>
      <button className="btn" onClick={onEdit}><Pencil />{t("修改")}</button>
      <button className="btn primary" autoFocus onClick={onClose}>{t("关闭")}</button>
    </>}>
      <div className="sd-head">
        <span className="row" style={{ gap: 8, minWidth: 0 }}><b className="ellipsis" title={share.paths.join("\n")}>{name}{share.paths.length > 1 ? " " + t("等 {n} 项", { n: share.paths.length }) : ""}</b>{status}</span>
        <span className="muted">{facts}</span>
      </div>
      <CopyField value={link} label={t("链接")}>
        <button type="button" className="icon-btn" onClick={() => setQR(true)} aria-label={t("二维码")} title={t("二维码")}><QrCode /></button>
      </CopyField>
      {err ? <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div> : !data ? <Empty /> : <>
        <div className="sd-days">
          <DayBars title={t("来访次数")} days={lastDays(data, "visits")} />
          <DayBars title={t("下载次数")} days={lastDays(data, "downloads")} />
        </div>
        {!data.items.length ? <Empty icon={<DoorOpen />} title={t("还没有人来过")} /> : (
          <ul className="sd-log" role="list" aria-label={t("访问记录")} tabIndex={0}>
            {data.items.map((e, i) => (
              <li key={i}>
                {e.action === "download" ? <Download aria-hidden="true" /> : e.action === "view" ? <Eye aria-hidden="true" /> : <DoorOpen aria-hidden="true" />}
                <span className="sd-what">
                  <span title={e.path}>{e.action === "open" ? t("打开了分享") : e.action === "view" ? t("看了 {name}", { name: baseName(e.path ?? "") }) : t("下载了 {name}", { name: baseName(e.path ?? "") })}</span>
                  <span className="muted">{[narrow ? fmtUnix(e.at) : "", from[e.from], e.ip, !narrow && e.path && parentOf(e.path) !== "/" ? parentOf(e.path) : ""].filter(Boolean).join(" · ")}</span>
                </span>
                {!narrow && <time className="muted num">{fmtUnix(e.at)}</time>}
              </li>
            ))}
          </ul>
        )}
        <span className="hint">{data.keep ? t("同一个地址半小时内反复看同一个文件只记一次。最多留最近 500 条，和操作记录一样保留 {n} 天。", { n: data.keep }) : t("同一个地址半小时内反复看同一个文件只记一次。最多留最近 500 条。")}</span>
      </>}
      {qr && <QRDialog link={link} name={name} locked={share.has_password} onClose={() => setQR(false)} />}
    </Modal>
  );
}

interface DayCount { day: string; n: number }

/** 最近 30 天，没人来的补成 0；日期按服务器的“今天”往回数。 */
function lastDays(v: ShareVisits, key: "visits" | "downloads"): DayCount[] {
  const have = new Map(v.days.map((d) => [d.day, d[key]]));
  const end = Date.parse(v.today + "T00:00:00Z");
  return Array.from({ length: SPAN }, (_, i) => {
    const day = new Date(end - (SPAN - 1 - i) * 86400_000).toISOString().slice(0, 10);
    return { day, n: have.get(day) ?? 0 };
  });
}

function DayBars({ title, days }: { title: string; days: DayCount[] }) {
  const t = useT();
  const max = Math.max(1, ...days.map((d) => d.n));
  const total = days.reduce((s, d) => s + d.n, 0);
  const short = (d: string) => d.slice(5);
  const read = [t("{title}，最近 {days} 天共 {n} 次", { title, days: days.length, n: total }), ...days.filter((d) => d.n).map((d) => t("{day}：{n} 次", { day: short(d.day), n: d.n }))].join(t("，"));
  return (
    <figure className="sd-day" role="img" aria-label={read}>
      <figcaption><span>{title}</span><b className="num">{total}</b><span className="muted">{t("最近 {n} 天", { n: days.length })}</span></figcaption>
      <div className="sd-bars">
        {days.map((d) => <span key={d.day} title={t("{day}：{n} 次", { day: short(d.day), n: d.n })}><i className={d.n ? "" : "none"} style={d.n ? { height: `${Math.max(8, (d.n / max) * 100)}%` } : undefined} /></span>)}
      </div>
      <div className="sd-axis muted num"><span>{short(days[0].day)}</span><span>{t("今天")}</span></div>
    </figure>
  );
}
