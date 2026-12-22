// 文件页的对话框：新建 / 重命名、删除、选择目标目录（复制、移动、解压）、批量重命名、离线下载、目录密码。
import { Select } from "../../components/Select";
import { useEffect, useMemo, useRef, useState } from "react";
import { Check, ChevronDown, ChevronRight, CircleAlert, Fingerprint, Folder, FolderOpen, House, LoaderCircle, Lock, LockOpen, Trash2 } from "lucide-react";
import { api, type ApiError, type Conflict, type DeleteMode, type Tool } from "../../api";
import { getAssertion, passkeySupported } from "../../webauthn";
import { t, useT } from "../../i18n";
import { join, splitExt } from "../../paths";
import { Modal, Pills, SwitchRow, toast, toastErr } from "../../components/ui";

/** 提示“已创建任务”，登录用户可以直接跳到任务页。 */
export function taskToast(goTasks?: () => void, n = 1) {
  toast(n > 1 ? t("已创建 {n} 个任务", { n }) : t("已创建任务"), "ok", goTasks ? { label: t("查看任务"), run: goTasks } : undefined);
}

export function NameDialog({ title, initial, action, onClose, onSubmit }: { title: string; initial: string; action: string; onClose: () => void; onSubmit: (name: string) => Promise<void> }) {
  const t = useT();
  const [name, setName] = useState(initial);
  const [busy, setBusy] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const el = input.current;
    if (!el) return;
    el.focus();
    const dot = initial.lastIndexOf(".");
    el.setSelectionRange(0, dot > 0 ? dot : initial.length);
  }, [initial]);
  const submit = async () => {
    setBusy(true);
    try { await onSubmit(name.trim()); onClose(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const bad = !name.trim() || /[/\\]/.test(name) || name.trim() === initial;
  return (
    <Modal title={title} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || bad} onClick={submit}>{action}</button>
    </>}>
      <form onSubmit={(e) => { e.preventDefault(); if (!bad) submit(); }} className="field">
        <label htmlFor="nm">{t("名称")}</label>
        <input id="nm" ref={input} className="input" value={name} onChange={(e) => setName(e.target.value)} spellCheck={false} />
      </form>
    </Modal>
  );
}

/** 删除确认。mode 说明这里删除会怎样；能放回收站时可以选择不放、直接彻底删除。 */
export function DeleteDialog({ names, mode = "permanent", days = 0, onClose, onConfirm }: { names: string[]; mode?: DeleteMode; days?: number; onClose: () => void; onConfirm: (permanent: boolean) => Promise<void> }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [forever, setForever] = useState(false);
  const note = mode === "native" ? t("会放进网盘自带的回收站，要恢复的话到网盘里操作。")
    : mode === "trash" && !forever ? (days ? t("会移到回收站，{n} 天内可以恢复。", { n: days }) : t("会移到回收站，可以恢复。"))
    : t("删除后不能恢复。目录会连同里面的内容一起删除。");
  const safe = mode === "native" || (mode === "trash" && !forever);
  return (
    <Modal title={t("删除")} onClose={onClose} foot={<>
      <button className="btn" autoFocus onClick={onClose}>{t("取消")}</button>
      <button className="btn danger-solid" disabled={busy} onClick={async () => { setBusy(true); try { await onConfirm(forever); onClose(); } catch (e) { toastErr(e); } finally { setBusy(false); } }}>
        <Trash2 />{forever ? t("彻底删除") : t("删除")}
      </button>
    </>}>
      <p>{names.length === 1 ? t("要删除“{name}”吗？", { name: names[0] }) : t("要删除这 {n} 项吗？", { n: names.length })}</p>
      <div className={"note" + (safe ? "" : " warn")}>{safe ? <Trash2 /> : <CircleAlert />}<span>{note}</span></div>
      {mode === "trash" && <label className="check"><input type="checkbox" checked={forever} onChange={(e) => setForever(e.target.checked)} /><span>{t("不放回收站，直接彻底删除")}</span></label>}
    </Modal>
  );
}

// ---------- 目录树 ----------

type Node = string[] | "loading" | { error: string };

/** 目录在多选目录树里的状态：on 是选中了，in 是被选中的上级目录包含了。 */
export type DirMark = "on" | "in" | undefined;

