// EPUB 阅读器：目录、字号、底色、翻页或滚动，记住看到哪里。
// 每一章放进不允许脚本的 sandbox 框架里显示（见 book.ts）；翻页靠分栏，把正文整体往左挪一屏。
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { ALargeSmall, ChevronLeft, ChevronRight, List as ListIcon, Minus, Plus, X } from "lucide-react";
import { useT } from "../i18n";
import { useTheme } from "../theme";
import { Failed, Loading } from "./common";
import { chapter, frameHTML, openBook, type Book, type Chapter } from "./book";
import { useOwnArrows } from "./host";
import { bindReader, useSaved, useStored, type ReaderActs } from "./reader";
import type { PreviewProps } from "./types";
import { Zip, imageType } from "./zip";
import "./reader.css";

type Paper = "auto" | "light" | "sepia" | "dark";
const papers: Record<Exclude<Paper, "auto">, { bg: string; fg: string; link: string }> = {
  light: { bg: "#ffffff", fg: "#1d2433", link: "#2456d6" },
  sepia: { bg: "#f5ecd9", fg: "#443524", link: "#8a4b12" },
  dark: { bg: "#15171c", fg: "#c9ced8", link: "#8ab4ff" },
};
/** 打开到哪里：一章里的比例（1 是最后一页），或者一个锚点。 */
type Spot = { i: number; at: number | string };

