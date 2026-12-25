import { Suspense, lazy, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { ArrowLeft, Check, ChevronsUpDown, CircleAlert, CircleCheck, Copy, Languages, LoaderCircle, Monitor, Moon, Sun, X } from "lucide-react";
import { setTheme, useTheme, type ThemeMode } from "../theme";
import { currentLang, languages, langMode, setLang, t, useT, type LangMode } from "../i18n";
import { avatarURL, logoURL } from "../api";

/** Lumibox 的标识：一只玻璃质感的立方盒，盖缝透出一圈光（名字来自 lumi 和 box：发光的盒子）。只出现在登录后的界面。 */
/** 站点标志：管理员上传过就用上传的图片，否则用默认的玻璃立方。v 是标志的更新时间。 */
export function SiteLogo({ v, size = 30 }: { v?: number; size?: number }) {
  const [broken, setBroken] = useState(false);
  const src = logoURL(v);
  useEffect(() => setBroken(false), [src]);
  if (src && !broken) return <img className="lb-logo site-logo" src={src} width={size} height={size} alt="" draggable={false} onError={() => setBroken(true)} />;
  return <Logo size={size} />;
}

export function Logo({ size = 30 }: { size?: number }) {
  // 渐变的编号带前缀，避免和页面上其他 SVG 冲突。
  return (
    <svg viewBox="0 0 64 64" width={size} height={size} aria-hidden="true" className="lb-logo">
      <defs>
        <linearGradient id="lumibox-t" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stopColor="#f7faff" /><stop offset="1" stopColor="#bfd3ff" /></linearGradient>
        <linearGradient id="lumibox-l" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stopColor="#55e4d3" /><stop offset="1" stopColor="#3b83f0" /></linearGradient>
        <linearGradient id="lumibox-r" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stopColor="#6d8eff" /><stop offset="1" stopColor="#7656ec" /></linearGradient>
        <linearGradient id="lumibox-s" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stopColor="#c8fbff" /><stop offset=".5" stopColor="#fff" /><stop offset="1" stopColor="#e6dcff" /></linearGradient>
        <filter id="lumibox-g" x="-30%" y="-150%" width="160%" height="400%">
          <feGaussianBlur stdDeviation="1.5" result="b" /><feMerge><feMergeNode in="b" /><feMergeNode in="SourceGraphic" /></feMerge>
        </filter>
      </defs>
      <g strokeLinejoin="round" strokeWidth="3">
        <path d="M32 6 55.5 18.8 32 31.6 8.5 18.8z" fill="url(#lumibox-t)" stroke="url(#lumibox-t)" />
        <path d="M8.5 18.8 32 31.6V58L8.5 45.2z" fill="url(#lumibox-l)" stroke="url(#lumibox-l)" />
        <path d="M55.5 18.8 32 31.6V58l23.5-12.8z" fill="url(#lumibox-r)" stroke="url(#lumibox-r)" />
      </g>
      <path d="M8.5 18.8 32 31.6l23.5-12.8" fill="none" stroke="#fff" strokeOpacity=".6" strokeWidth="1" strokeLinejoin="round" />
      <path d="M8.5 26.6 32 39.4l23.5-12.8" fill="none" stroke="url(#lumibox-s)" strokeWidth="2.3" strokeLinejoin="round" filter="url(#lumibox-g)" />
    </svg>
  );
}

/** 用户头像：有上传的头像就显示图片，否则显示名字的首字母。 */
export function Avatar({ id, name, v, size = 30 }: { id: number; name: string; v?: number; size?: number }) {
  const [broken, setBroken] = useState(false);
  const src = avatarURL(id, v);
  useEffect(() => setBroken(false), [src]);
  const style = { width: size, height: size, fontSize: Math.round(size * 0.42) };
  if (src && !broken) return <img className="avatar avatar-img" src={src} style={style} alt="" draggable={false} onError={() => setBroken(true)} />;
  return <span className="avatar" style={style} aria-hidden="true">{name.slice(0, 1).toUpperCase()}</span>;
}

/** 光晕背景。 */
export function Backdrop() {
  return <div className="lb-backdrop" aria-hidden="true"><div className="lb-orb o1" /><div className="lb-orb o2" /><div className="lb-orb o3" /></div>;
}

/** 弹出菜单：点外面或按 Esc 关闭。align 里写了 down，下面放不下时换到上面。 */
export function Menu({ button, children, className = "", align = "right down" }: {
  button: (open: boolean, toggle: () => void) => ReactNode; children: (close: () => void) => ReactNode; className?: string; align?: string;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  // 窄屏上工具栏会换行，按钮可能挤到屏幕最左边：菜单按对齐方式摆出去后超出屏幕的话，横向挪回屏幕里。
  useLayoutEffect(() => {
    const el = menu.current;
    if (!open || !el) return;
    el.style.translate = "";
    const at = ref.current!.getBoundingClientRect(), tall = el.offsetHeight + 14;
    if (/\bdown\b/.test(align) && at.bottom + tall > innerHeight && at.top > tall) el.classList.replace("down", "up");
    const r = el.getBoundingClientRect();
    const vw = document.documentElement.clientWidth;
    const dx = r.left < 8 ? 8 - r.left : r.right > vw - 8 ? Math.max(8 - r.left, vw - 8 - r.right) : 0;
    if (dx) el.style.translate = dx + "px 0";
  }, [open]);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => { if (!ref.current?.contains(e.target as Node)) setOpen(false); };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") setOpen(false); };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("mousedown", onDown); document.removeEventListener("keydown", onKey); };
  }, [open]);
  return (
    <div className={"pop-anchor " + className} ref={ref}>
      {button(open, () => setOpen((o) => !o))}
      {open && <div className={"menu " + align} role="menu" ref={menu}>{children(() => setOpen(false))}</div>}
    </div>
  );
}

