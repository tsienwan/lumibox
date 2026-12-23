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

// 登录用户的根目录。界面上的路径都从它算起；管理页里的规则、目录设置这些存的是从整个网盘算起的路径，要换算。
// 绝大多数管理员的根目录就是 /，两种写法一样。
let userRoot = "/";
export function setUserRoot(p: string) { userRoot = "/" + p.split("/").filter(Boolean).join("/"); }

/** 用户看到的路径 → 从整个网盘算起的路径。 */
export function toGlobal(p: string): string {
  return userRoot === "/" ? p : p === "/" ? userRoot : userRoot + p;
}

/** 从整个网盘算起的路径 → 用户看到的路径；不在用户的根目录里时返回 null。 */
export function fromGlobal(p: string): string | null {
  if (userRoot === "/") return p;
  if (p === userRoot) return "/";
  return p.startsWith(userRoot + "/") ? p.slice(userRoot.length) : null;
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
