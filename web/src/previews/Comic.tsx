// 漫画阅读器：CBZ 直接在浏览器里按页取；CBR、CB7、CBT 只能从头顺序读，由服务器一遍读完、图片依次发过来。
// 单页、双页、从右往左、条漫；点左右两边翻页，点中间收起工具条，双击中间放大。
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { ArrowLeftRight, BookOpen, ChevronLeft, ChevronRight, LoaderCircle, RectangleVertical, Rows3 } from "lucide-react";
import { useT, t as tr } from "../i18n";
import { comicURL } from "../api";
import { useNarrow } from "../components/ui";
import { Failed, Loading } from "./common";
import { useOwnArrows } from "./host";
import { bindReader, useSaved, useStored, type ReaderActs } from "./reader";
import type { PreviewProps } from "./types";
import { natural } from "./util";
import { NotZip, Zip, decodeText, imageType } from "./zip";
import "./reader.css";

interface Page { name: string; blob: () => Promise<Blob>; w?: number; h?: number }
type Mode = "single" | "double" | "strip";

/** 不算页的：系统放的垃圾文件、隐藏文件。 */
const junk = (p: string) => p.split("/").some((x) => x === "__MACOSX" || x.startsWith("."));
const isInfo = (p: string) => /(^|\/)comicinfo\.xml$/i.test(p);
const rtlOf = (xml: string) => /<Manga>\s*YesAndRightToLeft\s*<\/Manga>/i.test(xml);
const blobOf = (name: string, b: BlobPart) => new Blob([b], { type: imageType(name) });

/** 服务器依次发来的图片，格式见服务端 archive.ComicPages。 */
async function stream(url: string, signal: AbortSignal, each: (name: string, body: Blob) => void) {
  const res = await fetch(url, { signal });
  if (!res.ok || !res.body) {
    const j = await res.json().catch(() => null) as { error?: { message?: string } } | null;
    throw new Error(j?.error?.message ? tr(j.error.message) : tr("读取失败（{code}）", { code: res.status }));
  }
  const rd = res.body.getReader();
  let have: Uint8Array<ArrayBuffer>[] = [], n = 0;
  const take = async (want: number): Promise<Uint8Array<ArrayBuffer>[] | null> => {
    while (n < want) {
      const { done, value } = await rd.read();
      if (done) { if (n) throw new Error(tr("没有读完整")); return null; }
      have.push(value as Uint8Array<ArrayBuffer>); n += value.length;
    }
    const out: Uint8Array<ArrayBuffer>[] = [];
    for (let k = want; k > 0;) {
      const c = have[0];
      if (c.length <= k) { out.push(c); have.shift(); k -= c.length; } else { out.push(c.subarray(0, k)); have[0] = c.subarray(k); k = 0; }
    }
    n -= want;
    return out;
  };
  const join = async (want: number) => { const p = await take(want); return p && new Uint8Array(await new Blob(p).arrayBuffer()); };
  for (;;) {
    const h = await join(4);
    if (!h) return;
    const len = new DataView(h.buffer).getUint32(0);
    const m = await join(len + 8);
    if (!m) throw new Error(tr("没有读完整"));
    const name = new TextDecoder().decode(m.subarray(0, len)), size = Number(new DataView(m.buffer).getBigUint64(len));
    const body = size ? await take(size) : [];
    if (!body) throw new Error(tr("没有读完整"));
    each(name, new Blob(body, { type: imageType(name) }));
  }
}

