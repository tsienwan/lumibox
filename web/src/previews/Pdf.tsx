// PDF：pdfjs-dist。worker、CMap、标准字体和 wasm 解码器都用 Vite 打包成同源文件，不走 CDN；不执行 PDF 里的脚本。
// 连续滚动，页面进入视野时才渲染；翻页、缩放、适应宽度。
import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { ChevronDown, ChevronUp, MoveHorizontal, ZoomIn, ZoomOut } from "lucide-react";
import * as pdfjs from "pdfjs-dist";
import type { PDFDocumentProxy, PDFPageProxy, RenderTask } from "pdfjs-dist";
import workerURL from "pdfjs-dist/build/pdf.worker.min.mjs?url";
import { useT } from "../i18n";
import { toast } from "../components/ui";
import { Failed, Loading } from "./common";
import type { PreviewProps } from "./types";

pdfjs.GlobalWorkerOptions.workerSrc = workerURL;

// 资源文件名 → 打包后的同源地址。
function table(mods: Record<string, string>): Map<string, string> {
  const m = new Map<string, string>();
  for (const [k, v] of Object.entries(mods)) m.set(k.slice(k.lastIndexOf("/") + 1), v);
  return m;
}
const assets = {
  cMapUrl: table(import.meta.glob("../../node_modules/pdfjs-dist/cmaps/*.bcmap", { eager: true, query: "?url", import: "default" }) as Record<string, string>),
  standardFontDataUrl: table(import.meta.glob(["../../node_modules/pdfjs-dist/standard_fonts/*.pfb", "../../node_modules/pdfjs-dist/standard_fonts/*.ttf"], { eager: true, query: "?url", import: "default" }) as Record<string, string>),
  wasmUrl: table(import.meta.glob(["../../node_modules/pdfjs-dist/wasm/*.wasm", "!../../node_modules/pdfjs-dist/wasm/quickjs-eval.wasm"], { eager: true, query: "?url", import: "default" }) as Record<string, string>),
};

/** 给 pdf.js 取 CMap、字体、wasm：只从上面的表里取，不认识的文件直接失败。 */
class BinaryDataFactory {
  async fetch({ kind, filename }: { kind: keyof typeof assets; filename: string }): Promise<Uint8Array> {
    const url = assets[kind]?.get(filename);
    if (!url) throw new Error("pdf: " + kind + " " + filename);
    const res = await fetch(url);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return new Uint8Array(await res.arrayBuffer());
  }
}

const gap = 16;
/** 页数不少于这么多才记看到第几页；几页的单子不用。 */
const longDoc = 5;

