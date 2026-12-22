// 音乐播放器：整个页面只有一个 audio 元素，放在组件之外，所以关掉预览、换目录、换页面都不会断。
// 界面有两处：音频预览（previews/Audio.tsx）和底部常驻的小播放条（components/MiniPlayer.tsx）。
// 没有小播放条的地方（分享页）离开预览就停；登出、换人登录时也停。
import { useSyncExternalStore } from "react";
import { t } from "./i18n";
import { toast } from "./components/ui";
import { fmtDur } from "./previews/util";
import type { PreviewProps } from "./previews/types";

export interface Track {
  /** 完整路径，同一首歌的标识 */
  path: string;
  name: string; title: string; dir: string; url: string; cover?: string;
  /** 在文件页里能找到（不是压缩包里的），点播放条能回到它 */
  inFiles?: boolean;
  /** 听到哪里了；没有就不记 */
  progress?: PreviewProps["progress"];
}
export type PlayMode = "all" | "one" | "shuffle" | "off";
export const playModes: PlayMode[] = ["all", "one", "shuffle", "off"];

interface State { queue: Track[]; at: number; playing: boolean; failed: boolean; mode: PlayMode; vol: number; muted: boolean }

const store = "lumibox.player";
const kept = (() => { try { return JSON.parse(localStorage.getItem(store) ?? "{}") as Partial<State>; } catch { return {}; } })();
let state: State = { queue: [], at: -1, playing: false, failed: false, mode: playModes.includes(kept.mode!) ? kept.mode! : "all", vol: typeof kept.vol === "number" ? Math.min(1, Math.max(0, kept.vol)) : 1, muted: false };
let clock = { time: 0, dur: 0 };
const subs = new Set<() => void>(), ticks = new Set<() => void>();
const set = (p: Partial<State>) => { state = { ...state, ...p }; subs.forEach((f) => f()); };
const tick = () => { if (!el) return; clock = { time: el.currentTime, dur: isFinite(el.duration) ? el.duration : 0 }; ticks.forEach((f) => f()); };
const keep = () => { try { localStorage.setItem(store, JSON.stringify({ mode: state.mode, vol: state.vol })); } catch { /* 存不下就算了 */ } };

let el: HTMLAudioElement | null = null;
let order: number[] = []; // 随机播放的顺序，放完一轮再重新洗
let fails = 0; // 连着几首放不了
let loaded: Track | undefined; // 元素里现在是哪一首
let saved = -1, savedAt = 0; // 上次记到哪里、什么时候记的
let bars = 0, views = 0; // 播放条、音频预览各有几个开着

export const current = (): Track | undefined => state.queue[state.at];

function audio(): HTMLAudioElement {
  if (el) return el;
  const a = el = new Audio();
  a.preload = "metadata";
  a.volume = state.vol;
  a.addEventListener("play", () => { set({ playing: true, failed: false }); session(); });
  a.addEventListener("pause", () => { set({ playing: false }); savePos(); });
  a.addEventListener("playing", () => { fails = 0; });
  for (const k of ["timeupdate", "durationchange", "loadedmetadata", "seeked"]) a.addEventListener(k, tick);
  for (const k of ["durationchange", "seeked", "ratechange"]) a.addEventListener(k, position);
  a.addEventListener("loadedmetadata", resume);
  a.addEventListener("timeupdate", () => { if (!a.paused && performance.now() - savedAt > 10_000) savePos(); });
  a.addEventListener("ended", () => { if (state.mode === "one") { a.currentTime = 0; void a.play().catch(() => {}); } else step(1, true); });
  a.addEventListener("error", () => {
    if (!a.getAttribute("src")) return;
    // 放久了，地址里的签名会过期；登录着的话不带签名也能取。
    const q = a.src.indexOf("?");
    if (q > 0 && /[?&]s=/.test(a.src)) { const s = a.currentTime; a.src = a.src.slice(0, q); a.currentTime = s; void a.play().catch(() => {}); return; }
    set({ failed: true, playing: false });
    if (views) return; // 预览开着，那里会说明
    if (++fails < Math.min(3, state.queue.length)) step(1, true);
    else { toast(t("放不了：{name}", { name: current()?.name ?? "" }), "err"); stop(); }
  });
  // 放视频时音乐先停下。
  document.addEventListener("play", (e) => { if (e.target instanceof HTMLVideoElement) a.pause(); }, true);
  return a;
}

function load(at: number) {
  const a = audio();
  savePos();
  loaded = state.queue[at]; saved = -1; savedAt = performance.now();
  clock = { time: 0, dur: 0 };
  set({ at, failed: false });
  a.src = state.queue[at].url;
  a.play().catch(() => set({ playing: false })); // 浏览器不让自动放时停在开头，点一下就行
  session();
  ticks.forEach((f) => f());
}

// ---- 续播 ----

/** 这么长的音频（有声书、播客）才记听到哪里了；一首歌从头放。 */
const longAudio = 600;
const isLong = (a: HTMLAudioElement) => isFinite(a.duration) && a.duration >= longAudio;

