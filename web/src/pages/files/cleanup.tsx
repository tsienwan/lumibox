// 占用分析、查重这类“后台统计、看结果、挑一些删掉”的对话框共用的东西：盯着任务、批量删除、底部的状态。
import { useEffect, useRef, useState, type ReactNode } from "react";
import { LoaderCircle, RefreshCw } from "lucide-react";
import { api, type DeleteMode, type Task } from "../../api";
import { t, useT } from "../../i18n";
import { fmtUnix, toast, toastErr } from "../../components/ui";

/** 盯着一个后台任务：每秒问一次，结束时调一次 done。id 为 0 时什么都不做；页面切到后台时停下。 */
export function useTask(id: number, done: (t: Task) => void): Task | null {
  const [task, setTask] = useState<Task | null>(null);
  const ref = useRef(done);
  ref.current = done;
  useEffect(() => {
    setTask(null);
    if (!id) return;
    let live = true, timer = 0;
    const tick = async () => {
      if (document.hidden) return;
      try {
        const x = await api.task(id);
        if (!live) return;
        setTask(x);
        if (x.state !== "waiting" && x.state !== "running") { live = false; ref.current(x); return; }
      } catch { /* 偶尔问不到就等下一次 */ }
      if (live) timer = window.setTimeout(tick, 1000);
    };
    const onVis = () => { if (live && !document.hidden) { clearTimeout(timer); tick(); } };
    timer = window.setTimeout(tick, 300);
    document.addEventListener("visibilitychange", onVis);
    return () => { live = false; clearTimeout(timer); document.removeEventListener("visibilitychange", onVis); };
  }, [id]);
  return task;
}

/** 几个文件的删除方式不一样时，按最不能反悔的那种说明。 */
export function worstMode(modes: (DeleteMode | "" | undefined)[]): DeleteMode {
  return modes.some((m) => m === "permanent") ? "permanent" : modes.some((m) => m === "trash") ? "trash" : "native";
}

/** 删除一批文件（一次最多 1000 个，分几次提交），返回真正删掉的。 */
export async function removeFiles(paths: string[], permanent: boolean, goTrash: () => void, remove = api.remove): Promise<string[]> {
  const gone: string[] = [], failed: { path: string; error: string }[] = [];
  let trashed = 0;
  try {
    for (let i = 0; i < paths.length; i += 1000) {
      const part = paths.slice(i, i + 1000);
      const r = await remove(part, permanent);
      failed.push(...r.failed);
      trashed += r.trashed.length;
      const bad = new Set(r.failed.map((f) => f.path));
      gone.push(...part.filter((p) => !bad.has(p)));
    }
  } catch (e) {
    if (!gone.length) throw e;
    toastErr(e);
    return gone;
  }
  if (failed.length) toast(t("{n} 项没有删除：{err}", { n: failed.length, err: t(failed[0].error) }), "err");
  else if (trashed) toast(t("已移到回收站"), "ok", { label: t("打开回收站"), run: goTrash });
  else toast(t("已删除"));
  return gone;
}

/** 底部左边：什么时候统计的、从哪里来的；正在统计时换成进度。 */
export function ReportState({ at, note, running, text }: { at: number; note?: ReactNode; running: boolean; text: string }) {
  const t = useT();
  return (
    <span className="rep-state muted" aria-live="polite">
      {running ? <><LoaderCircle className="spin" aria-hidden="true" /><span className="num">{text}</span></>
        : at > 0 && <span>{t("{time} 统计", { time: fmtUnix(at) })}{note}</span>}
    </span>
  );
}

export function RerunButton({ running, onRun, onCancel, label }: { running: boolean; onRun: () => void; onCancel: () => void; label?: string }) {
  const t = useT();
  return running
    ? <button className="btn" onClick={onCancel}>{t("停止")}</button>
    : <button className="btn" onClick={onRun}><RefreshCw />{label ?? t("重新统计")}</button>;
}