export default function Epub({ item, path, url, downloadURL, progress }: PreviewProps) {
  const t = useT();
  useTheme(); // 换主题时重新画
  const dark = document.documentElement.dataset.theme === "dark";
  const [set, setSet] = useStored<{ size: number; paper: Paper; flow: "page" | "scroll" }>("lumibox.reader", { size: 100, paper: "auto", flow: "page" });
  const [err, setErr] = useState<unknown>(null);
  const [book, setBook] = useState<Book | null>(null);
  const [spot, setSpot] = useState<Spot | null>(null);
  const [cont, setCont] = useState<{ i: number; c: Chapter } | null>(null);
  const [pos, setPos] = useState({ page: 0, pages: 1 }); // 滚动时 pages 是 0，page 是看到的比例
  const [panel, setPanel] = useState<"toc" | "set" | null>(null);
  const [bars, setBars] = useState(true);
  const zip = useRef<Zip | null>(null);
  const images = useRef(new Map<string, Promise<string>>());
  const cache = useRef(new Map<number, Promise<Chapter>>());
  // 记的是第几章加章内的比例；总长按读到的百分比倒推，“继续看”里显示的就和这里一样。读完了记 0。
  const save = useSaved((v) => progress.set(path, percent >= 100 ? 0 : v, percent > 0 ? (v / percent) * 100 : 0));
  useOwnArrows();

  // ---- 打开书 ----
  useEffect(() => {
    const ac = new AbortController(), pics = images.current;
    (async () => {
      const z = await Zip.open(url, item.size, ac.signal);
      const b = await openBook(z);
      const last = await progress.get(path);
      if (ac.signal.aborted) return;
      zip.current = z;
      setBook(b);
      const i = Math.min(b.spine.length - 1, Math.max(0, Math.floor(last ?? 0)));
      setSpot({ i, at: last && Math.floor(last) === i ? last - i : 0 });
    })().catch((e) => { if (!ac.signal.aborted) setErr(e); });
    return () => { ac.abort(); for (const p of pics.values()) p.then((u) => URL.revokeObjectURL(u), () => {}); pics.clear(); };
  }, [url]);

  const load = useCallback((i: number): Promise<Chapter> => {
    const c = cache.current, had = c.get(i);
    if (had) return had;
    const z = zip.current!;
    const p = chapter(z, book!.spine[i].path, (name) => {
      let u = images.current.get(name);
      if (!u) images.current.set(name, u = z.read(z.find(name)!).then((b) => URL.createObjectURL(new Blob([b], { type: imageType(name) }))));
      return u;
    });
    p.catch(() => c.delete(i));
    c.set(i, p);
    for (const k of c.keys()) if (Math.abs(k - i) > 3) c.delete(k);
    return p;
  }, [book]);

  useEffect(() => {
    if (!book || !spot || cont?.i === spot.i) return;
    let live = true;
    load(spot.i).then((c) => {
      if (!live) return;
      setCont({ i: spot.i, c });
      if (spot.i + 1 < book.spine.length) load(spot.i + 1).catch(() => {});
    }, (e) => { if (live) setErr(e); });
    return () => { live = false; };
  }, [book, spot, load]);

  // ---- 排版 ----
  const stage = useRef<HTMLDivElement>(null);
  const frame = useRef<HTMLIFrameElement>(null);
  const cover = useRef<HTMLDivElement>(null);
  const [dim, setDim] = useState({ w: 0, h: 0 });
  const [ready, setReady] = useState(0); // 框架每装好一次加一
  useLayoutEffect(() => {
    const el = stage.current;
    if (!el) return;
    const fit = () => setDim({ w: el.clientWidth, h: el.clientHeight });
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => ro.disconnect();
  }, [!book]);
  const paper = papers[set.paper === "auto" ? (dark ? "dark" : "light") : set.paper];
  const scroll = set.flow === "scroll" && !book?.fixed;
  const html = useMemo(() => (cont ? frameHTML(cont.c) : ""), [cont]);
  const where = useRef(pos); // 现在的位置，重新排版后回到同样的比例
  where.current = pos;
  const target = useRef<number | string | null>(null);
  const inside = useRef(""); // 框架里装着的是哪份内容；新的一章还没装好时不能拿旧的那章来排
  useEffect(() => { if (spot) target.current = spot.at; }, [spot]);

  const layout = useCallback(() => {
    const doc = frame.current?.contentDocument, st = doc?.getElementById("lb");
    if (!doc?.body || !st || !dim.w || !cont || inside.current !== html) return;
    const { w, h } = dim, narrow = w < 700, keep = set.paper === "light" || (set.paper === "auto" && !dark);
    const base = `html{touch-action:pan-y pinch-zoom;overscroll-behavior:none;background:${paper.bg};font-size:${(17 * set.size) / 100}px!important;-webkit-text-size-adjust:100%;writing-mode:horizontal-tb!important}`
      + `body{box-sizing:border-box;margin:0!important;color:${paper.fg};background:transparent!important;line-height:1.75;overflow-wrap:break-word;writing-mode:horizontal-tb!important;font-family:system-ui,-apple-system,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;user-select:text}`
      + `img,svg,video{max-width:100%!important;height:auto;object-fit:contain;break-inside:avoid}h1,h2,h3{line-height:1.35;break-after:avoid}pre{white-space:pre-wrap}table{max-width:100%}a{color:${paper.link}}`
      + (keep ? "" : `body *{color:inherit!important;background-color:transparent!important;border-color:currentColor}a,a *{color:${paper.link}!important}`);
    const at = target.current ?? (where.current.pages ? where.current.page / where.current.pages : where.current.page);
    target.current = null;
    const anchor = typeof at === "string" && at ? doc.getElementById(at) ?? doc.getElementsByName(at)[0] : null;
    const f = frame.current!;
    if (book?.fixed && cont.c.view) { // 每页固定大小的书：整页缩放到放得下
      const v = cont.c.view, k = Math.min(w / v.w, h / v.h);
      st.textContent = "html,body{margin:0;overflow:hidden}";
      f.style.cssText = `width:${v.w}px;height:${v.h}px;transform-origin:0 0;transform:translate(${(w - v.w * k) / 2}px,${(h - v.h * k) / 2}px) scale(${k})`;
      setPos({ page: 0, pages: 1 });
      return;
    }
    if (scroll) {
      const pad = narrow ? 22 : 40;
      st.textContent = base + `html{overflow:hidden}body{max-width:${760 + pad * 2}px;margin:0 auto!important;padding:${pad}px ${pad}px 24px!important;height:auto!important}img,svg{max-height:${h}px}`;
      f.style.cssText = `width:100%;height:0`;
      f.style.height = Math.max(h * 0.6, doc.documentElement.scrollHeight) + "px";
      const box = stage.current!, y = anchor ? anchor.getBoundingClientRect().top + f.offsetTop - 16 : typeof at === "number" ? at * f.offsetHeight : 0;
      box.scrollTop = at === 1 ? box.scrollHeight : y;
      setPos({ page: Math.min(1, box.scrollTop / Math.max(1, f.offsetHeight)), pages: 0 });
      return;
    }
    const cols = w >= 1000 ? 2 : 1, col = Math.min(w / cols - (narrow ? 44 : 72), cols === 2 ? 620 : 720), gap = w / cols - col, top = narrow ? 28 : 40, bottom = narrow ? 64 : 72;
    st.textContent = base + `html{height:100%;overflow:hidden}body{height:${h}px!important;padding:${top}px ${gap / 2}px ${bottom}px!important;column-width:${col}px;column-gap:${gap}px;column-fill:auto}img,svg{max-height:${h - top - bottom - 8}px!important}`;
    f.style.cssText = "width:100%;height:100%";
    doc.body.style.transform = "none";
    const n = Math.max(1, Math.round((doc.documentElement.scrollWidth + gap / 4) / (col + gap)));
    const pages = Math.max(1, Math.ceil(n / cols));
    const page = anchor ? Math.floor((anchor.getBoundingClientRect().left + 2) / w) : typeof at === "number" ? Math.floor(at * pages + 1e-6) : 0;
    setPos({ page: Math.min(pages - 1, Math.max(0, page)), pages });
  }, [dim, cont, html, set, dark, book]);
  useLayoutEffect(layout, [layout, ready]);
  useLayoutEffect(() => {
    const b = frame.current?.contentDocument?.body;
    if (b && pos.pages && inside.current === html) b.style.transform = `translateX(${-pos.page * dim.w}px)`;
  }, [pos, dim.w, ready]);

  // ---- 翻页 ----
  const go = useCallback((i: number, at: number | string = 0) => {
    if (!book || i < 0 || i >= book.spine.length) return;
    setPanel(null);
    target.current = at;
    setSpot({ i, at });
    if (cont?.i === i) setReady((n) => n + 1); // 就在这一章里，重新定位
  }, [book, cont]);
  const turn = useCallback((d: number) => {
    if (!cont || !book || spot?.i !== cont.i) return;
    const p = where.current;
    if (!p.pages) {
      const el = stage.current!, max = el.scrollHeight - el.clientHeight;
      if (d > 0 && el.scrollTop < max - 4) el.scrollBy({ top: el.clientHeight * 0.88, behavior: "smooth" });
      else if (d < 0 && el.scrollTop > 4) el.scrollBy({ top: -el.clientHeight * 0.88, behavior: "smooth" });
      else go(cont.i + d, d > 0 ? 0 : 1);
    } else if (p.page + d >= 0 && p.page + d < p.pages) setPos({ ...p, page: p.page + d });
    else go(cont.i + d, d > 0 ? 0 : 1);
  }, [cont, book, spot, go]);
  const side = book?.rtl ? -1 : 1; // 从右往左翻的书，左边是下一页

  const acts = useRef<ReaderActs>({ tap() {} });
  acts.current = {
    tap: (x, y, e) => {
      const doc = frame.current?.contentDocument;
      const k = book?.fixed && cont?.c.view ? frame.current!.getBoundingClientRect().width / cont.c.view.w : 1;
      const a = doc?.elementFromPoint(x / k, y / k)?.closest("[data-go], [data-out]");
      e.preventDefault();
      if (panel) { setPanel(null); return; }
      if (a?.getAttribute("data-go")) {
        const [p, frag] = a.getAttribute("data-go")!.split("#", 2), i = book!.spine.findIndex((s) => s.path === p);
        if (i >= 0) go(i, frag || 0);
        return;
      }
      const out = a?.getAttribute("data-out");
      if (out) { window.open(out, "_blank", "noopener,noreferrer"); return; }
      if (doc?.getSelection()?.toString()) return;
      const f = x / Math.max(1, dim.w);
      if (scroll || (f > 0.3 && f < 0.7)) setBars((v) => !v);
      else turn(f < 0.5 ? -side : side);
    },
    swipe: scroll ? undefined : (d) => turn(d * side),
    wheel: scroll ? undefined : (d) => turn(d),
  };
  const onLoad = () => {
    const doc = frame.current?.contentDocument;
    if (!doc) return;
    inside.current = html;
    // 多数浏览器能直接在框架里收到点击，文字也就能选中复制；Safari 收不到，改由盖在上面的一层来接。
    let works = false;
    doc.addEventListener("lb-probe", () => { works = true; });
    doc.dispatchEvent(new Event("lb-probe"));
    if (cover.current) cover.current.hidden = works;
    if (works) {
      bindReader(doc, acts); // 框架换内容时整页连同登记的操作一起没了，不用取消
      doc.addEventListener("keydown", (e) => { const k = new KeyboardEvent("keydown", { key: e.key, ctrlKey: e.ctrlKey, metaKey: e.metaKey, altKey: e.altKey, shiftKey: e.shiftKey, cancelable: true }); if (!window.dispatchEvent(k)) e.preventDefault(); });
    }
    setReady((n) => n + 1);
  };
  useEffect(() => (cover.current ? bindReader(cover.current, acts) : undefined), [!cont]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.ctrlKey || e.metaKey || e.altKey || (e.target as HTMLElement | null)?.closest?.("input, select, textarea, .pv-rpanel")) return;
      const d = e.key === "ArrowRight" ? side : e.key === "ArrowLeft" ? -side : e.key === "PageDown" || (e.key === " " && !e.shiftKey) ? 1 : e.key === "PageUp" || e.key === " " ? -1 : 0;
      if (!d || (e.key === " " && (e.target as HTMLElement | null)?.closest?.("button, a"))) return;
      e.preventDefault();
      turn(d);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [turn, side]);

  // ---- 进度 ----
  const frac = pos.pages ? pos.page / pos.pages : pos.page;
  const settled = !!cont && spot?.i === cont.i && ready > 0;
  useEffect(() => { if (settled) save(cont!.i + Math.min(0.999, frac)); }, [settled, cont?.i, frac]);
  const percent = useMemo(() => {
    if (!book || !cont) return 0;
    const total = book.spine.reduce((n, s) => n + s.size, 0), before = book.spine.slice(0, cont.i).reduce((n, s) => n + s.size, 0);
    const end = cont.i === book.spine.length - 1 && (pos.pages ? pos.page === pos.pages - 1 : pos.page > 0.9);
    return end ? 100 : Math.floor(((before + book.spine[cont.i].size * frac) / total) * 100);
  }, [book, cont, pos]);
  const here = useMemo(() => {
    if (!book || !cont) return -1;
    let n = -1;
    book.toc.forEach((x, k) => { const i = book.spine.findIndex((s) => s.path === x.path); if (i >= 0 && i <= cont.i && (n < 0 || book.spine.findIndex((s) => s.path === book.toc[n].path) < i)) n = k; });
    return n;
  }, [book, cont]);

  if (err) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;
  if (!book) return <Loading />;
  const papersList: [Paper, string][] = [["auto", t("跟随界面")], ["light", t("白")], ["sepia", t("米黄")], ["dark", t("黑")]];
  return (
    <div className={"pv-reader" + (bars ? "" : " bare")} style={{ background: paper.bg, color: paper.fg }}>
      <div className={"pv-rstage" + (scroll ? " flow" : "")} ref={stage}
        onScroll={() => { const el = stage.current!, f = frame.current; if (scroll && f) setPos({ page: Math.min(1, el.scrollTop / Math.max(1, f.offsetHeight)), pages: 0 }); }}>
        {scroll && cont && cont.i > 0 && settled && <button className="btn sm pv-rnext" onClick={() => go(cont.i - 1, 1)}>{t("上一章")}</button>}
        <div className="pv-rframe">
          <iframe ref={frame} title={book.title || item.name} sandbox="allow-same-origin" srcDoc={html} onLoad={onLoad} scrolling="no" />
          <div className="pv-rcover" ref={cover} />
        </div>
        {scroll && cont && cont.i < book.spine.length - 1 && settled && <button className="btn sm pv-rnext" onClick={() => go(cont.i + 1)}>{t("下一章")}</button>}
      </div>
      {!settled && <div className="pv-overlay-center pv-late"><Loading /></div>}

      {panel === "toc" && (
        <aside className="pv-photo pv-rpanel pv-toc" aria-label={t("章节")}>
          <header><b className="grow ellipsis">{book.title || t("章节")}</b><button className="icon-btn sm round" onClick={() => setPanel(null)} aria-label={t("收起")} title={t("收起")}><X /></button></header>
          <nav>{book.toc.map((x, k) => (
            <button key={k} className={"pv-toc-item" + (k === here ? " on" : "")} aria-current={k === here || undefined} disabled={!x.path} style={{ paddingLeft: 10 + x.depth * 16 }}
              ref={k === here ? (el) => el?.scrollIntoView({ block: "center" }) : undefined}
              onClick={() => go(book.spine.findIndex((s) => s.path === x.path), x.frag || 0)}>{x.label}</button>
          ))}</nav>
        </aside>
      )}
      {panel === "set" && (
        <aside className="pv-photo pv-rpanel pv-rset" aria-label={t("阅读设置")}>
          <header><b className="grow">{t("阅读设置")}</b><button className="icon-btn sm round" onClick={() => setPanel(null)} aria-label={t("收起")} title={t("收起")}><X /></button></header>
          <div className="pv-rrow"><span>{t("字号")}</span>
            <span className="pv-rsize"><button className="icon-btn sm round" disabled={set.size <= 70} onClick={() => setSet({ size: set.size - 10 })} aria-label={t("小一点")} title={t("小一点")}><Minus /></button>
              <b className="num">{set.size}%</b>
              <button className="icon-btn sm" disabled={set.size >= 220} onClick={() => setSet({ size: set.size + 10 })} aria-label={t("大一点")} title={t("大一点")}><Plus /></button></span></div>
          <div className="pv-rrow col"><span>{t("底色")}</span>
            <div className="seg pref-seg" role="radiogroup" aria-label={t("底色")}>{papersList.map(([k, label]) => <button key={k} role="radio" aria-checked={set.paper === k} className={set.paper === k ? "on" : ""} onClick={() => setSet({ paper: k })}>{label}</button>)}</div></div>
          {!book.fixed && <div className="pv-rrow col"><span>{t("翻页方式")}</span>
            <div className="seg pref-seg" role="radiogroup" aria-label={t("翻页方式")}>{([["page", t("翻页")], ["scroll", t("上下滚动")]] as const).map(([k, label]) => <button key={k} role="radio" aria-checked={set.flow === k} className={set.flow === k ? "on" : ""} onClick={() => setSet({ flow: k })}>{label}</button>)}</div></div>}
        </aside>
      )}

      <div className="pv-image-tools">
        <div className="pv-pill glass">
          {book.toc.length > 0 && <button className={"icon-btn sm bare" + (panel === "toc" ? " on" : "")} aria-pressed={panel === "toc"} onClick={() => setPanel(panel === "toc" ? null : "toc")} aria-label={t("章节")} title={t("章节")}><ListIcon /></button>}
          <button className="icon-btn sm bare" onClick={() => turn(-side)} aria-label={side > 0 ? t("上一页") : t("下一页")} title={side > 0 ? t("上一页") : t("下一页")}><ChevronLeft /></button>
          <span className="pv-rpos num">{pos.pages > 1 ? `${pos.page + 1} / ${pos.pages} · ` : ""}{percent}%</span>
          <button className="icon-btn sm bare" onClick={() => turn(side)} aria-label={side > 0 ? t("下一页") : t("上一页")} title={side > 0 ? t("下一页") : t("上一页")}><ChevronRight /></button>
          <button className={"icon-btn sm bare" + (panel === "set" ? " on" : "")} aria-pressed={panel === "set"} onClick={() => setPanel(panel === "set" ? null : "set")} aria-label={t("阅读设置")} title={t("阅读设置：字号、底色、翻页或滚动")}><ALargeSmall /></button>
        </div>
      </div>
    </div>
  );
}