/** 放的时候每 10 秒记一次，暂停、换一首、停掉时也记。听完了记 0。 */
function savePos() {
  const a = el;
  if (!a || !loaded?.progress || !isLong(a) || a.currentTime < 5 || Math.abs(a.currentTime - saved) < 1) return;
  saved = a.currentTime; savedAt = performance.now();
  loaded.progress.set(loaded.path, a.duration - saved < 15 ? 0 : saved, a.duration);
}

function resume() {
  const a = el!, c = loaded;
  if (!c?.progress || !isLong(a)) return;
  c.progress.get(c.path).then((s) => {
    if (loaded !== c || !s || s < 5 || s > a.duration - 15 || a.currentTime > 5) return;
    a.currentTime = s;
    toast(t("从 {time} 继续播放", { time: fmtDur(s) }));
  }, () => { /* 取不到就从头放 */ });
}

function shuffle(first: number) {
  order = state.queue.map((_, i) => i).filter((i) => i !== first);
  for (let i = order.length - 1; i > 0; i--) { const j = Math.floor(Math.random() * (i + 1)); [order[i], order[j]] = [order[j], order[i]]; }
  order.unshift(first);
}

/** 从 queue 的第 at 首放起；正在放的就是这一首时只换列表，不从头来。 */
export function play(queue: Track[], at: number) {
  const same = current()?.path === queue[at].path && !state.failed;
  set({ queue, at });
  if (state.mode === "shuffle" && (!same || order.length !== queue.length)) shuffle(at);
  if (!same) load(at);
}

/** 上一首（-1）、下一首（1）。auto 是一首放完自动接的：顺序播放到了最后就停。 */
export function step(d: 1 | -1, auto = false) {
  const n = state.queue.length;
  if (!n) return;
  if (state.mode === "shuffle") {
    let k = order.indexOf(state.at) + d;
    if (k >= n) { const was = state.at; shuffle(was); k = n > 1 ? 1 : 0; }
    load(order[(k + n) % n]);
    return;
  }
  const k = state.at + d;
  if ((k < 0 || k >= n) && state.mode === "off") { if (auto) set({ playing: false }); return; }
  load((k + n) % n);
}

export function toggle() { const a = audio(); if (a.paused) void a.play().catch(() => {}); else a.pause(); }
export function seek(s: number) { if (el) { el.currentTime = s; tick(); } }
export function setMode(mode: PlayMode) { if (mode === "shuffle" && state.at >= 0) shuffle(state.at); set({ mode }); keep(); }
export function setVolume(vol: number, muted = false) { set({ vol, muted }); audio().volume = vol; audio().muted = muted; keep(); }

export function stop() {
  savePos();
  loaded = undefined;
  if (el) { el.pause(); el.removeAttribute("src"); el.load(); }
  fails = 0;
  if (state.queue.length) set({ queue: [], at: -1, playing: false, failed: false });
  if ("mediaSession" in navigator) { for (const a of actions) handler(a, null); navigator.mediaSession.metadata = null; }
}

/** 停掉 dir 里面的（加密库锁上了、离开了）。 */
export function stopIn(dir: string) { if (current()?.path.startsWith(dir === "/" ? "/" : dir + "/")) stop(); }

// ---- 锁屏和耳机上的控制（Media Session） ----

const actions: MediaSessionAction[] = ["play", "pause", "previoustrack", "nexttrack", "seekto"];
const handler = (a: MediaSessionAction, h: MediaSessionActionHandler | null) => { try { navigator.mediaSession.setActionHandler(a, h); } catch { /* 浏览器不支持这个动作 */ } };

function session() {
  const c = current();
  if (!("mediaSession" in navigator) || !c) return;
  const abs = (u: string) => new URL(u, location.origin).href;
  navigator.mediaSession.metadata = new MediaMetadata({ title: c.title, album: c.dir.split("/").filter(Boolean).pop() ?? "", artwork: c.cover ? [{ src: abs(c.cover) }] : [] });
  handler("play", () => void el?.play());
  handler("pause", () => el?.pause());
  handler("previoustrack", state.queue.length > 1 ? () => step(-1) : null);
  handler("nexttrack", state.queue.length > 1 ? () => step(1) : null);
  handler("seekto", (d) => { if (d.seekTime != null) seek(d.seekTime); });
}

function position() {
  if (!el || !isFinite(el.duration) || !el.duration || !("mediaSession" in navigator)) return;
  try { navigator.mediaSession.setPositionState({ duration: el.duration, position: Math.min(el.currentTime, el.duration), playbackRate: el.playbackRate }); } catch { /* 不支持就算了 */ }
}

// ---- 给界面用 ----

export function usePlayer(): State { return useSyncExternalStore((f) => { subs.add(f); return () => { subs.delete(f); }; }, () => state); }
export function useClock() { return useSyncExternalStore((f) => { ticks.add(f); return () => { ticks.delete(f); }; }, () => clock); }

/** 播放条或预览打开时登记，返回关闭时要做的。预览关掉后没有播放条接着，或者已经暂停了，就整个停掉。 */
export function attach(kind: "bar" | "view"): () => void {
  if (kind === "bar") bars++; else views++;
  return () => {
    if (kind === "bar") bars--; else views--;
    // 换曲目时预览会重新建一个，等它建好再看
    setTimeout(() => { if (!views && (!bars || !state.playing && kind === "view")) stop(); }, 0);
  };
}