/** 目录树：逐级展开，只列目录。value 是选中的路径；多选时用 marks 标出每个目录的状态，点击照样交给 onChange。 */
export function DirPicker({ value, onChange, initial = "/", marks }: { value: string; onChange: (p: string) => void; initial?: string; marks?: (p: string) => DirMark }) {
  const t = useT();
  const [nodes, setNodes] = useState<Record<string, Node>>({});
  const [open, setOpen] = useState<Set<string>>(() => {
    // 默认展开到起始目录。
    const s = new Set<string>(["/"]);
    const segs = initial.split("/").filter(Boolean);
    for (let i = 1; i < segs.length; i++) s.add("/" + segs.slice(0, i).join("/"));
    return s;
  });
  const loaded = useRef(new Set<string>());
  const load = (p: string) => {
    if (loaded.current.has(p)) return;
    loaded.current.add(p);
    setNodes((n) => ({ ...n, [p]: "loading" }));
    api.list(p).then(
      (r) => setNodes((n) => ({ ...n, [p]: r.items.filter((x) => x.is_dir).map((x) => x.name).sort((a, b) => a.localeCompare(b, undefined, { numeric: true })) })),
      (e) => setNodes((n) => ({ ...n, [p]: { error: (e as Error).message } })),
    );
  };
  useEffect(() => { open.forEach(load); }, [open]);
  const toggle = (p: string, force?: boolean) => setOpen((s) => {
    const n = new Set(s);
    const want = force ?? !n.has(p);
    if (want) n.add(p); else n.delete(p);
    return n;
  });

  const render = (p: string, label: React.ReactNode, depth: number): React.ReactNode => {
    const isOpen = open.has(p);
    const node = nodes[p];
    const mark = marks?.(p);
    const on = marks ? mark === "on" : value === p;
    return (
      <li key={p} role="treeitem" aria-expanded={isOpen} aria-selected={on} aria-level={depth + 1}>
        <div className={"tree-row" + (on ? " on" : "") + (mark === "in" ? " inside" : "")} style={{ paddingLeft: 6 + depth * 18 }}>
          <button type="button" className="tree-tog" tabIndex={-1} onClick={() => toggle(p)} aria-label={isOpen ? t("收起") : t("展开")}>
            {node === "loading" && isOpen ? <LoaderCircle className="spin" /> : isOpen ? <ChevronDown /> : <ChevronRight />}
          </button>
          <button type="button" className="tree-name" onClick={() => onChange(p)} onDoubleClick={() => toggle(p)}
            onKeyDown={(e) => {
              if (e.key === "ArrowRight") { e.preventDefault(); toggle(p, true); }
              else if (e.key === "ArrowLeft") { e.preventDefault(); toggle(p, false); }
            }}>
            {p === "/" ? <House /> : isOpen ? <FolderOpen /> : <Folder />}<span className="ellipsis grow">{label}</span>
            {mark === "on" && <Check className="tree-check" aria-hidden="true" />}
            {mark === "in" && <span className="tree-in">{t("已包含")}</span>}
          </button>
        </div>
        {isOpen && Array.isArray(node) && node.length > 0 && <ul role="group">{node.map((name) => render(join(p, name), name, depth + 1))}</ul>}
        {isOpen && node && !Array.isArray(node) && node !== "loading" && <div className="tree-err" style={{ paddingLeft: 30 + depth * 18 }}>{node.error}</div>}
      </li>
    );
  };
  return (
    <div className="tree glass-inset">
      <ul role="tree" aria-label={t("选择目标目录")}>{render("/", t("全部文件"), 0)}</ul>
    </div>
  );
}

export function ConflictPicker({ value, onChange }: { value: Conflict; onChange: (c: Conflict) => void }) {
  const t = useT();
  return (
    <div className="field">
      <span className="label" id="conflict-l">{t("目标已有同名文件时")}</span>
      <Pills label={t("目标已有同名文件时")} value={value} onChange={onChange}
        options={[{ v: "skip", label: t("跳过") }, { v: "overwrite", label: t("覆盖") }, { v: "rename", label: t("自动改名") }]} />
    </div>
  );
}

