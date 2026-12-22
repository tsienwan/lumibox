// EPUB：读出目录和章节，把每一章整理成能放进沙箱的网页。
// 书是别人做的，当作不可信的网页对待：脚本、表单、内嵌的框架、外部资源都去掉，
// 页面放在不允许脚本的 sandbox 里，自己的内容安全策略只放行书里取出来的图片和内联样式。
import { t } from "../i18n";
import { Zip, imageType } from "./zip";

export interface TocItem { label: string; path: string; frag: string; depth: number }
export interface Book {
  title: string; rtl: boolean; fixed: boolean;
  spine: { path: string; size: number }[];
  toc: TocItem[];
}

const XLINK = "http://www.w3.org/1999/xlink";

const dirOf = (p: string) => p.slice(0, p.lastIndexOf("/") + 1);

/** 相对 from 这个文件的地址换成包里的路径；站外的返回空。 */
function resolve(from: string, href: string): { path: string; frag: string } | null {
  if (/^[a-z][a-z0-9+.-]*:/i.test(href) || href.startsWith("//")) return null;
  const [p, frag = ""] = href.split("#", 2);
  const parts: string[] = [];
  let raw = p.split("?")[0];
  try { raw = decodeURIComponent(raw); } catch { /* 文件名里真的有百分号 */ }
  for (const s of (raw === "" ? from : raw.startsWith("/") ? raw : dirOf(from) + raw).split("/")) {
    if (s === "..") parts.pop(); else if (s && s !== ".") parts.push(s);
  }
  let f = frag;
  try { f = decodeURIComponent(frag); } catch { /* 原样 */ }
  return { path: parts.join("/"), frag: f };
}

const xml = (s: string) => new DOMParser().parseFromString(s, "application/xml");
const all = (root: Element | Document, name: string) => [...root.getElementsByTagNameNS("*", name)];
const words = (e: Element | null | undefined) => (e?.textContent ?? "").replace(/\s+/g, " ").trim();

