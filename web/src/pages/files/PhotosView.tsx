// 照片视图：这个目录和它下面所有子目录里的图片和视频，按拍摄日期分月，新的在前。
// 每一行多高是算得出来的，所以只画看得见的那几行，几万张也不卡；右边的时间轴可以直接拖到某年某月。
import { Suspense, lazy, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { Download, Eye, FolderOpen, Images, LoaderCircle, Play, Trash2 } from "lucide-react";
import { api, hasThumb, signedURL, thumbURL, type DeleteMode, type Item, type PhotosReply } from "../../api";
import { currentLang, useT } from "../../i18n";
import { TileMedia, useLongPress } from "../../components/FileList";
import { ContextMenu, Empty, fmtSize, toastErr, useNarrow, type CtxItem } from "../../components/ui";
import type { PreviewProps } from "../../previews/types";
import { join } from "../../paths";
import { DeleteDialog } from "./dialogs";
import { removeFiles } from "./cleanup";

const PreviewDialog = lazy(() => import("../../previews/PreviewDialog").then((m) => ({ default: m.PreviewDialog })));

const HEAD = 46; // 月份标题一行的高度
const PAD = 14; // 列表上下的留白
const AROUND = 60; // 预览里前后各带多少张

interface Shot {
  /** name 是相对这个目录的路径，在这一份结果里不会重复 */
  item: Item; base: string; dir: string; del: DeleteMode | "";
  /** 当地的钟点（当作世界时的秒数），0 表示不知道 */
  at: number; month: number; taken: boolean;
}
type Row = { month: number; count: number; i: number } | { i: number; n: number };
type Lib = Required<Pick<PhotosReply, "gen" | "seq" | "dirs" | "items" | "delete">>;

const videoExt = /\.(mp4|mov|m4v|mkv|webm|avi|3gp|mts|m2ts|wmv|flv)$/i;

/** 一个时刻换成看的人所在时区的钟点。 */
const wallOf = (s: number) => s - new Date(s * 1000).getTimezoneOffset() * 60;

function toShots(lib: Lib): Shot[] {
  const out: Shot[] = [];
  for (const it of lib.items) {
    if (!it) continue;
    const [d, base, size, mtime, when, wall] = it;
    const at = when ? (wall ? when : wallOf(when)) : mtime > 0 ? wallOf(mtime) : 0;
    const x = new Date(at * 1000);
    const dir = lib.dirs[d];
    out.push({ item: { name: dir ? dir + "/" + base : base, size, mtime: new Date(mtime * 1000).toISOString(), is_dir: false }, base, dir, del: lib.delete[d] ?? "", at, month: at ? x.getUTCFullYear() * 12 + x.getUTCMonth() : -1, taken: when !== 0 });
  }
  return out.sort((a, b) => b.at - a.at || (a.item.name < b.item.name ? -1 : 1));
}

/** 日期格式化器建一个很慢，滚动时每帧几十格都要用，所以按“语言 + 样式”各留一个；换了语言键就不同，自然用新的。 */
const formats = new Map<string, Intl.DateTimeFormat>();
function dateFormat(style: string, opt: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const lang = currentLang(), key = lang + " " + style;
  let f = formats.get(key);
  if (!f) formats.set(key, f = new Intl.DateTimeFormat(lang, { ...opt, timeZone: "UTC" }));
  return f;
}

function monthText(m: number, style: "long" | "short" = "long"): string {
  return dateFormat("month-" + style, { year: "numeric", month: style }).format(new Date(Date.UTC(Math.floor(m / 12), m % 12, 1)));
}

export function PhotosView({ path, tick, days, progress, onReveal, onRemoved, goTrash }: {
  path: string;
  /** 加一就重新找一遍 */
  tick: number;
  days?: number;
  progress: PreviewProps["progress"];
  onReveal: (dir: string, name: string) => void;
  onRemoved: () => void;
  goTrash: () => void;
}) {
  const t = useT();
  const narrow = useNarrow();
  const [lib, setLib] = useState<Lib | null>(null);
  const [state, setState] = useState<Pick<PhotosReply, "scanning" | "reading" | "failed" | "more">>({ scanning: true, reading: 0 });
  const [err, setErr] = useState("");
  const [round, setRound] = useState(0); // 删除之后马上问一次

  // ---- 取内容：有新的就接着问，都读完了就停；页面在后台时不问 ----
  const cur = useRef<Lib | null>(null);
  const lastTick = useRef(tick);
  useEffect(() => { cur.current = null; setLib(null); setErr(""); setState({ scanning: true, reading: 0 }); }, [path]);
  useEffect(() => {
    let live = true, timer = 0;
    let refresh = lastTick.current !== tick;
    lastTick.current = tick;
    const ask = async () => {
      if (document.hidden) return;
      let wait = 1000;
      try {
        const r = await api.photos(path, { gen: cur.current?.gen, seq: cur.current?.seq, refresh });
        if (!live) return;
        refresh = false;
        setErr("");
        if (r.items && r.dirs) cur.current = { gen: r.gen, seq: r.seq, dirs: r.dirs, items: r.items, delete: r.delete ?? [] };
        else if (cur.current && r.taken?.length) {
          const items = cur.current.items.slice();
          for (const [i, when, wall] of r.taken) { const it = items[i]; if (it) items[i] = [it[0], it[1], it[2], it[3], when, wall]; }
          cur.current = { ...cur.current, seq: r.seq, items };
        }
        setLib(cur.current);
        setState({ scanning: r.scanning, reading: r.reading, failed: r.failed, more: r.more });
        if (!r.scanning && !r.reading && cur.current) return;
        if (!r.scanning) wait = (cur.current?.items.length ?? 0) > 10000 ? 5000 : 2000;
      } catch (e) {
        if (!live) return;
        setErr((e as Error).message);
        if (!cur.current) { setState({ scanning: false, reading: 0 }); return; }
        wait = 10000;
      }
      timer = window.setTimeout(ask, wait);
    };
    const onVis = () => { clearTimeout(timer); if (!document.hidden) ask(); };
    ask();
    document.addEventListener("visibilitychange", onVis);
    return () => { live = false; clearTimeout(timer); document.removeEventListener("visibilitychange", onVis); };
  }, [path, tick, round]);

  const shots = useMemo(() => (lib ? toShots(lib) : []), [lib]);

  // ---- 排版 ----
  const box = useRef<HTMLDivElement>(null);
  const [dim, setDim] = useState({ w: 0, h: 0 }); // 不算四周的留白：手机上末尾那一截在底栏后面，时间轴的把手不能走到那里
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    const fit = () => { const s = getComputedStyle(el); setDim({ w: el.clientWidth - parseFloat(s.paddingLeft) - parseFloat(s.paddingRight), h: el.clientHeight - parseFloat(s.paddingTop) - parseFloat(s.paddingBottom) }); };
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => ro.disconnect();
  }, [!lib || !shots.length]);
  const gap = narrow ? 3 : 6;
  const cols = Math.max(3, Math.floor((dim.w + gap) / ((narrow ? 108 : 150) + gap)));
  const size = Math.max(40, Math.floor((dim.w - gap * (cols - 1)) / cols));
  const { rows, tops, height, months } = useMemo(() => {
    const rows: Row[] = [], tops: number[] = [], months: { month: number; top: number }[] = [];
    let y = PAD;
    for (let i = 0; i < shots.length;) {
      let j = i;
      while (j < shots.length && shots[j].month === shots[i].month) j++;
      rows.push({ month: shots[i].month, count: j - i, i }); tops.push(y); months.push({ month: shots[i].month, top: y });
      y += HEAD;
      for (let k = i; k < j; k += cols) { rows.push({ i: k, n: Math.min(cols, j - k) }); tops.push(y); y += size + gap; }
      i = j;
    }
    return { rows, tops, height: y + PAD, months };
  }, [shots, cols, size, gap]);

  const [top, setTop] = useState(0);
  /** 第一个顶端在 y 之后的行 */
  const rowAfter = (y: number) => { let a = 0, b = tops.length; while (a < b) { const m = (a + b) >> 1; if (tops[m] <= y) a = m + 1; else b = m; } return a; };
  const from = Math.max(0, rowAfter(top - 500) - 1), to = rowAfter(top + dim.h + 500);

  // 内容更新、窗口变宽时，正在看的那一张留在原来的位置。
  const keep = useRef<{ name: string; delta: number } | null>(null);
  const raf = useRef(0);
  const onScroll = () => {
    cancelAnimationFrame(raf.current);
    raf.current = requestAnimationFrame(() => {
      const el = box.current;
      if (!el) return;
      setTop(el.scrollTop);
      const r = Math.min(rows.length - 1, Math.max(0, rowAfter(el.scrollTop) - 1));
      keep.current = el.scrollTop < 20 || r < 0 ? null : { name: shots[rows[r].i].item.name, delta: el.scrollTop - tops[r] };
    });
  };
  useEffect(() => () => cancelAnimationFrame(raf.current), []);
  useLayoutEffect(() => {
    const el = box.current, k = keep.current;
    if (!el || !k) return;
    const i = shots.findIndex((x) => x.item.name === k.name);
    if (i < 0) return;
    let r = rows.findIndex((x) => "n" in x && i >= x.i && i < x.i + x.n);
    if (k.delta >= 0 && r > 0 && "month" in rows[r - 1] && shots[rows[r - 1].i].item.name === k.name && k.delta < HEAD) r--;
    el.scrollTop = tops[r] + Math.min(k.delta, size);
    setTop(el.scrollTop);
  }, [rows]);
  useEffect(() => { keep.current = null; if (box.current) box.current.scrollTop = 0; setTop(0); }, [path]);

  // ---- 打开、菜单、删除 ----
  const [view, setView] = useState<string | null>(null);
  const [ctx, setCtx] = useState<{ x: number; y: number; shot: Shot } | null>(null);
  const [removing, setRemoving] = useState<Shot | null>(null);
  const press = useCallback((i: number) => setCtx({ x: 0, y: 0, shot: shots[i] }), [shots]);
  const lp = useLongPress(narrow ? press : undefined);
  const vi = view === null ? -1 : shots.findIndex((x) => x.item.name === view);
  const shown = vi < 0 ? null : shots[vi];
  const around = useMemo(() => (vi < 0 ? [] : shots.slice(Math.max(0, vi - AROUND), vi + AROUND + 1).map((x) => x.item)), [vi, shots]);
  const byName = useMemo(() => new Map(around.map((x) => [x.name, x])), [around]);
  const thumbOf = (it: Item) => (hasThumb(it) ? thumbURL(join(path, it.name), it) : undefined);
  const menu = (s: Shot): CtxItem[] => [
    { label: t("打开"), icon: <Eye />, onClick: () => setView(s.item.name) },
    { label: t("下载"), icon: <Download />, href: signedURL(join(path, s.item.name), undefined, true) },
    { label: t("打开所在目录"), icon: <FolderOpen />, onClick: () => onReveal(s.dir ? join(path, s.dir) : path, s.base) },
    ...(s.del ? [{ label: "", sep: true }, { label: t("删除"), icon: <Trash2 />, danger: true, onClick: () => setRemoving(s) }] : []),
  ];

  if (!shots.length) {
    if (err) return <Empty icon={<Images />} title={t("打不开照片")}>{t(err)}</Empty>;
    if (!lib || state.scanning) return <Empty icon={<LoaderCircle className="spin" />} title={t("正在找照片…")}>{t("这个目录和它下面所有子目录里的图片、视频都会放进来。")}</Empty>;
    return <Empty icon={<Images />} title={t("这里没有照片")}>{t("这个目录和它的子目录里都没有图片和视频。")}</Empty>;
  }
  const status = state.scanning ? t("正在更新…") : state.reading ? t("正在读拍摄时间，还有 {n} 个", { n: state.reading }) : "";
  const dateText = (s: Shot) => (s.at ? dateFormat("shot", { dateStyle: "medium", timeStyle: "short" }).format(new Date(s.at * 1000)) : "");
  return (
    <div className="ph-view">
      <div className="ph-bar">
        <b className="num">{t("{n} 张照片和视频", { n: shots.length.toLocaleString() })}</b>
        <span className="muted" aria-live="polite">
          {status ? <><LoaderCircle className="spin" aria-hidden="true" />{status}</>
            : state.more ? t("太多了，还有 {n} 个没有显示", { n: state.more })
              : state.failed ? t("有 {n} 个目录没能读到", { n: state.failed }) : ""}
        </span>
      </div>
      <div className="ph-main">
        <div className="lb-filelist ph-scroll" ref={box} onScroll={onScroll} tabIndex={-1}>
          <div className="ph-canvas" style={{ height }}>
            {rows.slice(from, to).map((r, k) => {
              const y = tops[from + k];
              if ("month" in r) return <h2 key={"m" + r.month} className="ph-month" style={{ top: y, height: HEAD }}>{r.month < 0 ? t("日期未知") : monthText(r.month)}<span className="muted num">{r.count}</span></h2>;
              return shots.slice(r.i, r.i + r.n).map((s, c) => {
                const video = videoExt.test(s.base), src = thumbOf(s.item);
                return (
                  <button key={s.item.name} className="ph-tile" style={{ top: y, left: c * (size + gap), width: size, height: size }} {...lp.props(r.i + c)}
                    aria-label={s.base} title={s.item.name + "\n" + [dateText(s), fmtSize(s.item.size)].filter(Boolean).join(" · ")}
                    onClick={() => { if (!lp.consumed()) setView(s.item.name); }}
                    onContextMenu={(e) => { e.preventDefault(); if (!lp.touching.current) setCtx({ x: e.clientX, y: e.clientY, shot: s }); }}>
                    <TileMedia item={{ ...s.item, name: s.base }} src={src} />
                    {!src && <span className="ph-name ellipsis">{s.base}</span>}
                    {video && <Play className="ph-play" aria-hidden="true" />}
                  </button>
                );
              });
            })}
          </div>
        </div>
        {height > dim.h * 1.5 && dim.h > 120 && <Timeline months={months} top={top} max={height - dim.h} h={dim.h} scroll={(y) => { if (box.current) box.current.scrollTop = y; }} />}
      </div>

      {createPortal(<>
        {ctx && <ContextMenu x={ctx.x} y={ctx.y} label={t("文件操作")} title={ctx.shot.base} sub={[dateText(ctx.shot), fmtSize(ctx.shot.item.size)].filter(Boolean).join(" · ")} items={menu(ctx.shot)} onClose={() => setCtx(null)} />}
        {removing && <DeleteDialog names={[removing.base]} mode={removing.del || "permanent"} days={days} onClose={() => setRemoving(null)}
          onConfirm={async (permanent) => {
            const gone = await removeFiles([join(path, removing.item.name)], permanent, goTrash);
            if (gone.length) { setRound((n) => n + 1); onRemoved(); }
          }} />}
        {shown && (
          <Suspense fallback={null}>
            <PreviewDialog
              path={join(path, shown.item.name)} item={shown.item} url={signedURL(join(path, shown.item.name))} downloadURL={signedURL(join(path, shown.item.name), undefined, true)}
              siblings={around} ordered dir={path} urlOf={(n) => signedURL(join(path, n))}
              thumbOf={(n) => { const it = byName.get(n); return it ? thumbOf(it) : undefined; }}
              canWrite={false} progress={progress} photo={() => api.photo(join(path, shown.item.name)).catch((e) => { toastErr(e); throw e; })}
              qualities={() => api.videoStreams(join(path, shown.item.name)).then((r) => r.streams ?? [], () => [])}
              open={setView} onClose={() => setView(null)} />
          </Suspense>
        )}
      </>, document.body)}
    </div>
  );
}

