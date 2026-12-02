// 文件页的“剪贴板”：剪切或复制一批文件，换个目录（可以是另一个存储）再粘贴。
// 只在当前标签页里有效，刷新页面后还在（存在 sessionStorage），不碰系统剪贴板。
import { useSyncExternalStore } from "react";

export interface Clip { mode: "cut" | "copy"; dir: string; names: string[] }

const KEY = "lumibox.clipboard";
let clip: Clip | null = (() => {
  try { const v = sessionStorage.getItem(KEY); return v ? (JSON.parse(v) as Clip) : null; } catch { return null; }
})();
const subs = new Set<() => void>();

export function setClip(c: Clip | null) {
  clip = c && c.names.length ? c : null;
  try { if (clip) sessionStorage.setItem(KEY, JSON.stringify(clip)); else sessionStorage.removeItem(KEY); } catch { /* 存不下就只在内存里 */ }
  subs.forEach((f) => f());
}

export function useClip(): Clip | null {
  return useSyncExternalStore((f) => { subs.add(f); return () => { subs.delete(f); }; }, () => clip);
}

/** 拖动文件时 dataTransfer 里用的类型；内容是 {dir, names}。 */
export const DRAG_TYPE = "application/x-lumibox-items";
