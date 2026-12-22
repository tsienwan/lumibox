// 电子书和漫画共用的操作：点左右两边翻页、点中间收起工具条、左右滑动、滚轮。
import { useEffect, useRef, useState } from "react";

export interface ReaderActs {
  /** x、y 是在画面里的位置；返回后由调用方决定翻页还是别的 */
  tap: (x: number, y: number, e: Event) => void;
  /** 往左滑是 1（下一页的方向），往右滑是 -1 */
  swipe?: (d: 1 | -1) => void;
  wheel?: (d: 1 | -1) => void;
}

/** 在 el（一个元素，或者沙箱里的整页）上登记，返回取消的函数。 */
export function bindReader(el: EventTarget, acts: { current: ReaderActs }): () => void {
  let from: { x: number; y: number; at: number } | null = null, swiped = 0, wheeled = 0;
  const on = (k: string, f: (e: never) => void, o?: AddEventListenerOptions) => { el.addEventListener(k, f as EventListener, o); return () => el.removeEventListener(k, f as EventListener, o); };
  const off = [
    on("click", (e: MouseEvent) => {
      if (Date.now() - swiped < 400 || e.button) return;
      const r = "getBoundingClientRect" in el ? (el as HTMLElement).getBoundingClientRect() : { left: 0, top: 0 };
      acts.current.tap(e.clientX - r.left, e.clientY - r.top, e);
    }),
    on("touchstart", (e: TouchEvent) => { from = e.touches.length === 1 ? { x: e.touches[0].clientX, y: e.touches[0].clientY, at: Date.now() } : null; }, { passive: true }),
    on("touchend", (e: TouchEvent) => {
      const p = e.changedTouches[0];
      if (!from || !p || !acts.current.swipe || Date.now() - from.at > 800) return;
      const dx = p.clientX - from.x, dy = p.clientY - from.y;
      from = null;
      if (Math.abs(dx) > 45 && Math.abs(dx) > 1.5 * Math.abs(dy)) { swiped = Date.now(); acts.current.swipe(dx < 0 ? 1 : -1); }
    }, { passive: true }),
    on("wheel", (e: WheelEvent) => {
      if (!acts.current.wheel || e.ctrlKey || Math.abs(e.deltaY) < 8) return;
      if (Date.now() - wheeled < 260) return; // 触控板一次滑动会来一串
      wheeled = Date.now();
      acts.current.wheel(e.deltaY > 0 ? 1 : -1);
    }, { passive: true }),
  ];
  return () => off.forEach((f) => f());
}

/** 记在这台设备上的阅读设置。 */
export function useStored<T extends object>(key: string, init: T): [T, (v: Partial<T>) => void] {
  const [v, setV] = useState<T>(() => { try { return { ...init, ...JSON.parse(localStorage.getItem(key) ?? "{}") }; } catch { return init; } });
  const ref = useRef(v);
  ref.current = v;
  return [v, (p) => { const n = { ...ref.current, ...p }; setV(n); try { localStorage.setItem(key, JSON.stringify(n)); } catch { /* 存不下就算了 */ } }];
}

/** 看到哪里：停下来一秒后记一次，离开时马上记。 */
export function useSaved(save: (v: number) => void) {
  const pending = useRef<{ v: number; timer: number } | null>(null);
  const ref = useRef(save);
  ref.current = save;
  const flush = () => { const p = pending.current; if (p) { clearTimeout(p.timer); pending.current = null; ref.current(p.v); } };
  useEffect(() => {
    const onHide = () => { if (document.hidden) flush(); };
    document.addEventListener("visibilitychange", onHide);
    return () => { document.removeEventListener("visibilitychange", onHide); flush(); };
  }, []);
  return (v: number) => { if (pending.current) clearTimeout(pending.current.timer); pending.current = { v, timer: window.setTimeout(flush, 1000) }; };
}
