// 搜索结果：条件是一排可以点掉的标签，都写在地址栏里（见 search.ts）；结果直接能右键操作、打开所在目录。
import { useCallback, useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  ArrowLeft, Check, ChevronDown, CircleAlert, ClipboardCopy, Copy, Download, Ellipsis, ExternalLink, Eye, FolderInput, FolderOpen, Info, Link as LinkIcon, Pencil, Scissors, Search, Share2, Star, StarOff, Trash2, X,
} from "lucide-react";
import { api, signedURL, type SearchHit, type SearchReply } from "../../api";
import { ContextMenu, Empty, Modal, copyText, fmtSize, fmtUnix, toast, useNarrow, type CtxItem } from "../../components/ui";
import { ShareDialog } from "../../components/ShareDialog";
import { FileIcon } from "../../fileicon";
import { isFavorite, toggleFavorites, useFavorites } from "../../favorites";
import { useT } from "../../i18n";
import { join, parentOf, urlFromPath } from "../../paths";
import { noQuery, searchParams, searchURL, sizeChoices, sizeLabel, sortChoices, timeChoices, timeLabel, typeChoices, typeLabel, type Choice, type SearchQuery } from "../../search";
import { DetailsDialog } from "./DetailsDialog";
import { CopyMoveDialog, DeleteDialog, DirPicker, NameDialog } from "./dialogs";
import { setClip } from "./clipboard";

type Dialog = { kind: "rename" | "delete" | "copy" | "move" | "share" | "details"; hit: SearchHit } | { kind: "dates" } | { kind: "dir" };

