// 应用密码和 API 令牌的“只能访问的目录”：可以选多个，规则和服务端的 auth.NormalizeScopes 一致——
// 去掉重复的、去掉被别的目录包含的（选了 /a 就不必再列 /a/b），包含关系按路径段判断（/photos 不包含 /photos2）。

/** 最多能限定的目录数，和服务端的 auth.MaxScopes 一致。 */
export const maxScopes = 20;

/** 把输入整理成规范路径；不以 / 开头或带 .. 时返回 null。 */
export function normScope(raw: string): string | null {
  const s = raw.trim().replace(/\\/g, "/");
  if (!s.startsWith("/")) return null;
  const segs = s.split("/").filter((x) => x !== "" && x !== ".");
  if (segs.includes("..")) return null;
  return "/" + segs.join("/");
}

/** dir 是否包含 p（相同也算）。 */
export function scopeCovers(dir: string, p: string): boolean {
  return dir === "/" || p === dir || p.startsWith(dir + "/");
}

/** 往已选的目录里加一个 p 会怎样。list 已经是规范形式。 */
export type ScopeCheck =
  | { kind: "ok"; path: string }
  | { kind: "merge"; path: string; replaces: string[] } // p 包含已选的这些目录，加进来后它们合并掉
  | { kind: "dup"; path: string }                      // 已经选过
  | { kind: "in"; path: string; by: string }           // 已经包含在 by 里
  | { kind: "root" }                                   // 根目录要用“全部目录”
  | { kind: "full" }                                   // 超过上限
  | { kind: "bad" };                                   // 路径不合法

export function checkScope(list: string[], raw: string): ScopeCheck {
  const p = normScope(raw);
  if (p === null) return { kind: "bad" };
  if (p === "/") return { kind: "root" };
  if (list.includes(p)) return { kind: "dup", path: p };
  const by = list.find((d) => scopeCovers(d, p));
  if (by) return { kind: "in", path: p, by };
  const replaces = list.filter((d) => scopeCovers(p, d));
  if (list.length - replaces.length + 1 > maxScopes) return { kind: "full" };
  return replaces.length ? { kind: "merge", path: p, replaces } : { kind: "ok", path: p };
}

/** 按 checkScope 的结果把 p 加进去（只有 ok 和 merge 会改变列表），结果按字典序排好。 */
export function addScope(list: string[], c: ScopeCheck): string[] {
  if (c.kind === "ok") return [...list, c.path].sort();
  if (c.kind === "merge") return [...list.filter((d) => !c.replaces.includes(d)), c.path].sort();
  return list;
}

/** 目录字段的状态：all 表示全部目录；否则是 list 里的目录，draft 是输入框里还没点“添加”的内容。 */
export interface ScopeState { all: boolean; list: string[]; draft: string }

export const allScopes: ScopeState = { all: true, list: [], draft: "" };

/** 提交时用的目录列表。输入框里有能加进去的内容时一并算上；内容不合法或一个目录都没有时返回 null（不能提交）。 */
export function scopePaths(s: ScopeState): string[] | null {
  if (s.all) return ["/"];
  let list = s.list;
  if (s.draft.trim()) {
    const c = checkScope(list, s.draft);
    if (c.kind === "bad" || c.kind === "root" || c.kind === "full") return null;
    list = addScope(list, c);
  }
  return list.length ? list : null;
}
