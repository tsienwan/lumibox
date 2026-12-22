// 搜索条件和地址栏互相转换：/目录?q=…&type=video&size=1g-&time=30d&sort=time。能收藏、能后退；目录就是搜索的范围。
import { t } from "./i18n";
import { urlFromPath } from "./paths";

export interface SearchQuery { q: string; type: string; size: string; time: string; sort: string }

export const noQuery: SearchQuery = { q: "", type: "", size: "", time: "", sort: "" };
const keys = Object.keys(noQuery) as (keyof SearchQuery)[];

/** 地址栏里有搜索条件就返回它，没有返回 null。只有排序不算。 */
export function parseSearch(qs: string): SearchQuery | null {
  const p = new URLSearchParams(qs);
  const s = { ...noQuery };
  for (const k of keys) s[k] = p.get(k)?.trim() ?? "";
  return s.q || s.type || sizeRange(s.size) || timeRange(s.time) ? s : null;
}

export function searchURL(path: string, s: SearchQuery): string {
  const p = new URLSearchParams();
  for (const k of keys) if (s[k]) p.set(k, s[k]);
  const qs = p.toString();
  return urlFromPath(path) + (qs ? "?" + qs : "");
}

/** 请求参数。 */
export function searchParams(path: string, s: SearchQuery): Record<string, string> {
  const out: Record<string, string> = { q: s.q, scope: path };
  if (s.type) out.type = s.type;
  if (s.sort) out.sort = s.sort;
  const size = sizeRange(s.size), time = timeRange(s.time);
  if (size?.[0]) out.min = String(size[0]);
  if (size?.[1]) out.max = String(size[1]);
  if (time?.[0]) out.after = String(time[0]);
  if (time?.[1]) out.before = String(time[1]);
  return out;
}

const units: Record<string, number> = { "": 1, k: 1 << 10, m: 1 << 20, g: 1 << 30, t: 2 ** 40 };

/** 大小写成“从-到”，任一头可以不写：1g-、-1m、100m-1g。 */
function sizeRange(v: string): [number, number] | null {
  const m = /^(?:(\d+)([kmgt]?))?-(?:(\d+)([kmgt]?))?$/i.exec(v);
  if (!m || v === "-") return null;
  const n = (d?: string, u = "") => (d ? Number(d) * units[u.toLowerCase()] : 0);
  return [n(m[1], m[2]), n(m[3], m[4])];
}

const dayStart = (d: Date, days = 0) => Math.floor(new Date(d.getFullYear(), d.getMonth(), d.getDate() + days).getTime() / 1000);
const monthStart = (d: Date, months = 0) => Math.floor(new Date(d.getFullYear(), d.getMonth() + months, 1).getTime() / 1000);

/** 时间：today、7d、30d、last-month、year，或者两头的日期“2026-01-01~2026-01-31”（都算，任一头可以不写）。按浏览器的时区算。 */
function timeRange(v: string): [number, number] | null {
  const now = new Date();
  switch (v) {
    case "today": return [dayStart(now), 0];
    case "7d": return [dayStart(now, -6), 0];
    case "30d": return [dayStart(now, -29), 0];
    case "last-month": return [monthStart(now, -1), monthStart(now)];
    case "year": return [Math.floor(new Date(now.getFullYear(), 0, 1).getTime() / 1000), 0];
  }
  const m = /^(\d{4}-\d\d-\d\d)?~(\d{4}-\d\d-\d\d)?$/.exec(v);
  if (!m || v === "~") return null;
  const at = (s: string | undefined, days: number) => { if (!s) return 0; const d = new Date(s + "T00:00:00"); return isNaN(d.getTime()) ? 0 : dayStart(d, days); };
  const r: [number, number] = [at(m[1], 0), at(m[2], 1)];
  return r[0] || r[1] ? r : null;
}

export interface Choice { v: string; label: string }

export const typeChoices = (): Choice[] => [
  { v: "image", label: t("图片") }, { v: "video", label: t("视频") }, { v: "audio", label: t("音频") }, { v: "doc", label: t("文档") },
  { v: "book", label: t("书") }, { v: "archive", label: t("压缩包") }, { v: "other", label: t("其他文件") }, { v: "dir", label: t("文件夹") },
];
export const sizeChoices = (): Choice[] => [
  { v: "-1m", label: t("小于 {n}", { n: "1 MB" }) }, { v: "1m-100m", label: "1 – 100 MB" }, { v: "100m-1g", label: "100 MB – 1 GB" }, { v: "1g-", label: t("大于 {n}", { n: "1 GB" }) },
];
export const timeChoices = (): Choice[] => [
  { v: "today", label: t("今天") }, { v: "7d", label: t("最近 7 天") }, { v: "30d", label: t("最近 30 天") }, { v: "last-month", label: t("上个月") }, { v: "year", label: t("今年") },
];
export const sortChoices = (): Choice[] => [
  { v: "", label: t("相关度") }, { v: "time", label: t("最新的在前") }, { v: "size", label: t("最大的在前") }, { v: "name", label: t("按名字") },
];

const names = (list: Choice[], v: string) => v.split(",").map((x) => list.find((c) => c.v === x)?.label ?? x).join(t("、"));
export const typeLabel = (v: string) => names(typeChoices(), v);
export const sizeLabel = (v: string) => names(sizeChoices(), v);
export const timeLabel = (v: string) => (v.includes("~") ? v.replace("~", " ~ ").trim() : names(timeChoices(), v));
