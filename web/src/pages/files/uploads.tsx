// 上传队列：同时传 3 个文件；大文件分片，可以暂停、继续、取消；显示速度。
// 拖进来的文件夹用 webkitGetAsEntry 递归展开，先按层级建好子目录再上传。
import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { ChevronDown, ChevronUp, CircleAlert, CircleCheck, CirclePause, LoaderCircle, Pause, Play, RotateCw, Upload, X } from "lucide-react";
import { api, upload, type UploadHandle } from "../../api";
import { useT } from "../../i18n";
import { join } from "../../paths";
import { fmtSize, fmtSpeed } from "../../components/ui";

export interface PendingFile { file: File; /** 相对于目标目录的子目录，"" 表示就在目标目录里 */ rel: string }

type State = "wait" | "run" | "paused" | "ok" | "err" | "canceled";
/** 目标里已经有同名文件时怎么办：覆盖，或者另起一个名字（“名字 (1).扩展名”）都保留。 */
export type ConflictMode = "overwrite" | "keep";
export interface UpTask {
  id: number; name: string; dir: string; size: number; loaded: number; speed: number; state: State; error?: string; code?: string;
  file: File; resumable: boolean;
  /** 因为同名失败，等用户选覆盖、都保留还是跳过 */
  conflict?: boolean;
  mode?: ConflictMode;
  /** 都保留时试到第几个编号 */
  n?: number;
}

/** 都保留时的新名字：a.txt → a (1).txt，没有扩展名的 a → a (1)。 */
export function keepName(name: string, n: number): string {
  const dot = name.lastIndexOf(".");
  return dot > 0 ? `${name.slice(0, dot)} (${n})${name.slice(dot)}` : `${name} (${n})`;
}

/** 读出拖放的内容：文件夹递归展开（readEntries 一次只给一批，要循环读到空为止）。 */
export async function collectDrop(dt: DataTransfer): Promise<PendingFile[]> {
  const entries: FileSystemEntry[] = [];
  const loose: File[] = [];
  // webkitGetAsEntry 必须在 drop 事件里同步取出来。
  for (const it of [...dt.items]) {
    if (it.kind !== "file") continue;
    const e = it.webkitGetAsEntry?.();
    if (e) entries.push(e);
    else { const f = it.getAsFile(); if (f) loose.push(f); }
  }
  if (!entries.length) return [...dt.files].map((file) => ({ file, rel: "" }));
  const out: PendingFile[] = loose.map((file) => ({ file, rel: "" }));
  const walk = async (e: FileSystemEntry, rel: string): Promise<void> => {
    if (e.isFile) {
      const file = await new Promise<File>((res, rej) => (e as FileSystemFileEntry).file(res, rej));
      out.push({ file, rel });
      return;
    }
    if (!e.isDirectory) return;
    const sub = rel ? rel + "/" + e.name : e.name;
    const reader = (e as FileSystemDirectoryEntry).createReader();
    let any = false;
    for (;;) {
      const batch = await new Promise<FileSystemEntry[]>((res, rej) => reader.readEntries(res, rej));
      if (!batch.length) break;
      any = true;
      for (const c of batch) await walk(c, sub);
    }
    // 空目录也要建出来：用一个占位记录，大小为 -1 的不上传。
    if (!any) out.push({ file: new File([], ""), rel: sub });
  };
  for (const e of entries) await walk(e, "");
  return out;
}

/**
 * 能不能用 <input webkitdirectory> 选文件夹。iPhone、iPad 上的浏览器都是 WebKit，属性在但选不了文件夹，
 * 只能选照片和文件，所以在 iOS 上不提供“上传文件夹”。iPadOS 默认自称 Mac，用触控点数区分。
 */
export const canPickFolder = typeof navigator === "undefined" || !(
  /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1)
);

