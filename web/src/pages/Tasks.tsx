// 任务：复制、移动、批量重命名、解压、离线下载、建索引。每 2 秒刷新一次，页面不可见时停止。
import { useCallback, useEffect, useRef, useState } from "react";
import { ChevronDown, ChevronUp, HardDrive, CircleAlert, CircleCheck, CirclePause, CircleSlash, Clock, ListChecks, LoaderCircle, Pause, Play, RotateCw, Trash2, X } from "lucide-react";
import { api, type Task, type TaskDone } from "../api";
import { useT } from "../i18n";
import { Confirm, Empty, PageHead, Pills, fmtSize, fmtSpeed, fmtUnix, toast, toastErr, useVisibleInterval } from "../components/ui";

/** 任务种类的名字。 */
export const taskKinds = (t: (s: string) => string): Record<string, string> => ({
  copy: t("复制"), move: t("移动"), rename: t("批量重命名"), decompress: t("解压"), compress: t("压缩"), offline: t("离线下载"), index: t("建立索引"), trash: t("清空回收站"), backup: t("备份"), sync: t("同步"),
  usage: t("占用分析"), duplicates: t("找重复文件"), hash: t("算校验值"),
});

const active = (s: Task["state"]) => s === "waiting" || s === "running" || s === "paused";

export function Tasks({ admin }: { admin: boolean }) {
  const [all, setAll] = useState(false);
  return <TaskList key={admin && all ? "all" : "mine"} admin={admin} all={admin && all} setAll={setAll} />;
}

