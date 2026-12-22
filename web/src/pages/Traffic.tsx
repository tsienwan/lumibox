// 设置里的“限速”：经过服务器的下载、上传和后台任务各限各的，可以只在每天的一段时间里限。
import { useEffect, useState } from "react";
import { api, type Limits } from "../api";
import { useT } from "../i18n";
import { Empty, SwitchRow, toast, toastErr } from "../components/ui";
import { Card, SaveBtn } from "../components/SettingsCard";
import { Select } from "../components/Select";

const hereTZ = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
type Rate = "download" | "upload" | "task";
const rates: Rate[] = ["download", "upload", "task"];

/** 界面上填 MB/s，接口里是 KB/s；不限时留空。 */
const toMB = (kb: number) => (kb ? String(+(kb / 1024).toFixed(3)) : "");
const mbps = (kb: number) => { const n = (kb * 8.192) / 1000; return n < 10 ? +n.toFixed(1) : Math.round(n); };
const toKB = (mb: string) => Math.round(Number(mb || 0) * 1024);

export function LimitsCard() {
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
                {[...new Set([hereTZ, form.tz, "UTC"])].map((z) => <option key={z} value={z}>{z}</option>)}
              </Select>
            </div>
          )}
        </div>
      )}
    </Card>
  );
}