/**
 * 把键盘焦点关在对话框里：按 Tab / Shift+Tab 走到头时绕回另一头，不会跑到后面被挡住的页面上。
 * 叠了几层对话框时只管最上面那一层。
 */
export function useFocusTrap(ref: React.RefObject<HTMLElement | null>) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = ref.current;
      if (e.key !== "Tab" || !el) return;
      const all = document.querySelectorAll("[role=dialog][aria-modal=true]");
      if (all.length && all[all.length - 1] !== el) return;
      const items = Array.from(el.querySelectorAll<HTMLElement>(
        "a[href], button:not([disabled]), input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex='-1']), [contenteditable=true]",
      )).filter((x) => x.offsetParent !== null || x === document.activeElement);
      if (!items.length) { e.preventDefault(); return; }
      const first = items[0], last = items[items.length - 1];
      const inside = el.contains(document.activeElement);
      if (e.shiftKey && (document.activeElement === first || !inside)) { e.preventDefault(); last.focus(); }
      else if (!e.shiftKey && (document.activeElement === last || !inside)) { e.preventDefault(); first.focus(); }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [ref]);
}

/** 对话框。挂到页面最外层：卡片和对话框都带背景模糊，留在它们里面的浮层会被框住、裁掉。 */
/** onBack：多步流程里回到上一步，标题左边出现返回按钮，backLabel 说明回到哪里。 */
export function Modal({ title, onClose, children, foot, wide, onBack, backLabel, className }: { title: string; onClose: () => void; children: ReactNode; foot?: ReactNode; wide?: boolean; onBack?: () => void; backLabel?: string; className?: string }) {
  const t = useT();
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // 叠了几层对话框（或预览浮层）时，Esc 只关最上面那一层。
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      const all = document.querySelectorAll("[role=dialog][aria-modal=true]");
      if (all.length && all[all.length - 1] !== ref.current) return;
      e.preventDefault();
      onClose();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onClose]);
  // 打开时把焦点移进对话框，关闭后还给原来的元素。画出来之前就记下：里面带 autoFocus 的按钮一出现就会把焦点拿走。
  const [prev] = useState(() => document.activeElement as HTMLElement | null);
  const inner = useRef<HTMLElement | null>(null);
  useEffect(() => {
    const el = ref.current;
    if (inner.current) inner.current.focus(); // 开发模式下副作用会跑两遍，第二遍回到第一遍的位置
    else if (el && !el.contains(document.activeElement)) el.querySelector<HTMLElement>("[autofocus], input, textarea, select, button:not(.modal-x):not(.modal-back)")?.focus();
    inner.current = document.activeElement as HTMLElement | null;
    return () => { if (prev && document.contains(prev)) prev.focus({ preventScroll: true }); };
  }, []);
  useFocusTrap(ref);
  return createPortal(
    <div className="modal-wrap" onMouseDown={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div ref={ref} className={"modal" + (wide ? " wide" : "") + (className ? " " + className : "")} role="dialog" aria-modal="true" aria-label={title}>
        <div className="modal-head">{onBack && <button className="icon-btn modal-back" onClick={onBack} aria-label={backLabel ?? t("返回")} title={backLabel ?? t("返回")}><ArrowLeft /></button>}<h2>{title}</h2><button className="icon-btn modal-x" onClick={onClose} aria-label={t("关闭")}><X /></button></div>
        <div className="modal-body">{children}</div>
        {foot && <div className="modal-foot">{foot}</div>}
      </div>
    </div>, document.body);
}