export async function openBook(zip: Zip): Promise<Book> {
  const bad = () => new Error(t("这不是完整的 EPUB"));
  const lock = await zip.text("META-INF/encryption.xml");
  if (lock && /xmlenc#(aes|tripledes)/i.test(lock)) throw new Error(t("这本书有加密保护，只能用它自己的阅读软件打开"));
  const box = await zip.text("META-INF/container.xml");
  const opfPath = box && all(xml(box), "rootfile")[0]?.getAttribute("full-path");
  const text = opfPath && await zip.text(opfPath);
  if (!text) throw bad();
  const opf = xml(text);
  const items = new Map<string, { path: string; type: string; props: string }>();
  for (const e of all(opf, "item")) {
    const r = resolve(opfPath, e.getAttribute("href") ?? "");
    if (r) items.set(e.getAttribute("id") ?? "", { path: r.path, type: e.getAttribute("media-type") ?? "", props: e.getAttribute("properties") ?? "" });
  }
  const spineEl = all(opf, "spine")[0];
  const spine = all(opf, "itemref").flatMap((e) => {
    const it = items.get(e.getAttribute("idref") ?? ""), z = it && zip.find(it.path);
    return it && z ? [{ path: it.path, size: Math.max(1, z.size) }] : [];
  });
  if (!spine.length) throw bad();

  let toc: TocItem[] = [];
  const nav = [...items.values()].find((x) => x.props.split(/\s+/).includes("nav"));
  const navText = nav && await zip.text(nav.path);
  if (nav && navText) {
    const doc = page(navText);
    const root = [...doc.querySelectorAll("nav")].find((n) => (n.getAttribute("epub:type") ?? n.getAttributeNS("http://www.idpf.org/2007/ops", "type") ?? "").includes("toc")) ?? doc.querySelector("nav");
    const walk = (ol: Element | null | undefined, depth: number) => {
      for (const li of ol?.children ?? []) {
        const a = [...li.children].find((x) => /^(a|span)$/i.test(x.localName));
        const r = a?.getAttribute("href") ? resolve(nav.path, a.getAttribute("href")!) : null;
        if (a && words(a)) toc.push({ label: words(a), path: r?.path ?? "", frag: r?.frag ?? "", depth });
        walk([...li.children].find((x) => /^ol$/i.test(x.localName)), depth + 1);
      }
    };
    walk(root?.querySelector("ol"), 0);
  }
  const ncx = items.get(spineEl?.getAttribute("toc") ?? "") ?? [...items.values()].find((x) => x.type === "application/x-dtbncx+xml");
  const ncxText = !toc.length && ncx && await zip.text(ncx.path);
  if (ncx && ncxText) {
    const walk = (e: Element, depth: number) => {
      for (const c of e.children) {
        if (c.localName !== "navPoint") continue;
        const r = resolve(ncx.path, all(c, "content")[0]?.getAttribute("src") ?? "");
        toc.push({ label: words([...c.children].find((x) => x.localName === "navLabel")), path: r?.path ?? "", frag: r?.frag ?? "", depth });
        walk(c, depth + 1);
      }
    };
    const map = all(xml(ncxText), "navMap")[0];
    if (map) walk(map, 0);
  }
  const known = new Set(spine.map((s) => s.path));
  toc = toc.filter((x) => x.label && (!x.path || known.has(x.path)));
  const fixed = all(opf, "meta").some((m) => m.getAttribute("property") === "rendition:layout" && words(m) === "pre-paginated");
  return { title: words(all(opf, "title")[0]), rtl: spineEl?.getAttribute("page-progression-direction") === "rtl", fixed, spine, toc };
}

/** 解析一章：先按 XHTML，不合格的按 HTML（自己结束的标签先补全，不然后面的内容会被吞掉）。 */
function page(s: string): Document {
  const doc = new DOMParser().parseFromString(s, "application/xhtml+xml");
  if (!doc.querySelector("parsererror")) return doc;
  return new DOMParser().parseFromString(s.replace(/^\s*<\?xml[^>]*\?>/, "").replace(/<(title|script|style|a|p|div|span|i|b|em|strong|h[1-6]|td|th|li)(\s[^<>]*)?\/>/gi, "<$1$2></$1>"), "text/html");
}

/** 样式：外部地址、字体文件都不要；写死的字号换成跟着阅读字号变的单位。 */
function css(s: string): string {
  return s.replace(/\/\*[\s\S]*?\*\//g, "").replace(/@import[^;]*;?/gi, "").replace(/@font-face\s*\{[^}]*\}/gi, "").replace(/url\s*\((?:"[^"]*"|'[^']*'|[^)]*)\)/gi, "none")
    .replace(/(font-size\s*:\s*)([\d.]+)(px|pt)/gi, (_, k: string, n: string, u: string) => k + (Number(n) * (u.toLowerCase() === "pt" ? 4 / 3 : 1) / 16).toFixed(3) + "rem")
    .replace(/<\//g, "<\\/");
}

const DROP = "script, iframe, frame, frameset, object, embed, applet, audio, video, source, track, form, input, button, select, textarea, link, meta, base, title, noscript, template, portal";

export interface Chapter { head: string; body: string; attrs: string; view?: { w: number; h: number } }

/** 整理第 i 章。图片用 img 换成页面里能用的地址。 */
export async function chapter(zip: Zip, path: string, img: (path: string) => Promise<string>): Promise<Chapter> {
  const doc = page(await zip.text(path) ?? "");
  const root = doc.documentElement;
  const vp = /width\s*=\s*(\d+)[\s\S]*height\s*=\s*(\d+)/.exec(root.querySelector('meta[name="viewport"]')?.getAttribute("content") ?? "");
  const styles: string[] = [];
  for (const e of root.querySelectorAll("link, style")) {
    if (e.localName.toLowerCase() === "style") { styles.push(css(e.textContent ?? "")); e.remove(); continue; }
    if (!/stylesheet/i.test(e.getAttribute("rel") ?? "") || /alternate/i.test(e.getAttribute("rel") ?? "")) continue;
    const r = resolve(path, e.getAttribute("href") ?? ""), s = r && await zip.text(r.path);
    if (s) styles.push(css(s));
  }
  const src = root.querySelector("body") ?? root;
  const out = document.implementation.createHTMLDocument("");
  for (const n of [...src.childNodes]) out.body.appendChild(out.importNode(n, true));
  for (const a of ["class", "id", "style", "lang", "dir"]) { const v = src.getAttribute(a) ?? (a === "lang" || a === "dir" ? root.getAttribute(a) : null); if (v) out.body.setAttribute(a, v); }
  for (const e of out.body.querySelectorAll(DROP)) e.remove();
  const jobs: Promise<void>[] = [];
  for (const e of [out.body, ...out.body.querySelectorAll("*")]) {
    const tag = e.localName.toLowerCase();
    const link = tag === "a" ? e.getAttribute("href") ?? e.getAttributeNS(XLINK, "href") : null;
    const pic = tag === "img" ? e.getAttribute("src") : tag === "image" ? e.getAttributeNS(XLINK, "href") ?? e.getAttribute("href") : null;
    for (const a of [...e.attributes]) {
      const n = a.name.toLowerCase();
      if (n.startsWith("on") || /^(src|srcset|href|xlink:href|action|formaction|poster|background|data|ping|target|srcdoc|usemap|longdesc)$/.test(n) && !(n.endsWith("href") && tag === "use" && a.value.startsWith("#"))) e.removeAttributeNode(a);
      else if (n === "style") e.setAttribute("style", css(a.value));
    }
    if (link) {
      const r = resolve(path, link);
      if (r) e.setAttribute("data-go", r.path + "#" + r.frag);
      else if (/^https?:\/\//i.test(link)) e.setAttribute("data-out", link);
    }
    const r = pic ? resolve(path, pic) : null;
    if (r && imageType(r.path) && zip.find(r.path)) {
      jobs.push(img(r.path).then((u) => { if (tag === "img") e.setAttribute("src", u); else e.setAttribute("href", u); }, () => { /* 这张取不到就空着 */ }));
    }
  }
  await Promise.all(jobs);
  const body = out.body.innerHTML;
  const attrs = [...out.body.attributes].map((a) => ` ${a.name}="${a.value.replace(/&/g, "&amp;").replace(/"/g, "&quot;")}"`).join("");
  return { head: styles.map((s) => "<style>" + s + "</style>").join(""), body, attrs, view: vp ? { w: Number(vp[1]), h: Number(vp[2]) } : undefined };
}

/** 放进沙箱里的整页内容。 */
export function frameHTML(c: Chapter): string {
  return `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src blob:; style-src 'unsafe-inline'">${c.head}<style id="lb"></style></head><body${c.attrs}>${c.body}</body></html>`;
}
