// 定时任务：重建索引、备份、存储之间单向同步（见 internal/schedule）。
import { useCallback, useEffect, useState, type ReactNode } from "react";
import { ArchiveRestore, CalendarClock, CircleAlert, FolderSync, Pencil, Plus, Search, Trash2 } from "lucide-react";
import { api, type Schedule, type ScheduleInput, type ScheduleWhen } from "../api";
import { currentLang, useT } from "../i18n";
import { DirField } from "../components/DirField";
import { Presets, splitLines as lines, type Preset } from "../components/Presets";
import { Select } from "../components/Select";
import { SyncPreviewDialog } from "./SyncPreview";
import { Confirm, Empty, Modal, PageHead, Pills, SwitchRow, fmtUnix, toast, toastErr, useVisibleInterval } from "../components/ui";

type T = (s: string, vars?: Record<string, string | number>) => string;
type Kind = Schedule["kind"];

const kinds = (t: T): Record<Kind, { label: string; icon: ReactNode }> => ({
  index: { label: t("重建索引"), icon: <Search /> }, backup: { label: t("备份"), icon: <ArchiveRestore /> }, sync: { label: t("同步"), icon: <FolderSync /> },
});

const hours = [1, 2, 3, 4, 6, 8, 12];
const hereTZ = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
const weekday = (d: number) => new Intl.DateTimeFormat(currentLang(), { weekday: "long", timeZone: "UTC" }).format(new Date(Date.UTC(2023, 0, 1 + d))); // 2023-01-01 是星期日

/** 时区现在比 UTC 早几小时，例如 GMT+8。 */
const offset = (tz: string) => new Intl.DateTimeFormat("en", { timeZone: tz, timeZoneName: "longOffset" }).formatToParts().find((x) => x.type === "timeZoneName")?.value;

function whenText(t: T, w: ScheduleWhen): string {
  const tz = w.tz === hereTZ || offset(w.tz) === offset(hereTZ) ? "" : t("（{tz} 的时间）", { tz: w.tz });
  switch (w.every) {
    case "hour": return w.hours === 1 ? t("每小时") : t("每 {n} 小时", { n: w.hours ?? 1 }) + tz;
    case "week": return t("每{day} {at}", { day: weekday(w.weekday ?? 0), at: w.at ?? "" }) + tz;
    case "month": return t("每月 {n} 日 {at}", { n: w.day ?? 1, at: w.at ?? "" }) + tz;
    default: return t("每天 {at}", { at: w.at ?? "" }) + tz;
  }
}

function title(t: T, s: Schedule): string {
  const p = s.params;
  if (s.kind === "backup") return t("备份到 {path}", { path: p.dst ?? "" });
  if (s.kind === "sync") return t("同步 {src} → {dst}", { src: p.src ?? "", dst: p.dst ?? "" });
  const l = p.paths ?? ["/"];
  return l.includes("/") ? t("重建全部索引") : l.length === 1 ? t("重建 {path} 的索引", { path: l[0] }) : t("重建 {path} 等 {n} 个目录的索引", { path: l[0], n: l.length });
}

const busy = (s: Schedule) => s.last_state === "waiting" || s.last_state === "running";