// ---- 提示 ----
type ToastAction = { label: string; run: () => void };
type Toast = { id: number; kind: "ok" | "err"; text: string; action?: ToastAction };
let toasts: Toast[] = [];
let seq = 0;
const tl = new Set<() => void>();
function emit() { tl.forEach((f) => f()); }
function dismiss(id: number) { toasts = toasts.filter((x) => x.id !== id); emit(); }
/** 提示；可以带一个操作按钮（例如“查看任务”）。 */
export function toast(text: string, kind: "ok" | "err" = "ok", action?: ToastAction) {
  const id = ++seq;
  toasts = [...toasts, { id, kind, text, action }];
  emit();
  setTimeout(() => dismiss(id), kind === "err" || action ? 6000 : 3000);
}
export function toastErr(e: unknown) { toast(e instanceof Error ? e.message : String(e), "err"); }
export function Toasts() {
  const list = useSyncExternalStore((f) => { tl.add(f); return () => tl.delete(f); }, () => toasts);
  return (
    <div className="toasts" role="status" aria-live="polite">
      {list.map((x) => (
        <div key={x.id} className={"toast " + x.kind}>
          {x.kind === "ok" ? <CircleCheck /> : <CircleAlert />}<span>{x.text}</span>
          {x.action && <button className="toast-act" onClick={() => { dismiss(x.id); x.action!.run(); }}>{x.action.label}</button>}
        </div>
      ))}
    </div>
  );
}

/** 主题切换（圆形图标按钮 + 菜单）。 */
export function ThemeButton({ align = "right down" }: { align?: string }) {
  const t = useT();
  const mode = useTheme();
  const opts: { v: ThemeMode; label: string; icon: ReactNode }[] = [
    { v: "system", label: t("跟随系统"), icon: <Monitor /> },
    { v: "light", label: t("浅色"), icon: <Sun /> },
    { v: "dark", label: t("深色"), icon: <Moon /> },
  ];
  const cur = opts.find((o) => o.v === mode)!;
  return (
    <Menu align={align} button={(open, toggle) => <button className="icon-btn" onClick={toggle} aria-haspopup="menu" aria-expanded={open} aria-label={t("主题")} title={t("主题")}>{cur.icon}</button>}>
      {(close) => opts.map((o) => (
        <button key={o.v} className="menu-item" role="menuitemradio" aria-checked={o.v === mode} onClick={() => { setTheme(o.v); close(); }}>
          {o.icon}{o.label}{o.v === mode && <span className="tick">✓</span>}
        </button>
      ))}
    </Menu>
  );
}

/** 语言切换。named：按钮上写着现在是哪种语言（登录页表单下面那一颗），不给就只是图标。 */
export function LangButton({ align = "right down", named }: { align?: string; named?: boolean }) {
  const t = useT();
  const cur = langMode(), now = languages.find((l) => l.code === currentLang())?.label;
  const opts: { v: LangMode; label: string }[] = [{ v: "system", label: t("跟随浏览器") }, ...languages.map((l) => ({ v: l.code as LangMode, label: l.label }))];
  return (
    <Menu align={align} button={(open, toggle) => named ? (
      <button className="btn" onClick={toggle} aria-haspopup="menu" aria-expanded={open} aria-label={t("语言") + " " + now} title={t("语言")}><Languages /><span>{now}</span><ChevronsUpDown className="chev" /></button>
    ) : <button className="icon-btn" onClick={toggle} aria-haspopup="menu" aria-expanded={open} aria-label={t("语言")} title={t("语言")}><Languages /></button>}>
      {(close) => opts.map((o) => (
        <button key={o.v} className="menu-item" role="menuitemradio" aria-checked={o.v === cur} onClick={() => { setLang(o.v); close(); }}>
          {o.label}{o.v === cur && <span className="tick">✓</span>}
        </button>
      ))}
    </Menu>
  );
}

