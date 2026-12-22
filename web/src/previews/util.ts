// 预览器共用的小工具：扩展名、自然排序、文本编码识别、绝对地址。
import type { Item } from "../api";

/** 小写扩展名，没有时返回空串。 */
export function extOf(name: string): string {
  const i = name.lastIndexOf(".");
  return i > 0 ? name.slice(i + 1).toLowerCase() : "";
}

/** 去掉扩展名。 */
export function baseOf(name: string): string {
  const i = name.lastIndexOf(".");
  return i > 0 ? name.slice(0, i) : name;
}

export function hasExt(item: Item, list: readonly string[]): boolean {
  return !item.is_dir && list.includes(extOf(item.name));
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });
/** 自然排序：第2集排在第10集前面。 */
export function natural(a: string, b: string): number {
  return collator.compare(a, b);
}

/** 同目录里满足条件的文件，按自然顺序；ordered 时保持原来的顺序。 */
export function sameKind(siblings: Item[], match: (it: Item) => boolean, ordered = false): Item[] {
  const out = siblings.filter((it) => !it.is_dir && match(it));
  return ordered ? out : out.sort((a, b) => natural(a.name, b.name));
}

/** 相对地址换成本站的绝对地址。 */
export function absURL(url: string): string {
  return new URL(url, location.origin).href;
}

/** 秒数换成 m:ss 或 h:mm:ss。 */
export function fmtDur(s: number): string {
  if (!isFinite(s) || s < 0) s = 0;
  s = Math.floor(s);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = s % 60;
  const p = (n: number) => String(n).padStart(2, "0");
  return h > 0 ? `${h}:${p(m)}:${p(x)}` : `${m}:${p(x)}`;
}

// ---- 文本编码 ----

/** 能手动切换的编码。 */
export const encodings = ["utf-8", "gbk", "big5", "shift_jis", "euc-kr", "utf-16le", "utf-16be"] as const;

function tryDecode(buf: Uint8Array, enc: string, fatal: boolean): string | null {
  try {
    return new TextDecoder(enc, { fatal }).decode(buf);
  } catch {
    return null;
  }
}

// 解码结果里常见字符的比例，用来在几种都能解码成功的编码里挑一个。
function score(s: string): number {
  if (!s.length) return 1;
  let good = 0;
  const n = Math.min(s.length, 20000);
  for (let i = 0; i < n; i++) {
    const c = s.charCodeAt(i);
    if ((c >= 0x20 && c < 0x7f) || c === 9 || c === 10 || c === 13) good += 1;
    else if (c >= 0x4e00 && c <= 0x9fff) good += 1;
    else if (c >= 0x3000 && c <= 0x30ff) good += 1.2; // 标点、假名
    else if (c >= 0xff00 && c <= 0xffef) good += 1;
    else if (c >= 0xac00 && c <= 0xd7af) good += 1;
  }
  return good / n;
}

/** 解码文本：先看 BOM，再试 UTF-8，失败时在 gbk、big5、shift_jis 里挑最像的。指定 enc 时按它解码。 */
export function decodeText(input: ArrayBuffer | Uint8Array, enc?: string): { text: string; encoding: string } {
  const buf = input instanceof Uint8Array ? input : new Uint8Array(input);
  if (enc) return { text: tryDecode(buf, enc, false) ?? "", encoding: enc };
  if (buf[0] === 0xef && buf[1] === 0xbb && buf[2] === 0xbf) return { text: tryDecode(buf.subarray(3), "utf-8", false)!, encoding: "utf-8" };
  if (buf[0] === 0xff && buf[1] === 0xfe) return { text: tryDecode(buf.subarray(2), "utf-16le", false)!, encoding: "utf-16le" };
  if (buf[0] === 0xfe && buf[1] === 0xff) return { text: tryDecode(buf.subarray(2), "utf-16be", false)!, encoding: "utf-16be" };
  const u = tryDecode(buf, "utf-8", true);
  if (u !== null) return { text: u, encoding: "utf-8" };
  let best: { text: string; encoding: string; s: number } | null = null;
  for (const e of ["gbk", "big5", "shift_jis"]) {
    const s = tryDecode(buf, e, true);
    if (s === null) continue;
    const sc = score(s);
    if (!best || sc > best.s + 0.02) best = { text: s, encoding: e, s: sc };
  }
  if (best) return { text: best.text, encoding: best.encoding };
  return { text: tryDecode(buf, "utf-8", false) ?? "", encoding: "utf-8" };
}

/** 取回文件内容（同源，带会话）。 */
export async function fetchBytes(url: string, signal?: AbortSignal): Promise<ArrayBuffer> {
  const res = await fetch(url, { credentials: "same-origin", signal });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  return res.arrayBuffer();
}

/** 把路径和相对地址拼起来，处理 . 和 ..；越过根目录时返回 null。 */
export function joinPath(dir: string, rel: string): string | null {
  const parts = dir.split("/").filter(Boolean);
  for (const seg of rel.split("/")) {
    if (seg === "" || seg === ".") continue;
    if (seg === "..") {
      if (!parts.length) return null;
      parts.pop();
    } else parts.push(seg);
  }
  return "/" + parts.join("/");
}
