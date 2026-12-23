// 文件列表的两种展示（列表、网格），文件页和分享页共用。
// 选择逻辑和操作都由调用方给：这里只负责展示、虚拟滚动、排序表头和右键 / 键盘菜单的触发。
// 打开文件或文件夹都要双击（或在名字上按回车）；单击名字和单击这一行一样，只是选择。
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { ArrowDown, ArrowUp } from "lucide-react";
import type { Item } from "../api";
import { useT } from "../i18n";
import { FileIcon, kindLabel } from "../fileicon";
import { fmtSize, fmtTime } from "./ui";

export type SortKey = "name" | "size" | "mtime";
export interface SortState { key: SortKey; desc: boolean }

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

/** 目录在前，再按选定的列排。 */
export function sortItems(items: Item[], sort: SortState): Item[] {
  const out = [...items];
  out.sort((a, b) => {
    if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
    let c = 0;
    if (sort.key === "size") c = a.size - b.size;
    else if (sort.key === "mtime") c = new Date(a.mtime).getTime() - new Date(b.mtime).getTime();
    if (c === 0) c = collator.compare(a.name, b.name);
    return sort.desc ? -c : c;
  });
  return out;
}

/** 解析目录设置里的默认排序（name / size / mtime，可加 :desc）。 */
export function parseSort(s?: string): SortState | null {
  if (!s) return null;
  const [k, d] = s.split(":");
  if (k !== "name" && k !== "size" && k !== "mtime") return null;
  return { key: k, desc: d === "desc" };
}

export interface FileListProps {
  items: Item[];
  /** 选中的名字；不给时不显示勾选框 */
  sel?: Set<string>;
  click?: (e: React.MouseEvent, idx: number) => void;
  toggle?: (name: string) => void;
  allSelected?: boolean;
  selectAll?: () => void;
  open: (it: Item) => void;
  /** 右键或 Shift+F10 / 菜单键：给出菜单要出现的位置 */
  onMenu?: (it: Item, x: number, y: number) => void;
  rowMenu?: (it: Item) => ReactNode;
  sort: SortState;
  setSort?: (s: SortState) => void;
  /** 滚动到这一项并让它获得焦点（搜索结果跳转后用） */
  focusName?: string;
  label: string;
  /** 网格里显示缩略图：返回缩略图地址，没有缩略图时返回 undefined */
  thumb?: (it: Item) => string | undefined;
  /** 拖动文件到文件夹上（移动或复制）；不给时不能拖 */
  drag?: DragHandlers;
  /** 手机布局：列表没有表头和勾选框，每行两行字（名字，下面是大小和时间） */
  compact?: boolean;
  /** 手机布局里正在多选：每行前面出现选中标记，点一下是加选或取消 */
  selecting?: boolean;
  /** 长按某一项（手机上进入多选） */
  press?: (idx: number) => void;
}

/** 拖放：start 决定能不能拖这一项（返回 false 取消），accepts 决定这个文件夹能不能放，drop 处理放下。 */
export interface DragHandlers {
  start: (it: Item, e: React.DragEvent) => boolean;
  accepts: (it: Item, e: React.DragEvent) => boolean;
  drop: (it: Item, e: React.DragEvent) => void;
  end?: () => void;
}

/** 给一行（或一格）加上拖放的事件；over 是当前悬停的放置目标。 */
function useDnd(drag?: DragHandlers) {
  const [over, setOver] = useState<string | null>(null);
  const props = (it: Item) => !drag ? {} : {
    draggable: true,
    onDragStart: (e: React.DragEvent) => { if (!drag.start(it, e)) e.preventDefault(); },
    onDragEnd: () => { setOver(null); drag.end?.(); },
    onDragOver: (e: React.DragEvent) => {
      if (!it.is_dir || !drag.accepts(it, e)) return;
      e.preventDefault();
      e.stopPropagation();
      e.dataTransfer.dropEffect = e.ctrlKey || e.altKey || e.metaKey ? "copy" : "move";
      if (over !== it.name) setOver(it.name);
    },
    onDragLeave: (e: React.DragEvent) => { if (!e.currentTarget.contains(e.relatedTarget as Node)) setOver((o) => (o === it.name ? null : o)); },
    onDrop: (e: React.DragEvent) => {
      setOver(null);
      if (!it.is_dir || !drag.accepts(it, e)) return;
      e.preventDefault();
      e.stopPropagation();
      drag.drop(it, e);
    },
  };
  return { over, props };
}