export function Schedules() {
  const t = useT();
  const [list, setList] = useState<Schedule[] | null>(null);
  const [err, setErr] = useState("");
  const [edit, setEdit] = useState<Schedule | "new" | null>(null);
  const [review, setReview] = useState<Schedule | null>(null);
  const [acting, setActing] = useState(false);
  const load = useCallback(() => api.schedules().then((r) => { setList(r.items); setErr(""); }, (e) => setErr((e as Error).message)), []);
  useEffect(() => { load(); }, [load]);
  const running = !!list?.some(busy);
  // 有在跑的时候盯紧一点，没有的时候半分钟看一次。
  useVisibleInterval(load, running ? 2000 : 30_000);
  const act = async (f: () => Promise<{ items: Schedule[] }>) => {
    setActing(true);
    try { setList((await f()).items); } catch (e) { toastErr(e); } finally { setActing(false); }
  };
  const ks = kinds(t);
  const last = (s: Schedule): string => {
    const time = fmtUnix(s.last_at);
    if (busy(s)) return t("正在运行");
    if (s.last_state === "failed") return t("上次 {time} 没有做成：{err}", { time, err: t(s.last_error) });
    if (s.last_state === "canceled") return t("上次 {time} 被取消", { time });
    return s.kind === "sync" && s.last_result ? t("上次 {time}：{result}", { time, result: t(s.last_result) }) : t("上次 {time} 已完成", { time });
  };
  return (
    <>
      <PageHead title={t("定时任务")} sub={t("到点自动同步目录、备份或重建索引；程序没在运行时错过的不补。")}>
        <button className="btn primary" onClick={() => setEdit("new")}><Plus />{t("新建")}</button>
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          <section className="glass" aria-label={t("定时任务")}>
            {list === null ? (err ? null : <Empty />) : !list.length ? <Empty icon={<CalendarClock />} title={t("还没有定时任务")}>{t("比如每天凌晨把照片同步到另一个盘，每周备份一次设置。")}</Empty> : (
              <ul className="rows" role="list">
                {list.map((s) => (
                  <li key={s.id} className="rows-item sched">
                    <span className={"rows-ic line" + (s.last_state === "failed" ? " crit" : "")} aria-hidden="true">{ks[s.kind].icon}</span>
                    <div className="rows-main">
                      <b>{title(t, s)}</b>
                      <span className="muted">{whenText(t, s.when)}{s.enabled ? " · " + t("下次 {time}", { time: fmtUnix(s.next) }) : " · " + t("已停用")}</span>
                      {s.held > 0 && !busy(s) ? <span className="warn-text">{t("要从目标里删 {n} 个文件，先停下来等你确认", { n: s.held })}</span>
                        : (s.last_at > 0 || busy(s)) && <span className={s.last_state === "failed" ? "crit-text" : "muted"}>{last(s)}</span>}
                      {s.skipped_at > 0 && <span className="muted">{t("{time} 那次跳过了：前一次还没结束", { time: fmtUnix(s.skipped_at) })}</span>}
                    </div>
                    <div className="rows-acts">
                      {s.held > 0 && !busy(s) ? <button className="btn sm primary" disabled={acting} onClick={() => setReview(s)}>{t("看看并确认")}</button>
                        : <button className="btn sm" disabled={acting || busy(s)} onClick={() => act(() => api.runSchedule(s.id))}>{t("立即运行")}</button>}
                      <button className="icon-btn sm" onClick={() => setEdit(s)} aria-label={t("修改 {name}", { name: title(t, s) })} title={t("修改")}><Pencil /></button>
                    </div>
                    <input type="checkbox" className="switch" checked={s.enabled} disabled={acting} aria-label={t("启用 {name}", { name: title(t, s) })}
                      onChange={(e) => act(() => api.saveSchedule(s.id, { kind: s.kind, when: s.when, params: s.params, enabled: e.target.checked }))} />
                  </li>
                ))}
              </ul>
            )}
          </section>
        </div>
      </div>
      {review && <SyncPreviewDialog id={review.id} params={review.params} onClose={() => setReview(null)} onRun={async (approve) => { setList((await api.runSchedule(review.id, approve)).items); setReview(null); }} />}
      {edit && <EditDialog key={edit === "new" ? 0 : edit.id} s={edit === "new" ? null : edit} onClose={() => setEdit(null)} onSaved={(l) => { setList(l); setEdit(null); }} />}
    </>
  );
}

/** 同步常要跳过的，写法见 internal/transfer/exclude.go。 */
const skipPresets = (t: ReturnType<typeof useT>): Preset[] => [
  { label: t("点开头的文件"), items: [".*"] },
  { label: t("临时文件和没下载完的"), items: ["*.tmp", "*.temp", "*.part", "*.crdownload", "~$*"] },
  { label: t("系统自动生成的"), items: ["Thumbs.db", "desktop.ini", ".DS_Store", "__MACOSX/", "@eaDir/", "[#]recycle/", "$RECYCLE.BIN/", "System Volume Information/"] },
];