/** 从 <input webkitdirectory> 选出来的文件：相对路径在 webkitRelativePath 里。 */
export function fromDirInput(files: File[]): PendingFile[] {
  return files.map((file) => {
    const rp = (file as File & { webkitRelativePath?: string }).webkitRelativePath ?? "";
    const i = rp.lastIndexOf("/");
    return { file, rel: i > 0 ? rp.slice(0, i) : "" };
  });
}

type Send = (dir: string, file: File, onProgress: (loaded: number) => void, overwrite: boolean, name: string) => UploadHandle;

/** send 是怎么传一个文件，默认传到自己的目录里；keep 表示再加文件时留着已经传完的记录。 */
export function useUploads(onDone: (dir: string) => void, { send = upload, keep = false }: { send?: Send; keep?: boolean } = {}) {
  const [ups, setUps] = useState<UpTask[]>([]);
  const seq = useRef(0);
  const tasks = useRef(new Map<number, UpTask>());
  const handles = useRef(new Map<number, UploadHandle>());
  const queue = useRef<number[]>([]);
  const running = useRef(0);
  const doneCb = useRef(onDone);
  doneCb.current = onDone;
  const flushTimer = useRef<number | null>(null);

  // 进度回调很频繁，合并成每 200 毫秒刷新一次界面。
  const flush = useCallback((now = false) => {
    if (now) {
      if (flushTimer.current !== null) { clearTimeout(flushTimer.current); flushTimer.current = null; }
      setUps([...tasks.current.values()]);
      return;
    }
    if (flushTimer.current !== null) return;
    flushTimer.current = window.setTimeout(() => { flushTimer.current = null; setUps([...tasks.current.values()]); }, 200);
  }, []);
  const patch = useCallback((id: number, p: Partial<UpTask>, now = true) => {
    const cur = tasks.current.get(id);
    if (!cur) return;
    tasks.current.set(id, { ...cur, ...p });
    flush(now);
  }, [flush]);

  const pump = useCallback(() => {
    while (running.current < 3 && queue.current.length) {
      const id = queue.current.shift()!;
      const task = tasks.current.get(id);
      if (!task || task.state !== "wait") continue;
      running.current++;
      let lastT = performance.now();
      let lastL = task.loaded;
      let speed = 0;
      const target = task.mode === "keep" ? keepName(task.file.name, task.n ?? 1) : task.file.name;
      const h = send(task.dir, task.file, (loaded) => {
        const now = performance.now();
        const dt = now - lastT;
        if (dt >= 500) {
          const inst = ((loaded - lastL) * 1000) / dt;
          speed = speed ? speed * 0.6 + inst * 0.4 : inst;
          lastT = now; lastL = loaded;
        }
        patch(id, { loaded, speed }, false);
      }, task.mode === "overwrite", target);
      handles.current.set(id, h);
      patch(id, { state: "run", resumable: h.resumable, error: undefined });
      h.promise.then(
        () => { patch(id, { state: "ok", loaded: task.size, speed: 0, name: target }); doneCb.current(task.dir); },
        (e: Error & { code?: string }) => {
          const cur = tasks.current.get(id);
          // 暂停和取消时状态已经由按钮设好了，不要覆盖成失败。
          if (cur && (cur.state === "paused" || cur.state === "canceled")) return;
          if (e.code === "exists" && cur?.mode === "keep" && (cur.n ?? 1) < 99) {
            // 另起的名字也有了：换下一个编号接着试。
            tasks.current.set(id, { ...cur, n: (cur.n ?? 1) + 1, state: "wait", loaded: 0 });
            queue.current.push(id);
            return;
          }
          patch(id, { state: "err", error: e.message, code: e.code, speed: 0, conflict: e.code === "exists" && !cur?.mode });
        },
      ).finally(() => {
        // 暂停的保留句柄，取消时用它放弃服务器上的分片会话。
        if (tasks.current.get(id)?.state !== "paused") handles.current.delete(id);
        running.current--;
        pump();
      });
    }
  }, [patch, send]);

  /** 加入队列：先按层级建子目录，再上传。 */
  const enqueue = useCallback(async (base: string, list: PendingFile[]) => {
    const dirs = new Set<string>();
    for (const p of list) {
      const segs = p.rel.split("/").filter(Boolean);
      for (let i = 1; i <= segs.length; i++) dirs.add(segs.slice(0, i).join("/"));
    }
    const sorted = [...dirs].sort((a, b) => a.split("/").length - b.split("/").length || a.localeCompare(b));
    for (const d of sorted) {
      const i = d.lastIndexOf("/");
      const parent = i < 0 ? base : join(base, d.slice(0, i));
      // 目录已经存在时会报错，忽略；真的建不出来时，后面的上传会报出原因。
      await api.mkdir(parent, d.slice(i + 1)).catch(() => undefined);
    }
    const files = list.filter((p) => p.file.name !== "");
    if (!files.length) { if (sorted.length) doneCb.current(base); return; }
    // 清掉已经结束的旧记录。
    if (!keep) for (const [id, x] of tasks.current) if (x.state === "ok" || x.state === "canceled") tasks.current.delete(id);
    for (const p of files) {
      const id = ++seq.current;
      tasks.current.set(id, { id, name: p.file.name, dir: p.rel ? join(base, p.rel) : base, size: p.file.size, loaded: 0, speed: 0, state: "wait", file: p.file, resumable: false });
      queue.current.push(id);
    }
    flush(true);
    pump();
  }, [flush, pump, keep]);

  const pause = useCallback((id: number) => {
    patch(id, { state: "paused", speed: 0 });
    handles.current.get(id)?.abort(false);
  }, [patch]);
  const resume = useCallback((id: number) => {
    handles.current.delete(id);
    patch(id, { state: "wait", error: undefined });
    queue.current.push(id);
    pump();
  }, [patch, pump]);
  const cancel = useCallback((id: number) => {
    const cur = tasks.current.get(id);
    if (!cur) return;
    const h = handles.current.get(id);
    patch(id, { state: "canceled", speed: 0 });
    // 进行中的直接停下；暂停中的分片上传会放弃服务器上的会话。
    h?.abort(true);
    if (cur.state === "paused") handles.current.delete(id);
    queue.current = queue.current.filter((x) => x !== id);
  }, [patch]);
  /** 同名冲突的处理：覆盖、都保留重新排队；跳过就是取消。ids 为空时处理全部冲突项。 */
  const resolve = useCallback((mode: ConflictMode | "skip", ids?: number[]) => {
    for (const [id, x] of tasks.current) {
      if (!x.conflict || x.state !== "err" || (ids && !ids.includes(id))) continue;
      if (mode === "skip") { tasks.current.set(id, { ...x, conflict: false, state: "canceled", error: undefined }); continue; }
      tasks.current.set(id, { ...x, conflict: false, mode, n: 1, state: "wait", error: undefined, loaded: 0 });
      handles.current.delete(id);
      queue.current.push(id);
    }
    flush(true);
    pump();
  }, [flush, pump]);
  const clearFinished = useCallback(() => {
    for (const [id, x] of tasks.current) if (x.state === "ok" || x.state === "canceled" || x.state === "err") tasks.current.delete(id);
    flush(true);
  }, [flush]);

  // 有上传进行中时离开页面要提醒。
  useEffect(() => {
    const busy = ups.some((u) => u.state === "run" || u.state === "wait");
    if (!busy) return;
    const f = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener("beforeunload", f);
    return () => window.removeEventListener("beforeunload", f);
  }, [ups]);

  return { ups, enqueue, pause, resume, cancel, resolve, clearFinished };
}

