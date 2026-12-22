// 只做一件事：收到推送时显示通知，点通知时回到对应的页面。
// 不拦截请求、不缓存页面，所以不会有“更新了却还看到旧页面”的问题。
// 内容由服务器加密后发来，一律当纯文本显示。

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
