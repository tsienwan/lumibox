// 多语言：原文即键。代码里用 t 包住中文原文，英文词典在 locales/en.ts。
// 服务端只输出中文，错误信息等在显示时同样用 t() 翻译；带 {名字} 的是模板。
import { useSyncExternalStore } from "react";

export type Lang = "zh-CN" | "en";
export type LangMode = Lang | "system";

export const languages: { code: Lang; label: string }[] = [
  { code: "zh-CN", label: "简体中文" },
  { code: "en", label: "English" },
];

const key = "lumibox.lang";
const listeners = new Set<() => void>();
let dict: Record<string, string> = {};
let mode: LangMode = readMode();
let lang: Lang = resolve(mode);

function readMode(): LangMode {
  try {
    const v = localStorage.getItem(key);
    if (v === "system" || languages.some((l) => l.code === v)) return v as LangMode;
  } catch { /* 忽略 */ }
  return "system";
}

function resolve(m: LangMode): Lang {
  if (m !== "system") return m;
  return navigator.language.toLowerCase().startsWith("zh") ? "zh-CN" : "en";
}

async function load(l: Lang) {
  dict = l === "en" ? (await import("./locales/en")).default : {};
  document.documentElement.lang = l;
}

/** 启动时先把词典下载好再渲染（中文不用下载）。 */
export async function initI18n() {
  await load(lang);
}

export async function setLang(m: LangMode) {
  mode = m;
  try { localStorage.setItem(key, m); } catch { /* 忽略 */ }
  lang = resolve(m);
  await load(lang);
  listeners.forEach((f) => f());
}

export function langMode(): LangMode { return mode; }
export function currentLang(): Lang { return lang; }

/** 翻译。vars 里的值替换 {名字}。 */
export function t(text: string, vars?: Record<string, string | number>): string {
  let s = dict[text] ?? text;
  if (s === text && lang !== "zh-CN") s = translateTemplate(text) ?? text;
  if (vars) for (const [k, v] of Object.entries(vars)) s = s.split("{" + k + "}").join(String(v));
  return s;
}

// 服务端发来的已经填好值的句子（例如“请填写“目录””），按词典里的模板反查翻译。
let templates: { re: RegExp; names: string[]; out: string }[] | null = null;
function translateTemplate(text: string): string | undefined {
  if (!templates) {
    templates = [];
    // 写死的字多的先试：“{action}：{name}”这样宽的要是先试，带冒号的错误信息都会被它配走，冒号前面那句就翻译不出来。
    const fixed = (src: string) => src.replace(/\{\w+\}/g, "").length;
    for (const [src, out] of Object.entries(dict).sort(([x], [y]) => fixed(y) - fixed(x))) {
      if (!src.includes("{")) continue;
      const names: string[] = [];
      const pattern = src.replace(/[.*+?^$()|[\]\\]/g, "\\$&").replace(/\{(\w+)\}/g, (_, n) => { names.push(n); return "(.+?)"; });
      templates.push({ re: new RegExp("^" + pattern + "$"), names, out });
    }
  }
  for (const tp of templates) {
    const m = tp.re.exec(text);
    if (!m) continue;
    let s = tp.out;
    // 填进去的值本身也可能是要翻译的句子或模板（例如“读取发布信息失败：服务器返回 403”），一层层往下翻；
    // 值总比整句短，所以一定会停。{file} 是用户自己的文件名、目录名，照原样，不然叫“照片”的目录会被翻译掉。
    tp.names.forEach((n, i) => { const v = m[i + 1]; s = s.split("{" + n + "}").join(n === "file" ? v : dict[v] ?? (v.length < text.length ? translateTemplate(v) : undefined) ?? v); });
    return s;
  }
  return undefined;
}

/** 组件里用：语言切换时重新渲染。 */
export function useT() {
  useSyncExternalStore((f) => { listeners.add(f); return () => listeners.delete(f); }, () => lang);
  return t;
}

// 切换语言后清掉模板缓存。
listeners.add(() => { templates = null; });