export default function Comic({ item, path, dir, url, downloadURL, inFiles, progress }: PreviewProps) {
  const t = useT();
  const narrow = useNarrow();
  const [set, setSet] = useStored<{ mode: Mode; rtl: Record<string, boolean> }>("lumibox.comic", { mode: "single", rtl: {} });
  const [err, setErr] = useState<unknown>(null);
  const [pages, setPages] = useState<Page[]>([]);
  const [busy, setBusy] = useState(true); // 还在一页页收
  const [auto, setAuto] = useState(false); // 文件里写着从右往左
  const [cur, setCur] = useState(0);
  const [bars, setBars] = useState(true);
  const [zoom, setZoom] = useState(false);
  const [, redraw] = useState(0); // 知道了某一页的尺寸
  const start = useRef<number | null>(null); // 上次看到第几页，还没收到那么多页时先记着
  const save = useSaved((n) => progress.set(path, n <= 1 || (!busy && n >= pages.length) ? 0 : n, busy ? 0 : pages.length)); // 记页码，翻到最后算看完
  useOwnArrows();
  const rtl = set.rtl[dir] ?? auto;
  const mode: Mode = narrow && set.mode === "double" ? "single" : set.mode;

  useEffect(() => {
    const ac = new AbortController();
    (async () => {
      start.current = Math.max(0, Math.floor((await progress.get(path)) ?? 1) - 1);
      try {
        const z = await Zip.open(url, item.size, ac.signal);
        const list = z.entries.filter((e) => !junk(e.name) && imageType(e.name)).sort((a, b) => natural(a.name, b.name));
        if (!list.length) throw new Error(t("里面没有图片"));
        const info = z.entries.find((e) => isInfo(e.name));
        if (info) setAuto(rtlOf(decodeText(await z.read(info).catch(() => new Uint8Array()))));
        if (ac.signal.aborted) return;
        setCur(Math.min(list.length - 1, start.current));
        setPages(list.map((e) => ({ name: e.name, blob: () => z.read(e).then((b) => blobOf(e.name, b)) })));
      } catch (e) {
        if (!(e instanceof NotZip)) throw e;
        if (!inFiles) throw new Error(t("这种格式要下载后才能看"));
        const got: Page[] = [];
        let timer = 0;
        const show = () => { timer = 0; setPages([...got].sort((a, b) => natural(a.name, b.name))); };
        await stream(comicURL(path), ac.signal, (name, body) => {
          if (isInfo(name)) { void body.text().then((x) => setAuto(rtlOf(x))); return; }
          got.push({ name, blob: async () => body });
          if (!timer) timer = window.setTimeout(show, got.length < 4 ? 0 : 300);
        }).finally(() => { clearTimeout(timer); if (!ac.signal.aborted) show(); });
        if (!got.length) throw new Error(t("里面没有图片"));
      }
      if (!ac.signal.aborted) setBusy(false);
    })().catch((e) => { if (!ac.signal.aborted) { setErr(e); setBusy(false); } });
    return () => ac.abort();
  }, [url]);
  // 边收边看时，收到了上次看到的那一页才翻过去；收的时候前面可能插进来几页，跟着正在看的那一页走。
  const at = useRef("");
  useLayoutEffect(() => {
    if (!pages.length) return;
    if (start.current !== null && (pages.length > start.current || !busy)) { const n = Math.min(pages.length - 1, start.current); start.current = null; setCur(n); at.current = pages[n].name; return; }
    const i = pages.findIndex((p) => p.name === at.current);
    if (i >= 0) setCur(i);
  }, [pages, busy]);
  useEffect(() => { if (pages[cur]) at.current = pages[cur].name; }, [cur]);

  // ---- 图片：留着最近的二十来张，其余的放掉 ----
  const urls = useRef(new Map<string, Promise<string>>());
  const live = useRef(new Set<string>());
  useEffect(() => () => { for (const p of urls.current.values()) p.then((u) => URL.revokeObjectURL(u), () => {}); urls.current.clear(); }, []);
  const urlOf = useCallback((p: Page): Promise<string> => {
    const m = urls.current;
    let u = m.get(p.name);
    if (u) m.delete(p.name); // 放到最后，算最近用过
    else {
      u = p.blob().then(async (b) => {
        const s = URL.createObjectURL(b);
        if (!p.w) { const i = new Image(); i.src = s; await i.decode().catch(() => {}); if (i.naturalWidth) { p.w = i.naturalWidth; p.h = i.naturalHeight; redraw((n) => n + 1); } }
        return s;
      });
      u.catch(() => m.delete(p.name));
    }
    m.set(p.name, u);
    for (const [k, v] of m) { if (m.size <= 24) break; if (!live.current.has(k)) { m.delete(k); v.then((x) => URL.revokeObjectURL(x), () => {}); } }
    return u;
  }, []);

  // ---- 翻页 ----
  const wide = (i: number) => { const p = pages[i]; return !!p?.w && p.w > p.h! * 1.1; };
  const spreads: number[][] = [];
  for (let i = 0; i < pages.length;) {
    if (mode !== "double" || i === 0 || wide(i) || i + 1 >= pages.length || wide(i + 1)) spreads.push([i++]);
    else { spreads.push([i, i + 1]); i += 2; }
  }
  const si = Math.max(0, spreads.findIndex((s) => s.includes(cur)));
  const shown = spreads[si] ?? [];
  const ended = si === spreads.length - 1;
  useEffect(() => { if (pages.length && start.current === null) save(ended ? pages.length : cur + 1); }, [cur, ended, busy, pages.length > 0]);
  const strip = useRef<HTMLDivElement>(null);
  const jump = useCallback((n: number) => {
    n = Math.min(pages.length - 1, Math.max(0, n));
    setCur(n); setZoom(false);
    strip.current?.children[n]?.scrollIntoView({ block: "start" });
  }, [pages.length]);
  const turn = (d: number) => {
    if (mode === "strip") { strip.current?.scrollBy({ top: d * strip.current.clientHeight * 0.88, behavior: "smooth" }); return; }
    const s = spreads[si + d];
    if (s) { setCur(s[0]); setZoom(false); }
  };
  const side = rtl && mode !== "strip" ? -1 : 1;
  useEffect(() => {
    if (mode === "strip") return;
    for (const d of [1, 2, -1]) for (const i of spreads[si + d] ?? []) urlOf(pages[i]).catch(() => {});
  }, [si, mode, pages.length]);

  const stage = useRef<HTMLDivElement>(null);
  const last = useRef(0);
  const acts = useRef<ReaderActs>({ tap() {} });
  acts.current = {
    tap: (x, y) => {
      const el = stage.current!, f = x / Math.max(1, el.clientWidth), mid = f > 0.3 && f < 0.7;
      const twice = Date.now() - last.current < 300;
      last.current = Date.now();
      if (zoom ? twice : twice && mid) { // 放大时对准点的地方
        last.current = 0;
        const gx = (el.scrollLeft + x) / el.scrollWidth, gy = (el.scrollTop + y) / el.scrollHeight;
        setZoom(!zoom); setBars(true);
        if (!zoom) requestAnimationFrame(() => { el.scrollLeft = gx * el.scrollWidth - el.clientWidth / 2; el.scrollTop = gy * el.scrollHeight - el.clientHeight / 2; });
      } else if (mid || zoom) setBars((v) => !v);
      else turn(f < 0.5 ? -side : side);
    },
    swipe: zoom ? undefined : (d) => turn(d * side),
    wheel: zoom ? undefined : (d) => turn(d),
  };
  const ready = pages.length > 0;
  useEffect(() => (stage.current && mode !== "strip" ? bindReader(stage.current, acts) : undefined), [ready, mode]);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.ctrlKey || e.metaKey || e.altKey || (e.target as HTMLElement | null)?.closest?.("input, select, textarea")) return;
      const d = e.key === "ArrowRight" ? side : e.key === "ArrowLeft" ? -side : e.key === "PageDown" || (e.key === " " && !e.shiftKey) ? 1 : e.key === "PageUp" || e.key === " " ? -1 : 0;
      if (e.key === "Home" || e.key === "End") { e.preventDefault(); jump(e.key === "Home" ? 0 : pages.length - 1); return; }
      if (!d || (e.key === " " && (e.target as HTMLElement | null)?.closest?.("button, a"))) return;
      e.preventDefault();
      turn(d);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });
  // 换成条漫时滚到正在看的那一页
  useLayoutEffect(() => { if (mode === "strip" && ready) strip.current?.children[cur]?.scrollIntoView({ block: "start" }); }, [mode, ready]);

  if (err && !pages.length) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;
  if (!pages.length) return <Loading />;
  const modes: [Mode, string, typeof Rows3][] = [["single", t("单页"), RectangleVertical], ...(narrow ? [] : [["double", t("双页"), BookOpen] as [Mode, string, typeof Rows3]]), ["strip", t("条漫：从上往下连着看"), Rows3]];
  return (
    <div className={"pv-reader pv-comic" + (bars ? "" : " bare")}>
      {mode === "strip" ? (
        <div className="pv-strips" ref={strip} onClick={() => setBars((v) => !v)}
          onScroll={() => {
            const el = strip.current!, y = el.scrollTop + el.clientHeight / 3;
            let a = 0, b = el.children.length - 1;
            while (a < b) { const m = (a + b + 1) >> 1; if ((el.children[m] as HTMLElement).offsetTop <= y) a = m; else b = m - 1; }
            if (a !== cur) setCur(a);
          }}>
          {pages.map((p) => <StripPage key={p.name} page={p} urlOf={urlOf} live={live.current} root={strip} />)}
        </div>
      ) : (
        <div className={"pv-spread" + (zoom ? " zoom" : "")} ref={stage}>
          <div className="pv-sheet2" style={{ flexDirection: rtl ? "row-reverse" : "row" }}>
            {shown.map((i) => <PageImg key={pages[i].name} page={pages[i]} urlOf={urlOf} live={live.current} half={shown.length > 1} alt={t("第 {n} 页", { n: i + 1 })} />)}
          </div>
        </div>
      )}
      <div className="pv-image-tools">
        <div className="pv-pill glass">
          <button className="icon-btn sm bare" onClick={() => turn(-side)} aria-label={side > 0 ? t("上一页") : t("下一页")} title={side > 0 ? t("上一页") : t("下一页")}><ChevronLeft /></button>
          <PageInput cur={cur} n={pages.length} go={jump} />
          {busy && <LoaderCircle className="spin pv-rbusy" aria-label={t("还在收后面的页")} />}
          <button className="icon-btn sm bare" onClick={() => turn(side)} aria-label={side > 0 ? t("下一页") : t("上一页")} title={side > 0 ? t("下一页") : t("上一页")}><ChevronRight /></button>
          <span className="pv-pill-sep" />
          {modes.map(([k, label, Icon]) => <button key={k} className={"icon-btn sm bare" + (mode === k ? " on" : "")} aria-pressed={mode === k} onClick={() => { setSet({ mode: k }); setZoom(false); }} aria-label={label} title={label}><Icon /></button>)}
          {mode !== "strip" && <button className={"icon-btn sm bare" + (rtl ? " on" : "")} aria-pressed={rtl} aria-label={t("从右往左翻")} title={t("从右往左翻")}
            onClick={() => setSet({ rtl: Object.fromEntries([...Object.entries(set.rtl).filter(([k]) => k !== dir), [dir, !rtl]].slice(-50)) })}><ArrowLeftRight /></button>}
        </div>
      </div>
      {!!err && <div className="pv-rnote">{(err as Error).message}</div>}
    </div>
  );
}