/** 上传队列放在页面外壳上：离开文件页（去任务、分享、设置）时上传照常进行，进度面板也还在。 */
export interface Uploads extends ReturnType<typeof useUploads> {
  /** 订阅“某个目录里有文件传完了”，返回取消订阅的函数。 */
  onDone: (f: (dir: string) => void) => () => void;
  /** 显示进度面板。 */
  show: () => void;
}

const UploadsContext = createContext<Uploads | null>(null);

export function UploadsProvider({ children }: { children: ReactNode }) {
  const listeners = useRef(new Set<(dir: string) => void>());
  const u = useUploads((dir) => { for (const f of listeners.current) f(dir); });
  const [shown, setShown] = useState(false);
  const onDone = useCallback((f: (dir: string) => void) => { listeners.current.add(f); return () => { listeners.current.delete(f); }; }, []);
  const show = useCallback(() => setShown(true), []);
  return (
    <UploadsContext.Provider value={{ ...u, onDone, show }}>
      {children}
      {shown && u.ups.length > 0 && <UploadPanel ups={u.ups} pause={u.pause} resume={u.resume} cancel={u.cancel} resolve={u.resolve}
        onClose={() => { u.clearFinished(); setShown(false); }} />}
    </UploadsContext.Provider>
  );
}

export function useUploadsContext(): Uploads {
  const v = useContext(UploadsContext);
  if (!v) throw new Error("UploadsProvider 缺失");
  return v;
}