/** 右边的时间轴：年份排在它们在列表里的位置上，按住拖动就到那里。手机上平时只露出一个把手。 */
function Timeline({ months, top, max, h, scroll }: { months: { month: number; top: number }[]; top: number; max: number; h: number; scroll: (y: number) => void }) {
  const t = useT();
  const rail = useRef<HTMLDivElement>(null);
  const [drag, setDrag] = useState(false);
  const inner = h - 2 * PAD;
  const at = (y: number) => PAD + Math.min(1, Math.max(0, y / max)) * inner;
  const marks = useMemo(() => {
    const out: { y: number; year?: number; key: number }[] = [];
    let year = -1, text = -100, dot = -100;
    for (const m of months) {
      if (m.month < 0) continue;
      const y = at(m.top), yy = Math.floor(m.month / 12);
      if (yy !== year && y - text >= 20 && y <= h - PAD) { out.push({ y, year: yy, key: m.month }); text = dot = y; }
      else if (y - dot >= 9 && y - text >= 12) { out.push({ y, key: m.month }); dot = y; }
      year = yy;
    }
    // 点离后面的年份太近就不画
    return out.filter((m, i) => m.year !== undefined || !(out[i + 1]?.year !== undefined && out[i + 1].y - m.y < 12));
  }, [months, max, h]);
  // 正在看的月份：标题已经滚到顶上的最后一个。
  let i = months.findIndex((m) => m.top > top + HEAD);
  i = i < 0 ? months.length - 1 : Math.max(0, i - 1);
  const label = months[i].month < 0 ? t("日期未知") : monthText(months[i].month, "short");
  const move = (e: React.PointerEvent) => { const r = rail.current!.getBoundingClientRect(); scroll(Math.min(1, Math.max(0, (e.clientY - r.top - PAD) / inner)) * max); };
  return (
    <div ref={rail} className={"ph-rail" + (drag ? " drag" : "")} role="slider" tabIndex={0} aria-label={t("时间轴")} aria-orientation="vertical" aria-valuemin={0} aria-valuemax={months.length - 1} aria-valuenow={i} aria-valuetext={label}
      onPointerDown={(e) => { if (e.button) return; e.preventDefault(); e.currentTarget.setPointerCapture(e.pointerId); setDrag(true); if (!(e.target as HTMLElement).closest(".ph-knob")) move(e); }}
      onPointerMove={(e) => { if (drag) move(e); }} onPointerUp={() => setDrag(false)} onPointerCancel={() => setDrag(false)}
      onKeyDown={(e) => {
        const d = e.key === "ArrowDown" || e.key === "ArrowRight" ? 1 : e.key === "ArrowUp" || e.key === "ArrowLeft" ? -1 : 0;
        const n = e.key === "Home" ? 0 : e.key === "End" ? months.length - 1 : d ? Math.min(months.length - 1, Math.max(0, i + d)) : -1;
        if (n >= 0) { e.preventDefault(); e.stopPropagation(); scroll(n ? months[n].top : 0); }
      }}>
      {marks.map((m) => (m.year !== undefined ? <span key={m.key} className="ph-year num" style={{ top: m.y }}>{m.year}</span> : <i key={m.key} className="ph-dot" style={{ top: m.y }} />))}
      <span className="ph-knob" style={{ top: at(top) }}><b>{label}</b></span>
    </div>
  );
}