function PageInput({ cur, n, go }: { cur: number; n: number; go: (i: number) => void }) {
  const t = useT();
  const [v, setV] = useState("");
  const [on, setOn] = useState(false);
  return <>
    <input className="pv-page num" value={on ? v : String(cur + 1)} inputMode="numeric" aria-label={t("页码")}
      onFocus={(e) => { setV(String(cur + 1)); setOn(true); e.target.select(); }} onBlur={() => setOn(false)} onChange={(e) => setV(e.target.value.replace(/\D/g, ""))}
      onKeyDown={(e) => { if (e.key === "Enter") { go((Number(v) || 1) - 1); e.currentTarget.blur(); } }} />
    <span className="muted num">/ {n}</span>
  </>;
}

type ImgProps = { page: Page; urlOf: (p: Page) => Promise<string>; live: Set<string> };

function usePage({ page, urlOf, live }: ImgProps, on: boolean) {
  const [src, setSrc] = useState("");
  const [bad, setBad] = useState(false);
  useEffect(() => {
    if (!on) { setSrc(""); return; }
    let ok = true;
    live.add(page.name);
    urlOf(page).then((u) => { if (ok) setSrc(u); }, () => { if (ok) setBad(true); });
    return () => { ok = false; live.delete(page.name); };
  }, [page, on]);
  return { src, bad };
}

