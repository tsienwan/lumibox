// 代码高亮：highlight.js 的 core 加按需加载的语言。结果从它的记号树直接生成 React 元素，不经过 HTML 字符串。
import type { ReactNode } from "react";
import type { HLJSApi } from "highlight.js";
import { extOf } from "./util";

type LangModule = { default: (hljs: HLJSApi) => unknown };
const loaders: Record<string, () => Promise<LangModule>> = {
  bash: () => import("highlight.js/lib/languages/bash"),
  c: () => import("highlight.js/lib/languages/c"),
  clojure: () => import("highlight.js/lib/languages/clojure"),
  cmake: () => import("highlight.js/lib/languages/cmake"),
  cpp: () => import("highlight.js/lib/languages/cpp"),
  csharp: () => import("highlight.js/lib/languages/csharp"),
  css: () => import("highlight.js/lib/languages/css"),
  dart: () => import("highlight.js/lib/languages/dart"),
  diff: () => import("highlight.js/lib/languages/diff"),
  dockerfile: () => import("highlight.js/lib/languages/dockerfile"),
  dos: () => import("highlight.js/lib/languages/dos"),
  elixir: () => import("highlight.js/lib/languages/elixir"),
  erlang: () => import("highlight.js/lib/languages/erlang"),
  fsharp: () => import("highlight.js/lib/languages/fsharp"),
  go: () => import("highlight.js/lib/languages/go"),
  graphql: () => import("highlight.js/lib/languages/graphql"),
  groovy: () => import("highlight.js/lib/languages/groovy"),
  haskell: () => import("highlight.js/lib/languages/haskell"),
  ini: () => import("highlight.js/lib/languages/ini"),
  java: () => import("highlight.js/lib/languages/java"),
  javascript: () => import("highlight.js/lib/languages/javascript"),
  json: () => import("highlight.js/lib/languages/json"),
  kotlin: () => import("highlight.js/lib/languages/kotlin"),
  latex: () => import("highlight.js/lib/languages/latex"),
  less: () => import("highlight.js/lib/languages/less"),
  lua: () => import("highlight.js/lib/languages/lua"),
  makefile: () => import("highlight.js/lib/languages/makefile"),
  markdown: () => import("highlight.js/lib/languages/markdown"),
  nginx: () => import("highlight.js/lib/languages/nginx"),
  objectivec: () => import("highlight.js/lib/languages/objectivec"),
  perl: () => import("highlight.js/lib/languages/perl"),
  php: () => import("highlight.js/lib/languages/php"),
  plaintext: () => import("highlight.js/lib/languages/plaintext"),
  powershell: () => import("highlight.js/lib/languages/powershell"),
  properties: () => import("highlight.js/lib/languages/properties"),
  protobuf: () => import("highlight.js/lib/languages/protobuf"),
  python: () => import("highlight.js/lib/languages/python"),
  r: () => import("highlight.js/lib/languages/r"),
  ruby: () => import("highlight.js/lib/languages/ruby"),
  rust: () => import("highlight.js/lib/languages/rust"),
  scala: () => import("highlight.js/lib/languages/scala"),
  scss: () => import("highlight.js/lib/languages/scss"),
  sql: () => import("highlight.js/lib/languages/sql"),
  swift: () => import("highlight.js/lib/languages/swift"),
  typescript: () => import("highlight.js/lib/languages/typescript"),
  vbnet: () => import("highlight.js/lib/languages/vbnet"),
  xml: () => import("highlight.js/lib/languages/xml"),
  yaml: () => import("highlight.js/lib/languages/yaml"),
};

