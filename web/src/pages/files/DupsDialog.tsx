// 找重复文件：内容一样的排成一组，挑一个留下，其余删掉。先选“每组留哪个”，再逐个改；没有选之前什么都不勾。
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { CircleAlert, CopyCheck, FolderOpen, Trash2 } from "lucide-react";
import { api, type DupsReport } from "../../api";
import { useT } from "../../i18n";
import { FileIcon } from "../../fileicon";
import { baseName, parentOf } from "../../paths";
import { Select } from "../../components/Select";
import { Empty, Modal, fmtSize, fmtUnix, toast, toastErr, useNarrow } from "../../components/ui";
import { DeleteDialog } from "./dialogs";
import { ReportState, RerunButton, removeFiles, useTask, worstMode } from "./cleanup";

type Group = DupsReport["groups"][number];
type Row = { g: number; f: number }; // f 为 -1 时是这一组的标题

const under = (p: string, dir: string) => dir === "/" || p.startsWith(dir + "/");

/** 按“每组留哪个”挑出要删的。目录里没有的组不动；不能删的总是留着。 */
function pickRest(groups: Group[], keep: string): Set<string> {
  const out = new Set<string>();
  for (const g of groups) {
    const inDir = keep.startsWith("/") ? g.files.filter((f) => under(f.path, keep)) : g.files;
    if (!inDir.length) continue;
    const best = inDir.reduce((a, b) => ((keep === "new" ? b.mtime > a.mtime : b.mtime < a.mtime) ? b : a));
    for (const f of g.files) if (f !== best && f.delete) out.add(f.path);
  }
  return out;
}