/** 字节数换成好读的大小。 */
export function fmtSize(n: number): string {
  if (n < 1024) return n + " B";
  const u = ["KB", "MB", "GB", "TB", "PB"];
  let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
  return (n >= 100 ? n.toFixed(0) : n >= 10 ? n.toFixed(1) : n.toFixed(2)) + " " + u[i];
}

/** 时间显示成本地格式。 */
export function fmtTime(iso: string): string {
  const d = new Date(iso);
  if (!iso || isNaN(d.getTime()) || d.getFullYear() < 1980) return "—";
  const p = (x: number) => String(x).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

// ---------- 以下是文件页、个人设置和管理页共用的小部件 ----------

const LazyMarkdown = lazy(() => import("./Markdown"));

/** Markdown（按需加载渲染器；不渲染原始 HTML）。 */
export function Md({ text }: { text: string }) {
  return <Suspense fallback={<div className="md muted">…</div>}><LazyMarkdown text={text} /></Suspense>;
}

/** 秒级时间戳显示成本地格式；0 显示破折号。 */
export function fmtUnix(sec: number | null | undefined): string {
  if (!sec) return "—";
  return fmtTime(new Date(sec * 1000).toISOString());
}

/** 每秒字节数。 */
export function fmtSpeed(n: number): string {
  return fmtSize(Math.max(0, Math.round(n))) + "/s";
}

/** 复制到剪贴板，成功后提示。 */
export async function copyText(text: string, done?: string) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    // 非安全上下文没有 clipboard 接口，退回到选中文本复制。
    const ta = document.createElement("textarea");
    ta.value = text; ta.style.position = "fixed"; ta.style.opacity = "0";
    document.body.appendChild(ta); ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    if (!ok) { toast(t("复制失败，请手动复制"), "err"); return; }
  }
  toast(done ?? t("已复制"));
}

/** 确认对话框。 */
export function Confirm({ title, children, action, danger, onClose, onConfirm }: {
  title: string; children: ReactNode; action: ReactNode; danger?: boolean; onClose: () => void; onConfirm: () => Promise<void> | void;
}) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  return (
    <Modal title={title} onClose={onClose} foot={<>
      <button className="btn" onClick={onClose}>{t("取消")}</button>
      <button className={"btn " + (danger ? "danger-solid" : "primary")} disabled={busy} autoFocus
        onClick={async (e) => {
          const button = e.currentTarget;
          setBusy(true);
          try {
            await onConfirm();
            // 请求慢时，用户可能已经关掉了这个对话框。旧请求不能关掉后来打开的窗口。
            if (button.isConnected) onClose();
          } catch (err) { toastErr(err); } finally { setBusy(false); }
        }}>{action}</button>
    </>}>
      {children}
    </Modal>
  );
}

/**
 * 开关行：开关加标题和说明。
 * why 是不能点的原因：disabled 时标题变淡、说明换成它。两句叠在同一格里，占的高度始终是长的那句，换的时候下面的东西不挪位置。
 * 只是保存时锁一下的不用给 why，免得文字跟着闪。
 */
export function SwitchRow({ checked, onChange, label, hint, disabled, why }: { checked: boolean; onChange: (v: boolean) => void; label: ReactNode; hint?: ReactNode; disabled?: boolean; why?: ReactNode }) {
  return (
    <label className={"switch-row" + (disabled && why ? " off" : "")}>
      <input type="checkbox" className="switch" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
      <span className="col" style={{ gap: 0 }}>
        <span className="switch-label">{label}</span>
        {(hint || why) && <span className="switch-hint muted"><span>{hint}</span>{why && <span className="why">{why}</span>}</span>}
      </span>
    </label>
  );
}

/** 能多选的胶囊：选中时变成主题色，前面有对勾。里面是真的勾选框（看不见），键盘和读屏照常用。 */
export function CheckChip({ checked, onChange, disabled, children }: { checked: boolean; onChange: () => void; disabled?: boolean; children: ReactNode }) {
  return (
    <label className={"chip-check" + (checked ? " on" : "")}>
      <input type="checkbox" checked={checked} disabled={disabled} onChange={onChange} /><Check aria-hidden="true" />{children}
    </label>
  );
}

