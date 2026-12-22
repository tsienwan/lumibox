// 设置里的“流量和限速”：经过服务器的文件内容有多少、每月额度，和下载、上传、后台任务各自的上限。
import { useEffect, useState, type KeyboardEvent, type PointerEvent } from "react";
import { api, type Limits, type TrafficQuota, type TrafficRow, type TrafficStats } from "../api";
import { currentLang, useT } from "../i18n";
import { Empty, Pills, SwitchRow, fmtSize, toast, toastErr } from "../components/ui";
import { Card, SaveBtn } from "../components/SettingsCard";
import { Select } from "../components/Select";

const hereTZ = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
const zones = (tz: string) => [...new Set([hereTZ, tz, "UTC"])].map((z) => <option key={z} value={z}>{z}</option>);

export function TrafficSection() {
  const [stats, setStats] = useState<TrafficStats | null>(null);
  const [quota, setQuota] = useState<TrafficQuota | null>(null);
  const load = () => { api.traffic().then(setStats, toastErr); };
  useEffect(() => { load(); api.getSettings<TrafficQuota>("traffic").then(setQuota, toastErr); }, []);
  if (!stats || !quota) return <section className="glass"><Empty /></section>;
  return (
    <>
      <StatsCard stats={stats} quota={quota} />
      <QuotaCard quota={quota} zone={stats.zone} onSaved={(q) => { setQuota(q); load(); }} />
      <LimitsCard />
    </>
  );
}

const dayText = (day: string) => new Intl.DateTimeFormat(currentLang(), { month: "short", day: "numeric", timeZone: "UTC" }).format(new Date(day + "T00:00:00Z"));

function StatsCard({ stats, quota }: { stats: TrafficStats; quota: TrafficQuota }) {
  const t = useT();
  const [by, setBy] = useState<keyof TrafficStats["by"]>("storages");
  const { month } = stats;
  const used = month.out + (quota.count === "both" ? month.in : 0), total = quota.quota_gb * 1024 ** 3;
  const pct = total ? Math.floor((used / total) * 100) : 0;
  const level = pct >= 100 ? "crit" : pct >= quota.alert ? "warn" : "";
  const sources: Record<string, string> = { web: t("网页"), api: t("API 令牌"), webdav: "WebDAV", share: t("分享和收文件"), task: t("后台任务") };
  const name = (r: TrafficRow) => (by === "sources" ? sources[r.name] ?? r.name
    : r.name || (by === "users" ? (r.id ? t("已删除的用户") : t("访客")) : r.id ? t("已删除的存储") : t("其他")));
  const rows = stats.by[by];
  return (
    <Card title={t("流量")}>
      <p className="dim">{t("经过服务器的文件内容有多少字节。直接跳到网盘下载的（302）不经过服务器，不算在里面；打开网页、列目录和网络协议本身的零头也不算，所以服务商那边的数字会大一些。")}</p>
      <div className="tf-month">
        <div><span className="hint">{t("本月发出")}</span><b>{fmtSize(month.out)}</b></div>
        <div><span className="hint">{t("本月收进")}</span><b>{fmtSize(month.in)}</b></div>
        {total > 0 && (
          <div className="tf-quota">
            <span className="hint">{quota.count === "both" ? t("每月额度（收发都算）") : t("每月额度（只算发出）")}</span>
            <span className={"tf-used " + level}>{level === "crit" ? t("用完了，{used} / {total}", { used: fmtSize(used), total: fmtSize(total) }) : t("用了 {n}%，{used} / {total}", { n: pct, used: fmtSize(used), total: fmtSize(total) })}</span>
            <div className={"bar " + level}><i style={{ width: Math.min(100, pct) + "%" }} /></div>
          </div>
        )}
      </div>
      <DayChart days={stats.days} />
      <div className="tf-by">
        <div className="tf-head">
          <h4>{t("本月是谁用的")}</h4>
          <Pills label={t("分开看")} value={by} onChange={setBy} options={[{ v: "storages", label: t("存储") }, { v: "users", label: t("用户") }, { v: "sources", label: t("来源") }]} />
        </div>
        {rows.length === 0 ? <p className="hint">{t("这个月还没有流量")}</p> : (
          <table className="tf-table">
            <thead><tr><th>{by === "storages" ? t("存储") : by === "users" ? t("用户") : t("来源")}</th><th>{t("发出")}</th><th>{t("收进")}</th></tr></thead>
            <tbody>{rows.map((r) => <tr key={(r.id ?? 0) + r.name}><td>{name(r)}</td><td>{fmtSize(r.out)}</td><td>{fmtSize(r.in)}</td></tr>)}</tbody>
          </table>
        )}
        {by === "storages" && rows.length > 0 && <span className="hint">{t("下载网盘里的文件时先从网盘收进来、再发给看的人，两边都算；本机存储只算发给人的和收到的上传。")}</span>}
        {by === "users" && rows.length > 0 && <span className="hint">{t("用分享和收文件链接传的，算在建链接的人头上。")}</span>}
      </div>
    </Card>
  );
}