export default function Pdf({ item, path, url, downloadURL, progress }: PreviewProps) {
  const t = useT();
  const [doc, setDoc] = useState<PDFDocumentProxy | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [sizes, setSizes] = useState<{ w: number; h: number }[]>([]);
  const [scale, setScale] = useState(0); // 0 表示还没定，先按适应宽度
  const [fitW, setFitW] = useState(true);
  const [page, setPage] = useState(1);
  const [pageInput, setPageInput] = useState("1");
  const scroller = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setDoc(null); setErr(null); setSizes([]); setScale(0); setFitW(true); setPage(1);
    const task = pdfjs.getDocument({
      url, isEvalSupported: false, enableXfa: false, useWorkerFetch: false, cMapPacked: true,
      cMapUrl: "/", standardFontDataUrl: "/", wasmUrl: "/",
      BinaryDataFactory,
    } as Parameters<typeof pdfjs.getDocument>[0]);
    let live = true;
    task.promise.then(async (d) => {
      // 先按第一页的尺寸给每页占位，再在后台取各页的真实尺寸（大多数文档每页一样大）。
      const first = (await d.getPage(1)).getViewport({ scale: 1 });
      if (!live) return;
      const out = Array.from({ length: d.numPages }, () => ({ w: first.width, h: first.height }));
      setSizes(out.slice());
      setDoc(d);
      let changed = false;
      for (let i = 2; i <= d.numPages && live; i++) {
        const vp = (await d.getPage(i)).getViewport({ scale: 1 });
        if (vp.width !== out[i - 1].w || vp.height !== out[i - 1].h) { out[i - 1] = { w: vp.width, h: vp.height }; changed = true; }
        if (changed && (i % 50 === 0 || i === d.numPages)) { changed = false; if (live) setSizes(out.slice()); }
      }
    }).catch((e) => { if (live) setErr(e); });
    return () => { live = false; void task.destroy(); };
  }, [url]);

  const widest = useMemo(() => sizes.reduce((m, s) => Math.max(m, s.w), 0), [sizes]);
  const fitScale = useCallback(() => {
    const el = scroller.current;
    if (!el || !widest) return 1;
    return Math.max(0.2, Math.min(4, (el.clientWidth - 48) / widest));
  }, [widest]);

  useEffect(() => {
    if (!widest) return;
    if (fitW) setScale(fitScale());
    const el = scroller.current;
    if (!el || !fitW) return;
    const ro = new ResizeObserver(() => setScale(fitScale()));
    ro.observe(el);
    return () => ro.disconnect();
  }, [widest, fitW, fitScale]);

  // 跟踪当前页：看视口中线落在哪一页。
  const onScroll = () => {
    const el = scroller.current;
    if (!el || !scale) return;
    const mid = el.scrollTop + el.clientHeight / 3;
    let y = gap, p = 1;
    for (let i = 0; i < sizes.length; i++) {
      y += sizes[i].h * scale + gap;
      if (y > mid) { p = i + 1; break; }
      p = i + 1;
    }
    if (p !== page) { setPage(p); setPageInput(String(p)); }
  };

  const goto = (n: number) => {
    const el = scroller.current;
    if (!el || !sizes.length) return;
    n = Math.max(1, Math.min(sizes.length, n));
    let y = gap;
    for (let i = 0; i < n - 1; i++) y += sizes[i].h * scale + gap;
    el.scrollTo({ top: y - gap / 2 });
    setPage(n); setPageInput(String(n));
  };

  // 缩放时保持当前阅读位置的比例。
  const zoom = (s: number) => {
    const el = scroller.current;
    const ratio = el ? el.scrollTop / Math.max(1, el.scrollHeight) : 0;
    setFitW(false);
    setScale(Math.max(0.2, Math.min(5, s)));
    requestAnimationFrame(() => { if (el) el.scrollTop = ratio * el.scrollHeight; });
  };

  // 接着上次看到的那一页；停在一页上一会儿才记，离开时也记。翻到最后一页算看完，记 0。
  const total = sizes.length;
  const store = useRef(progress);
  store.current = progress;
  const at = useRef(1), saved = useRef(1), resumed = useRef(false);
  at.current = page;
  const ready = !!doc && !!scale;
  const savePage = useCallback(() => {
    if (!resumed.current || total < longDoc || at.current === saved.current) return;
    saved.current = at.current;
    store.current.set(path, at.current <= 1 || at.current >= total ? 0 : at.current, total);
  }, [path, total]);
  const gotoRef = useRef(goto);
  gotoRef.current = goto;
  useEffect(() => {
    if (!ready || total < longDoc || resumed.current) return;
    let live = true;
    store.current.get(path).then((n) => {
      if (!live) return;
      resumed.current = true;
      if (!n || n < 2 || n >= total || at.current !== 1) return;
      saved.current = n;
      gotoRef.current(n);
      toast(t("从第 {n} 页继续", { n }));
    }, () => { if (live) resumed.current = true; });
    return () => { live = false; };
  }, [ready, total, path, t]);
  useEffect(() => {
    const id = window.setTimeout(savePage, 1500);
    return () => window.clearTimeout(id);
  }, [page, savePage]);
  useEffect(() => savePage, [savePage]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null;
      if (el && /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName)) return;
      if ((e.ctrlKey || e.metaKey) && (e.key === "=" || e.key === "+")) { e.preventDefault(); zoom(scale * 1.2); }
      else if ((e.ctrlKey || e.metaKey) && e.key === "-") { e.preventDefault(); zoom(scale / 1.2); }
      else if (e.key === "PageDown") { e.preventDefault(); goto(page + 1); }
      else if (e.key === "PageUp") { e.preventDefault(); goto(page - 1); }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  if (err) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;
  if (!doc || !scale) return <><div className="pv-scroll" ref={scroller} /><div className="pv-overlay-center"><Loading /></div></>;

  return (
    <div className="pv-pdf">
      <div className="pv-scroll pv-pdf-pages" ref={scroller} onScroll={onScroll}>
        {sizes.map((s, i) => <PageView key={i} doc={doc} n={i + 1} w={s.w * scale} h={s.h * scale} scale={scale} root={scroller} />)}
      </div>
      <div className="pv-image-tools">
        <div className="pv-pill glass">
          <button className="icon-btn sm bare" onClick={() => goto(page - 1)} disabled={page <= 1} aria-label={t("上一页")} title={t("上一页")}><ChevronUp /></button>
          <input className="pv-page num" value={pageInput} inputMode="numeric" aria-label={t("页码")}
            onChange={(e) => setPageInput(e.target.value.replace(/\D/g, ""))}
            onKeyDown={(e) => { if (e.key === "Enter") goto(Number(pageInput) || 1); }}
            onBlur={() => setPageInput(String(page))} />
          <span className="muted num">/ {sizes.length}</span>
          <button className="icon-btn sm bare" onClick={() => goto(page + 1)} disabled={page >= sizes.length} aria-label={t("下一页")} title={t("下一页")}><ChevronDown /></button>
          <span className="pv-pill-sep" />
          <button className="icon-btn sm bare" onClick={() => zoom(scale / 1.2)} aria-label={t("缩小")} title={t("缩小")}><ZoomOut /></button>
          <span className="pv-zoom num">{Math.round(scale * 100)}%</span>
          <button className="icon-btn sm bare" onClick={() => zoom(scale * 1.2)} aria-label={t("放大")} title={t("放大")}><ZoomIn /></button>
          <button className={"icon-btn sm bare" + (fitW ? " on" : "")} onClick={() => setFitW(true)} aria-label={t("适应宽度")} title={t("适应宽度")}><MoveHorizontal /></button>
        </div>
      </div>
    </div>
  );
}

