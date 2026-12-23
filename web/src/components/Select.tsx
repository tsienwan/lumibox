import { Children, Fragment, isValidElement, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { Check, ChevronDown } from "lucide-react";

type Opt = { value: string; label: ReactNode; text: string; disabled?: boolean };

/** 取节点里的纯文字，用于按键跳转。 */
function textOf(n: ReactNode): string {
  if (n == null || typeof n === "boolean") return "";
  if (typeof n === "string" || typeof n === "number") return String(n);
  if (Array.isArray(n)) return n.map(textOf).join("");
  if (isValidElement<{ children?: ReactNode }>(n)) return textOf(n.props.children);
  return "";
}

/** 从 <option> 子元素里收集选项（支持数组和 Fragment）。 */
function collect(children: ReactNode, out: Opt[] = []): Opt[] {
  Children.forEach(children, (c) => {
    if (!isValidElement<{ value?: string | number; children?: ReactNode; disabled?: boolean }>(c)) return;
    if (c.type === Fragment) { collect(c.props.children, out); return; }
    if (c.type !== "option") return;
    const label = c.props.children;
    out.push({ value: String(c.props.value ?? textOf(label)), label, text: textOf(label), disabled: c.props.disabled });
  });
  return out;
}

/**
 * 下拉选择：用法和原生 <select> 一样（子元素写 <option>，onChange 里读 e.target.value），
 * 但弹出的列表是自己画的，深浅色、圆角和菜单一致，不再是系统样式。
 */
export function Select({ value, onChange, children, className = "", id, disabled, title, ...aria }: {
  value: string | number; onChange: (e: { target: { value: string } }) => void; children: ReactNode;
  className?: string; id?: string; disabled?: boolean; title?: string; "aria-label"?: string;
}) {
  const opts = collect(children);
  const cur = String(value);
  const sel = opts.find((o) => o.value === cur);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const btn = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState<{ left: number; top: number; width: number; maxH: number; up: boolean } | null>(null);
  const listId = useId();
  const typed = useRef({ s: "", at: 0 });

  const place = () => {
    const r = btn.current?.getBoundingClientRect();
    if (!r) return;
    const below = innerHeight - r.bottom - 12, above = r.top - 12;
    const up = below < 220 && above > below;
    setPos({ left: r.left, top: up ? r.top - 6 : r.bottom + 6, width: r.width, maxH: Math.min(320, up ? above : below), up });
  };
  const show = () => {
    if (disabled) return;
    place();
    setActive(Math.max(0, opts.findIndex((o) => o.value === cur)));
    setOpen(true);
  };
  const close = (focus = true) => { setOpen(false); if (focus) btn.current?.focus({ preventScroll: true }); };
  const pick = (i: number) => {
    const o = opts[i];
    if (!o || o.disabled) return;
    close();
    if (o.value !== cur) onChange({ target: { value: o.value } });
  };

  // 列表打开后：点外面、滚动、改窗口大小都关掉。
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      if (!list.current?.contains(t) && !btn.current?.contains(t)) close(false);
    };
    const onScroll = (e: Event) => { if (!list.current?.contains(e.target as Node)) close(false); };
    const onResize = () => close(false);
    document.addEventListener("mousedown", onDown);
    window.addEventListener("scroll", onScroll, true);
    window.addEventListener("resize", onResize);
    return () => {
      document.removeEventListener("mousedown", onDown);
      window.removeEventListener("scroll", onScroll, true);
      window.removeEventListener("resize", onResize);
    };
  }, [open]);
  // 让当前项留在可见区域里。
  useLayoutEffect(() => {
    if (open) list.current?.querySelector<HTMLElement>(`[data-i="${active}"]`)?.scrollIntoView({ block: "nearest" });
  }, [open, active]);

  const move = (d: number) => {
    if (!opts.length) return;
    let i = active;
    for (let n = 0; n < opts.length; n++) {
      i = (i + d + opts.length) % opts.length;
      if (!opts[i].disabled) break;
    }
    setActive(i);
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (disabled) return;
    const k = e.key;
    if (!open) {
      if (k === "ArrowDown" || k === "ArrowUp" || k === "Enter" || k === " ") { e.preventDefault(); show(); }
      return;
    }
    if (k === "Escape") { e.preventDefault(); e.stopPropagation(); e.nativeEvent.stopImmediatePropagation(); close(); return; }
    if (k === "Tab") { close(false); return; }
    if (k === "ArrowDown" || k === "ArrowUp") { e.preventDefault(); move(k === "ArrowDown" ? 1 : -1); return; }
    if (k === "Home" || k === "End") { e.preventDefault(); setActive(k === "Home" ? 0 : opts.length - 1); return; }
    if (k === "Enter" || k === " ") { e.preventDefault(); pick(active); return; }
    if (k.length === 1) {
      // 连续按键按前缀跳转。
      const now = Date.now();
      typed.current = { s: (now - typed.current.at < 700 ? typed.current.s : "") + k.toLowerCase(), at: now };
      const i = opts.findIndex((o) => !o.disabled && o.text.toLowerCase().startsWith(typed.current.s));
      if (i >= 0) setActive(i);
    }
  };

  return (
    <>
      <button ref={btn} type="button" id={id} className={"select lb-select" + (open ? " open" : "") + (className ? " " + className : "")}
        disabled={disabled} title={title} aria-label={aria["aria-label"]} role="combobox" aria-haspopup="listbox" aria-expanded={open}
        aria-controls={open ? listId : undefined} aria-activedescendant={open && active >= 0 ? `${listId}-${active}` : undefined}
        onClick={() => (open ? close() : show())} onKeyDown={onKey}>
        <span className="lb-select-val">{sel?.label ?? ""}</span>
        <ChevronDown className="lb-select-chev" aria-hidden="true" />
      </button>
      {open && pos && createPortal(
        <div ref={list} id={listId} role="listbox" className={"lb-select-pop" + (pos.up ? " up" : "")}
          style={{ left: Math.max(8, Math.min(pos.left, innerWidth - Math.max(pos.width, 160) - 8)), top: pos.up ? undefined : pos.top, bottom: pos.up ? innerHeight - pos.top : undefined, minWidth: pos.width, maxWidth: Math.max(pos.width, innerWidth - pos.left - 8), maxHeight: pos.maxH }}
          onMouseDown={(e) => e.preventDefault()}>
          {opts.map((o, i) => (
            <div key={o.value + ":" + i} id={`${listId}-${i}`} data-i={i} role="option" aria-selected={o.value === cur} aria-disabled={o.disabled || undefined}
              className={"lb-select-opt" + (i === active ? " active" : "") + (o.value === cur ? " on" : "")}
              onMouseEnter={() => !o.disabled && setActive(i)} onClick={() => pick(i)}>
              <span className="grow ellipsis">{o.label}</span>
              {o.value === cur && <Check aria-hidden="true" />}
            </div>
          ))}
        </div>,
        document.body,
      )}
    </>
  );
}