// 切换查看范围后丢弃上个列表的请求和确认框，防止旧请求覆盖新列表。
function TaskList({ admin, all, setAll }: { admin: boolean; all: boolean; setAll: (v: boolean) => void }) {
  const t = useT();
  const [list, setList] = useState<Task[] | null>(null);
  const [err, setErr] = useState("");
  const [clearing, setClearing] = useState(false);

  const version = useRef(0);
  const reading = useRef(false);
  const reload = useCallback(async () => {
    reading.current = true;
    const current = ++version.current;
    try {
      const l = await api.tasks(all);
      if (current === version.current) { setList(l ?? []); setErr(""); }
    } catch (e) {
      if (current === version.current) setErr((e as Error).message);
    } finally {
      if (current === version.current) reading.current = false;
    }
  }, [all]);
  useEffect(() => { void reload(); }, [reload]);
  useVisibleInterval(() => { if (!reading.current) void reload(); }, 2000);

  const running = (list ?? []).filter((x) => active(x.state));
  const finished = (list ?? []).filter((x) => !active(x.state));
  const kept = finished.reduce((n, x) => n + (x.kept ?? 0), 0);
  const act = async (f: () => Promise<unknown>) => { try { await f(); } catch (e) { toastErr(e); } await reload(); };
  const warn = (r: TaskDone) => { if (r.warning) toast(t(r.warning), "err"); };
  const cancel = (x: Task) => act(() => api.cancelTask(x.id).then(warn));
  const drop = async (x: Task) => { warn(await api.deleteTask(x.id)); reload(); };

  return (
    <>
      <PageHead title={t("任务")} sub={t("关掉页面后，任务仍会在后台继续。")}>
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

interface Acts { act: (f: () => Promise<unknown>) => Promise<void>; cancel: (x: Task) => Promise<void>; drop: (x: Task) => Promise<void>; showCreator: boolean }

function TaskGroup({ title, tasks, ...acts }: Acts & { title: string; tasks: Task[] }) {
  const t = useT();
  if (!tasks.length) return null;
  return (
    <section className="glass task-group" aria-label={title}>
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
  const [canceling, setCanceling] = useState(false);
  const [pending, setPending] = useState(false);
  const change = async (f: () => Promise<void>) => {
    if (pending) return;
    setPending(true);
    try { await f(); } finally { setPending(false); }
  };
  const kept = active(task.state) ? 0 : task.kept ?? 0;
  const kinds = taskKinds(t);
  const states: Record<string, { label: string; cls: string; icon: React.ReactNode }> = {
    waiting: { label: t("等待中"), cls: "off", icon: <Clock /> },
    running: { label: t("进行中"), cls: "run", icon: <LoaderCircle className="spin" /> },
    paused: { label: t("已暂停"), cls: "off", icon: <CirclePause /> },
    succeeded: { label: t("已完成"), cls: "ok", icon: <CircleCheck /> },
    failed: { label: t("失败"), cls: "crit", icon: <CircleAlert /> },
    canceled: { label: t("已取消"), cls: "off", icon: <CircleSlash /> },
  };
  const st = states[task.state] ?? states.waiting;
  const kind = kinds[task.kind] ?? task.kind;
  const title = t(task.title);
  const prefix = kind + " ";
  const busy = active(task.state);
  const total = task.total_bytes > 0 ? task.total_bytes : Math.max(0, task.total_items);
  const done = task.total_bytes > 0 ? task.done_bytes : task.done_items;
  const pct = !total ? 0 : Math.min(100, Math.max(0, Math.floor(done / total * 100)));
  const canRetry = task.state === "failed" || task.state === "canceled";
  const hasFailures = task.state === "failed" || !!task.error || !!task.failures?.length;
  const failures = (detail ?? task).failures ?? [];
  const name = title.startsWith(prefix) ? title.slice(prefix.length) : title;
  const panel = "task-failures-" + task.id;

  // 详情只在展开时查询。上一次重试留下的结果不能盖住本次查询。
  useEffect(() => {
    if (!open || !hasFailures) return;
    let live = true;
    setDetail(null);
    api.task(task.id).then((x) => { if (live) setDetail(x); }, (e) => {
      if (live) { setOpen(false); toastErr(e); }
    });
    return () => { live = false; };
  }, [open, hasFailures, task.id, task.finished_at]);

  return (
    <li className="task-row">
      <div className="task-main">
        <div className="task-heading">
          <b dir="auto">{name || kind}</b>
          <span className={"task-state " + st.cls}>{st.icon}{st.label}</span>
        </div>
        <div className="task-actions">
          {task.kind === "offline" && (task.state === "paused" ? (
            <button className="icon-btn sm" disabled={pending} onClick={() => change(() => act(() => api.resumeTask(task.id)))} aria-label={t("继续下载")} title={t("继续下载")}><Play /></button>
          ) : task.can_pause && (
            <button className="icon-btn sm" disabled={pending} onClick={() => change(() => act(() => api.pauseTask(task.id)))} aria-label={t("暂停下载")} title={t("暂停下载")}><Pause /></button>
          ))}
          {busy && <button className="icon-btn sm" disabled={pending} onClick={() => task.kind === "offline" ? setCanceling(true) : change(() => cancel(task))} aria-label={t("取消")} title={t("取消")}><X /></button>}
          {canRetry && <button className="btn sm task-retry" disabled={pending} onClick={() => change(() => act(() => api.retryTask(task.id)))}><RotateCw />{t("重试")}</button>}
          {!busy && !kept && <button className="icon-btn sm" disabled={pending} onClick={() => setDropping(true)} aria-label={t("删除记录")} title={t("删除记录")}><Trash2 /></button>}
        </div>
        <div className="task-meta num">
          {name && name !== kind && <span>{kind}</span>}
          {!busy && task.total_items > 0 && <span>{t("{done} / {total} 项", { done: task.done_items, total: task.total_items })}</span>}
          {showCreator && task.creator && <bdi>{task.creator}</bdi>}
          <span>{fmtUnix(task.finished_at || task.started_at || task.created_at)}</span>
        </div>
      </div>
      {busy && (
        <div className="bar" role="progressbar" aria-label={t("进度")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={total ? pct : undefined}>
          <i style={{ width: pct + "%" }} />
        </div>
      )}
      {((busy && task.total_items > 0) || task.total_bytes > 0 || (task.state === "running" && !!task.speed)) && (
        <div className="task-stats num">
          {busy && !!total && <strong>{pct}%</strong>}
          {task.total_bytes > 0 && <span>{fmtSize(task.done_bytes)} / {fmtSize(task.total_bytes)}</span>}
          {busy && task.total_items > 0 && <span>{t("{done} / {total} 项", { done: task.done_items, total: task.total_items })}</span>}
          {task.state === "running" && !!task.speed && <span className="task-speed">{fmtSpeed(task.speed)}</span>}
        </div>
      )}
      {task.error && <p className="task-err">{t(task.error)}</p>}
      {(kept > 0 || hasFailures) && (
        <div className="task-info">
          <div className="task-tools">
            {hasFailures && (
              <button className="task-disclosure" onClick={() => setOpen(!open)} aria-expanded={open} aria-controls={panel}>
                {t("失败详情")}{open ? <ChevronUp /> : <ChevronDown />}
              </button>
            )}
            {kept > 0 && (
              <div className="task-kept">
                <span><HardDrive />{t("暂存 {size}", { size: fmtSize(kept) })}</span>
                <button onClick={() => setDropping(true)}>{t("清理")}</button>
              </div>
            )}
          </div>
          {hasFailures && (
            <div className="task-fail" id={panel} hidden={!open}>
              {open && (detail === null ? <span role="status">…</span> : !failures.length ? <span>{t("没有单独失败的条目")}</span> : (
                <ul role="list" aria-label={t("失败的条目")}>
                  {failures.map((f, i) => (
                    <li key={i}>
                      <dl>
                        <div><dt>{t("路径")}</dt><dd><bdi>{f.path}</bdi></dd></div>
                        <div><dt>{t("原因")}</dt><dd><bdi>{t(f.error)}</bdi></dd></div>
                      </dl>
                    </li>
                  ))}
                </ul>
              ))}
            </div>
          )}
        </div>
      )}
      {canceling && busy && (
        <Confirm title={t("取消下载")} action={t("取消下载")} danger onClose={() => setCanceling(false)} onConfirm={() => change(() => cancel(task))}>
          <p>{t("取消后会清理下载进度，已经保存的文件不受影响。")}</p>
        </Confirm>
      )}
      {dropping && !busy && (kept ? (
        <Confirm title={t("不要这些文件了？")} action={t("删掉")} danger onClose={() => setDropping(false)} onConfirm={() => drop(task)}>
          <p>{t("没存进网盘的 {size} 会删掉，任务也从列表里去掉。以后还要的话，得重新下载。", { size: fmtSize(kept) })}</p>
        </Confirm>
      ) : (
        <Confirm title={t("删除记录")} action={t("删除记录")} danger onClose={() => setDropping(false)} onConfirm={() => drop(task)}>
          <p>{t("只删除任务记录，已经保存的文件不受影响。")}</p>
        </Confirm>
      ))}
    </li>
  );
}