export function DupsDialog({ path, days, onClose, onOpen, goTrash, onChanged }: {
  path: string; days?: number; onClose: () => void; onOpen: (dir: string, focus: string) => void; goTrash: () => void; onChanged: () => void;
}) {
  const t = useT();
  const [rep, setRep] = useState<DupsReport | null>(null);
  const [task, setTask] = useState(0);
  const [err, setErr] = useState("");
  const [keep, setKeep] = useState("");
  const [drop, setDrop] = useState<Set<string>>(new Set());
  const [deleting, setDeleting] = useState(false);
  const box = useRef<HTMLDivElement>(null);

  const start = useCallback(async (read: boolean) => {
    setErr("");
    try { setTask((await api.dupsStart(path, read)).task); } catch (e) { setErr((e as Error).message); }
  }, [path]);
  const load = useCallback(async (auto = false) => {
    try {
      const r = await api.dups(path);
      setRep(r.report); setErr("");
      if (r.task) setTask(r.task);
      else if (!r.report && auto) start(false);
    } catch (e) { setErr((e as Error).message); }
  }, [path, start]);
  useEffect(() => { load(true); }, [load]);
  const job = useTask(task, (x) => {
    setTask(0);
    if (x.state === "succeeded") { setKeep(""); setDrop(new Set()); load(); } else if (x.state === "failed") setErr(t(x.error || "失败"));
  });
  const running = task > 0;
  const progress = job?.total_bytes ? t("正在比较内容 {done} / {total}", { done: fmtSize(job.done_bytes), total: fmtSize(job.total_bytes) })
    : job?.done_items ? t("已经看过 {n} 项", { n: job.done_items.toLocaleString() }) : t("正在查找…");

  const groups = rep?.groups ?? [];
  const rows = useMemo(() => groups.flatMap((g, i): Row[] => [{ g: i, f: -1 }, ...g.files.map((_, f) => ({ g: i, f }))]), [groups]);
  const waste = useMemo(() => groups.reduce((n, g) => n + g.size * (g.files.length - 1), 0), [groups]);
  // 重复文件所在的目录（连同上级），重复得多的在前，供“留某个目录里的”选。
  const dirs = useMemo(() => {
    const n = new Map<string, number>();
    for (const g of groups) {
      const seen = new Set<string>();
      for (const f of g.files) for (let d = parentOf(f.path); d !== path && d !== "/" && !seen.has(d); d = parentOf(d)) seen.add(d);
      for (const d of seen) n.set(d, (n.get(d) ?? 0) + 1);
    }
    return [...n].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).slice(0, 100);
  }, [groups, path]);
  const virt = useVirtualizer({ count: rows.length, getScrollElement: () => box.current, estimateSize: (i) => (rows[i].f < 0 ? 50 : 54), overscan: 12, getItemKey: (i) => rows[i].g + ":" + rows[i].f });

  const choose = (k: string) => { setKeep(k); setDrop(pickRest(groups, k)); };
  const toggle = (g: Group, p: string) => {
    if (!drop.has(p) && g.files.every((f) => f.path === p || drop.has(f.path))) { toast(t("每组至少留一个"), "err"); return; }
    setDrop((s) => { const n = new Set(s); if (!n.delete(p)) n.add(p); return n; });
  };
  const picked = useMemo(() => {
    let size = 0;
    const files = groups.flatMap((g) => g.files.filter((f) => drop.has(f.path) && (size += g.size)));
    return { files, size };
  }, [groups, drop]);

  return (
    <>
      <Modal title={t("找重复文件")} onClose={onClose} wide className="rep-modal" foot={<>
        <ReportState at={rep?.at ?? 0} running={running} text={progress} />
        {picked.files.length > 0
          ? <button className="btn danger" onClick={() => setDeleting(true)}><Trash2 />{t("删除 {n} 个（{size}）", { n: picked.files.length.toLocaleString(), size: fmtSize(picked.size) })}</button>
          : (rep || running || err) && <RerunButton running={running} onRun={() => start(false)} onCancel={() => { api.cancelTask(task).catch(toastErr); }} label={t("重新查找")} />}
      </>}>
        <div className="rep-head dups">
          <span className="ellipsis grow" title={path}><b>{baseName(path) || t("全部文件")}</b></span>
          {groups.length > 0 && <span className="rep-sum num"><span className="muted">{t("{n} 组重复，多占了", { n: groups.length.toLocaleString() })}</span><b>{fmtSize(waste)}</b></span>}
        </div>
        {groups.length > 0 && (
          <div className="rep-keep">
            <label htmlFor="dups-keep">{t("每组留一个")}</label>
            <Select id="dups-keep" value={keep} onChange={(e) => choose(e.target.value)}>
              {!keep && <option value="">{t("选择留哪个…")}</option>}
              <option value="old">{t("留最早的")}</option>
              <option value="new">{t("留最新的")}</option>
              {dirs.map(([d]) => <option key={d} value={d}>{t("留“{dir}”里的", { dir: d.slice(path === "/" ? 1 : path.length + 1) })}</option>)}
            </Select>
          </div>
        )}
        {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
        <div className="rep-body" ref={box}>
          {!rep ? (running ? <Empty title={t("正在查找…")}>{t("目录很大时要等一会儿，可以先关掉，查找会接着做。")}</Empty> : !err && <Empty />)
            : !groups.length ? <Empty icon={<CopyCheck />} title={t("没有找到重复的文件")} /> : (
              <div role="list" aria-label={t("重复的文件")} style={{ height: virt.getTotalSize(), position: "relative" }}>
                {virt.getVirtualItems().map((v) => {
                  const { g: gi, f: fi } = rows[v.index], g = groups[gi];
                  const style = { position: "absolute", top: 0, left: 0, right: 0, height: v.size, transform: `translateY(${v.start}px)` } as const;
                  if (fi < 0) {
                    const name = g.files.map((x) => baseName(x.path)).reduce((a, b) => (b.length < a.length ? b : a)); // 最短的名字，多半不是“副本”
                    return (
                      <div key={v.key} className="dup-head" style={style}>
                        <FileIcon item={{ name, is_dir: false, size: g.size, mtime: "" }} size={26} />
                        <b className="ellipsis grow">{name}</b>
                        <span className="muted num">{t("{n} 份，每份 {size}", { n: g.files.length, size: fmtSize(g.size) })}</span>
                      </div>
                    );
                  }
                  const f = g.files[fi], off = drop.has(f.path);
                  const mark = off ? <span className="badge crit">{t("删除")}</span> : g.files.some((x) => drop.has(x.path)) && <span className="badge ok">{t("留下")}</span>;
                  return (
                    <div key={v.key} role="listitem" className={"dup-file" + (off ? " off" : "")} style={style}>
                      {f.delete ? <label className="check dup-pick"><input type="checkbox" checked={off} onChange={() => toggle(g, f.path)} aria-label={t("删除 {path}", { path: f.path })} /><Name path={f.path} mtime={f.mtime}>{mark}</Name></label>
                        : <span className="dup-pick"><span className="rep-nocheck" /><Name path={f.path} mtime={f.mtime}>{mark}</Name></span>}
                      <button className="icon-btn sm bare" onClick={() => onOpen(parentOf(f.path), baseName(f.path))} aria-label={t("打开所在目录")} title={t("打开所在目录")}><FolderOpen /></button>
                    </div>
                  );
                })}
              </div>
            )}
        </div>
        {rep && !running && (rep.unsure > 0 || rep.more > 0 || rep.skipped > 0 || rep.failed > 0) && (
          <p className="muted rep-note">
            {rep.unsure > 0 && <span>{t("{n} 个文件大小和别的一样，但没有能比较的校验值。", { n: rep.unsure.toLocaleString() })}{!rep.read && <button className="link-btn" onClick={() => start(true)}>{t("读内容来比较（最多读 {size}）", { size: fmtSize(rep.unsure_size) })}</button>}</span>}
            {rep.more > 0 && <span>{t("还有 {n} 组更小的没有列出来。", { n: rep.more.toLocaleString() })}</span>}
            {rep.skipped > 0 && <span>{t("{n} 个没有解锁的目录没有算进去。", { n: rep.skipped })}</span>}
            {rep.failed > 0 && <span>{t("{n} 项读不出来，没有算进去。", { n: rep.failed })}</span>}
          </p>
        )}
      </Modal>
      {deleting && <DeleteDialog names={picked.files.map((f) => baseName(f.path))} mode={worstMode(picked.files.map((f) => f.delete))} days={days} onClose={() => setDeleting(false)}
        onConfirm={async (permanent) => {
          await removeFiles(picked.files.map((f) => f.path), permanent, goTrash, (ps, forever) => api.dupsRemove(path, ps, !!forever));
          setKeep(""); setDrop(new Set()); load(); onChanged();
        }} />}
    </>
  );
}

function Name({ path, mtime, children }: { path: string; mtime: number; children: ReactNode }) {
  const narrow = useNarrow();
  return (
    <span className="dup-name">
      <span className="dup-line"><span className="ellipsis" title={path}>{baseName(path)}</span>{children}</span>
      <span className="dup-line muted rep-path"><span className="ellipsis" title={parentOf(path)}>{parentOf(path)}</span><span className="num">{fmtUnix(mtime).slice(0, narrow ? 10 : undefined)}</span></span>
    </span>
  );
}