function EditDialog({ s, onClose, onSaved }: { s: Schedule | null; onClose: () => void; onSaved: (l: Schedule[]) => void }) {
  const t = useT();
  const ks = kinds(t);
  const [kind, setKind] = useState<Kind>(s?.kind ?? "sync");
  const [when, setWhen] = useState<ScheduleWhen>(s?.when ?? { every: "day", at: "03:00", tz: hereTZ });
  const p = s?.params ?? {};
  const [src, setSrc] = useState(p.src ?? "");
  const [dst, setDst] = useState(p.dst ?? "");
  const [mirror, setMirror] = useState(!!p.mirror);
  const [maxDelete, setMaxDelete] = useState(String(p.max_delete || 50));
  const [keep, setKeep] = useState(String(p.keep || 7));
  const [pass, setPass] = useState("");
  const [paths, setPaths] = useState((p.paths ?? ["/"]).join("\n"));
  const [ignore, setIgnore] = useState((p.ignore ?? []).join("\n"));
  const [saving, setSaving] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [exclude, setExclude] = useState((p.exclude ?? []).join("\n"));
  const [previewing, setPreviewing] = useState(false);

  const int = (v: string, max: number) => { const n = Number(v); return Number.isInteger(n) && n >= 1 && n <= max; };
  const okDir = (v: string) => v.trim().startsWith("/");
  const bad = (when.every !== "hour" && !/^\d\d:\d\d$/.test(when.at ?? "")) || (
    kind === "sync" ? !okDir(src) || !okDir(dst) || (mirror && !int(maxDelete, 100000))
      : kind === "backup" ? !okDir(dst) || !int(keep, 365) || (s ? pass.length > 0 && pass.length < 8 : pass.length < 8)
        : !lines(paths).length);
  const params: ScheduleInput["params"] = kind === "sync" ? { src: src.trim(), dst: dst.trim(), mirror, max_delete: mirror ? Number(maxDelete) : 0, exclude: lines(exclude) }
    : kind === "backup" ? { dst: dst.trim(), keep: Number(keep) } : { paths: lines(paths), ignore: lines(ignore) };
  const save = async () => {
    setSaving(true);
    try {
      const r = await api.saveSchedule(s?.id ?? 0, { kind, when, params, enabled: s?.enabled ?? true, ...(kind === "backup" && pass ? { passphrase: pass } : {}) });
      toast(t("已保存")); onSaved(r.items);
    } catch (e) { toastErr(e); setSaving(false); }
  };
  const every = (v: ScheduleWhen["every"]) => setWhen({ every: v, tz: when.tz, ...(v === "hour" ? { hours: when.hours || 6 } : { at: when.at || "03:00" }), ...(v === "week" ? { weekday: when.weekday ?? 1 } : {}), ...(v === "month" ? { day: when.day ?? 1 } : {}) });
  const zones = [...new Set([hereTZ, when.tz, "UTC"])];

  if (removing && s) {
    return <Confirm title={t("删除定时任务")} action={t("删除")} danger onClose={() => setRemoving(false)} onConfirm={async () => { const r = await api.deleteSchedule(s.id); toast(t("已删除")); onSaved(r.items); }}>
      <p>{t("以后不再自动运行。已经存下的备份和同步过去的文件都留着。")}</p></Confirm>;
  }
  if (previewing) return <SyncPreviewDialog id={s?.id ?? 0} params={params} onClose={() => setPreviewing(false)} />;
  return (
    <Modal title={s ? ks[kind].label : t("新建定时任务")} onClose={onClose} foot={<>
      {s && <button className="btn danger" disabled={saving} onClick={() => setRemoving(true)}><Trash2 />{t("删除")}</button>}
      <span className="grow" />
      {kind === "sync" && <button className="btn" disabled={bad || saving} onClick={() => setPreviewing(true)}>{t("预演")}</button>}
      <button className="btn primary" disabled={bad || saving} onClick={save}>{t("保存")}</button>
    </>}>
      <form className="form-grid" onSubmit={(e) => { e.preventDefault(); if (!bad && !saving) save(); }}>
        {!s && <div className="full"><Pills value={kind} label={t("做什么")} onChange={setKind} options={(["sync", "backup", "index"] as Kind[]).map((k) => ({ v: k, label: ks[k].label }))} /></div>}
        {kind === "sync" && <>
          <DirField id="sc-src" label={t("源目录")} value={src} onChange={setSrc} required />
          <DirField id="sc-dst" label={t("目标目录")} value={dst} onChange={setDst} required hint={t("只从源到目标：新增的和改过的复制过去，目标里原有的不动。")} />
          <div className="field full">
            <label htmlFor="sc-exclude">{t("跳过哪些")}</label>
            <Presets options={skipPresets(t)} list={lines(exclude)} onChange={(l) => setExclude(l.join("\n"))} />
            <textarea id="sc-exclude" className="textarea mono" rows={2} value={exclude} onChange={(e) => setExclude(e.target.value)} spellCheck={false} placeholder={"*.tmp\n" + t("缓存/")} />
            <span className="hint">{t("一行一条：*.tmp 是任何一层里的，缓存/ 是所有叫这个名字的目录，/照片/草稿 从源目录算起。跳过的两边都不动，不复制也不删。")}</span>
          </div>
          <div className="full"><SwitchRow checked={mirror} onChange={setMirror} label={t("也删掉源里没有的")} hint={t("目标里多出来的移到回收站，让两边一样。")} /></div>
          {mirror && <div className="field full">
            <label htmlFor="sc-max">{t("一次最多删")}</label>
            <div className="inline-num"><input id="sc-max" className="input" type="number" min={1} max={100000} value={maxDelete} onChange={(e) => setMaxDelete(e.target.value)} /><span>{t("个文件")}</span></div>
            <span className="hint">{t("超过这个数，或者超过目标里文件的一半，就先一个都不删，发通知等你确认。源目录是空的或者有内容没同步成功时也不删。")}</span>
          </div>}
        </>}
        {kind === "backup" && <>
          <DirField id="sc-dst" label={t("存到")} value={dst} onChange={setDst} required hint={t("选另一块盘或者网盘，这台机器坏了备份还在。")} />
          <div className="field">
            <label htmlFor="sc-pass">{t("备份口令")}{!s && <span className="req">*</span>}</label>
            <input id="sc-pass" className="input" type="password" autoComplete="new-password" value={pass} onChange={(e) => setPass(e.target.value)} placeholder={s ? t("已保存，留空不改") : ""} />
          </div>
          <div className="field">
            <label htmlFor="sc-keep">{t("保留最近")}</label>
            <div className="inline-num"><input id="sc-keep" className="input" type="number" min={1} max={365} value={keep} onChange={(e) => setKeep(e.target.value)} /><span>{t("份")}</span></div>
          </div>
          <span className="hint full">{t("至少 8 个字符。还原时要用这个口令，忘了就打不开备份，请另外记一份。")}</span>
        </>}
        {kind === "index" && <>
          <div className="field full">
            <label htmlFor="sc-paths">{t("要索引的目录")}</label>
            <textarea id="sc-paths" className="textarea mono" rows={2} value={paths} onChange={(e) => setPaths(e.target.value)} spellCheck={false} />
            <span className="hint">{t("一行一个，/ 表示全部。")}</span>
          </div>
          <div className="field full">
            <label htmlFor="sc-ignore">{t("跳过的目录")}</label>
            <textarea id="sc-ignore" className="textarea mono" rows={2} value={ignore} onChange={(e) => setIgnore(e.target.value)} spellCheck={false} />
          </div>
        </>}
        <div className="field">
          <label htmlFor="sc-every">{t("多久一次")}</label>
          <Select id="sc-every" value={when.every} onChange={(e) => every(e.target.value as ScheduleWhen["every"])}>
            <option value="hour">{t("每几小时")}</option><option value="day">{t("每天")}</option><option value="week">{t("每周")}</option><option value="month">{t("每月")}</option>
          </Select>
        </div>
        {when.every === "hour" && <div className="field">
          <label htmlFor="sc-hours">{t("间隔")}</label>
          <Select id="sc-hours" value={when.hours ?? 6} onChange={(e) => setWhen({ ...when, hours: Number(e.target.value) })}>
            {hours.map((h) => <option key={h} value={h}>{h === 1 ? t("1 小时") : t("{n} 小时", { n: h })}</option>)}
          </Select>
        </div>}
        {when.every === "week" && <div className="field">
          <label htmlFor="sc-wd">{t("星期几")}</label>
          <Select id="sc-wd" value={when.weekday ?? 1} onChange={(e) => setWhen({ ...when, weekday: Number(e.target.value) })}>
            {[1, 2, 3, 4, 5, 6, 0].map((d) => <option key={d} value={d}>{weekday(d)}</option>)}
          </Select>
        </div>}
        {when.every === "month" && <div className="field">
          <label htmlFor="sc-day">{t("几号")}</label>
          <Select id="sc-day" value={when.day ?? 1} onChange={(e) => setWhen({ ...when, day: Number(e.target.value) })}>
            {Array.from({ length: 31 }, (_, i) => <option key={i} value={i + 1}>{i + 1}</option>)}
          </Select>
          {(when.day ?? 1) > 28 && <span className="hint">{t("没有这一天的月份，在最后一天运行。")}</span>}
        </div>}
        {when.every !== "hour" && <div className="field">
          <label htmlFor="sc-at">{t("几点")}</label>
          <input id="sc-at" className="input" type="time" value={when.at} onChange={(e) => setWhen({ ...when, at: e.target.value })} />
        </div>}
        <div className="field">
          <label htmlFor="sc-tz">{t("时区")}</label>
          <Select id="sc-tz" value={when.tz} onChange={(e) => setWhen({ ...when, tz: e.target.value })}>
            {zones.map((z) => <option key={z} value={z}>{z}</option>)}
          </Select>
        </div>
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}
