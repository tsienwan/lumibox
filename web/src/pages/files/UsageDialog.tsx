// 占用分析：一个目录里什么占了空间。子目录从大到小排成条形列表，可以一层层点进去；最大的 100 个文件可以直接挑着删。
// 统计在后台任务里做，关掉对话框也会接着做，结果留着，下次打开直接看。
import { Fragment, useCallback, useEffect, useMemo, useState } from "react";
import { ChevronRight, CircleAlert, FileText, Folder, FolderOpen, Trash2 } from "lucide-react";
import { api, type SpaceReport } from "../../api";
import { useT } from "../../i18n";
import { FileIcon } from "../../fileicon";
import { baseName, join, parentOf } from "../../paths";
import { Empty, Modal, Pills, fmtSize, fmtUnix, toastErr } from "../../components/ui";
import { DeleteDialog } from "./dialogs";
import { ReportState, RerunButton, removeFiles, useTask, worstMode } from "./cleanup";

export function UsageDialog({ path, days, onClose, onOpen, goTrash, onChanged }: {
  path: string; days?: number; onClose: () => void; onOpen: (dir: string, focus?: string) => void; goTrash: () => void; onChanged: () => void;
}) {
  const t = useT();
  const [dir, setDir] = useState(path);
  const [rep, setRep] = useState<SpaceReport | null>(null);
  const [task, setTask] = useState(0);
  const [err, setErr] = useState("");
  const [tab, setTab] = useState<"dirs" | "files">("dirs");
  const [sel, setSel] = useState<Set<string>>(new Set());
  const [deleting, setDeleting] = useState(false);

  const start = useCallback(async (fresh: boolean) => {
    setErr("");
    try { setTask((await api.usageStart(path, fresh)).task); } catch (e) { setErr((e as Error).message); }
  }, [path]);
  const load = useCallback(async (d: string, auto = false) => {
    try {
      const r = await api.usage(path, d);
      setRep(r.report); setErr("");
      if (r.task) setTask(r.task);
      else if (!r.report && auto) start(false);
    } catch (e) { setErr((e as Error).message); }
  }, [path, start]);
  useEffect(() => { load(path, true); }, [load, path]);
  const go = (d: string) => { setDir(d); load(d); };

  const job = useTask(task, (x) => {
    setTask(0);
    if (x.state === "succeeded") { setDir(path); setSel(new Set()); load(path); } else if (x.state === "failed") setErr(t(x.error || "失败"));
  });
  const running = task > 0;
  const progress = job?.done_items ? t("已经看过 {n} 项", { n: job.done_items.toLocaleString() }) : t("正在统计…");
  const cancel = () => { api.cancelTask(task).catch(toastErr); };

  const top = rep?.top ?? [];
  const picked = top.filter((f) => sel.has(f.path));
  const pickedSize = picked.reduce((n, f) => n + f.size, 0);
  const toggle = (p: string) => setSel((s) => { const n = new Set(s); if (!n.delete(p)) n.add(p); return n; });
  // 路径：从统计的目录到现在这一层。
  const crumbs = useMemo(() => {
    const out = [path];
    const rel = path === "/" ? dir : dir.slice(path.length);
    for (const s of rel.split("/").filter(Boolean)) out.push(join(out[out.length - 1], s));
    return out;
  }, [path, dir]);
  const rootName = baseName(path) || t("全部文件");
  const widest = Math.max(1, rep?.dirs[0]?.size ?? 0, rep?.own ?? 0);
  // 直接放在这一层的文件合成一行，和子目录一起从大到小排。
  const own = rep && rep.own_files > 0 ? rep.dirs.filter((d) => d.size > rep.own).length : -1;
  const ownRow = rep && own >= 0 && (
    <li key="/">
      <div className="rep-row own">
        <FileText className="rep-ic" aria-hidden="true" />
        <Bar name={t("直接放在这里的文件")} size={rep.own} files={rep.own_files} total={rep.size} widest={widest} />
      </div>
      <button className="icon-btn sm bare" onClick={() => onOpen(dir)} aria-label={t("打开这个目录")} title={t("打开这个目录")}><FolderOpen /></button>
    </li>
  );

  return (
    <>
      <Modal title={t("占用分析")} onClose={onClose} wide className="rep-modal" foot={<>
        <ReportState at={rep?.at ?? 0} running={running} text={progress} />
        {picked.length > 0 && tab === "files"
          ? <button className="btn danger" onClick={() => setDeleting(true)}><Trash2 />{t("删除 {n} 个（{size}）", { n: picked.length, size: fmtSize(pickedSize) })}</button>
          : (rep || running || err) && <RerunButton running={running} onRun={() => start(false)} onCancel={cancel} />}
      </>}>
        <div className="rep-head">
          <nav className="rep-crumbs" aria-label={t("当前位置")}>
            {crumbs.map((c, i) => (
              <span key={c} className="row" style={{ gap: 2, minWidth: 0 }}>
                {i > 0 && <ChevronRight className="sep" aria-hidden="true" />}
                <button className={"lb-crumb" + (i === crumbs.length - 1 ? " current" : "")} title={c} aria-current={i === crumbs.length - 1 ? "page" : undefined}
                  disabled={!rep} onClick={() => go(c)}>{i ? baseName(c) : rootName}</button>
              </span>
            ))}
          </nav>
          {rep && <span className="rep-sum num"><b>{fmtSize(rep.size)}</b><span className="muted">{t("{n} 个文件", { n: rep.files.toLocaleString() })}</span></span>}
        </div>
        {rep && <Pills label={t("看什么")} value={tab} onChange={setTab} options={[{ v: "dirs", label: t("按目录") }, { v: "files", label: t("最大的文件") }]} />}
        {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
        <div className="rep-body">
          {!rep ? (running ? <Empty title={t("正在统计…")}>{t("目录很大时要等一会儿，可以先关掉，统计会接着做。")}</Empty> : !err && <Empty />)
            : tab === "dirs" ? (
              rep.dirs.length || rep.own_files ? (
                <ul className="rep-list" role="list" aria-label={t("子目录")}>
                  {rep.dirs.map((d, i) => <Fragment key={d.name}>
                    {i === own && ownRow}
                    <li>
                      <button className="rep-row" onClick={() => go(join(dir, d.name))} title={d.name}>
                        <Folder className="rep-ic" aria-hidden="true" />
                        <Bar name={d.name} size={d.size} files={d.files} total={rep.size} widest={widest} />
                        <ChevronRight className="chev" aria-hidden="true" />
                      </button>
                      <button className="icon-btn sm bare" onClick={() => onOpen(join(dir, d.name))} aria-label={t("打开 {name}", { name: d.name })} title={t("打开这个目录")}><FolderOpen /></button>
                    </li>
                  </Fragment>)}
                  {own === rep.dirs.length && ownRow}
                  {rep.more > 0 && <li className="muted rep-more">{t("还有 {n} 个更小的子目录", { n: rep.more })}</li>}
                </ul>
              ) : <Empty icon={<FolderOpen />} title={t("这个目录是空的")} />
            ) : top.length ? (
              <ul className="rep-list" role="list" aria-label={t("最大的文件")}>
                {top.map((f) => (
                  <li key={f.path} className="rep-file">
                    {f.delete ? <label className="check"><input type="checkbox" checked={sel.has(f.path)} onChange={() => toggle(f.path)} aria-label={baseName(f.path)} /></label> : <span className="rep-nocheck" />}
                    <FileIcon item={{ name: baseName(f.path), is_dir: false, size: f.size, mtime: "" }} size={30} />
                    <span className="col grow" style={{ gap: 0, minWidth: 0 }}>
                      <span className="ellipsis" title={baseName(f.path)}>{baseName(f.path)}</span>
                      <span className="ellipsis muted rep-path" title={parentOf(f.path)}>{parentOf(f.path)}</span>
                    </span>
                    <span className="rep-side num"><b>{fmtSize(f.size)}</b><span className="muted">{fmtUnix(f.mtime)}</span></span>
                    <button className="icon-btn sm bare" onClick={() => onOpen(parentOf(f.path), baseName(f.path))} aria-label={t("打开所在目录")} title={t("打开所在目录")}><FolderOpen /></button>
                  </li>
                ))}
              </ul>
            ) : <Empty icon={<FileText />} title={t("这里没有文件")} />}
        </div>
        {rep && !running && (rep.indexed || rep.skipped > 0 || rep.failed > 0) && (
          <p className="muted rep-note">
            {rep.indexed && <>{t("按搜索索引统计，和存储里的可能有出入。")}<button className="link-btn" onClick={() => start(true)}>{t("逐个目录重新读一遍")}</button></>}
            {rep.skipped > 0 && <span>{t("{n} 个没有解锁的目录没有算进去。", { n: rep.skipped })}</span>}
            {rep.failed > 0 && <span>{t("{n} 个目录读不出来，没有算进去。", { n: rep.failed })}</span>}
          </p>
        )}
      </Modal>
      {deleting && <DeleteDialog names={picked.map((f) => baseName(f.path))} mode={worstMode(picked.map((f) => f.delete))} days={days} onClose={() => setDeleting(false)}
        onConfirm={async (permanent) => {
          await removeFiles(picked.map((f) => f.path), permanent, goTrash);
          setSel(new Set()); load(dir); onChanged();
        }} />}
    </>
  );
}

function Bar({ name, size, files, total, widest }: { name: string; size: number; files: number; total: number; widest: number }) {
  const t = useT();
  const pct = total > 0 ? (size / total) * 100 : 0;
  return (
    <span className="rep-bar">
      <span className="rep-line"><span className="ellipsis">{name}</span><span className="num rep-size">{fmtSize(size)}</span></span>
      <span className="bar" aria-hidden="true"><i style={{ width: (size / widest) * 100 + "%" }} /></span>
      <span className="rep-line muted num"><span>{t("{n} 个文件", { n: files.toLocaleString() })}</span><span>{pct > 0 && pct < 0.1 ? "<0.1" : pct.toFixed(1)}%</span></span>
    </span>
  );
}
