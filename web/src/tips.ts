// 悬停提示：页面上所有的 title 都用同一种浮框显示，不再出现浏览器自带的小方框。
// 组件里照常写 title。鼠标停上去时先把它换成空的（浏览器就不会弹自己的），离开时放回去；
// 停着的时候组件改了或去掉了 title，也跟着变。触屏没有悬停，什么也不做。
const WAIT = 380; // 停多久才出来
const AGAIN = 400; // 刚看过一个，紧接着看旁边的就不用等

let box: HTMLDivElement | null = null;
let cur: Element | null = null;
let text = "";
let timer = 0;
let hidAt = 0;
let shown = false;
let at: DOMRect | null = null; // 停上去时它在哪里
const mouse = { x: 0, y: 0 };

/** 文字已经完整显示在那里了，就不用再提示一遍。 */
function redundant(el: Element): boolean {
  if (el instanceof HTMLElement && !el.innerText.trim()) return false; // 文字藏起来了，只剩图标
  if (el.textContent?.trim() !== text.trim()) return false;
  return ![el, ...el.querySelectorAll("*")].some((x) => x.scrollWidth > x.clientWidth + 1 && x.clientWidth > 0 || x.scrollHeight > x.clientHeight + 2 && x.clientHeight > 0 && getComputedStyle(x).overflowY !== "visible");
}

function show() {
  if (!cur?.isConnected || !text || redundant(cur)) return;
  if (!box) {
    box = document.createElement("div");
    box.className = "tip";
    box.setAttribute("role", "tooltip");
    box.popover = "manual"; // 放进顶层，对话框打开时也不会被盖住
  }
  if (!box.isConnected) document.body.append(box);
  box.textContent = text;
  if (!shown) box.showPopover?.();
  shown = true;
  // 小的东西对着它居中；一整行、一大块的贴着鼠标，免得离得太远。
  const r = at = cur.getBoundingClientRect(), near = r.width <= 320 && r.height <= 72;
  const x = near ? r.left + r.width / 2 : mouse.x, over = near ? r.top - 8 : mouse.y - 12, under = near ? r.bottom + 8 : mouse.y + 22;
  const w = box.offsetWidth, h = box.offsetHeight;
  box.style.left = Math.max(8, Math.min(x - w / 2, document.documentElement.clientWidth - w - 8)) + "px";
  box.style.top = (over - h >= 8 ? over - h : Math.min(under, innerHeight - h - 8)) + "px";
}

function hide() {
  clearTimeout(timer);
  if (!shown) return;
  shown = false;
  hidAt = Date.now();
  box?.hidePopover?.();
  box?.remove();
}

const watch = new MutationObserver(() => {
  const now = cur?.getAttribute("title");
  if (now === "") return; // 自己换上去的
  if (now) { text = now; cur!.setAttribute("title", ""); if (shown) show(); }
  else { text = ""; hide(); }
});

function leave() {
  hide();
  watch.disconnect();
  if (cur?.getAttribute("title") === "" && text) cur.setAttribute("title", text);
  cur = null;
  text = "";
}

function enter(el: Element) {
  cur = el;
  const own = el.getAttribute("title");
  text = own ?? el.getAttribute("data-tip") ?? "";
  if (own) {
    el.setAttribute("title", "");
    watch.observe(el, { attributes: true, attributeFilter: ["title"] });
  }
  at = el.getBoundingClientRect();
  timer = window.setTimeout(show, Date.now() - hidAt < AGAIN ? 60 : WAIT);
}

export function initTips() {
  addEventListener("pointermove", (e) => { mouse.x = e.clientX; mouse.y = e.clientY; }, { passive: true, capture: true });
  addEventListener("pointerover", (e) => {
    if (e.pointerType !== "mouse" || !(e.target instanceof Element)) return;
    const el = e.target.closest("[title],[data-tip]");
    if (el === cur) return;
    leave();
    if (el && el.tagName !== "IFRAME") enter(el);
  }, true);
  document.documentElement.addEventListener("pointerleave", leave);
  addEventListener("blur", leave);
  for (const k of ["pointerdown", "keydown", "wheel"]) addEventListener(k, hide, { passive: true, capture: true });
  // 滚动时只有它自己跟着动了才收起：别处在滚、它吸在原地不动的不算。
  addEventListener("scroll", () => {
    if (!cur || !at) return;
    const r = cur.getBoundingClientRect();
    if (Math.abs(r.top - at.top) > 1 || Math.abs(r.left - at.left) > 1) hide();
  }, { passive: true, capture: true });
}