/**
 * 长按：按住 450 毫秒不动算长按，手指移动超过 10 像素（在滚动）就取消。
 * 长按之后松手不再算一次点击；安卓长按会触发右键菜单事件，这时也不弹菜单。
 */
export function useLongPress(press?: (idx: number) => void) {
  const timer = useRef<number | undefined>(undefined);
  const fired = useRef(false);
  const touching = useRef(false);
  const from = useRef({ x: 0, y: 0 });
  useEffect(() => () => clearTimeout(timer.current), []);
  const props = (idx: number) => !press ? {} : {
    onTouchStart: (e: React.TouchEvent) => {
      if (e.touches.length !== 1) { clearTimeout(timer.current); return; }
      fired.current = false; touching.current = true;
      from.current = { x: e.touches[0].clientX, y: e.touches[0].clientY };
      clearTimeout(timer.current);
      timer.current = window.setTimeout(() => { fired.current = true; navigator.vibrate?.(12); press(idx); }, 450);
    },
    onTouchMove: (e: React.TouchEvent) => {
      const p = e.touches[0];
      if (p && Math.hypot(p.clientX - from.current.x, p.clientY - from.current.y) > 10) clearTimeout(timer.current);
    },
    onTouchEnd: (e: React.TouchEvent) => {
      clearTimeout(timer.current);
      window.setTimeout(() => { touching.current = false; }, 400);
      if (fired.current) e.preventDefault();
    },
    onTouchCancel: () => { clearTimeout(timer.current); touching.current = false; },
  };
  /** 刚长按过（这次点击是长按松手带出来的）：吞掉这次点击。 */
  const consumed = () => { if (!fired.current) return false; fired.current = false; return true; };
  return { props, consumed, touching };
}

/** 手机列表每行的第二行字：存储显示类型，文件夹显示修改时间，文件显示大小和修改时间。 */
function subline(it: Item, t: ReturnType<typeof useT>): ReactNode {
  const time = fmtTime(it.mtime);
  if (it.mount) return it.driver_name ? t(it.driver_name) : kindLabel(it);
  if (it.is_dir) return time === "—" ? t("文件夹") : time;
  return time === "—" ? fmtSize(it.size) : fmtSize(it.size) + " · " + time;
}

/** 键盘打开菜单：Shift+F10 或菜单键，菜单出现在这一行的左下方。 */
function menuKey(e: React.KeyboardEvent, it: Item, onMenu?: FileListProps["onMenu"]) {
  if (!onMenu) return;
  if (e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) {
    e.preventDefault();
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect();
    onMenu(it, r.left + 40, r.top + Math.min(r.height, 40));
  }
}

/** 手机上列表的末尾被浮着的底栏、小播放器、收起的上传面板挡住多少。读样式里的 scroll-padding-bottom，虚拟滚动和 scrollIntoView 才会停在同一处。 */
const covered = (box: HTMLElement | null) => (box && parseFloat(getComputedStyle(box).scrollPaddingBottom)) || 0;

/** 滚到 focusName 那一项并把焦点放上去（跳转过来、键盘移动、改名之后）。每个名字只做一次：之后列表刷新时不再抢焦点。near 表示那一行已经画出来了。 */
function useFocusName(box: React.RefObject<HTMLDivElement | null>, items: Item[], focusName: string | undefined, compact: boolean | undefined, scroll: (index: number, near: boolean) => void) {
  const done = useRef("");
  useEffect(() => {
    if (!focusName) { done.current = ""; return; }
    if (done.current === focusName) return;
    const i = items.findIndex((x) => x.name === focusName);
    if (i < 0) return;
    const find = () => box.current?.querySelector<HTMLElement>(`[data-name="${CSS.escape(focusName)}"] button.link`);
    scroll(i, !!find());
    const id = setTimeout(() => {
      done.current = focusName;
      const el = find();
      // 手机上目录带说明时，列表外面那一层也能滚：一起滚到不被底栏挡住的地方
      if (compact) el?.closest("[data-name]")?.scrollIntoView({ block: "nearest" });
      el?.focus({ preventScroll: true });
    }, 60);
    return () => clearTimeout(id);
  }, [focusName, items]);
}