export function UploadPanel({ ups, pause, resume, cancel, resolve, onClose }: {
  ups: UpTask[]; pause: (id: number) => void; resume: (id: number) => void; cancel: (id: number) => void;
  resolve: (mode: ConflictMode | "skip", ids?: number[]) => void; onClose: () => void;
}) {
  const t = useT();
  const [min, setMin] = useState(false);
  const active = ups.filter((u) => u.state === "run" || u.state === "wait");
  const total = ups.reduce((s, u) => s + (u.state === "canceled" ? 0 : u.size), 0);
  const loaded = ups.reduce((s, u) => s + (u.state === "canceled" ? 0 : u.state === "ok" ? u.size : u.loaded), 0);
  const speed = ups.reduce((s, u) => s + (u.state === "run" ? u.speed : 0), 0);
  const failed = ups.filter((u) => u.state === "err").length;
  const conflicts = ups.filter((u) => u.state === "err" && u.conflict).length;
  const done = ups.filter((u) => u.state === "ok").length;
  const allOK = !active.length && !failed && ups.every((u) => u.state === "ok" || u.state === "canceled");
  const state = active.length ? "run" : failed ? "err" : "ok";
  const pct = total ? Math.min(100, (loaded / total) * 100) : allOK ? 100 : 0;
  // 全部传完、没有失败时，几秒后自动收起面板；鼠标停在上面或者展开看过列表就不自动关。
  const touched = useRef(false);
  const hover = useRef(false);
  const close = useRef(onClose);
  close.current = onClose;
  useEffect(() => {
    if (!allOK) return;
    const id = window.setTimeout(() => { if (!touched.current && !hover.current) close.current(); }, 5000);
    return () => window.clearTimeout(id);
  }, [allOK]);
  return (
    <aside className={"uploads " + state + (min ? " min" : "")} aria-label={t("上传")}
      onPointerEnter={() => { hover.current = true; }} onPointerLeave={() => { hover.current = false; }}>
      <div className="uploads-head">
        <span className="uploads-ic" aria-hidden="true">
          {state === "run" ? <LoaderCircle className="spin" /> : state === "err" ? <CircleAlert /> : <CircleCheck />}
        </span>
        <span className="uploads-title">
          <b>{state === "run" ? t("正在上传 {n} 个文件", { n: active.length }) : state === "err" ? t("{n} 个文件上传失败", { n: failed }) : t("上传完成")}</b>
          <span className="muted num">
            {state === "run" ? `${fmtSize(loaded)} / ${fmtSize(total)} · ${fmtSpeed(speed)}` : t("{n} 个文件 · {size}", { n: done, size: fmtSize(total) })}
          </span>
        </span>
        <button className="icon-btn sm round" onClick={() => { touched.current = true; setMin(!min); }} aria-expanded={!min} aria-label={min ? t("展开") : t("收起")} title={min ? t("展开") : t("收起")}>
          {min ? <ChevronUp /> : <ChevronDown />}
        </button>
        {!active.length && <button className="icon-btn sm round" onClick={onClose} aria-label={t("关闭")} title={t("关闭")}><X /></button>}
        {state === "run" && <span className="uploads-total" role="progressbar" aria-label={t("总进度")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.floor(pct)}><i style={{ width: pct + "%" }} /></span>}
      </div>
      {!min && conflicts > 1 && (
        <div className="uploads-conflicts">
          <span className="grow">{t("{n} 个文件和已有文件同名", { n: conflicts })}</span>
          <button className="btn sm" onClick={() => resolve("overwrite")}>{t("全部覆盖")}</button>
          <button className="btn sm" onClick={() => resolve("keep")}>{t("全部保留")}</button>
          <button className="btn sm" onClick={() => resolve("skip")}>{t("全部跳过")}</button>
        </div>
      )}
      {!min && (
        <ul className="uploads-list" role="list">
          {ups.map((u) => {
            const pct = u.size ? Math.min(100, (u.loaded / u.size) * 100) : u.state === "ok" ? 100 : 0;
            return (
              <li key={u.id} className={"up-item" + (u.state === "err" ? " err" : "")}>
                <div className="row">
                  {u.state === "ok" ? <CircleCheck style={{ color: "var(--ok)" }} /> : u.state === "err" ? <CircleAlert style={{ color: "var(--crit)" }} />
                    : u.state === "paused" ? <CirclePause className="muted" /> : <Upload className="muted" />}
                  <span className="grow ellipsis" title={u.dir === "/" ? u.name : u.dir + "/" + u.name}>{u.name}</span>
                  <span className="muted num" style={{ fontSize: 12 }}>
                    {u.state === "err" ? t("失败") : u.state === "wait" ? t("等待中") : u.state === "paused" ? t("已暂停") : u.state === "canceled" ? t("已取消")
                      : u.state === "run" ? `${Math.floor(pct)}% · ${fmtSpeed(u.speed)}` : fmtSize(u.size)}
                  </span>
                  {u.state === "run" && u.resumable && <button className="icon-btn sm bare" onClick={() => pause(u.id)} aria-label={t("暂停")} title={t("暂停")}><Pause /></button>}
                  {u.state === "paused" && <button className="icon-btn sm bare" onClick={() => resume(u.id)} aria-label={t("继续")} title={t("继续")}><Play /></button>}
                  {u.state === "err" && !u.conflict && <button className="icon-btn sm bare" onClick={() => resume(u.id)} aria-label={t("重试")} title={t("重试")}><RotateCw /></button>}
                  {(u.state === "run" || u.state === "wait" || u.state === "paused") && <button className="icon-btn sm bare" onClick={() => cancel(u.id)} aria-label={t("取消")} title={t("取消")}><X /></button>}
                </div>
                {u.state === "err" && u.conflict ? (
                  <div className="up-conflict">
                    <span className="grow">{t("已经有同名文件")}</span>
                    <button className="btn sm" onClick={() => resolve("overwrite", [u.id])}>{t("覆盖")}</button>
                    <button className="btn sm" onClick={() => resolve("keep", [u.id])} title={t("另存为 {name}", { name: keepName(u.file.name, 1) })}>{t("都保留")}</button>
                    <button className="btn sm" onClick={() => resolve("skip", [u.id])}>{t("跳过")}</button>
                  </div>
                ) : u.state === "err" ? <span style={{ color: "var(--crit)", fontSize: 12 }}>{u.error}</span>
                  : u.state !== "canceled" && u.state !== "ok" && <div className="bar" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.floor(pct)} aria-label={u.name}><i style={{ width: pct + "%" }} /></div>}
              </li>
            );
          })}
        </ul>
      )}
    </aside>
  );
}
