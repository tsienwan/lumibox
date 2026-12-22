// 装到主屏幕，以及接住手机系统“分享”菜单交来的文件。
// 应用说明（manifest）里有站点名和图标，只在登录之后才挂到页面上，登录页看不出背后是什么系统。
import { useSyncExternalStore } from "react";

export const SHARE_IN = "/@share-in";

const android = /Android/.test(navigator.userAgent);
const iosSafari = /iPhone|iPad/.test(navigator.userAgent) && !/CriOS|FxiOS|EdgiOS/.test(navigator.userAgent);
const standalone = matchMedia("(display-mode: standalone)").matches || (navigator as { standalone?: boolean }).standalone === true;

/** 登录之后调用：让浏览器知道这个网页可以装，并在装得了的安卓上登记接文件的 service worker。别的浏览器用不上它，不登记。 */
export function setupApp() {
  if (!document.querySelector('link[rel="manifest"]')) {
    const l = document.createElement("link");
    l.rel = "manifest"; l.href = "/api/v1/manifest";
    l.crossOrigin = "use-credentials"; // 默认取它时不带登录状态
    document.head.appendChild(l);
  }
  if (android || standalone) navigator.serviceWorker?.register("/sw.js", { updateViaCache: "none" }).catch(() => { /* 不是 https 时登记不了，只是用不了系统分享 */ });
}

// ---- 安装 ----

interface InstallPrompt extends Event { prompt: () => Promise<unknown>; userChoice: Promise<{ outcome: "accepted" | "dismissed" }> }
let prompt: InstallPrompt | null = null;
const subs = new Set<() => void>();
const changed = () => subs.forEach((f) => f());
window.addEventListener("beforeinstallprompt", (e) => { prompt = e as InstallPrompt; changed(); });
window.addEventListener("appinstalled", () => { prompt = null; changed(); });

export type Install = "prompt" | "ios" | null;

/** 现在能不能装：prompt 是浏览器能直接弹出安装，ios 是要自己在 Safari 里点，null 是已经装了或者装不了。 */
export function useInstall(): Install {
  return useSyncExternalStore((f) => { subs.add(f); return () => { subs.delete(f); }; }, () => (standalone ? null : iosSafari ? "ios" : prompt ? "prompt" : null));
}

/** 弹出浏览器的安装确认，返回装了没有。 */
export async function install(): Promise<boolean> {
  const p = prompt;
  if (!p) return false;
  prompt = null; changed(); // 一个安装提示只能用一次，浏览器愿意时会再给一个
  await p.prompt();
  return (await p.userChoice).outcome === "accepted";
}

/** 装好以后系统的分享菜单里会不会有它：只有安卓会。 */
export const canShareIn = android;

// ---- 系统分享交来的文件 ----

let taken: Promise<File[]> | null = null;

function take(): Promise<File[]> {
  return new Promise((resolve) => {
    const sw = navigator.serviceWorker?.controller;
    if (!sw) { resolve([]); return; }
    const ch = new MessageChannel();
    const timer = window.setTimeout(() => resolve([]), 60_000); // 大文件要等 service worker 收完
    ch.port1.onmessage = (e) => { clearTimeout(timer); resolve(Array.isArray(e.data) ? (e.data as File[]) : []); };
    sw.postMessage({ type: "take-shared" }, [ch.port2]);
  });
}

// 一打开页面就取，不等登录：service worker 只留两分钟，先登录再取可能已经没了。
if (location.pathname === SHARE_IN) taken = take();

export const sharedFiles = (): Promise<File[]> => (taken ??= Promise.resolve([]));
export const forgetShared = () => { taken = null; };