/** 胶囊式分段选择。 */
export function Pills<T extends string>({ value, options, onChange, label }: { value: T; options: { v: T; label: string }[]; onChange: (v: T) => void; label: string }) {
  return (
    <div className="pills" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button key={o.v} type="button" role="radio" aria-checked={o.v === value} className={o.v === value ? "on" : ""} onClick={() => onChange(o.v)}>{o.label}</button>
      ))}
    </div>
  );
}

/** 页面可见时才定时执行（切到后台就停，回来时立即执行一次）。 */
export function useVisibleInterval(fn: () => void, ms: number, enabled = true) {
  const ref = useRef(fn);
  ref.current = fn;
  useEffect(() => {
    if (!enabled) return;
    let id: number | undefined;
    const start = () => { if (id === undefined) id = window.setInterval(() => ref.current(), ms); };
    const stop = () => { if (id !== undefined) { clearInterval(id); id = undefined; } };
    const onVis = () => { if (document.hidden) stop(); else { ref.current(); start(); } };
    if (!document.hidden) start();
    document.addEventListener("visibilitychange", onVis);
    return () => { stop(); document.removeEventListener("visibilitychange", onVis); };
  }, [ms, enabled]);
}

export interface CtxItem { label: string; icon?: ReactNode; onClick?: () => void; danger?: boolean; disabled?: boolean; sep?: boolean; href?: string; target?: string; hint?: string }

/** 窄屏（手机）布局的断点，和样式表里的 max-width: 860px 一致。 */
const narrowQuery = "(max-width: 860px)";
function subscribeNarrow(cb: () => void) {
  if (typeof matchMedia !== "function") return () => { /* 没有 matchMedia 时不变 */ };
  const m = matchMedia(narrowQuery);
  m.addEventListener("change", cb);
  return () => m.removeEventListener("change", cb);
}
/** 是不是窄屏：手机上换一套布局（底部标签栏、两行的列表、悬浮按钮、底部弹出的菜单）。 */
export function useNarrow(): boolean {
  return useSyncExternalStore(subscribeNarrow, () => typeof matchMedia === "function" && matchMedia(narrowQuery).matches, () => false);
}

/** 从底部弹出的面板（手机上的菜单）：点遮罩、按 Esc 或下面的“取消”关闭。 */
export function Sheet({ title, sub, label, onClose, children }: { title?: ReactNode; sub?: ReactNode; label: string; onClose: () => void; children: ReactNode }) {
  const t = useT();
  const ref = useRef<HTMLDivElement>(null);
  const close = useRef(onClose);
  close.current = onClose;
  useFocusTrap(ref);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape" && !e.defaultPrevented) { e.preventDefault(); close.current(); } };
    document.addEventListener("keydown", onKey);
    ref.current?.querySelector<HTMLElement>(".sheet-body button, .sheet-body a")?.focus({ preventScroll: true });
    return () => document.removeEventListener("keydown", onKey);
  }, []);
  return createPortal(
    <div className="sheet-wrap" onClick={(e) => { if (e.target === e.currentTarget) onClose(); }} onContextMenu={(e) => e.preventDefault()}>
      <div ref={ref} className="sheet" role="dialog" aria-modal="true" aria-label={label}>
        {(title || sub) && <div className="sheet-head">{title && <b className="ellipsis">{title}</b>}{sub && <span className="muted ellipsis">{sub}</span>}</div>}
        <div className="sheet-body">{children}</div>
        <button className="sheet-cancel" onClick={onClose}>{t("取消")}</button>
      </div>
    </div>,
    document.body,
  );
}

/** 菜单项排成底部面板里的一列。 */
export function SheetItems({ items, onClose }: { items: CtxItem[]; onClose: () => void }) {
  return <>{items.map((it, i) => it.sep ? <div key={i} className="menu-sep" role="separator" /> : it.href ? (
    <a key={i} className={"sheet-item" + (it.danger ? " danger" : "")} href={it.href} target={it.target} rel={it.target ? "noopener" : undefined} onClick={() => onClose()}>{it.icon}<span>{it.label}</span></a>
  ) : (
    <button key={i} className={"sheet-item" + (it.danger ? " danger" : "")} disabled={it.disabled} onClick={() => { onClose(); it.onClick?.(); }}>{it.icon}<span>{it.label}</span></button>
  ))}</>;
}