export function ListView({ items, sel, click, toggle, allSelected, selectAll, open, onMenu, rowMenu, sort, setSort, focusName, label, drag, thumb, compact, selecting, press }: FileListProps) {
  const t = useT();
  const dnd = useDnd(compact ? undefined : drag);
  const lp = useLongPress(press);
  const scroller = useRef<HTMLDivElement>(null);
  const rowH = compact ? 64 : 52;
  const v = useVirtualizer({ count: items.length, getScrollElement: () => scroller.current, estimateSize: () => rowH, overscan: 12, scrollPaddingEnd: compact ? covered(scroller.current) : 0 });
  useEffect(() => { v.measure(); }, [rowH]);
  const selectable = !!sel;
  useFocusName(scroller, items, focusName, compact, (i, near) => v.scrollToIndex(i, { align: near ? "auto" : "center" }));
  const head = (key: SortKey, text: string) => setSort ? (
    <button onClick={() => setSort({ key, desc: sort.key === key ? !sort.desc : false })}>
      {text}{sort.key === key && (sort.desc ? <ArrowDown aria-label={t("降序")} /> : <ArrowUp aria-label={t("升序")} />)}
    </button>
  ) : text;
  const ariaSort = (key: SortKey) => (sort.key === key ? (sort.desc ? "descending" : "ascending") : "none") as "descending" | "ascending" | "none";
  const cls = "lb-filehead" + (selectable ? "" : " nosel") + (rowMenu ? "" : " noacts");
  if (compact) return (
    <div className="lb-listwrap m-list" role="grid" aria-label={label} aria-rowcount={items.length} aria-multiselectable={selectable || undefined}>
      <div className="lb-filelist" ref={scroller}>
        <div style={{ height: v.getTotalSize(), position: "relative" }} role="rowgroup">
          {v.getVirtualItems().map((r) => {
            const it = items[r.index];
            const on = !!sel?.has(it.name);
            return (
              <div key={it.name} role="row" aria-rowindex={r.index + 1} aria-selected={selectable ? on : undefined} data-name={it.name}
                className={"lb-mrow" + (on ? " selected" : "") + (selecting ? " picking" : "")}
                style={{ position: "absolute", top: r.start, left: 0, right: 0, height: rowH }}
                {...lp.props(r.index)}
                onClick={(e) => { if (lp.consumed()) return; click?.(e, r.index); }}
                onContextMenu={onMenu ? (e) => { e.preventDefault(); if (!lp.touching.current && !selecting) onMenu(it, e.clientX, e.clientY); } : undefined}
                onKeyDown={(e) => menuKey(e, it, onMenu)}>
                {selecting && <span className="m-check" role="gridcell" aria-hidden="true" />}
                <span className="name" role="gridcell">
                  {thumb ? <TileMedia item={it} src={thumb(it)} small /> : <FileIcon item={it} />}
                  <span className="m-text">
                    <button className="link" onClick={(e) => { if (e.detail === 0) { e.stopPropagation(); if (selecting) toggle?.(it.name); else open(it); } }} title={it.name}>{it.name}</button>
                    <span className="m-sub">{it.status === "error" && <span className="badge crit">{t("出错")}</span>}<span className="ellipsis">{subline(it, t)}</span></span>
                  </span>
                </span>
                {rowMenu && !selecting && <span className="acts" role="gridcell" onClick={(e) => e.stopPropagation()}>{rowMenu(it)}</span>}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
  return (
    <div className="lb-listwrap" role="grid" aria-label={label} aria-rowcount={items.length + 1} aria-multiselectable={selectable || undefined}>
      <div className={cls} role="row" aria-rowindex={1}>
        {selectable && <span role="columnheader"><label className="check"><input type="checkbox" checked={!!allSelected} ref={(el) => { if (el) el.indeterminate = (sel?.size ?? 0) > 0 && !allSelected; }} onChange={selectAll} aria-label={t("全选")} /></label></span>}
        <span role="columnheader" aria-sort={ariaSort("name")}>{head("name", t("名称"))}</span>
        <span role="columnheader" className="c-kind">{t("类型")}</span>
        <span role="columnheader" aria-sort={ariaSort("size")} className="right">{head("size", t("大小"))}</span>
        <span role="columnheader" aria-sort={ariaSort("mtime")} className="c-time">{head("mtime", t("修改时间"))}</span>
        {rowMenu && <span role="columnheader"><span className="sr-only">{t("操作")}</span></span>}
      </div>
      <div className="lb-filelist" ref={scroller}>
        <div style={{ height: v.getTotalSize() + 12, position: "relative" }} role="rowgroup">
          {v.getVirtualItems().map((r) => {
            const it = items[r.index];
            const on = !!sel?.has(it.name);
            return (
              <div key={it.name} role="row" aria-rowindex={r.index + 2} aria-selected={selectable ? on : undefined} data-name={it.name}
                className={"lb-file-row" + (on ? " selected" : "") + (selectable ? "" : " nosel") + (rowMenu ? "" : " noacts") + (dnd.over === it.name ? " drop-target" : "")}
                {...dnd.props(it)}
                style={{ position: "absolute", top: 6 + r.start, left: 0, right: 0 }}
                onClick={(e) => click?.(e, r.index)} onDoubleClick={() => open(it)}
                onContextMenu={onMenu ? (e) => { e.preventDefault(); onMenu(it, e.clientX, e.clientY); } : undefined}
                onKeyDown={(e) => menuKey(e, it, onMenu)}>
                {selectable && <span role="gridcell"><label className="check" onClick={(e) => e.stopPropagation()}><input type="checkbox" checked={on} onChange={() => toggle?.(it.name)} aria-label={t("选择 {name}", { name: it.name })} /></label></span>}
                <span className="name" role="gridcell">
                  {thumb ? <TileMedia item={it} src={thumb(it)} small /> : <FileIcon item={it} />}
                  <button className="link" onClick={(e) => { if (e.detail === 0) { e.stopPropagation(); open(it); } }} title={it.name}>{it.name}</button>
                  {it.status === "error" && <span className="badge crit">{t("出错")}</span>}
                </span>
                <span className="meta c-kind ellipsis" role="gridcell">{kindLabel(it)}</span>
                <span className="meta right" role="gridcell">{it.is_dir ? <span className="dim">—</span> : fmtSize(it.size)}</span>
                <span className="meta c-time" role="gridcell">{fmtTime(it.mtime) === "—" ? <span className="dim">—</span> : fmtTime(it.mtime)}</span>
                {rowMenu && <span className="acts right" role="gridcell" onClick={(e) => e.stopPropagation()}>{rowMenu(it)}</span>}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}

// 加载过的缩略图：滚动时格子会被回收再重建，已经加载过的直接显示，不再先闪一下图标。
const loadedThumbs = new Set<string>();

/** 格子里（或列表行里，small）的图：有缩略图时先显示文件图标，图加载好了淡入替换；加载失败就一直显示图标。 */
export function TileMedia({ item, src, small }: { item: Item; src?: string; small?: boolean }) {
  const [state, setState] = useState<"load" | "ok" | "err">(() => (!src ? "err" : loadedThumbs.has(src) ? "ok" : "load"));
  // 只给真正进了屏幕、并且停留了 120 毫秒的格子加载：虚拟滚动预先渲染的屏幕外的行、快速滚动时一闪而过的格子都不加载，
  // 免得它们占着请求，挡住停下来后眼前要看的。
  const [go, setGo] = useState(() => !!src && loadedThumbs.has(src));
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    setState(!src ? "err" : loadedThumbs.has(src) ? "ok" : "load");
    if (!src || loadedThumbs.has(src)) { setGo(true); return; }
    setGo(false);
    const el = box.current;
    if (!el || typeof IntersectionObserver !== "function") { setGo(true); return; }
    let timer: number | undefined;
    const io = new IntersectionObserver(([e]) => {
      if (e.isIntersecting) { if (timer === undefined) timer = window.setTimeout(() => { setGo(true); io.disconnect(); }, 120); }
      else if (timer !== undefined) { clearTimeout(timer); timer = undefined; }
    });
    io.observe(el);
    return () => { io.disconnect(); if (timer !== undefined) clearTimeout(timer); };
  }, [src]);
  return (
    <div className={small ? "lb-row-media" : "lb-tile-media"} ref={box}>
      {state !== "ok" && <FileIcon item={item} size={small ? undefined : 64} />}
      {src && go && state !== "err" && (
        <img src={src} alt="" loading="lazy" decoding="async" draggable={false} className={"lb-thumb" + (state === "ok" ? " on" : "")}
          onLoad={() => { loadedThumbs.add(src); setState("ok"); }} onError={() => setState("err")} />
      )}
    </div>
  );
}

// 网格的排法：格子最窄 140px，间距 12px，四周留 14px。
const GRID_MIN = 140, GRID_GAP = 12, GRID_PAD = 14;

export function GridView({ items, sel, click, toggle, allSelected, selectAll, open, onMenu, focusName, label, drag, thumb, compact, selecting, press }: FileListProps) {
  const t = useT();
  const dnd = useDnd(compact ? undefined : drag);
  const lp = useLongPress(press);
  const box = useRef<HTMLDivElement>(null);
  const grid = useRef<HTMLDivElement>(null);
  // 网格也只渲染看得见的几行：先按容器宽度算出一行放几格（和原来 minmax(140px, 1fr) 的排法一样），再按行虚拟滚动。
  const [cols, setCols] = useState(1);
  const fitted = useRef(1); // 刚量出来的列数：跳转定位和第一次量在同一轮里，等不到上面的状态更新
  const [margin, setMargin] = useState(0);
  useEffect(() => {
    const el = grid.current;
    if (!el) return;
    const fit = () => {
      const w = el.clientWidth - GRID_PAD * 2;
      setCols(fitted.current = Math.max(1, Math.floor((w + GRID_GAP) / (GRID_MIN + GRID_GAP))));
      setMargin(el.offsetTop);
    };
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const rows = Math.ceil(items.length / cols);
  const v = useVirtualizer({
    count: rows, getScrollElement: () => box.current, estimateSize: () => 206, overscan: 3,
    gap: GRID_GAP, paddingStart: GRID_PAD, paddingEnd: GRID_PAD, scrollMargin: margin, scrollPaddingEnd: compact ? covered(box.current) : 0,
  });
  useFocusName(box, items, focusName, compact, (i) => v.scrollToIndex(Math.floor(i / fitted.current), { align: "auto" }));
  return (
    <div className="lb-filelist" ref={box}>
      {sel && selectAll && !compact && (
        <div className="lb-gridbar">
          <label className="check">
            <input type="checkbox" checked={!!allSelected} ref={(el) => { if (el) el.indeterminate = sel.size > 0 && !allSelected; }} onChange={selectAll} />
            <span>{allSelected ? t("取消全选") : t("全选")}</span>
          </label>
          <span className="muted">{sel.size > 0 ? t("已选 {n} / {total} 项", { n: sel.size, total: items.length }) : t("共 {n} 项", { n: items.length })}</span>
        </div>
      )}
      <div ref={grid} className="lb-grid-v" role="grid" aria-rowcount={rows} aria-colcount={cols} aria-multiselectable={sel ? true : undefined} aria-label={label} data-cols={cols}
        style={{ height: v.getTotalSize(), position: "relative" }}>
        {v.getVirtualItems().map((r) => (
          <div key={r.key} data-index={r.index} ref={v.measureElement} className="lb-grid" role="row" aria-rowindex={r.index + 1}
            style={{ position: "absolute", top: r.start - margin, left: 0, right: 0, gridTemplateColumns: `repeat(${cols}, minmax(0, 1fr))` }}>
        {items.slice(r.index * cols, r.index * cols + cols).map((it, j) => {
          const i = r.index * cols + j;
          const on = !!sel?.has(it.name);
          return (
            <div key={it.name} data-name={it.name} className={"lb-tile" + (on ? " selected" : "") + (dnd.over === it.name ? " drop-target" : "") + (compact ? " m-tile" : "")} role="gridcell" aria-colindex={j + 1} aria-selected={on}
              {...dnd.props(it)} {...lp.props(i)}
              onClick={(e) => { if (lp.consumed()) return; click?.(e, i); }} onDoubleClick={compact ? undefined : () => open(it)}
              onContextMenu={onMenu ? (e) => { e.preventDefault(); if (!lp.touching.current && !selecting) onMenu(it, e.clientX, e.clientY); } : undefined}
              onKeyDown={(e) => menuKey(e, it, onMenu)}>
              {sel && (!compact || selecting) && <label className="check" onClick={(e) => e.stopPropagation()}><input type="checkbox" checked={on} onChange={() => toggle?.(it.name)} aria-label={t("选择 {name}", { name: it.name })} /></label>}
              <TileMedia item={it} src={thumb?.(it)} />
              <button className="tname link" onClick={(e) => { if (e.detail === 0) { e.stopPropagation(); open(it); } }} title={it.name}>{it.name}</button>
              {!it.is_dir && <span className="tmeta">{fmtSize(it.size)}</span>}
            </div>
          );
        })}
          </div>
        ))}
      </div>
    </div>
  );
}
