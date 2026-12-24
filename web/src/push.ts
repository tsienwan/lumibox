// 这台设备上的推送：注册后台脚本（public/sw.js），向浏览器要一个推送地址和密钥，交给服务器存成一个通知渠道。
import { t } from "./i18n";

const b64 = (buf: ArrayBuffer | null) => btoa(String.fromCharCode(...new Uint8Array(buf ?? new ArrayBuffer(0)))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
const unb64 = (s: string) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

const isIOS = () => /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);

/** 这台设备现在为什么不能开推送；能开就是空字符串。 */
export function pushProblem(): string {
  if (!window.isSecureContext) return t("要在这台设备上收通知，得用 HTTPS 地址打开这个网站。");
  if (!("serviceWorker" in navigator) || !("PushManager" in window) || !("Notification" in window)) {
    return isIOS()
      ? t("iPhone 和 iPad 要先把这个网站加到主屏幕：在 Safari 里点“分享 → 添加到主屏幕”，再从主屏幕打开它，回到这里开启。需要 iOS 16.4 或更新的版本。")
      : t("这个浏览器不支持推送，换 Chrome、Edge、Firefox 或 Safari 试试。");
  }
  if (Notification.permission === "denied") return t("浏览器里已经禁止了这个网站发通知。到浏览器的网站设置里把“通知”改成允许，再回来开启。");
  return "";
}

/** 给设备起个名字：看得出是哪台、哪个浏览器。 */
export function deviceName(): string {
  const ua = navigator.userAgent;
  const os = /iPhone/.test(ua) ? "iPhone" : isIOS() ? "iPad" : /Android/.test(ua) ? "Android" : /Windows/.test(ua) ? "Windows" : /Mac/.test(ua) ? "Mac" : /CrOS/.test(ua) ? "ChromeOS" : /Linux/.test(ua) ? "Linux" : "";
  if (os === "iPhone" || os === "iPad") return os;
  const br = /Edg/.test(ua) ? "Edge" : /OPR\//.test(ua) ? "Opera" : /SamsungBrowser/.test(ua) ? "Samsung" : /Firefox/.test(ua) ? "Firefox" : /Chrome/.test(ua) ? "Chrome" : /Safari/.test(ua) ? "Safari" : "";
  return [os, br].filter(Boolean).join(" · ") || "Web";
}

async function current(): Promise<PushSubscription | null> {
  if (!("serviceWorker" in navigator)) return null;
  const reg = await navigator.serviceWorker.getRegistration("/").catch(() => undefined);
  return (await reg?.pushManager?.getSubscription().catch(() => null)) ?? null;
}

/** 一台设备的渠道名：推送地址的指纹，和服务器算的一样（internal/notify/webpush.go）。 */
async function nameOf(sub: PushSubscription): Promise<string> {
  const sum = new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(sub.endpoint)));
  return "push-" + [...sum.slice(0, 8)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** 这台设备的渠道名；没打开过推送是空字符串。 */
export async function thisDevice(): Promise<string> {
  const sub = await current();
  return sub && crypto.subtle ? nameOf(sub) : "";
}

/** 同上，给第一次画通知分区用：查不出来、超过一秒都当没打开过，不让整个分区等着浏览器。 */
export const thisDeviceSoon = (): Promise<string> =>
  Promise.race([thisDevice().catch(() => ""), new Promise<string>((ok) => window.setTimeout(() => ok(""), 1000))]);

/** 打开这台设备的推送。要在点击里调用：浏览器只在这时弹出授权。fresh 表示不要以前的地址，重新要一个。 */
export async function subscribe(key: () => Promise<string>, fresh: boolean): Promise<{ name: string; config: Record<string, string> }> {
  const bad = pushProblem();
  if (bad) throw new Error(bad);
  if (await Notification.requestPermission() !== "granted") throw new Error(t("没有允许通知，推送没有开启。"));
  await navigator.serviceWorker.register("/sw.js", { updateViaCache: "none" });
  const reg = await navigator.serviceWorker.ready;
  const want = unb64(await key());
  let sub = await reg.pushManager.getSubscription();
  // 换过服务器的签名密钥（比如重装过）：旧的订阅收不到了，重新来。
  if (sub && (fresh || b64(sub.options.applicationServerKey) !== b64(want.buffer))) { await sub.unsubscribe(); sub = null; }
  try {
    sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: want });
  } catch {
    throw new Error(t("浏览器连不上它的推送服务。检查这台设备能不能访问（Chrome 用的是谷歌的服务），或者换个浏览器。"));
  }
  return { name: await nameOf(sub), config: { device: deviceName(), endpoint: sub.endpoint, p256dh: b64(sub.getKey("p256dh")), auth: b64(sub.getKey("auth")) } };
}

/** 移除的正好是这台设备：浏览器这边也退订，不留一个没用的地址。 */
export async function forget(name: string): Promise<void> {
  if (name === await thisDevice()) await (await current())?.unsubscribe().catch(() => false);
}

/** 点了通知：后台脚本把已经打开的页面切到前面，再告诉它去哪一页。正在编辑、有没保存的改动时先问（见 PreviewDialog）。 */
export function onNotificationClick(go: (link: string) => void): () => void {
  if (!("serviceWorker" in navigator)) return () => {};
  const f = (e: MessageEvent) => {
    const link = e.data?.type === "open" ? e.data.link : null;
    if (typeof link === "string" && /^\/(?![/\\])/.test(link) && window.dispatchEvent(new Event("leavepage", { cancelable: true }))) go(link);
  };
  navigator.serviceWorker.addEventListener("message", f);
  return () => navigator.serviceWorker.removeEventListener("message", f);
}