const byExt: Record<string, string> = {
  js: "javascript", mjs: "javascript", cjs: "javascript", jsx: "javascript",
  ts: "typescript", mts: "typescript", cts: "typescript", tsx: "typescript",
  json: "json", jsonc: "json", json5: "json",
  go: "go", py: "python", rb: "ruby", rs: "rust", java: "java", kt: "kotlin", kts: "kotlin", scala: "scala", groovy: "groovy", gradle: "groovy",
  c: "c", h: "c", cc: "cpp", cpp: "cpp", cxx: "cpp", hpp: "cpp", hh: "cpp", cs: "csharp", m: "objectivec", mm: "objectivec", swift: "swift",
  php: "php", pl: "perl", pm: "perl", lua: "lua", r: "r", dart: "dart",
  sh: "bash", bash: "bash", zsh: "bash", fish: "bash", ps1: "powershell", psm1: "powershell", bat: "dos", cmd: "dos",
  sql: "sql", graphql: "graphql", gql: "graphql", proto: "protobuf",
  yaml: "yaml", yml: "yaml", toml: "ini", ini: "ini", conf: "ini", cfg: "ini", properties: "properties", env: "bash",
  xml: "xml", html: "xml", htm: "xml", xhtml: "xml", svg: "xml", vue: "xml", svelte: "xml",
  css: "css", scss: "scss", sass: "scss", less: "less",
  md: "markdown", markdown: "markdown", mdown: "markdown", mkd: "markdown",
  dockerfile: "dockerfile", makefile: "makefile", mk: "makefile", cmake: "cmake", nginx: "nginx",
  diff: "diff", patch: "diff", tex: "latex", hs: "haskell", ex: "elixir", exs: "elixir", erl: "erlang", clj: "clojure", fs: "fsharp", vb: "vbnet",
};
const byName: Record<string, string> = { dockerfile: "dockerfile", makefile: "makefile", "cmakelists.txt": "cmake", gemfile: "ruby", vagrantfile: "ruby", jenkinsfile: "groovy" };

/** 按文件名猜语言，猜不到返回 null。 */
export function langOfFile(name: string): string | null {
  const n = name.toLowerCase();
  return byName[n] ?? byExt[extOf(n)] ?? null;
}

/** Markdown 代码块的语言名（如 js、golang）换成 highlight.js 的名字。 */
export function langOfFence(name: string): string | null {
  const n = name.toLowerCase();
  if (loaders[n]) return n;
  const alias: Record<string, string> = { golang: "go", shell: "bash", console: "bash", zsh: "bash", py: "python", rs: "rust", "c++": "cpp", "c#": "csharp", html: "xml", vue: "xml", yml: "yaml", toml: "ini", kt: "kotlin", text: "plaintext", txt: "plaintext" };
  return alias[n] ?? byExt[n] ?? null;
}

let core: Promise<HLJSApi> | null = null;
const loaded = new Map<string, Promise<void>>();

async function ensure(lang: string): Promise<HLJSApi | null> {
  const load = loaders[lang];
  if (!load) return null;
  core ??= import("highlight.js/lib/core").then((m) => m.default);
  const hljs = await core;
  let p = loaded.get(lang);
  if (!p) {
    p = load().then((m) => { hljs.registerLanguage(lang, m.default as Parameters<HLJSApi["registerLanguage"]>[1]); });
    loaded.set(lang, p);
  }
  await p;
  // 有的语言（如 html 里的 css、js）引用别的语言，缺了也能高亮主体。
  return hljs;
}

interface TreeNode { scope?: string; kind?: string; children: (string | TreeNode)[] }

function classOf(scope: string): string {
  if (scope.startsWith("language:")) return "language-" + scope.slice(9);
  return scope.split(".").map((x, i) => (i === 0 ? "hljs-" + x : x + "_".repeat(i))).join(" ");
}

function render(node: TreeNode, key: number): ReactNode {
  const kids = node.children.map((c, i) => (typeof c === "string" ? c : render(c, i)));
  const scope = node.scope ?? node.kind;
  return scope ? <span key={key} className={classOf(scope)}>{kids}</span> : kids;
}

/** 高亮一段代码，返回 React 元素；语言不认识或出错时返回 null（调用方显示纯文本）。 */
export async function highlight(code: string, lang: string | null): Promise<ReactNode | null> {
  if (!lang) return null;
  try {
    const hljs = await ensure(lang);
    if (!hljs || !hljs.getLanguage(lang)) return null;
    const res = hljs.highlight(code, { language: lang, ignoreIllegals: true });
    const root = (res._emitter as unknown as { rootNode?: TreeNode }).rootNode;
    if (!root) return null;
    return render(root, 0);
  } catch {
    return null;
  }
}