/** 右键菜单：固定在指定位置，自动避开窗口边缘；方向键切换，Esc 或点外面关闭。窄屏上改成从底部弹出，title 是面板标题。 */
export function ContextMenu(props: { x: number; y: number; items: CtxItem[]; onClose: () => void; label: string; title?: ReactNode; sub?: ReactNode }) {
  const narrow = useNarrow();
  if (narrow) return <Sheet label={props.label} title={props.title} sub={props.sub} onClose={props.onClose}><SheetItems items={props.items} onClose={props.onClose} /></Sheet>;
  return <PopMenu {...props} />;
}

function PopMenu({ x, y, items, onClose, label }: { x: number; y: number; items: CtxItem[]; onClose: () => void; label: string }) {
  const ref = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState({ left: x, top: y });
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const r = el.getBoundingClientRect();
    setPos({ left: Math.max(8, Math.min(x, innerWidth - r.width - 8)), top: Math.max(8, Math.min(y, innerHeight - r.height - 8)) });
    el.querySelector<HTMLElement>("[role=menuitem]:not([aria-disabled=true])")?.focus();
  }, [x, y]);
  useEffect(() => {
    const onDown = (e: MouseEvent) => { if (!ref.current?.contains(e.target as Node)) onClose(); };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape" || e.key === "Tab") { e.preventDefault(); e.stopPropagation(); onClose(); } };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey, true);
    window.addEventListener("resize", onClose);
    return () => { document.removeEventListener("mousedown", onDown); document.removeEventListener("keydown", onKey, true); window.removeEventListener("resize", onClose); };
  }, [onClose]);
  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp" && e.key !== "Home" && e.key !== "End") return;
    e.preventDefault();
    const list = [...(ref.current?.querySelectorAll<HTMLElement>("[role=menuitem]:not([aria-disabled=true])") ?? [])];
    if (!list.length) return;
    const i = list.indexOf(document.activeElement as HTMLElement);
    const n = e.key === "Home" ? 0 : e.key === "End" ? list.length - 1 : (i + (e.key === "ArrowDown" ? 1 : -1) + list.length) % list.length;
    list[n].focus();
  };
  return createPortal(
    <div ref={ref} className="menu ctx-menu" role="menu" aria-label={label} style={{ left: pos.left, top: pos.top }} onKeyDown={onKeyDown} onContextMenu={(e) => e.preventDefault()}>
      {items.map((it, i) => it.sep ? <div key={i} className="menu-sep" role="separator" /> : it.href ? (
        <a key={i} role="menuitem" className={"menu-item" + (it.danger ? " danger" : "")} href={it.href} target={it.target} rel={it.target ? "noopener" : undefined} onClick={() => onClose()}>{it.icon}{it.label}</a>
      ) : (
        <button key={i} role="menuitem" className={"menu-item" + (it.danger ? " danger" : "")} disabled={it.disabled} aria-disabled={it.disabled || undefined}
          onClick={() => { onClose(); it.onClick?.(); }}>{it.icon}{it.label}{it.hint && <kbd className="menu-hint">{it.hint}</kbd>}</button>
      ))}
    </div>,
    document.body,
  );
}

/** 一段只读的可复制文字（链接、密码）。 */
export function CopyField({ value, label, mono = true, children }: { value: string; label: string; mono?: boolean; children?: ReactNode }) {
  const t = useT();
  const copy = <button type="button" className="icon-btn" onClick={() => copyText(value)} aria-label={t("复制")} title={t("复制")}><Copy /></button>;
  return (
    <div className="copy-field">
      <input className={"input" + (mono ? " mono" : "")} readOnly value={value} aria-label={label} onFocus={(e) => e.target.select()} />
      {children ? <div className="tool-set">{copy}{children}</div> : copy}
    </div>
  );
}

/** 空状态；不给图标时是加载中。 */
export function Empty({ icon, title, children }: { icon?: ReactNode; title?: string; children?: ReactNode }) {
  return <div className="lb-empty" role={icon ? undefined : "status"}>{icon ?? <LoaderCircle className="spin" />}{title && <b>{title}</b>}{children && <span>{children}</span>}</div>;
}

/** 页头：标题、说明和右侧操作。 */
export function PageHead({ title, sub, children }: { title: string; sub?: ReactNode; children?: ReactNode }) {
  return (
    <header className="lb-topbar">
      <div className="grow">
        <h1 className="page-title">{title}</h1>
        {sub && <p className="page-sub">{sub}</p>}
      </div>
      {children && <div className="toolbar">{children}</div>}
    </header>
  );
}