/** 刻度的最大值：1、2、5 开头的整数。 */
const niceTop = (max: number) => {
  let unit = 1;
  while (max / unit >= 1000) unit *= 1024;
  const n = [1, 2, 5, 10, 20, 50, 100, 200, 500, 1000].find((x) => x * unit >= max);
  return (n ?? 1000) * unit;
};

/** 每天一根，发出和收进叠在一起；指着哪天（或者用左右键走到哪天），上面那行就写哪天的数字。 */
function DayChart({ days }: { days: TrafficStats["days"] }) {
  const t = useT();
  const [at, setAt] = useState(-1);
  const top = niceTop(Math.max(1, ...days.map((d) => d.in + d.out)));
  const sum = days.reduce((a, d) => ({ in: a.in + d.in, out: a.out + d.out }), { in: 0, out: 0 });
  const cur = days[at] ?? sum;
  const point = (e: PointerEvent<HTMLDivElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    setAt(Math.max(0, Math.min(days.length - 1, Math.floor(((e.clientX - r.left) / r.width) * days.length))));
  };
  const key = (e: KeyboardEvent) => {
    const to = { ArrowLeft: at < 0 ? days.length - 1 : Math.max(0, at - 1), ArrowRight: Math.min(days.length - 1, at + 1), Home: 0, End: days.length - 1, Escape: -1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    setAt(to);
  };
  return (
    <div className="tf-chart">
      <div className="tf-head" aria-live="polite">
        <h4>{at < 0 ? t("近 30 天") : dayText(days[at].day)}</h4>
        <div className="tf-legend"><span className="out">{t("发出")} <b>{fmtSize(cur.out)}</b></span><span className="in">{t("收进")} <b>{fmtSize(cur.in)}</b></span></div>
      </div>
      {sum.in + sum.out > 0 && (
        <>
          <div className="tf-plot">
            <span className="tf-line" style={{ bottom: "100%" }}>{fmtSize(top)}</span>
            <span className="tf-line" style={{ bottom: "50%" }}>{fmtSize(top / 2)}</span>
            <div className="tf-cols" tabIndex={0} role="group" aria-label={t("每天的流量，用左右键看每一天")} onPointerMove={point} onPointerDown={point} onPointerLeave={(e) => { if (e.pointerType === "mouse") setAt(-1); }} onKeyDown={key} onBlur={() => setAt(-1)}>
              {days.map((d, i) => (
                <span key={d.day} className={i === at ? "on" : ""}>
                  {d.in > 0 && <i className="in" style={{ height: (d.in / top) * 100 + "%" }} />}
                  {d.out > 0 && <i className="out" style={{ height: (d.out / top) * 100 + "%" }} />}
                </span>
              ))}
            </div>
          </div>
          <div className="tf-axis"><span>{dayText(days[0].day)}</span><span>{dayText(days[Math.floor(days.length / 2)].day)}</span><span>{t("今天")}</span></div>
        </>
      )}
    </div>
  );
}

function QuotaCard({ quota, zone, onSaved }: { quota: TrafficQuota; zone: string; onSaved: (q: TrafficQuota) => void }) {
  const t = useT();
  const [form, setForm] = useState({ gb: quota.quota_gb ? String(quota.quota_gb) : "", count: quota.count, alert: String(quota.alert), tz: quota.tz || (quota.quota_gb ? zone : hereTZ) });
  const [busy, setBusy] = useState(false);
  const gb = Number(form.gb || 0), alert = Number(form.alert);
  const bad = !Number.isInteger(gb) || gb < 0 || (gb > 0 && !(Number.isInteger(alert) && alert >= 1 && alert <= 100));
  const save = async () => {
    setBusy(true);
    try {
      onSaved(await api.putSettings<TrafficQuota>("traffic", { quota_gb: gb, count: form.count, alert: gb ? alert : 80, tz: form.tz }));
      toast(t("已保存"));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Card title={t("每月额度")} foot={<SaveBtn busy={busy} onClick={save} disabled={bad} />}>
      <p className="dim">{t("服务商按月给流量时填在这里，快用完和用完时各发一次通知。只提醒，不会停掉服务；每个月从 1 号算起。")}</p>
      <div className="form-grid">
        <div className="field">
          <label htmlFor="tf-gb">{t("每月额度")}</label>
          <div className="inline-num"><input id="tf-gb" className="input" inputMode="numeric" autoComplete="off" value={form.gb} placeholder={t("没有")} onChange={(e) => setForm({ ...form, gb: e.target.value.trim() })} /><span>GB</span></div>
        </div>
        {gb > 0 && (
          <div className="field">
            <label htmlFor="tf-alert">{t("用到多少时提醒")}</label>
            <div className="inline-num"><input id="tf-alert" className="input" inputMode="numeric" autoComplete="off" value={form.alert} onChange={(e) => setForm({ ...form, alert: e.target.value.trim() })} /><span>%</span></div>
          </div>
        )}
        {gb > 0 && (
          <div className="field">
            <label id="tf-count">{t("额度怎么算")}</label>
            <Pills label={t("额度怎么算")} value={form.count} onChange={(count) => setForm({ ...form, count })} options={[{ v: "out", label: t("只算发出") }, { v: "both", label: t("收发都算") }]} />
          </div>
        )}
        <div className="field">
          <label htmlFor="tf-tz">{t("按哪个时区算一天")}</label>
          <Select id="tf-tz" value={form.tz} onChange={(e) => setForm({ ...form, tz: e.target.value })}>{zones(form.tz)}</Select>
        </div>
      </div>
    </Card>
  );
}

type Rate = "download" | "upload" | "task";
const rates: Rate[] = ["download", "upload", "task"];

/** 界面上填 MB/s，接口里是 KB/s；不限时留空。 */
const toMB = (kb: number) => (kb ? String(+(kb / 1024).toFixed(3)) : "");
const mbps = (kb: number) => { const n = (kb * 8.192) / 1000; return n < 10 ? +n.toFixed(1) : Math.round(n); };
const toKB = (mb: string) => Math.round(Number(mb || 0) * 1024);

function LimitsCard() {
  const t = useT();
  const [form, setForm] = useState<(Record<Rate, string> & { on: boolean; from: string; to: string; tz: string }) | null>(null);
  const [busy, setBusy] = useState(false);
  const show = (v: Limits) => setForm({ download: toMB(v.download), upload: toMB(v.upload), task: toMB(v.task), on: !!v.from, from: v.from || "08:00", to: v.to || "23:00", tz: v.tz || hereTZ });
  useEffect(() => { api.getSettings<Limits>("limits").then(show, toastErr); }, []);
  if (!form) return <section className="glass"><Empty /></section>;
  const bad = rates.some((k) => !(Number(form[k] || 0) >= 0));
  const some = rates.some((k) => toKB(form[k]) > 0);
  const save = async () => {
    setBusy(true);
    try {
      const at = some && form.on ? { from: form.from, to: form.to, tz: form.tz } : { from: "", to: "", tz: "" };
      show(await api.putSettings<Limits>("limits", { download: toKB(form.download), upload: toKB(form.upload), task: toKB(form.task), ...at }));
      toast(t("已保存，正在传的也按新的来"));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const label: Record<Rate, string> = { download: t("下载"), upload: t("上传"), task: t("后台任务") };
  return (
    <Card title={t("限速")} foot={<SaveBtn busy={busy} onClick={save} disabled={bad} />}>
      <p className="dim">{t("服务器带宽小的时候，一个大文件就能把网占满，别人连页面都打不开。这里设的上限由所有人一起分；网页本身和列目录不限。直接跳到网盘下载的（302）不经过服务器，也不受影响。")}</p>
      <div className="rate-list">
        {rates.map((k) => (
          <div className="field" key={k}>
            <label htmlFor={"rate-" + k}>{label[k]}</label>
            <div className="inline-num">
              <input id={"rate-" + k} className="input" inputMode="decimal" autoComplete="off" value={form[k]} placeholder={t("不限")} onChange={(e) => setForm({ ...form, [k]: e.target.value })} />
              <span>MB/s</span>
              {toKB(form[k]) > 0 && <span className="hint">{t("约 {n} Mbps", { n: mbps(toKB(form[k])) })}</span>}
            </div>
          </div>
        ))}
      </div>
      <span className="hint">{t("后台任务包括复制、移动、同步、备份、解压和内置的离线下载；aria2 这类外部下载工具自己上网，要在它们那里限速。")}</span>
      {some && (
        <div className="col" style={{ gap: 12 }}>
          <SwitchRow checked={form.on} onChange={(on) => setForm({ ...form, on })} label={t("只在每天的一段时间里限速")} hint={t("比如白天限、夜里不限。")} />
          {form.on && (
            <div className="rate-when">
              <input className="input" type="time" value={form.from} onChange={(e) => setForm({ ...form, from: e.target.value })} aria-label={t("开始时间")} />
              <span>{t("到")}</span>
              <input className="input" type="time" value={form.to} onChange={(e) => setForm({ ...form, to: e.target.value })} aria-label={t("结束时间")} />
              <Select aria-label={t("时区")} value={form.tz} onChange={(e) => setForm({ ...form, tz: e.target.value })}>
                {zones(form.tz)}
              </Select>
            </div>
          )}
        </div>
      )}
    </Card>
  );
}