export function SearchView({ query, path, guest, admin, goTasks, onUndo, onTask, onStorage }: {
  query: SearchQuery; path: string; guest: boolean; admin: boolean; goTasks?: () => void;
  onUndo: (ids: number[]) => Promise<void>; onTask: () => void; onStorage: (path: string, mode: "edit" | "icon") => void;
}) {
  const t = useT();
  const nav = useNavigate();
  const narrow = useNarrow();
  const favs = useFavorites();
  const [res, setRes] = useState<SearchReply | null>(null);
  const [err, setErr] = useState("");
  const [cur, setCur] = useState("");
  const [menu, setMenu] = useState<{ x: number; y: number; label: string; title?: string; sub?: string; items: CtxItem[] } | null>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const list = useRef<HTMLUListElement>(null);

  const seq = useRef(0);
  const key = JSON.stringify([path, query]);
  const load = useCallback(async () => {
    const n = ++seq.current;
    const [p, q] = JSON.parse(key) as [string, SearchQuery];
    try {
      const r = await api.search(searchParams(p, q));
      if (n !== seq.current) return;
      if (q.sort === "name") r.hits.sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: "base" }));
      setRes(r); setErr("");
    } catch (e) { if (n === seq.current) { setErr((e as Error).message); setRes(null); } }
  }, [key]);
  // 换条件时先留着原来的结果，新的到了再换，页面不闪。
  useEffect(() => { load(); return () => { seq.current++; }; }, [load]);
  const later = () => window.setTimeout(load, 700); // 删除之后索引在后台更新，等它一下

  const set = (part: Partial<SearchQuery>, to = path) => {
    const next = { ...query, ...part };
    // 条件都去掉了，就回到这个目录。
    nav(searchURL(to, next.q || next.type || next.size || next.time ? next : noQuery));
  };
  const go = (h: SearchHit, open: boolean) => {
    if (open && h.is_dir) nav(urlFromPath(h.path));
    else nav(urlFromPath(parentOf(h.path)), { state: { focus: h.name, open } });
  };

  // ---- 条件 ----
  const pick = (e: React.MouseEvent, label: string, items: CtxItem[]) => {
    const r = e.currentTarget.getBoundingClientRect();
    setMenu({ x: r.left, y: r.bottom + 6, label, title: label, items });
  };
  const tick = (on: boolean) => (on ? <Check /> : <span className="menu-gap" />);
  const choose = (list: Choice[], now: string, on: (v: string) => void): CtxItem[] => list.map((c) => ({ label: c.label, icon: tick(c.v === now), onClick: () => on(c.v) }));
  const ups = path.split("/").filter(Boolean).map((_, i, a) => "/" + a.slice(0, i + 1).join("/")).reverse();
  const filters: { id: string; name: string; value: string; clear: () => void; items: CtxItem[] }[] = [
    { id: "type", name: t("类型"), value: query.type && typeLabel(query.type), clear: () => set({ type: "" }), items: choose(typeChoices(), query.type, (type) => set({ type })) },
    { id: "size", name: t("大小"), value: query.size && sizeLabel(query.size), clear: () => set({ size: "" }), items: choose(sizeChoices(), query.size, (size) => set({ size })) },
    { id: "time", name: t("修改时间"), value: query.time && timeLabel(query.time), clear: () => set({ time: "" }),
      items: [...choose(timeChoices(), query.time, (time) => set({ time })), { label: t("自己选日期…"), icon: tick(query.time.includes("~")), onClick: () => setDialog({ kind: "dates" }) }] },
    { id: "dir", name: t("所在目录"), value: path === "/" ? "" : path, clear: () => set({}, "/"),
      items: [...choose([{ v: "/", label: t("全部文件") }, ...ups.reverse().map((v) => ({ v, label: v }))], path, (v) => set({}, v)), { label: "", sep: true }, { label: t("选别的目录…"), icon: <FolderInput />, onClick: () => setDialog({ kind: "dir" }) }] },
  ];
  const sortName = sortChoices().find((c) => c.v === query.sort)?.label ?? t("相关度");

  // ---- 结果上的操作 ----
  const at = (h: SearchHit) => res?.dirs[parentOf(h.path)];
  const url = (h: SearchHit, attach = false) => signedURL(h.path, h.sign, attach);
  const menuFor = (h: SearchHit): CtxItem[] => {
    const can = (a: string) => !h.mount && !!at(h)?.perms.includes(a);
    const out: CtxItem[] = [{ label: t("打开"), icon: h.is_dir ? <FolderOpen /> : <Eye />, onClick: () => go(h, true) }];
    if (h.is_dir || h.sign) out.push({ label: t("在新标签打开"), icon: <ExternalLink />, href: h.is_dir ? urlFromPath(h.path) : url(h), target: "_blank" });
    out.push({ label: t("打开所在目录"), icon: <FolderOpen />, onClick: () => go(h, false) });
    if (h.sign) {
      out.push({ label: t("下载"), icon: <Download />, href: url(h, true) });
      out.push({ label: t("复制链接"), icon: <LinkIcon />, onClick: () => copyText(location.origin + url(h), t("已复制链接")) });
    }
    out.push({ label: "", sep: true });
    const n = out.length;
    if (can("rename")) out.push({ label: t("重命名"), icon: <Pencil />, onClick: () => setDialog({ kind: "rename", hit: h }) });
    if (can("copy")) out.push({ label: t("复制到…"), icon: <Copy />, onClick: () => setDialog({ kind: "copy", hit: h }) });
    if (can("move")) out.push({ label: t("移动到…"), icon: <FolderInput />, onClick: () => setDialog({ kind: "move", hit: h }) });
    if (can("move")) out.push({ label: t("剪切"), icon: <Scissors />, onClick: () => clipTo(h, "cut") });
    if (can("copy")) out.push({ label: t("复制"), icon: <ClipboardCopy />, onClick: () => clipTo(h, "copy") });
    if (!guest && can("share")) out.push({ label: t("分享"), icon: <Share2 />, onClick: () => setDialog({ kind: "share", hit: h }) });
    if (!guest) out.push(isFavorite(favs, h.path) ? { label: t("取消收藏"), icon: <StarOff />, onClick: () => toggleFavorites([h.path]) } : { label: t("加入收藏"), icon: <Star />, onClick: () => toggleFavorites([h.path]) });
    if (can("delete")) out.push({ label: "", sep: true }, { label: t("删除"), icon: <Trash2 />, danger: true, onClick: () => setDialog({ kind: "delete", hit: h }) });
    if (out.length > n) out.push({ label: "", sep: true });
    out.push({ label: t("详情"), icon: <Info />, onClick: () => setDialog({ kind: "details", hit: h }) });
    return out;
  };
  const clipTo = (h: SearchHit, mode: "cut" | "copy") => {
    if (h.mount || !at(h)?.perms.includes(mode === "cut" ? "move" : "copy")) return false;
    setClip({ mode, dir: parentOf(h.path), names: [h.name] });
    toast(mode === "cut" ? t("已剪切 {n} 项，到目标目录粘贴", { n: 1 }) : t("已复制 {n} 项，到目标目录粘贴", { n: 1 }));
    return true;
  };
  const openMenu = (h: SearchHit, x: number, y: number) => { setCur(h.path); setMenu({ x, y, label: t("更多操作"), title: h.name, sub: parentOf(h.path), items: menuFor(h) }); };
  const onKey = (e: React.KeyboardEvent, h: SearchHit) => {
    const rows = [...(list.current?.querySelectorAll<HTMLElement>("button.hit") ?? [])];
    const i = rows.indexOf(e.currentTarget as HTMLElement);
    const to = e.key === "ArrowDown" ? i + 1 : e.key === "ArrowUp" ? i - 1 : e.key === "Home" ? 0 : e.key === "End" ? rows.length - 1 : -1;
    if (rows[to]) rows[to].focus();
    else if (e.key === "Enter" || e.key === " ") go(h, true);
    else if ((e.ctrlKey || e.metaKey) && /^[xc]$/i.test(e.key)) { if (window.getSelection()?.toString() || !clipTo(h, e.key.toLowerCase() === "x" ? "cut" : "copy")) return; }
    else if (e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) { const r = e.currentTarget.getBoundingClientRect(); openMenu(h, r.left + 60, r.bottom - 6); }
    else if (e.key === "F2" && !h.mount && at(h)?.perms.includes("rename")) setDialog({ kind: "rename", hit: h });
    else if (e.key === "Delete" && !h.mount && at(h)?.perms.includes("delete")) setDialog({ kind: "delete", hit: h });
    else return;
    e.preventDefault(); e.stopPropagation();
  };
  const patch = (p: string, next: SearchHit | null) => setRes((r) => r && { ...r, hits: r.hits.flatMap((x) => (x.path === p ? (next ? [next] : []) : [x])) });
  const close = () => setDialog(null);

  const row = (h: SearchHit) => (
    <li key={h.path} className={"hit-row" + (cur === h.path ? " selected" : "")} onContextMenu={(e) => { e.preventDefault(); openMenu(h, e.clientX, e.clientY); }}>
      <button className="hit" title={h.path} aria-label={h.name} onFocus={() => setCur(h.path)}
        onClick={() => (narrow ? go(h, true) : setCur(h.path))} onDoubleClick={() => go(h, true)} onKeyDown={(e) => onKey(e, h)}>
        <FileIcon item={{ name: h.name, is_dir: h.is_dir, size: h.size, mtime: "" }} />
        <span className="col grow" style={{ gap: 0, minWidth: 0 }}>
          <span className="ellipsis hit-name">{h.name}</span>
          <span className="ellipsis muted mono hit-path">{parentOf(h.path)}</span>
          {narrow && <span className="ellipsis muted hit-path">{[h.is_dir ? "" : fmtSize(h.size), h.mtime > 0 ? fmtUnix(h.mtime) : ""].filter(Boolean).join(" · ")}</span>}
        </span>
        {!narrow && <span className="meta num">{h.is_dir ? "" : fmtSize(h.size)}</span>}
        {!narrow && <span className="meta num c-time">{fmtUnix(h.mtime)}</span>}
      </button>
      <span className="hit-acts">
        {!narrow && <button className="icon-btn sm bare" onClick={() => go(h, false)} aria-label={t("打开所在目录")} title={t("打开所在目录")}><FolderOpen /></button>}
        <button className="icon-btn sm bare" aria-haspopup="menu" aria-label={t("“{name}”的更多操作", { name: h.name })} title={t("更多操作")}
          onClick={(e) => { const r = e.currentTarget.getBoundingClientRect(); openMenu(h, r.right - 190, r.bottom + 4); }}><Ellipsis /></button>
      </span>
    </li>
  );

  return (
    <div className="search-results">
      <div className="search-head">
        <button className="icon-btn sm bare" onClick={() => nav(urlFromPath(path))} aria-label={t("返回目录")} title={t("返回目录")}><ArrowLeft /></button>
        <span className="grow ellipsis" aria-live="polite">
          <b>{query.q ? t("“{q}”的搜索结果", { q: query.q }) : t("搜索结果")}</b>
          {res && <span className="muted"> · {res.more ? t("前 {n} 项", { n: res.hits.length }) : t("{n} 项", { n: res.hits.length })}</span>}
        </span>
      </div>
      <div className="search-filters" role="group" aria-label={t("搜索条件")}>
        {filters.map((f) => (
          <span key={f.id} className={"filter" + (f.value ? " on" : "")}>
            <button className="filter-btn" aria-haspopup="menu" onClick={(e) => pick(e, f.name, f.items)} title={f.value || undefined}>
              {f.value ? <><span className="sr-only">{f.name}{t("：")}</span><span className="ellipsis">{f.value}</span></> : <>{f.name}<ChevronDown aria-hidden="true" /></>}
            </button>
            {f.value && <button className="filter-x" onClick={f.clear} aria-label={t("去掉条件：{name}", { name: f.name })} title={t("去掉这个条件")}><X /></button>}
          </span>
        ))}
        <span className="filter filter-sort"><button className="filter-btn" aria-haspopup="menu" onClick={(e) => pick(e, t("排序"), choose(sortChoices(), query.sort, (sort) => set({ sort })))}><span className="sr-only">{t("排序")}{t("：")}</span>{sortName}<ChevronDown aria-hidden="true" /></button></span>
      </div>
      {res && !res.indexed && <div className="note warn" style={{ margin: "0 14px 8px" }}><CircleAlert /><span>{t("这里还没有建立搜索索引，结果可能不全。")}</span></div>}
      {err ? <Empty icon={<CircleAlert />} title={t("搜索失败")}>{err}</Empty>
        : !res ? <Empty />
          : !res.hits.length ? <Empty icon={<Search />} title={t("没有找到匹配的文件")} />
            : <ul ref={list} className="lb-filelist hit-list" role="list" aria-label={t("搜索结果")}>
              {res.hits.map(row)}
              {res.more && <li className="hit-more muted">{t("只列出前 {n} 项，加几个条件再找。", { n: res.hits.length })}</li>}
            </ul>}
      {menu && <ContextMenu {...menu} onClose={() => setMenu(null)} />}
      {dialog?.kind === "dates" && <DatesDialog value={query.time} onClose={close} onPick={(time) => { close(); set({ time }); }} />}
      {dialog?.kind === "dir" && <DirDialog value={path} onClose={close} onPick={(p) => { close(); set({}, p); }} />}
      {dialog?.kind === "rename" && <NameDialog title={t("重命名")} initial={dialog.hit.name} action={t("保存")} onClose={close}
        onSubmit={async (name) => { const h = dialog.hit; await api.rename(h.path, name); const p = join(parentOf(h.path), name); patch(h.path, { ...h, name, path: p, sign: undefined }); setCur(p); load(); }} />}
      {dialog?.kind === "delete" && <DeleteDialog names={[dialog.hit.name]} mode={at(dialog.hit)?.delete} days={res?.trash_days} onClose={close}
        onConfirm={async (permanent) => {
          const h = dialog.hit;
          const { failed, trashed } = await api.remove([h.path], permanent);
          if (failed.length) { toast(t("{n} 项没有删除：{err}", { n: failed.length, err: t(failed[0].error) }), "err"); return; }
          if (trashed.length && !guest) toast(t("已移到回收站"), "ok", { label: t("撤销"), run: () => onUndo(trashed).then(later) });
          else toast(trashed.length ? t("已移到回收站") : t("已删除"));
          patch(h.path, null); later();
        }} />}
      {(dialog?.kind === "copy" || dialog?.kind === "move") && <CopyMoveDialog mode={dialog.kind} dir={parentOf(dialog.hit.path)} names={[dialog.hit.name]} goTasks={goTasks}
        onClose={() => { close(); onTask(); window.setTimeout(load, 2000); }} />}
      {dialog?.kind === "share" && <ShareDialog paths={[dialog.hit.path]} onClose={close} />}
      {dialog?.kind === "details" && <DetailsDialog guest={guest} dir={parentOf(dialog.hit.path)} item={{ name: dialog.hit.name, is_dir: dialog.hit.is_dir, size: dialog.hit.size, mtime: dialog.hit.mtime > 0 ? new Date(dialog.hit.mtime * 1000).toISOString() : "", mount: dialog.hit.mount }} admin={admin} canFavorite={!guest} onClose={close}
        onEditStorage={(p) => onStorage(p, "edit")} onChangeIcon={(p) => onStorage(p, "icon")} onChanged={load} />}
    </div>
  );
}