/** 一页：进入视野（前后各留一屏）时渲染到 canvas，离开很远时释放。 */
function PageView({ doc, n, w, h, scale, root }: { doc: PDFDocumentProxy; n: number; w: number; h: number; scale: number; root: RefObject<HTMLDivElement | null> }) {
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const [visible, setVisible] = useState(false);

  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const io = new IntersectionObserver((es) => setVisible(es.some((e) => e.isIntersecting)), { root: root.current, rootMargin: "100% 0px" });
    io.observe(el);
    return () => io.disconnect();
  }, [root]);

  useEffect(() => {
    if (!visible) return;
    let task: RenderTask | null = null;
    let page: PDFPageProxy | null = null;
    let live = true;
    const timer = setTimeout(async () => {
      try {
        page = await doc.getPage(n);
        const c = canvas.current;
        if (!live || !c) return;
        const dpr = Math.min(window.devicePixelRatio || 1, 3);
        const vp = page.getViewport({ scale: scale * dpr });
        c.width = Math.floor(vp.width);
        c.height = Math.floor(vp.height);
        task = page.render({ canvas: c, viewport: vp });
        await task.promise;
      } catch { /* 取消或单页失败时留白 */ }
    }, 60);
    return () => { live = false; clearTimeout(timer); task?.cancel(); };
  }, [visible, doc, n, scale]);

  return (
    <div className="pv-pdf-page" ref={box} style={{ width: w, height: h }} data-page={n}>
      {visible && <canvas ref={canvas} style={{ width: w, height: h }} />}
    </div>
  );
}
