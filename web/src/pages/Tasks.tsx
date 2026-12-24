// 任务：复制、移动、批量重命名、解压、离线下载、建索引。每 2 秒刷新一次，页面不可见时停止。
import { useCallback, useEffect, useState } from "react";
import { ChevronDown, ChevronRight, CircleAlert, CircleCheck, CircleSlash, Clock, ListChecks, LoaderCircle, RotateCw, Trash2, X } from "lucide-react";
import { api, type Task, type TaskDone } from "../api";
import { useT } from "../i18n";
import { Confirm, Empty, PageHead, Pills, fmtSize, fmtSpeed, fmtUnix, toast, toastErr, useVisibleInterval } from "../components/ui";

/** 任务种类的名字。 */
export const taskKinds = (t: (s: string) => string): Record<string, string> => ({
  copy: t("复制"), move: t("移动"), rename: t("批量重命名"), decompress: t("解压"), compress: t("压缩"), offline: t("离线下载"), index: t("建立索引"), trash: t("清空回收站"), backup: t("备份"), sync: t("同步"),
  usage: t("占用分析"), duplicates: t("找重复文件"), hash: t("算校验值"),
});

const active = (s: Task["state"]) => s === "waiting" || s === "running";

export function Tasks({ admin }: { admin: boolean }) {
  const t = useT();
  const [all, setAll] = useState(false);
  const [list, setList] = useState<Task[] | null>(null);
  const [err, setErr] = useState("");
  const [clearing, setClearing] = useState(false);

  const reload = useCallback(() => {
    api.tasks(admin && all).then((l) => { setList(l ?? []); setErr(""); }, (e) => setErr((e as Error).message));
  }, [admin, all]);
  useEffect(() => { setList(null); reload(); }, [reload]);
  useVisibleInterval(reload, 2000);

  const running = (list ?? []).filter((x) => active(x.state));
  const finished = (list ?? []).filter((x) => !active(x.state));
  const kept = finished.reduce((n, x) => n + (x.kept ?? 0), 0);
  const act = async (f: () => Promise<unknown>) => { try { await f(); reload(); } catch (e) { toastErr(e); } };
  const warn = (r: TaskDone) => { if (r.warning) toast(t(r.warning), "err"); };
  const cancel = (x: Task) => act(() => api.cancelTask(x.id).then(warn));
  const drop = (x: Task) => act(() => api.deleteTask(x.id).then(warn));

  return (
    <>
      <PageHead title={t("任务")} sub={t("复制、移动、解压、离线下载等在后台进行，关掉页面也不会中断。")}>
        {admin && <Pills label={t("范围")} value={all ? "all" : "mine"} onChange={(v) => setAll(v === "all")} options={[{ v: "mine", label: t("我的") }, { v: "all", label: t("全部") }]} />}
        <button className="btn" onClick={() => setClearing(true)} disabled={!finished.length}><Trash2 />{t("清空已结束")}</button>
      </PageHead>
      <div className="lb-content">
        <div className="stack">
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          {list === null ? <section className="glass"><Empty /></section> : list.length === 0 ? (
            <section className="glass"><Empty icon={<ListChecks />} title={t("没有任务")}>{t("在文件页复制、移动、解压或离线下载时，这里会出现进度。")}</Empty></section>
          ) : <>
            <TaskGroup title={t("进行中")} tasks={running} {...{ act, cancel, drop }} showCreator={all} />
            <TaskGroup title={t("已结束")} tasks={finished} {...{ act, cancel, drop }} showCreator={all} />
          </>}
        </div>
      </div>
      {clearing && (
        <Confirm title={t("清空已结束的任务")} action={t("清空")} danger onClose={() => setClearing(false)}
          onConfirm={async () => { await api.clearTasks(admin && all).then(warn); reload(); }}>
          <p>{admin && all ? t("会删除所有人已经结束的任务记录。") : t("会删除你已经结束的任务记录。")}{t("进行中的任务不受影响。")}</p>
          {kept > 0 && <p>{t("其中没存进网盘的下载还占着 {size}，会一起删掉。", { size: fmtSize(kept) })}</p>}
        </Confirm>
      )}
    </>
  );
}

interface Acts { act: (f: () => Promise<unknown>) => void; cancel: (x: Task) => void; drop: (x: Task) => Promise<void>; showCreator: boolean }

function TaskGroup({ title, tasks, ...acts }: Acts & { title: string; tasks: Task[] }) {
  const t = useT();
  if (!tasks.length) return null;
  return (
    <section className="glass" aria-label={title}>
      <div className="card-head"><h2>{title}</h2><span className="badge plain">{tasks.length}</span></div>
      <ul className="task-list" role="list">
        {tasks.map((x) => <TaskRow key={x.id} task={x} {...acts} />)}
      </ul>
      <span className="sr-only">{t("每 2 秒自动刷新")}</span>
    </section>
  );
}

