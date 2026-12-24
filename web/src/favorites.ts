// 收藏：全页面共用一份，侧栏、首页、右键菜单、详情和快速跳转都从这里读。
// 能不能看到由服务器每次现算；登录后的第一份跟着启动信息一起到，文件有变动或锁上加密库时再读，页面可见时每分钟看一眼。
import { useSyncExternalStore } from "react";
import { api, type Favorite } from "./api";
import { toast, toastErr } from "./components/ui";
import { t } from "./i18n";
import { parentOf, urlFromPath } from "./paths";

let items: Favorite[] = [];
let seq = 0; // 请求编号：晚到的旧回应不能盖掉新的
const subs = new Set<() => void>();

function set(next: Favorite[]) {
  items = next;
  subs.forEach((f) => f());
}

export function useFavorites(): Favorite[] {
  return useSyncExternalStore((f) => { subs.add(f); return () => { subs.delete(f); }; }, () => items);
}

/** 读一遍；没登录、没网时不打扰。 */
async function loadFavorites() {
  const n = ++seq;
  try { const r = await api.favorites(); if (n === seq) set(r.items); } catch { /* 下次再读 */ }
}

/** 文件有变动之后再读一遍；一项收藏都没有时不用读。 */
export function refreshFavorites() { if (items.length) loadFavorites(); }

/** 刚列出来的目录和记着的“还在不在”对不上：服务器列目录时已经更新了，这边该再读一遍。 */
export function favoritesOutdated(dir: string, list: { name: string }[]): boolean {
  const here = items.filter((f) => usable(f) && (f.path === dir ? f.state === "missing" : parentOf(f.path) === dir));
  return here.length > 0 && here.some((f) => f.path === dir || (f.state === "missing") === list.some((x) => x.name === f.name));
}

/**
 * 登录、退出、换人时整份换掉，不会看到上一个人的。list 是启动信息里带着的，在主界面画出来之前就放好，
 * 侧栏和首页不会先空着、读到了再把下面的内容推下去；服务器没读出来时再单独读一次。
 */
export function startFavorites(signedIn: boolean, list?: Favorite[]) {
  seq++;
  if (items.length || list?.length) set(list ?? []);
  if (signedIn && !list) loadFavorites();
}

async function save(run: () => Promise<{ items: Favorite[] }>): Promise<boolean> {
  const n = ++seq;
  try {
    const r = await run();
    if (n === seq) set(r.items);
    return true;
  } catch (e) { toastErr(e); return false; }
}

const usable = (f: Favorite) => f.state === "ok" || f.state === "missing";
export const isFavorite = (list: Favorite[], path: string) => list.some((f) => f.path === path && usable(f));

/** 全都收藏过就取消，否则把没收藏的加上。 */
export async function toggleFavorites(paths: string[]) {
  if (paths.every((p) => isFavorite(items, p))) {
    const ids = items.filter((f) => usable(f) && paths.includes(f.path)).map((f) => f.id);
    if (await save(() => api.removeFavorites(ids))) toast(t("已取消收藏"));
  } else if (await save(() => api.addFavorites(paths.filter((p) => !isFavorite(items, p))))) toast(t("已收藏"));
}

export const removeFavorite = (f: Favorite) => save(() => api.removeFavorites(
  // 锁着的目录里可能收藏了好几项，页面上只显示一行，一起去掉。
  f.state === "locked" ? items.filter((x) => x.state === "locked" && x.path === f.path).map((x) => x.id) : [f.id]));

/** 按页面上排好的顺序保存；先在本地换过来，不等服务器。 */
export function orderFavorites(ids: number[]) {
  const pos = new Map(ids.map((id, i) => [id, i]));
  // 同一个锁着的目录只显示了一行，其余几项跟着它走。
  const lead = new Map<string, number>();
  for (const f of items) if (f.state === "locked" && pos.has(f.id)) lead.set(f.path, pos.get(f.id)!);
  const at = (f: Favorite) => pos.get(f.id) ?? lead.get(f.path) ?? ids.length;
  const next = items.map((f, i) => ({ f, i })).sort((a, b) => at(a.f) - at(b.f) || a.i - b.i).map((x) => x.f);
  set(next);
  return save(() => api.orderFavorites(next.map((f) => f.id)));
}

/** 页面上要显示的：同一个锁着的目录里收藏了几项，只显示一行（里面的名字不能露出来，几行都一样）。 */
export function shownFavorites(list: Favorite[]): Favorite[] {
  const seen = new Set<string>();
  return list.filter((f) => {
    if (f.state !== "locked") return true;
    if (seen.has(f.path)) return false;
    seen.add(f.path);
    return true;
  });
}

/** 打开一项收藏要去的地方：文件夹直接进去，文件去它所在的目录并打开预览。 */
export function favoriteTarget(f: Favorite): { to: string; state?: { focus: string; open: boolean } } {
  if (f.is_dir) return { to: urlFromPath(f.path) };
  return { to: urlFromPath(parentOf(f.path)), state: { focus: f.name, open: true } };
}
