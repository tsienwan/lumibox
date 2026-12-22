// 预览器注册表。每个预览器都是动态 import，重依赖（播放器、PDF、Office、编辑器）各自在单独的 chunk 里，不进主包。
// pickPreviewers 按 priority 从大到小排，最后总有“下载”兜底。
import { lazy, type ComponentType, type LazyExoticComponent } from "react";
import type { Item } from "../api";
import { t } from "../i18n";
import type { PreviewProps, Previewer } from "./types";
import { extOf, hasExt } from "./util";

export type { PreviewProps, Previewer } from "./types";

export const videoExts = ["mp4", "m4v", "webm", "mov", "mkv", "ogv", "m3u8", "ts", "m2ts", "avi", "flv", "wmv", "rmvb", "3gp"] as const;
export const audioExts = ["mp3", "flac", "wav", "aac", "m4a", "ogg", "oga", "opus", "weba"] as const;
export const imageExts = ["jpg", "jpeg", "png", "gif", "webp", "bmp", "svg", "avif", "ico", "heic", "heif"] as const;
export const comicExts = ["cbz", "cbr", "cb7", "cbt"] as const;
export const markdownExts = ["md", "markdown", "mdown", "mkd"] as const;
export const officeExts = ["docx", "xlsx", "xls", "csv", "pptx"] as const;
export const htmlExts = ["html", "htm", "xhtml"] as const;
export const textExts = [
  "txt", "text", "log", "md", "markdown", "csv", "tsv", "json", "jsonc", "json5", "yaml", "yml", "toml", "ini", "conf", "cfg", "env", "properties",
  "xml", "html", "htm", "xhtml", "svg", "css", "scss", "sass", "less", "js", "mjs", "cjs", "jsx", "ts", "mts", "cts", "tsx", "vue", "svelte",
  "go", "py", "rb", "rs", "java", "kt", "kts", "scala", "groovy", "gradle", "c", "h", "cc", "cpp", "cxx", "hpp", "hh", "cs", "m", "mm", "swift",
  "php", "pl", "pm", "lua", "r", "dart", "sh", "bash", "zsh", "fish", "ps1", "psm1", "bat", "cmd", "sql", "graphql", "gql", "proto",
  "dockerfile", "makefile", "mk", "cmake", "nginx", "diff", "patch", "srt", "vtt", "ass", "ssa", "lrc", "tex", "bib", "rst", "adoc", "org",
  "gitignore", "gitattributes", "editorconfig", "npmrc", "lock", "sum", "mod", "tf", "hcl", "nix", "zig", "elm", "ex", "exs", "erl", "hs", "clj", "fs", "vb", "asm", "s",
] as const;
const textNames = ["dockerfile", "makefile", "license", "licence", "readme", "changelog", "authors", "contributors", "copying", "notice", "todo", "vagrantfile", "gemfile", "procfile", "jenkinsfile"];

function isText(item: Item): boolean {
  if (item.is_dir) return false;
  const n = item.name.toLowerCase();
  return textExts.includes(extOf(n) as (typeof textExts)[number]) || textNames.includes(n) || (n.startsWith(".") && !n.slice(1).includes("."));
}

export const previewers: Previewer[] = [
  {
    key: "video", get label() { return t("视频播放器"); }, priority: 100,
    match: (it) => hasExt(it, videoExts), load: () => import("./Video"),
  },
  {
    key: "audio", get label() { return t("音频播放器"); }, priority: 100, inArchive: true,
    match: (it) => hasExt(it, audioExts), load: () => import("./Audio"),
  },
  {
    key: "image", get label() { return t("图片查看器"); }, priority: 100, inArchive: true,
    match: (it) => hasExt(it, imageExts), load: () => import("./Image"),
  },
  {
    key: "pdf", get label() { return t("PDF 阅读器"); }, priority: 100, inArchive: true,
    match: (it) => hasExt(it, ["pdf"]), load: () => import("./Pdf"),
  },
  {
    key: "epub", get label() { return t("电子书阅读器"); }, priority: 100, inArchive: true,
    match: (it) => hasExt(it, ["epub"]), load: () => import("./Epub"),
  },
  {
    key: "comic", get label() { return t("漫画阅读器"); }, priority: 100, inArchive: true,
    match: (it) => hasExt(it, comicExts), load: () => import("./Comic"),
  },
  {
    key: "markdown", get label() { return t("Markdown 渲染"); }, priority: 100, inArchive: true,
    match: (it) => hasExt(it, markdownExts), load: () => import("./Markdown"),
  },
  {
    key: "office", get label() { return t("Office 文档"); }, priority: 90, inArchive: true,
    match: (it) => hasExt(it, officeExts), load: () => import("./Office"),
  },
  {
    key: "html", get label() { return t("网页（沙箱）"); }, priority: 90, inArchive: true,
    match: (it) => hasExt(it, htmlExts), load: () => import("./Html"),
  },
  {
    key: "text", get label() { return t("文本和代码"); }, priority: 50, inArchive: true,
    match: isText, load: () => import("./Text"),
  },
  {
    key: "download", get label() { return t("下载"); }, priority: 0, inArchive: true,
    match: () => true, load: () => import("./Download"),
  },
];

/** 适用于这个文件的预览器，优先的在前，最后一个总是“下载”。 */
export function pickPreviewers(item: Item): Previewer[] {
  const list = previewers.filter((p) => p.key !== "download" && !item.is_dir && p.match(item)).sort((a, b) => b.priority - a.priority);
  list.push(previewers.find((p) => p.key === "download")!);
  return list;
}

const lazies = new Map<string, LazyExoticComponent<ComponentType<PreviewProps>>>();
/** 每个预览器只建一次 lazy 组件。 */
export function lazyOf(p: Previewer): LazyExoticComponent<ComponentType<PreviewProps>> {
  let c = lazies.get(p.key);
  if (!c) {
    c = lazy(p.load);
    lazies.set(p.key, c);
  }
  return c;
}
