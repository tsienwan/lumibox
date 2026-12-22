import { useSyncExternalStore } from "react";

export type ThemeMode = "system" | "light" | "dark";

const key = "lumibox.theme";
const listeners = new Set<() => void>();
const media = window.matchMedia("(prefers-color-scheme: dark)");

function read(): ThemeMode {
  try {
    const v = localStorage.getItem(key);
    if (v === "light" || v === "dark" || v === "system") return v;
  } catch { /* 隐私模式下读不到，用默认值 */ }
  return "system";
}

let mode: ThemeMode = read();

function apply() {
  const dark = mode === "dark" || (mode === "system" && media.matches);
  document.documentElement.dataset.theme = dark ? "dark" : "light";
  // 手机上状态栏、装到主屏幕后的标题栏跟着页面底色（styles.css 的 --bg）。
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", dark ? "#000000" : "#eef1f7");
}

/** 启动时调用一次：应用主题，并在“跟随系统”时监听系统切换。 */
export function initTheme() {
  apply();
  media.addEventListener("change", () => { apply(); listeners.forEach((f) => f()); });
}

export function setTheme(m: ThemeMode) {
  mode = m;
  try { localStorage.setItem(key, m); } catch { /* 忽略 */ }
  apply();
  listeners.forEach((f) => f());
}

export function useTheme(): ThemeMode {
  return useSyncExternalStore((f) => { listeners.add(f); return () => listeners.delete(f); }, () => mode);
}