function TaskRow({ task, act, cancel, drop, showCreator }: Acts & { task: Task }) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const [detail, setDetail] = useState<Task | null>(null);
  const [dropping, setDropping] = useState(false);
  const kept = active(task.state) ? 0 : task.kept ?? 0;
  const kinds = taskKinds(t);
  const states: Record<string, { label: string; cls: string; icon: React.ReactNode }> = {
    waiting: { label: t("等待中"), cls: "off", icon: <Clock /> },
    running: { label: t("进行中"), cls: "run", icon: <LoaderCircle className="spin" /> },
    succeeded: { label: t("已完成"), cls: "ok", icon: <CircleCheck /> },
    failed: { label: t("失败"), cls: "crit", icon: <CircleAlert /> },
    canceled: { label: t("已取消"), cls: "off", icon: <CircleSlash /> },
  };
  const st = states[task.state] ?? states.waiting;
  const pct = task.total_bytes > 0 ? (task.done_bytes / task.total_bytes) * 100 : task.total_items > 0 ? (task.done_items / task.total_items) * 100 : task.state === "succeeded" ? 100 : 0;
  // 结束了还有失败的条目（部分失败）时可以展开看。
  const hasFailures = task.state === "failed" || !!task.error || (task.failures?.length ?? 0) > 0;
  const expand = async () => {
    const next = !open;
    setOpen(next);
    if (next) api.task(task.id).then(setDetail, toastErr);
  };
  const failures = (detail ?? task).failures ?? [];
  return (
    <li className="task-row">
      <div className="task-main">
        <span className={"task-ic " + st.cls} aria-hidden="true">{st.icon}</span>
        <div className="col grow" style={{ gap: 4, minWidth: 0 }}>
          <div className="row" style={{ gap: 8, minWidth: 0 }}>
            <span className="tag-mount">{kinds[task.kind] ?? task.kind}</span>
            <b className="ellipsis" title={task.title}>{t(task.title)}</b>
          </div>
          {active(task.state) && (
            <div className="bar" role="progressbar" aria-label={t("进度")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.floor(pct)}>
              <i style={{ width: (task.state === "waiting" ? 0 : pct) + "%" }} />
            </div>
          )}
          <div className="task-meta muted num">
            <span className={"badge " + st.cls}>{st.label}</span>
            {task.total_items > 0 && <span>{t("{done} / {total} 项", { done: task.done_items, total: task.total_items })}</span>}
            {task.total_bytes > 0 && <span>{fmtSize(task.done_bytes)} / {fmtSize(task.total_bytes)}</span>}
            {task.state === "running" && !!task.speed && <span>{fmtSpeed(task.speed)}</span>}
            {showCreator && task.creator && <span>{task.creator}</span>}
            <span>{fmtUnix(task.finished_at || task.started_at || task.created_at)}</span>
          </div>
          {task.error && <span className="task-err">{t(task.error)}</span>}
          {kept > 0 && (
            <div className="task-kept">
              <span>{t("还占着磁盘 {size}", { size: fmtSize(kept) })}</span>
              <button className="btn sm" onClick={() => setDropping(true)}>{t("不要了")}</button>
            </div>
          )}
        </div>
        <div className="row" style={{ gap: 4 }}>
          {hasFailures && <button className="icon-btn sm bare" onClick={expand} aria-expanded={open} aria-label={t("失败的条目")} title={t("失败的条目")}>{open ? <ChevronDown /> : <ChevronRight />}</button>}
          {active(task.state) && <button className="icon-btn sm" onClick={() => cancel(task)} aria-label={t("取消")} title={t("取消")}><X /></button>}
          {(task.state === "failed" || task.state === "canceled") && <button className="icon-btn sm" onClick={() => act(() => api.retryTask(task.id))} aria-label={t("重试")} title={t("重试")}><RotateCw /></button>}
          {!active(task.state) && !kept && <button className="icon-btn sm" onClick={() => drop(task)} aria-label={t("删除")} title={t("删除")}><Trash2 /></button>}
        </div>
      </div>
      {open && (
        <div className="task-fail">
          {detail === null ? <span className="muted">…</span> : failures.length === 0 ? <span className="muted">{t("没有单独失败的条目")}</span> : (
            <table className="table">
              <caption className="sr-only">{t("失败的条目")}</caption>
              <thead><tr><th scope="col">{t("路径")}</th><th scope="col">{t("原因")}</th></tr></thead>
              <tbody>{failures.map((f, i) => <tr key={i}><td className="mono ellipsis" title={f.path}>{f.path}</td><td>{t(f.error)}</td></tr>)}</tbody>
            </table>
          )}
        </div>
      )}
      {dropping && (
        <Confirm title={t("不要这些文件了？")} action={t("删掉")} danger onClose={() => setDropping(false)} onConfirm={() => drop(task)}>
          <p>{t("没存进网盘的 {size} 会删掉，任务也从列表里去掉。以后还要的话，得重新下载。", { size: fmtSize(kept) })}</p>
        </Confirm>
      )}
    </li>
  );
}
