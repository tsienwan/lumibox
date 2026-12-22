// 手机上装到主屏幕之后，在相册等应用里点“分享”选它，系统会把文件用 POST 交到 /@share-in。
// 这里接住文件，先放在内存里，等页面来取；取走就忘掉。不缓存任何文件、页面和接口数据，别的请求一概不经手。
const SHARE_IN = "/@share-in";
let shared = null; // { files, forget }

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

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
