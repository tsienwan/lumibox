// 路径小工具：用户看到的路径一律以 / 开头，不带末尾的 /。

/** 拼接目录和名字。 */
export const join = (dir: string, name: string) => (dir === "/" || dir === "" ? "" : dir.replace(/\/+$/, "")) + "/" + name.replace(/^\/+/, "");

/** 上级目录。 */
export function parentOf(p: string): string {
  const i = p.replace(/\/+$/, "").lastIndexOf("/");
  return i <= 0 ? "/" : p.slice(0, i);
}

/** 最后一段。 */
export function baseName(p: string): string {
  const s = p.replace(/\/+$/, "");
  return s.slice(s.lastIndexOf("/") + 1);
}

/** 地址栏路径 → 用户看到的路径。 */
export function pathFromURL(pathname: string): string {
  const segs = pathname.split("/").filter(Boolean).map((s) => { try { return decodeURIComponent(s); } catch { return s; } });
  return "/" + segs.join("/");
}

/** 用户看到的路径 → 地址栏路径。 */
export function urlFromPath(p: string): string {
  return "/" + p.split("/").filter(Boolean).map(encodeURIComponent).join("/");
}

/** 服务端能列出内容的压缩包。 */
export function isArchive(name: string): boolean {
  return /\.(zip|7z|rar|tar|tar\.gz|tgz)$/i.test(name);
}

/** 拆出扩展名（.tar.gz 这类双扩展名算一个）。 */
export function splitExt(name: string): [string, string] {
  const m = /^(.+?)(\.tar\.(?:gz|bz2|xz|zst)|\.[^.]+)?$/i.exec(name);
  if (!m || !m[2] || !m[1]) return [name, ""];
  return [m[1], m[2]];
}