function PageImg(p: ImgProps & { half: boolean; alt: string }) {
  const t = useT();
  const { src, bad } = usePage(p, true);
  if (bad) return <span className="pv-rbad">{t("这一页打不开")}</span>;
  return src ? <img src={src} alt={p.alt} draggable={false} className={p.half ? "half" : ""} /> : <span className={"pv-rwait pv-late" + (p.half ? " half" : "")}><LoaderCircle className="spin" /></span>;
}

/** 条漫的一页：快要看到时才取图，离远了放掉；高度按图片的比例占好，上面的页变高时不把正在看的顶走。 */
function StripPage(p: ImgProps & { root: React.RefObject<HTMLDivElement | null> }) {
  const t = useT();
  const box = useRef<HTMLDivElement>(null);
  const [near, setNear] = useState(false);
  const { src, bad } = usePage(p, near);
  useEffect(() => {
    const io = new IntersectionObserver((es) => setNear(es[es.length - 1].isIntersecting), { root: p.root.current, rootMargin: "150% 0px" });
    io.observe(box.current!);
    return () => io.disconnect();
  }, []);
  const ratio = p.page.w ? p.page.h! / p.page.w : 1.42;
  const was = useRef(0);
  useLayoutEffect(() => {
    const el = box.current!, root = p.root.current, h = el.offsetHeight, d = h - was.current;
    if (was.current && d && root && el.offsetTop + was.current < root.scrollTop) root.scrollTop += d;
    was.current = h;
  }, [ratio]);
  return <div ref={box} className="pv-strip-page" style={{ aspectRatio: String(1 / ratio) }}>{bad ? <span className="pv-rbad">{t("这一页打不开")}</span> : src && <img src={src} alt="" draggable={false} />}</div>;
}
