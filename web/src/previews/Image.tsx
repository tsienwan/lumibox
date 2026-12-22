// 图片查看器：滚轮朝光标缩放、拖动、旋转、适应窗口、切换同目录图片、底部缩略条。HEIC/HEIF 在浏览器里解码。
// 触屏上：两指捏合缩放，适应窗口时左右滑动切换上一张、下一张。
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type PointerEvent as RPointerEvent, type WheelEvent as RWheelEvent } from "react";
import { ChevronLeft, ChevronRight, Expand, Info, RotateCcw, RotateCw, ZoomIn, ZoomOut } from "lucide-react";
import { useT } from "../i18n";
import { imageExts } from "./index";
import { Failed, Loading } from "./common";
import { PhotoPanel } from "./PhotoPanel";
import type { PreviewProps } from "./types";
import { extOf, fetchBytes, hasExt, sameKind } from "./util";

const heicExts = ["heic", "heif"];
const minScale = 0.02, maxScale = 40;

// 换一张图会重新建这个组件，信息面板开着没有记在外面。
let infoOpen = false;

interface View { s: number; x: number; y: number; r: number }

export default function Image({ item, url, downloadURL, siblings, urlOf, thumbOf, photo, ordered, open }: PreviewProps) {
  const t = useT();
  const isHeic = heicExts.includes(extOf(item.name));
  const [src, setSrc] = useState<string | null>(isHeic ? null : url);
  const [err, setErr] = useState<unknown>(null);
  const [nat, setNat] = useState<{ w: number; h: number } | null>(null);
  const [view, setView] = useState<View>({ s: 1, x: 0, y: 0, r: 0 });
  const [fitted, setFitted] = useState(true);
  const stage = useRef<HTMLDivElement>(null);
  const placeholder = thumbOf?.(item.name);
  const [info, setInfo] = useState(infoOpen);
  const showInfo = (v: boolean) => { infoOpen = v; setInfo(v); };
  const drag = useRef<{ id: number; x: number; y: number; vx: number; vy: number; touch: boolean; fitted: boolean } | null>(null);
  // 屏幕上按着的手指；两根手指时是捏合缩放。
  const pts = useRef(new Map<number, { x: number; y: number }>());
  const pinch = useRef<{ d: number; s: number; mx: number; my: number; vx: number; vy: number } | null>(null);

  // 换图：普通图片直接用地址；HEIC 先下载再解码成 PNG。
  useEffect(() => {
    setErr(null); setNat(null); setFitted(true);
    if (!isHeic) { setSrc(url); return; }
    setSrc(null);
    const ac = new AbortController();
    let obj = "";
    (async () => {
      const buf = await fetchBytes(url, ac.signal);
      const { decodeHeic } = await import("./heic");
      const blob = await decodeHeic(buf);
      if (ac.signal.aborted) return;
      obj = URL.createObjectURL(blob);
      setSrc(obj);
    })().catch((e) => { if (!ac.signal.aborted) setErr(e); });
    return () => { ac.abort(); if (obj) URL.revokeObjectURL(obj); };
  }, [url, isHeic]);

  const fitScale = useCallback((r: number, n = nat): number => {
    const el = stage.current;
    if (!el || !n) return 1;
    const rot = r % 180 !== 0;
    const w = rot ? n.h : n.w, h = rot ? n.w : n.h;
    const pad = 32;
    return Math.min((el.clientWidth - pad) / w, (el.clientHeight - pad) / h, 1);
  }, [nat]);

  const fit = useCallback((r = view.r) => { setView({ s: fitScale(r), x: 0, y: 0, r }); setFitted(true); }, [fitScale, view.r]);

  useLayoutEffect(() => { if (nat) setView({ s: fitScale(0, nat), x: 0, y: 0, r: 0 }); }, [nat, fitScale]);

  // 窗口变化时，如果还是“适应窗口”状态就重新适应。
  useEffect(() => {
    const el = stage.current;
    if (!el) return;
    const ro = new ResizeObserver(() => { if (fitted) setView((v) => ({ ...v, s: fitScale(v.r), x: 0, y: 0 })); });
    ro.observe(el);
    return () => ro.disconnect();
  }, [fitted, fitScale]);

  // 以容器中心为原点的点 (px, py) 保持不动，缩放到 s2。
  const zoomAt = useCallback((s2: number, px = 0, py = 0) => {
    setFitted(false);
    setView((v) => {
      const s = Math.min(maxScale, Math.max(minScale, s2));
      const k = s / v.s;
      return { ...v, s, x: px - k * (px - v.x), y: py - k * (py - v.y) };
    });
  }, []);

  const onWheel = (e: RWheelEvent) => {
    const el = stage.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    const px = e.clientX - rect.left - rect.width / 2, py = e.clientY - rect.top - rect.height / 2;
    const factor = Math.exp(-e.deltaY * (e.deltaMode === 1 ? 0.05 : 0.0015));
    zoomAt(view.s * factor, px, py);
  };
  // React 的 wheel 监听是被动的，不能阻止页面滚动；另外挂一个非被动的。
  useEffect(() => {
    const el = stage.current;
    if (!el) return;
    const stop = (e: WheelEvent) => e.preventDefault();
    el.addEventListener("wheel", stop, { passive: false });
    return () => el.removeEventListener("wheel", stop);
  }, []);

  const peers = useMemo(() => sameKind(siblings, (it) => hasExt(it, imageExts), ordered), [siblings, ordered]);
  const idx = peers.findIndex((p) => p.name === item.name);
  const go = (d: number) => { const next = ordered ? peers[idx + d] : peers[(idx + d + peers.length) % peers.length]; if (peers.length > 1 && idx >= 0 && next) open(next.name); };

  // 相对舞台中心的坐标。
  const local = (x: number, y: number) => {
    const r = stage.current?.getBoundingClientRect();
    return r ? { x: x - r.left - r.width / 2, y: y - r.top - r.height / 2 } : { x: 0, y: 0 };
  };
  const onDown = (e: RPointerEvent) => {
    if (e.button !== 0) return;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    pts.current.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (pts.current.size === 2) {
      // 第二根手指落下：从拖动改成捏合。
      const [a, b] = [...pts.current.values()];
      const m = local((a.x + b.x) / 2, (a.y + b.y) / 2);
      pinch.current = { d: Math.hypot(a.x - b.x, a.y - b.y) || 1, s: view.s, mx: m.x, my: m.y, vx: view.x, vy: view.y };
      drag.current = null;
      return;
    }
    if (pts.current.size > 2) return;
    drag.current = { id: e.pointerId, x: e.clientX, y: e.clientY, vx: view.x, vy: view.y, touch: e.pointerType === "touch", fitted };
  };
  const onMove = (e: RPointerEvent) => {
    if (pts.current.has(e.pointerId)) pts.current.set(e.pointerId, { x: e.clientX, y: e.clientY });
    const p = pinch.current;
    if (p && pts.current.size >= 2) {
      const [a, b] = [...pts.current.values()];
      const m = local((a.x + b.x) / 2, (a.y + b.y) / 2);
      const s = Math.min(maxScale, Math.max(minScale, p.s * (Math.hypot(a.x - b.x, a.y - b.y) / p.d)));
      const k = s / p.s;
      // 两指中点下的那一点跟着手指走。
      setFitted(false);
      setView((v) => ({ ...v, s, x: m.x - k * (p.mx - p.vx), y: m.y - k * (p.my - p.vy) }));
      return;
    }
    const d = drag.current;
    if (!d || d.id !== e.pointerId) return;
    // 适应窗口时用手指横着滑是翻页，不拖动图片。
    if (d.touch && d.fitted) return;
    setFitted(false);
    setView((v) => ({ ...v, x: d.vx + e.clientX - d.x, y: d.vy + e.clientY - d.y }));
  };
  const onUp = (e: RPointerEvent) => {
    pts.current.delete(e.pointerId);
    if (pts.current.size < 2) pinch.current = null;
    const d = drag.current;
    if (d?.id !== e.pointerId) return;
    drag.current = null;
    if (d.touch && d.fitted && e.type === "pointerup") {
      const dx = e.clientX - d.x, dy = e.clientY - d.y;
      if (Math.abs(dx) > 60 && Math.abs(dx) > Math.abs(dy) * 1.5) go(dx < 0 ? 1 : -1);
    }
  };

  const rotate = (d: number) => { const r = (view.r + d + 360) % 360; if (fitted) fit(r); else setView((v) => ({ ...v, r })); };
  const actual = () => { setFitted(false); setView((v) => ({ ...v, s: 1, x: 0, y: 0 })); };


  // 键盘：+ - 缩放，0 适应窗口，1 原始大小，R 旋转，I 照片信息。左右方向键由浮层处理。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null;
      if (e.ctrlKey || e.metaKey || e.altKey || (el && /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName))) return;
      if (e.key === "+" || e.key === "=") zoomAt(view.s * 1.25);
      else if (e.key === "-") zoomAt(view.s / 1.25);
      else if (e.key === "0") fit();
      else if (e.key === "1") actual();
      else if (e.key === "r" || e.key === "R") rotate(e.shiftKey ? -90 : 90);
      else if ((e.key === "i" || e.key === "I") && photo) showInfo(!info);
      else return;
      e.preventDefault();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  // 缩略条：当前图片滚到可见处。
  const strip = useRef<HTMLDivElement>(null);
  useEffect(() => { strip.current?.querySelector(".on")?.scrollIntoView({ block: "nearest", inline: "center", behavior: "smooth" }); }, [idx]);

  if (err) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;

  return (
    <div className={"pv-image" + (info && photo ? " with-info" : "")}>
      <div className="pv-stage" ref={stage} onWheel={onWheel} onPointerDown={onDown} onPointerMove={onMove} onPointerUp={onUp} onPointerCancel={onUp}
        onDoubleClick={() => (fitted ? actual() : fit())}>
        {/* 原图还没加载好时先铺一张缩略图（已经在网格里加载过，通常是现成的），看起来是“立刻打开、逐渐变清楚”。 */}
        {!nat && placeholder && <img src={placeholder} alt="" aria-hidden="true" draggable={false} className="pv-ph" />}
        {(!src || !nat) && !placeholder ? <Loading text={isHeic && !src ? t("正在解码 HEIC…") : undefined} /> : null}
        {src && (
          <img key={src} src={src} alt={item.name} draggable={false} className="pv-img"
            style={{ visibility: nat ? "visible" : "hidden", transform: `translate(-50%, -50%) translate(${view.x}px, ${view.y}px) scale(${view.s}) rotate(${view.r}deg)` }}
            onLoad={(e) => setNat({ w: e.currentTarget.naturalWidth || 800, h: e.currentTarget.naturalHeight || 600 })}
            onError={() => setErr(new Error(t("浏览器无法显示这张图片")))} />
        )}
        {peers.length > 1 && <>
          <button className="icon-btn pv-nav left" onClick={() => go(-1)} onPointerDown={(e) => e.stopPropagation()} aria-label={t("上一张")} title={t("上一张")}><ChevronLeft /></button>
          <button className="icon-btn pv-nav right" onClick={() => go(1)} onPointerDown={(e) => e.stopPropagation()} aria-label={t("下一张")} title={t("下一张")}><ChevronRight /></button>
        </>}
      </div>
      <div className="pv-image-tools">
        <div className="pv-pill glass">
          <button className="icon-btn sm bare" onClick={() => zoomAt(view.s / 1.25)} aria-label={t("缩小")} title={t("缩小")}><ZoomOut /></button>
          <button className="pv-zoom num" onClick={actual} title={t("原始大小")}>{Math.round(view.s * 100)}%</button>
          <button className="icon-btn sm bare" onClick={() => zoomAt(view.s * 1.25)} aria-label={t("放大")} title={t("放大")}><ZoomIn /></button>
          <span className="pv-pill-sep" />
          <button className={"icon-btn sm bare" + (fitted ? " on" : "")} onClick={() => fit()} aria-label={t("适应窗口")} title={t("适应窗口")}><Expand /></button>
          <button className="icon-btn sm bare" onClick={() => rotate(-90)} aria-label={t("向左旋转")} title={t("向左旋转")}><RotateCcw /></button>
          <button className="icon-btn sm bare" onClick={() => rotate(90)} aria-label={t("向右旋转")} title={t("向右旋转")}><RotateCw /></button>
          {photo && <button className={"icon-btn sm bare" + (info ? " on" : "")} aria-pressed={info} onClick={() => showInfo(!info)} aria-label={t("照片信息")} title={t("照片信息")}><Info /></button>}
          {nat && <span className="muted num pv-dim">{nat.w} × {nat.h}</span>}
        </div>
      </div>
      {info && photo && <PhotoPanel item={item} load={photo} dim={nat} onClose={() => showInfo(false)} />}
      {peers.length > 1 && (
        <div className="pv-strip" ref={strip} role="listbox" aria-label={t("同目录的图片")}>
          {peers.map((p) => (
            <button key={p.name} role="option" aria-selected={p.name === item.name} className={"pv-thumb" + (p.name === item.name ? " on" : "")} onClick={() => open(p.name)} title={p.name}>
              {heicExts.includes(extOf(p.name)) ? <span className="pv-thumb-label">HEIC</span> : <img src={thumbOf?.(p.name) ?? urlOf(p.name)} alt="" loading="lazy" decoding="async" fetchPriority="low" draggable={false} />}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