function DatesDialog({ value, onClose, onPick }: { value: string; onClose: () => void; onPick: (v: string) => void }) {
  const t = useT();
  const [from0, to0] = value.includes("~") ? value.split("~") : ["", ""];
  const [from, setFrom] = useState(from0);
  const [to, setTo] = useState(to0);
  const wrong = !!from && !!to && from > to;
  return (
    <Modal title={t("修改时间")} onClose={onClose} foot={<>
      <button className="btn" onClick={onClose}>{t("取消")}</button>
      <button className="btn primary" disabled={(!from && !to) || wrong} onClick={() => onPick(from + "~" + to)}>{t("搜索")}</button>
    </>}>
      <div className="form-grid">
        <div className="field"><label htmlFor="sf-from">{t("从哪天")}</label><input id="sf-from" className="input" type="date" value={from} max={to || undefined} onChange={(e) => setFrom(e.target.value)} /></div>
        <div className="field"><label htmlFor="sf-to">{t("到哪天")}</label><input id="sf-to" className="input" type="date" value={to} min={from || undefined} onChange={(e) => setTo(e.target.value)} /></div>
        <span className="hint full">{wrong ? t("结束的日期不能早于开始的日期") : t("两头都算，可以只填一头。")}</span>
      </div>
    </Modal>
  );
}

function DirDialog({ value, onClose, onPick }: { value: string; onClose: () => void; onPick: (p: string) => void }) {
  const t = useT();
  const [dir, setDir] = useState(value);
  return (
    <Modal title={t("在哪个目录里搜")} onClose={onClose} foot={<>
      <button className="btn" onClick={onClose}>{t("取消")}</button>
      <button className="btn primary" onClick={() => onPick(dir)}>{t("搜索")}</button>
    </>}>
      <DirPicker value={dir} initial={value} onChange={setDir} />
    </Modal>
  );
}
