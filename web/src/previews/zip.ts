// 在浏览器里读 zip（EPUB、CBZ 都是）：先读末尾的目录，再按需要取其中一项，不用下载整个文件。
// 小文件，或者服务器不支持按范围读（压缩包里的文件）时，一次取回来。
import { t } from "../i18n";

export interface ZipEntry { name: string; size: number; packed: number; method: number; at: number; head: number }

/** 不是 zip（CBR 之类扩展名对不上的，换别的办法读）。 */
export class NotZip extends Error {}

const WHOLE = 4 << 20; // 不超过这么大就一次取回来
const TAIL = 64 << 10;
const ENTRY_MAX = 256 << 20; // 一项最大多少，免得坏文件把内存占满

export class Zip {
  entries: ZipEntry[] = [];
  private byName = new Map<string, ZipEntry>();
  private whole: Uint8Array | null = null;
  private constructor(private url: string, private size: number, private signal: AbortSignal) {}

  static async open(url: string, size: number, signal: AbortSignal): Promise<Zip> {
    const z = new Zip(url, size, signal);
    await z.index();
    return z;
  }

  private async bytes(off: number, n: number): Promise<Uint8Array> {
    if (!this.whole) {
      const part = this.size > WHOLE;
      const res = await fetch(this.url, { signal: this.signal, headers: part ? { Range: `bytes=${off}-${off + n - 1}` } : {} });
      if (!res.ok) throw new Error(t("读取失败（{code}）", { code: res.status }));
      const b = new Uint8Array(await res.arrayBuffer());
      if (part && res.status === 206) return b;
      this.whole = b;
      this.size = b.length;
    }
    return this.whole.subarray(off, off + n);
  }

  private async index() {
    let tail = await this.bytes(Math.max(0, this.size - TAIL), Math.min(this.size, TAIL));
    if (this.whole) tail = this.whole.subarray(Math.max(0, this.size - TAIL));
    const base = this.size - tail.length;
    const v = new DataView(tail.buffer, tail.byteOffset, tail.length);
    let e = tail.length - 22;
    while (e >= 0 && v.getUint32(e, true) !== 0x06054b50) e--;
    if (e < 0) throw new NotZip(t("文件打不开，可能是坏的"));
    const len = v.getUint32(e + 12, true), off = v.getUint32(e + 16, true);
    if (off === 0xffffffff) throw new Error(t("文件太大，不能在线看"));
    const at = base + e - len; // 前面多出一段内容的 zip，位置要整体往后挪
    const shift = at - off;
    if (at < 0 || shift < 0) throw new NotZip(t("文件打不开，可能是坏的"));
    const dir = at >= base ? tail.subarray(at - base, at - base + len) : await this.bytes(at, len);
    const d = new DataView(dir.buffer, dir.byteOffset, dir.length);
    for (let p = 0; p + 46 <= dir.length && d.getUint32(p, true) === 0x02014b50;) {
      const flags = d.getUint16(p + 8, true), n = d.getUint16(p + 28, true), x = d.getUint16(p + 30, true), c = d.getUint16(p + 32, true);
      if (flags & 1) throw new Error(t("这个文件有密码，不能在线看"));
      const name = nameOf(dir.subarray(p + 46, p + 46 + n), !!(flags & 0x800)).replace(/\\/g, "/");
      const it: ZipEntry = { name, method: d.getUint16(p + 10, true), packed: d.getUint32(p + 20, true), size: d.getUint32(p + 24, true), at: d.getUint32(p + 42, true) + shift, head: 30 + n + x };
      if (!name.endsWith("/")) { this.entries.push(it); this.byName.set(name, it); this.byName.set(name.toLowerCase(), this.byName.get(name.toLowerCase()) ?? it); }
      p += 46 + n + x + c;
    }
  }

  find(name: string): ZipEntry | undefined { return this.byName.get(name) ?? this.byName.get(name.toLowerCase()); }

  async read(it: ZipEntry): Promise<Uint8Array<ArrayBuffer>> {
    if (it.size > ENTRY_MAX || it.packed > ENTRY_MAX) throw new Error(t("文件太大，不能在线看"));
    // 本地文件头里的附加内容可能比目录里的长一点，多取一些；还不够再补。
    let b = await this.bytes(it.at, Math.min(it.head + 128 + it.packed, this.size - it.at));
    if (b.length < 30) throw new Error(t("文件打不开，可能是坏的"));
    const v = new DataView(b.buffer, b.byteOffset, b.length);
    if (v.getUint32(0, true) !== 0x04034b50) throw new Error(t("文件打不开，可能是坏的"));
    const from = 30 + v.getUint16(26, true) + v.getUint16(28, true);
    if (b.length < from + it.packed) b = await this.bytes(it.at, Math.min(from + it.packed, this.size - it.at));
    const raw = b.slice(from, from + it.packed);
    if (it.method === 0) return raw;
    if (it.method !== 8 || typeof DecompressionStream !== "function") throw new Error(t("这个文件用了浏览器不支持的压缩方式"));
    const rd = new Blob([raw]).stream().pipeThrough(new DecompressionStream("deflate-raw")).getReader();
    const out = new Uint8Array(it.size);
    let n = 0;
    for (;;) {
      const { done, value } = await rd.read();
      if (done) break;
      if (n + value.length > out.length) { void rd.cancel(); throw new Error(t("文件打不开，可能是坏的")); }
      out.set(value, n);
      n += value.length;
    }
    return out.slice(0, n);
  }

  async text(name: string): Promise<string | null> {
    const it = this.find(name);
    return it ? decodeText(await this.read(it)) : null;
  }
}

function nameOf(b: Uint8Array, utf8: boolean): string {
  try { return new TextDecoder("utf-8", { fatal: !utf8 }).decode(b); } catch { return new TextDecoder("gb18030").decode(b); }
}

/** XML 和 CSS 的文字：看 BOM 和开头的 encoding 声明，都没有就是 UTF-8。 */
export function decodeText(b: Uint8Array): string {
  if (b[0] === 0xff && b[1] === 0xfe) return new TextDecoder("utf-16le").decode(b);
  if (b[0] === 0xfe && b[1] === 0xff) return new TextDecoder("utf-16be").decode(b);
  const m = /encoding=["']([\w-]+)["']/i.exec(new TextDecoder("latin1").decode(b.subarray(0, 200)));
  try { return new TextDecoder(m?.[1] ?? "utf-8").decode(b); } catch { return new TextDecoder().decode(b); }
}

const types: Record<string, string> = { jpg: "image/jpeg", jpeg: "image/jpeg", jfif: "image/jpeg", png: "image/png", gif: "image/gif", webp: "image/webp", avif: "image/avif", bmp: "image/bmp", svg: "image/svg+xml" };
/** 图片的类型，不是图片时返回空。 */
export function imageType(name: string): string { return types[name.slice(name.lastIndexOf(".") + 1).toLowerCase()] ?? ""; }