/** 复制或移动到另一个目录：创建一个任务。 */
export function CopyMoveDialog({ mode, dir, names, onClose, goTasks }: { mode: "copy" | "move"; dir: string; names: string[]; onClose: () => void; goTasks?: () => void }) {
  const t = useT();
  const [dst, setDst] = useState(dir);
  const [conflict, setConflict] = useState<Conflict>("skip");
  const [busy, setBusy] = useState(false);
  const same = dst === dir;
  const inside = names.some((n) => { const p = join(dir, n); return dst === p || dst.startsWith(p + "/"); });
  const submit = async () => {
    setBusy(true);
    try {
      const src = names.map((n) => join(dir, n));
      await (mode === "copy" ? api.copy(src, dst, conflict) : api.move(src, dst, conflict));
      taskToast(goTasks);
      onClose();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal wide title={mode === "copy" ? t("复制到…") : t("移动到…")} onClose={onClose} foot={<>
      <span className="grow muted ellipsis" style={{ fontSize: 13 }} title={dst}>{t("目标：{path}", { path: dst })}</span>
      <button className="btn primary" disabled={busy || same || inside} onClick={submit}>{mode === "copy" ? t("复制") : t("移动")}</button>
    </>}>
      <p className="dim">{names.length === 1 ? t("把“{name}”{verb}到：", { name: names[0], verb: mode === "copy" ? t("复制") : t("移动") }) : t("把 {n} 项{verb}到：", { n: names.length, verb: mode === "copy" ? t("复制") : t("移动") })}</p>
      <DirPicker value={dst} onChange={setDst} initial={dir} />
      {same && <div className="note"><CircleAlert /><span>{t("目标就是当前目录，请选另一个目录。")}</span></div>}
      {inside && <div className="note warn"><CircleAlert /><span>{t("不能放进它自己里面。")}</span></div>}
      <ConflictPicker value={conflict} onChange={setConflict} />
    </Modal>
  );
}

/** 粘贴或拖放：目标已经定了，只确认方向和同名时怎么办。目标可以在另一个存储里。 */
export function TransferConfirm({ mode, from, names, to, onClose, onDone, goTasks }: {
  mode: "copy" | "move"; from: string; names: string[]; to: string; onClose: () => void; onDone?: () => void; goTasks?: () => void;
}) {
  const t = useT();
  const same = from === to;
  // 复制到同一个目录只能另起名字。
  const [conflict, setConflict] = useState<Conflict>(same ? "rename" : "skip");
  const [busy, setBusy] = useState(false);
  const inside = names.some((n) => { const p = join(from, n); return to === p || to.startsWith(p + "/"); });
  const blocked = inside || (same && mode === "move");
  const submit = async () => {
    setBusy(true);
    try {
      const src = names.map((n) => join(from, n));
      await (mode === "copy" ? api.copy(src, to, conflict) : api.move(src, to, conflict));
      taskToast(goTasks);
      onDone?.();
      onClose();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const verb = mode === "copy" ? t("复制") : t("移动");
  return (
    <Modal title={mode === "copy" ? t("复制到这里") : t("移动到这里")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || blocked} onClick={submit} autoFocus>{verb}</button>
    </>}>
      <p className="dim">{names.length === 1 ? t("把“{name}”{verb}到：", { name: names[0], verb }) : t("把 {n} 项{verb}到：", { n: names.length, verb })}</p>
      <div className="xfer-route">
        <span className="mono ellipsis" title={from}>{from}</span>
        <ChevronRight aria-hidden="true" />
        <span className="mono ellipsis" title={to}><b>{to}</b></span>
      </div>
      {mode === "move" && !blocked && <p className="hint">{t("跨存储移动是逐个文件复制过去再删除原文件；失败或被跳过的文件会留在原处。")}</p>}
      {same && mode === "move" && <div className="note"><CircleAlert /><span>{t("目标就是原来的目录。")}</span></div>}
      {inside && <div className="note warn"><CircleAlert /><span>{t("不能放进它自己里面。")}</span></div>}
      {!same && <ConflictPicker value={conflict} onChange={setConflict} />}
    </Modal>
  );
}

/** 压缩成一个 zip 存进网盘：创建一个任务。 */
export function CompressDialog({ dir, names, initial, onClose, goTasks }: { dir: string; names: string[]; initial: string; onClose: () => void; goTasks?: () => void }) {
  const t = useT();
  const [dst, setDst] = useState(dir);
  const [name, setName] = useState(initial);
  const [busy, setBusy] = useState(false);
  const file = /\.zip$/i.test(name.trim()) ? name.trim() : name.trim() + ".zip";
  const submit = async () => {
    setBusy(true);
    try { await api.compress(names.map((n) => join(dir, n)), dst, file); taskToast(goTasks); onClose(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal wide title={t("压缩到…")} onClose={onClose} foot={<>
      <span className="grow muted ellipsis" style={{ fontSize: 13 }} title={join(dst, file)}>{name.trim() && t("目标：{path}", { path: join(dst, file) })}</span>
      <button className="btn primary" disabled={busy || !name.trim()} onClick={submit}>{t("压缩")}</button>
    </>}>
      <form className="field" onSubmit={(e) => { e.preventDefault(); if (name.trim() && !busy) submit(); }}>
        <label htmlFor="zip-name">{t("压缩包的名字")}</label>
        <div className="inline-num"><input id="zip-name" className="input" style={{ flex: 1, width: "auto" }} value={name} maxLength={200} autoComplete="off" spellCheck={false} onChange={(e) => setName(e.target.value)} /><span>.zip</span></div>
      </form>
      <p className="dim">{names.length === 1 ? t("把“{name}”压缩后存到：", { name: names[0] }) : t("把选中的 {n} 项压缩后存到：", { n: names.length })}</p>
      <DirPicker value={dst} onChange={setDst} initial={dir} />
    </Modal>
  );
}

/** 解压到某个目录：创建一个任务。 */
export function DecompressDialog({ path, dir, onClose, goTasks }: { path: string; dir: string; onClose: () => void; goTasks?: () => void }) {
  const t = useT();
  const [dst, setDst] = useState(dir);
  const [newDir, setNewDir] = useState(true);
  const [conflict, setConflict] = useState<Conflict>("skip");
  const [busy, setBusy] = useState(false);
  const name = path.slice(path.lastIndexOf("/") + 1);
  const submit = async () => {
    setBusy(true);
    try { await api.decompress(path, dst, newDir, conflict); taskToast(goTasks); onClose(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal wide title={t("解压到…")} onClose={onClose} foot={<>
      <span className="grow muted ellipsis" style={{ fontSize: 13 }} title={dst}>{t("目标：{path}", { path: newDir ? join(dst, splitExt(name)[0]) : dst })}</span>
      <button className="btn primary" disabled={busy} onClick={submit}>{t("解压")}</button>
    </>}>
      <p className="dim">{t("把“{name}”解压到：", { name })}</p>
      <DirPicker value={dst} onChange={setDst} initial={dir} />
      <SwitchRow checked={newDir} onChange={setNewDir} label={t("解压到以压缩包命名的新文件夹")} />
      <ConflictPicker value={conflict} onChange={setConflict} />
    </Modal>
  );
}

// ---------- 批量重命名 ----------

type Mode = "find" | "regex" | "seq";

/** 按规则算出新名字。出错（正则写错）时抛出。 */
function renameOne(name: string, i: number, o: { mode: Mode; find: string; repl: string; ignoreCase: boolean; tpl: string; pad: number; start: number; keepExt: boolean }): string {
  const [base, ext] = o.keepExt ? splitExt(name) : [name, ""];
  let out = base;
  if (o.mode === "find") {
    if (o.find) {
      if (o.ignoreCase) out = base.replace(new RegExp(o.find.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "gi"), () => o.repl);
      else out = base.split(o.find).join(o.repl);
    }
  } else if (o.mode === "regex") {
    if (o.find) out = base.replace(new RegExp(o.find, o.ignoreCase ? "gi" : "g"), o.repl);
  } else {
    const n = String(o.start + i).padStart(o.pad, "0");
    out = o.tpl.split("{n}").join(n).split("{name}").join(base);
  }
  return out + ext;
}

export function BatchRenameDialog({ dir, names, existing, onClose, goTasks }: { dir: string; names: string[]; existing: string[]; onClose: () => void; goTasks?: () => void }) {
  const t = useT();
  const [mode, setMode] = useState<Mode>("find");
  const [find, setFind] = useState("");
  const [repl, setRepl] = useState("");
  const [ignoreCase, setIgnoreCase] = useState(false);
  const [tpl, setTpl] = useState("{name} {n}");
  const [pad, setPad] = useState(2);
  const [start, setStart] = useState(1);
  const [keepExt, setKeepExt] = useState(true);
  const [busy, setBusy] = useState(false);

  const preview = useMemo(() => {
    let err = "";
    const rows = names.map((from, i) => {
      let to = from;
      try { to = renameOne(from, i, { mode, find, repl, ignoreCase, tpl, pad, start, keepExt }); } catch (e) { err = (e as Error).message; }
      return { from, to, problem: "" as "" | "invalid" | "dup" | "exists" };
    });
    // 冲突：新名字和别的新名字重复，或者和目录里没参与改名的文件重名。
    const others = new Set(existing.filter((n) => !names.includes(n)).map((n) => n.toLowerCase()));
    const count = new Map<string, number>();
    for (const r of rows) count.set(r.to.toLowerCase(), (count.get(r.to.toLowerCase()) ?? 0) + 1);
    for (const r of rows) {
      if (!r.to.trim() || /[/\\]/.test(r.to) || r.to === "." || r.to === "..") r.problem = "invalid";
      else if ((count.get(r.to.toLowerCase()) ?? 0) > 1) r.problem = "dup";
      else if (r.to !== r.from && others.has(r.to.toLowerCase())) r.problem = "exists";
    }
    return { rows, err };
  }, [names, existing, mode, find, repl, ignoreCase, tpl, pad, start, keepExt]);

  const changed = preview.rows.filter((r) => r.to !== r.from);
  const bad = preview.rows.some((r) => r.problem) || !!preview.err;
  const submit = async () => {
    setBusy(true);
    try { await api.batchRename(dir, changed.map((r) => ({ from: r.from, to: r.to }))); taskToast(goTasks); onClose(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const problemText = { "": "", invalid: t("名字不合法"), dup: t("重复"), exists: t("已存在") };

  return (
    <Modal wide title={t("批量重命名")} onClose={onClose} foot={<>
      <span className="grow muted" style={{ fontSize: 13 }}>{t("{n} 项会改名", { n: changed.length })}</span>
      <button className="btn primary" disabled={busy || bad || !changed.length} onClick={submit}>{t("重命名")}</button>
    </>}>
      <Pills label={t("方式")} value={mode} onChange={setMode}
        options={[{ v: "find", label: t("查找替换") }, { v: "regex", label: t("正则替换") }, { v: "seq", label: t("序号") }]} />
      {mode !== "seq" ? (
        <div className="form-grid">
          <div className="field">
            <label htmlFor="br-f">{mode === "regex" ? t("正则表达式") : t("查找")}</label>
            <input id="br-f" className="input mono" value={find} onChange={(e) => setFind(e.target.value)} spellCheck={false} autoFocus />
          </div>
          <div className="field">
            <label htmlFor="br-r">{t("替换为")}</label>
            <input id="br-r" className="input mono" value={repl} onChange={(e) => setRepl(e.target.value)} spellCheck={false} />
            {mode === "regex" && <span className="hint">{t("可以用 $1、$2 引用捕获组")}</span>}
          </div>
          <label className="check full"><input type="checkbox" checked={ignoreCase} onChange={(e) => setIgnoreCase(e.target.checked)} />{t("忽略大小写")}</label>
        </div>
      ) : (
        <div className="form-grid">
          <div className="field full">
            <label htmlFor="br-t">{t("名字模板")}</label>
            <input id="br-t" className="input mono" value={tpl} onChange={(e) => setTpl(e.target.value)} spellCheck={false} autoFocus />
            <span className="hint">{t("{n} 换成序号，{name} 换成原来的名字（不含扩展名）")}</span>
          </div>
          <div className="field">
            <label htmlFor="br-s">{t("起始号")}</label>
            <input id="br-s" className="input" type="number" value={start} onChange={(e) => setStart(Number(e.target.value) || 0)} />
          </div>
          <div className="field">
            <label htmlFor="br-p">{t("补零到几位")}</label>
            <input id="br-p" className="input" type="number" min={1} max={10} value={pad} onChange={(e) => setPad(Math.max(1, Math.min(10, Number(e.target.value) || 1)))} />
          </div>
        </div>
      )}
      <label className="check"><input type="checkbox" checked={keepExt} onChange={(e) => setKeepExt(e.target.checked)} />{t("保留扩展名")}</label>
      {preview.err && <div className="note crit" role="alert"><CircleAlert /><span>{t("正则表达式有误：{err}", { err: preview.err })}</span></div>}
      <div className="table-wrap glass-inset" style={{ maxHeight: 280 }}>
        <table className="table">
          <caption className="sr-only">{t("改名预览")}</caption>
          <thead><tr><th scope="col">{t("原名")}</th><th scope="col">{t("新名")}</th><th scope="col"><span className="sr-only">{t("状态")}</span></th></tr></thead>
          <tbody>
            {preview.rows.map((r) => (
              <tr key={r.from} className={r.problem ? "bad" : r.to === r.from ? "same" : ""}>
                <td className="mono ellipsis" title={r.from}>{r.from}</td>
                <td className="mono ellipsis" title={r.to}>{r.to}</td>
                <td>{r.problem ? <span className="badge crit">{problemText[r.problem]}</span> : r.to === r.from ? <span className="badge off">{t("不变")}</span> : null}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Modal>
  );
}

// ---------- 离线下载 ----------

export function OfflineDialog({ dir, onClose, goTasks }: { dir: string; onClose: () => void; goTasks?: () => void }) {
  const t = useT();
  const [tools, setTools] = useState<Tool[] | null>(null);
  const [tool, setTool] = useState("");
  const [urls, setUrls] = useState("");
  const [torrent, setTorrent] = useState<File | null>(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    api.offlineTools().then((l) => { setTools(l ?? []); if (l?.length) setTool(l[0].slug); }).catch((e) => { setTools([]); toastErr(e); });
  }, []);
  const list = urls.split(/\s+/).map((s) => s.trim()).filter(Boolean);
  const submit = async () => {
    setBusy(true);
    try {
      let n = 0;
      if (list.length) n += (await api.offline(list, dir, tool)).tasks?.length ?? list.length;
      if (torrent) { await api.offlineTorrent(torrent, dir, tool); n++; }
      taskToast(goTasks, n);
      onClose();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal wide title={t("离线下载")} onClose={onClose} foot={<>
      <span className="grow muted ellipsis" style={{ fontSize: 13 }} title={dir}>{t("保存到：{path}", { path: dir })}</span>
      <button className="btn primary" disabled={busy || !tool || (!list.length && !torrent)} onClick={submit}>{t("开始下载")}</button>
    </>}>
      <div className="field">
        <label htmlFor="off-u">{t("链接")}</label>
        <textarea id="off-u" className="textarea mono" rows={5} value={urls} onChange={(e) => setUrls(e.target.value)} spellCheck={false} autoFocus
          placeholder={"https://example.com/file.iso\nmagnet:?xt=urn:btih:…"} />
        <span className="hint">{t("每行一个，支持 http(s) 地址和磁力链")}</span>
      </div>
      <div className="field">
        <label htmlFor="off-t">{t("种子文件")}</label>
        <input id="off-t" type="file" accept=".torrent,application/x-bittorrent" className="input file-input" onChange={(e) => setTorrent(e.target.files?.[0] ?? null)} />
      </div>
      <div className="field">
        <label htmlFor="off-tool">{t("下载工具")}</label>
        {tools === null ? <span className="muted">…</span> : tools.length === 0 ? (
          <div className="note warn"><CircleAlert /><span>{t("没有可用的下载工具，请管理员在“设置 → 离线下载”里启用。")}</span></div>
        ) : (
          <Select id="off-tool" className="select" value={tool} onChange={(e) => setTool(e.target.value)}>
            {tools.map((x) => <option key={x.slug} value={x.slug}>{t(x.name)}</option>)}
          </Select>
        )}
      </div>
    </Modal>
  );
}

// ---------- 目录密码 ----------

export function UnlockForm({ path, onUnlocked }: { path: string; onUnlocked: () => void }) {
  const t = useT();
  const [pwd, setPwd] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const submit = async () => {
    setBusy(true); setErr("");
    try { await api.unlock(path, pwd); onUnlocked(); } catch (e) { setErr((e as Error).message); setPwd(""); } finally { setBusy(false); }
  };
  return (
    <div className="lb-empty">
      <Lock />
      <b>{t("这个目录需要密码")}</b>
      <form className="unlock-form" onSubmit={(e) => { e.preventDefault(); if (pwd) submit(); }}>
        <label htmlFor="dir-pwd" className="sr-only">{t("目录密码")}</label>
        <input id="dir-pwd" className="input" type="password" autoComplete="off" value={pwd} onChange={(e) => setPwd(e.target.value)} autoFocus placeholder={t("目录密码")} />
        <button className="btn primary" type="submit" disabled={busy || !pwd}><LockOpen />{t("解锁")}</button>
      </form>
      {err && <span role="alert" style={{ color: "var(--crit)" }}>{err}</span>}
    </div>
  );
}

/** 加密库空闲锁定后的解锁框：用登录密码解锁。 */
export function VaultUnlockForm({ path, onUnlocked }: { path: string; onUnlocked: () => void }) {
  const t = useT();
  // 当前用户能用哪些方式：加了 Passkey（并且浏览器支持）就能用 Passkey；绑定了动态码就输动态码，否则输登录密码。
  const [ways, setWays] = useState<{ totp: boolean; passkey: boolean } | null>(null);
  const [val, setVal] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  useEffect(() => {
    let live = true;
    api.me().then((m) => { if (live) setWays({ totp: m.totp, passkey: (m.passkeys ?? []).length > 0 && passkeySupported() }); })
      .catch(() => { if (live) setWays({ totp: false, passkey: false }); });
    return () => { live = false; };
  }, []);
  const code = !!ways?.totp;
  const run = async (f: () => Promise<unknown>) => {
    setBusy(true); setErr("");
    try { await f(); onUnlocked(); } catch (e) {
      if ((e as ApiError).code !== "aborted") setErr((e as Error).message);
      setVal("");
    } finally { setBusy(false); }
  };
  const submit = () => run(() => api.vaultUnlock(path, code ? { code: val } : { password: val }));
  const passkey = () => run(async () => {
    const b = await api.vaultPasskey();
    const credential = await getAssertion(b.options);
    await api.vaultUnlock(path, { ceremony: b.ceremony, credential });
  });
  return (
    <div className="lb-empty vault-lock">
      <Lock />
      <b>{t("加密库已锁定")}</b>
      <span>{t("这个加密库设了空闲自动锁定，验证身份后才能查看。")}</span>
      {ways?.passkey && (
        <>
          <button type="button" className="btn primary vault-pk" onClick={passkey} disabled={busy}><Fingerprint />{t("用 Passkey 解锁")}</button>
          <span className="vault-or">{t("或者")}</span>
        </>
      )}
      {ways && (
        <form className="unlock-form" onSubmit={(e) => { e.preventDefault(); if (val) submit(); }}>
          <input type="text" name="username" autoComplete="username" hidden readOnly />
          <label htmlFor="vault-pwd" className="sr-only">{code ? t("动态码") : t("登录密码")}</label>
          {code
            ? <input id="vault-pwd" key="code" className="input mono" autoFocus={!ways.passkey} inputMode="numeric" autoComplete="one-time-code" maxLength={8} value={val}
              onChange={(e) => setVal(e.target.value.replace(/\D/g, ""))} placeholder={t("验证器 App 里的 6 位动态码")} />
            : <input id="vault-pwd" key="pwd" className="input" type="password" autoComplete="current-password" value={val}
              onChange={(e) => setVal(e.target.value)} autoFocus={!ways.passkey} placeholder={t("登录密码")} />}
          <button className={"btn" + (ways.passkey ? "" : " primary")} type="submit" disabled={busy || !val}><LockOpen />{t("解锁")}</button>
        </form>
      )}
      {err && <span role="alert" style={{ color: "var(--crit)" }}>{err}</span>}
    </div>
  );
}
