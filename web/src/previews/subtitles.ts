// 字幕：找同名字幕，并把 srt、ass/ssa、vtt 都转成只含纯文本的 WebVTT（样式和标签一律去掉）。
import type { Item } from "../api";
import { baseOf, extOf, natural } from "./util";

export const subtitleExts = ["srt", "vtt", "ass", "ssa"];

/** 同目录里和视频同名的字幕（a.mp4 → a.srt、a.zh.srt、a.chs.ass…），完全同名的排前面。 */
export function findSubtitles(video: string, siblings: Item[]): Item[] {
  const base = baseOf(video).toLowerCase();
  return siblings
    .filter((it) => !it.is_dir && subtitleExts.includes(extOf(it.name)))
    .filter((it) => {
      const b = baseOf(it.name).toLowerCase();
      return b === base || b.startsWith(base + ".") || b.startsWith(base + "_") || b.startsWith(base + "-") || b.startsWith(base + " ");
    })
    .sort((a, b) => {
      const ea = baseOf(a.name).toLowerCase() === base ? 0 : 1, eb = baseOf(b.name).toLowerCase() === base ? 0 : 1;
      return ea - eb || natural(a.name, b.name);
    });
}

// 去掉标签：<i>、<font …>、{\an8} 之类。
function plain(s: string): string {
  return s.replace(/<[^>]*>/g, "").replace(/\{\\[^}]*\}/g, "").replace(/&nbsp;/g, " ").trim();
}

function pad(n: number, w = 2) { return String(n).padStart(w, "0"); }
function stamp(sec: number): string {
  if (!isFinite(sec) || sec < 0) sec = 0;
  const ms = Math.round(sec * 1000);
  return `${pad(Math.floor(ms / 3600000))}:${pad(Math.floor(ms / 60000) % 60)}:${pad(Math.floor(ms / 1000) % 60)}.${pad(ms % 1000, 3)}`;
}

// 解析 h:mm:ss.cc、hh:mm:ss,mmm、mm:ss.mmm。
function parseTime(s: string): number {
  const m = /(?:(\d+):)?(\d{1,2}):(\d{1,2})(?:[.,](\d{1,3}))?/.exec(s.trim());
  if (!m) return NaN;
  const frac = m[4] ? Number(m[4].padEnd(3, "0")) / 1000 : 0;
  return Number(m[1] ?? 0) * 3600 + Number(m[2]) * 60 + Number(m[3]) + frac;
}

interface Cue { start: number; end: number; text: string }

function toVtt(cues: Cue[]): string {
  const body = cues
    .filter((c) => c.text && c.end > c.start)
    .sort((a, b) => a.start - b.start)
    // 文本里不能出现 "-->"，也不能有空行（空行会结束这条字幕）。
    .map((c) => `${stamp(c.start)} --> ${stamp(c.end)}\n${c.text.replace(/-->/g, "→").split(/\n+/).join("\n")}`)
    .join("\n\n");
  return "WEBVTT\n\n" + body + "\n";
}

/** SRT 或 VTT：按时间轴切块。 */
function parseBlocks(text: string): Cue[] {
  const cues: Cue[] = [];
  for (const block of text.replace(/\r\n?/g, "\n").split(/\n{2,}/)) {
    const lines = block.split("\n");
    const i = lines.findIndex((l) => l.includes("-->"));
    if (i < 0) continue;
    const [a, b] = lines[i].split("-->");
    const start = parseTime(a), end = parseTime(b.trim().split(/\s+/)[0] ?? "");
    if (isNaN(start) || isNaN(end)) continue;
    const t = lines.slice(i + 1).map(plain).filter(Boolean).join("\n");
    cues.push({ start, end, text: t });
  }
  return cues;
}

/** ASS/SSA：按 [Events] 的 Format 行找 Start、End、Text 三列，去掉样式代码。 */
function parseAss(text: string): Cue[] {
  const cues: Cue[] = [];
  let fmt = ["layer", "start", "end", "style", "name", "marginl", "marginr", "marginv", "effect", "text"];
  let inEvents = false;
  for (const raw of text.replace(/\r\n?/g, "\n").split("\n")) {
    const line = raw.trim();
    if (line.startsWith("[")) { inEvents = line.toLowerCase() === "[events]"; continue; }
    if (!inEvents) continue;
    const colon = line.indexOf(":");
    if (colon < 0) continue;
    const kind = line.slice(0, colon).trim().toLowerCase();
    const rest = line.slice(colon + 1);
    if (kind === "format") { fmt = rest.split(",").map((x) => x.trim().toLowerCase()); continue; }
    if (kind !== "dialogue") continue;
    const parts: string[] = [];
    let s = rest;
    for (let i = 0; i < fmt.length - 1; i++) {
      const j = s.indexOf(",");
      if (j < 0) break;
      parts.push(s.slice(0, j));
      s = s.slice(j + 1);
    }
    parts.push(s);
    const get = (k: string) => parts[fmt.indexOf(k)] ?? "";
    const start = parseTime(get("start")), end = parseTime(get("end"));
    if (isNaN(start) || isNaN(end)) continue;
    const t = get("text")
      .replace(/\{[^}]*\}/g, "")
      .replace(/\\[Nn]/g, "\n")
      .replace(/\\h/g, " ")
      .split("\n").map((x) => plain(x)).filter(Boolean).join("\n");
    cues.push({ start, end, text: t });
  }
  return cues;
}

/** 把字幕文本转成纯文本 WebVTT。 */
export function convertSubtitle(text: string, ext: string): string {
  return toVtt(ext === "ass" || ext === "ssa" ? parseAss(text) : parseBlocks(text));
}
