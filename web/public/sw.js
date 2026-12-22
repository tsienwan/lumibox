// 只做两件事，不缓存任何文件、页面和接口数据，别的请求一概不经手，所以不会有“更新了却还看到旧页面”的问题：
//
// 1. 收到推送时显示通知，点通知时回到对应的页面。内容由服务器加密后发来，一律当纯文本显示。
// 2. 手机上装到主屏幕之后，在相册等应用里点“分享”选它，系统会把文件用 POST 交到 /@share-in。
//    这里接住文件，先放在内存里，等页面来取；取走就忘掉。
const SHARE_IN = "/@share-in";
let shared = null; // { files, forget }

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("push", (e) => {
  let m = {};
  try { m = e.data ? e.data.json() : {}; } catch { /* 内容坏了也要显示一条，不然浏览器会收回推送权限 */ }
  e.waitUntil(self.registration.showNotification(m.title || self.location.host, {
    body: m.body || "",
    icon: m.icon || undefined,
    tag: m.tag || undefined,
    renotify: !!m.tag,
    data: { link: m.link || "/" },
  }));
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  // 只打开本站的页面，别的地址一律回首页。
  let url = new URL("/", self.location.origin);
  try {
    const u = new URL(e.notification.data?.link || "/", self.location.origin);
    if (u.origin === self.location.origin) url = u;
  } catch { /* 地址不对就回首页 */ }
  e.waitUntil((async () => {
    const open = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    // 只借用文件页和管理页；分享页是给别人看的那种窗口，不动它。
    const c = open.find((x) => x.frameType === "top-level" && !/^\/(@s|@r|d|p|t|ad|sd|vd)\//.test(new URL(x.url).pathname));
    if (c) {
      try {
        await c.focus();
        c.postMessage({ type: "open", link: url.pathname + url.search });
        return;
      } catch { /* 有的浏览器不让切过去，就另开一个 */ }
    }
    await self.clients.openWindow(url.href);
  })());
});

self.addEventListener("fetch", (e) => {
  if (e.request.method !== "POST") return;
  const url = new URL(e.request.url);
  if (url.origin !== self.location.origin || url.pathname !== SHARE_IN) return;
  // 页面来取之前别让浏览器把这里关掉；一直没人取，两分钟后丢掉。
  e.waitUntil(new Promise((resolve) => {
    if (shared) shared.forget();
    const mine = { files: null, forget: () => { clearTimeout(timer); if (shared === mine) shared = null; resolve(); } };
    const timer = setTimeout(() => mine.forget(), 120_000);
    shared = mine;
    mine.files = e.request.formData().then((d) => d.getAll("files").filter((f) => f instanceof File), () => []);
    e.respondWith(mine.files.then(() => Response.redirect(SHARE_IN, 303)));
  }));
});

self.addEventListener("message", (e) => {
  if (!e.data || e.data.type !== "take-shared" || !e.ports[0]) return;
  const now = shared;
  if (!now) { e.ports[0].postMessage([]); return; }
  e.waitUntil(now.files.then((files) => { e.ports[0].postMessage(files); now.forget(); }));
});
