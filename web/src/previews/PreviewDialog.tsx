// 预览浮层：全屏的深色玻璃底，顶部栏有文件名、预览器切换、下载和关闭；Esc 关闭，左右方向键切换同目录的同类文件。
import { Select } from "../components/Select";
import { Component, Suspense, useCallback, useEffect, useMemo, useRef, useState, type ErrorInfo, type ReactNode } from "react";
import { ChevronLeft, ChevronRight, Download, X } from "lucide-react";
import { useT } from "../i18n";
import { FileIcon } from "../fileicon";
import { fmtSize, useFocusTrap } from "../components/ui";
import { Failed, Loading } from "./common";
import { HostContext, type PreviewHost } from "./host";
import { lazyOf, pickPreviewers } from "./index";
import type { PreviewProps } from "./types";
import { sameKind } from "./util";
import "./previews.css";

export function PreviewDialog({ onClose, ...props }: PreviewProps & { onClose: () => void }) {
  const t = useT();
  const { item, path, downloadURL, siblings, ordered, open } = props;
  const title = item.name.slice(item.name.lastIndexOf("/") + 1); // 照片视图里 name 带着子目录
  const list = useMemo(() => pickPreviewers(item), [item]);
  const choices = useMemo(() => list.filter((p) => p.key !== "download"), [list]);
  const [key, setKey] = useState(list[0].key);
  // 换了文件：如果当前预览器还适用就保留，否则回到首选。
  useEffect(() => {
    setKey((k) => (list.some((p) => p.key === k) ? k : list[0].key));
  }, [list]);
  const current = list.find((p) => p.key === key) ?? list[0];
  const Comp = lazyOf(current);

  const dirty = useRef<(() => boolean) | null>(null);
  const ownArrows = useRef(false);
  const host = useMemo<PreviewHost>(() => ({
    setDirty: (f) => { dirty.current = f; },
    setOwnArrows: (v) => { ownArrows.current = v; },
  }), []);
  const canLeave = useCallback(() => !dirty.current?.() || confirm(t("有没保存的改动，确定离开吗？")), [t]);

  const close = useCallback(() => { if (canLeave()) onClose(); }, [canLeave, onClose]);

  // 同类文件：和当前预览器匹配的同目录文件。
  const peers = useMemo(() => sameKind(siblings, current.key === "download" ? () => false : current.match, ordered), [siblings, current, ordered]);
  const idx = peers.findIndex((p) => p.name === item.name);
  const go = useCallback((d: number) => {
    if (idx < 0 || !peers.length) return;
    const next = ordered ? peers[idx + d] : peers[(idx + d + peers.length) % peers.length]; // 照片视图只带了前后几十张，不绕回去
    if (next && next.name !== item.name && canLeave()) open(next.name);
  }, [idx, peers, ordered, item.name, canLeave, open]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented) return;
      if (e.key === "Escape") {
        // 全屏时 Esc 交给浏览器退出全屏。
        if (document.fullscreenElement) return;
        e.preventDefault();
        close();
        return;
      }
      if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
      if (ownArrows.current || e.altKey || e.ctrlKey || e.metaKey) return;
      const el = e.target as HTMLElement | null;
      if (el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName) || el.closest(".cm-editor"))) return;
      e.preventDefault();
      go(e.key === "ArrowLeft" ? -1 : 1);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [close, go]);

  // 关闭页面前，有没保存的改动时让浏览器提醒；点了通知要去别的页面时（push.ts）先问。
  useEffect(() => {
    const onBefore = (e: BeforeUnloadEvent) => { if (dirty.current?.()) e.preventDefault(); };
    const onLeave = (e: Event) => { if (!canLeave()) e.preventDefault(); };
    window.addEventListener("beforeunload", onBefore);
    window.addEventListener("leavepage", onLeave);
    return () => { window.removeEventListener("beforeunload", onBefore); window.removeEventListener("leavepage", onLeave); };
  }, [canLeave]);

  // 打开时把焦点移进预览（关闭按钮上），关闭后还给原来的元素，后面的列表不跟着滚；Tab 不会走到后面被挡住的列表上。
  const wrap = useRef<HTMLDivElement>(null);
  const closeBtn = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const prev = document.activeElement as HTMLElement | null;
    closeBtn.current?.focus();
    return () => { if (prev && document.contains(prev)) prev.focus({ preventScroll: true }); };
  }, []);
  useFocusTrap(wrap);

  const switchTo = (k: string) => { if (k !== key && canLeave()) { dirty.current = null; setKey(k); } };

  return (
    <div ref={wrap} className="pv-wrap" role="dialog" aria-modal="true" aria-label={title}>
      <header className="pv-top">
        <FileIcon item={item} />
        <div className="pv-title">
          <b className="ellipsis" title={path}>{title}</b>
          <span className="muted num">{fmtSize(item.size)}{!ordered && peers.length > 1 && idx >= 0 ? ` · ${idx + 1} / ${peers.length}` : ""}</span>
        </div>
        {peers.length > 1 && idx >= 0 && <div className="tool-set">
          <button className="icon-btn" onClick={() => go(-1)} aria-label={t("上一个")} title={t("上一个")}><ChevronLeft /></button>
          <button className="icon-btn" onClick={() => go(1)} aria-label={t("下一个")} title={t("下一个")}><ChevronRight /></button>
        </div>}
        {/* “下载”只是兜底的预览器，旁边已经有下载按钮，不再放进打开方式里。 */}
        {choices.length > 1 && (
          <Select className="select pv-picker" value={current.key} onChange={(e) => switchTo(e.target.value)} aria-label={t("打开方式")} title={t("打开方式")}>
            {choices.map((p) => <option key={p.key} value={p.key}>{p.label}</option>)}
          </Select>
        )}
        <a className="btn sm pv-dl" href={downloadURL} download={title} aria-label={t("下载")} title={t("下载")}><Download /><span className="pv-dl-label">{t("下载")}</span></a>
        <button ref={closeBtn} className="icon-btn" onClick={close} aria-label={t("关闭")} title={t("关闭")}><X /></button>
      </header>
      <main className="pv-body">
        <HostContext.Provider value={host}>
          <Boundary key={current.key + "\n" + path} downloadURL={downloadURL} name={item.name}>
            <Suspense fallback={<Loading />}>
              <Comp {...props} />
            </Suspense>
          </Boundary>
        </HostContext.Provider>
      </main>
    </div>
  );
}

export default PreviewDialog;

class Boundary extends Component<{ children: ReactNode; downloadURL: string; name: string }, { error: unknown }> {
  state = { error: null as unknown };
  static getDerivedStateFromError(error: unknown) { return { error }; }
  componentDidCatch(error: unknown, info: ErrorInfo) { console.error("预览失败", error, info.componentStack); }
  render() {
    if (this.state.error) return <Failed error={this.state.error} downloadURL={this.props.downloadURL} name={this.props.name} />;
    return this.props.children;
  }
}
