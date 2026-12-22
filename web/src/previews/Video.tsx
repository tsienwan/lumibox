// 视频：artplayer（m3u8 用 hls.js，其他格式交给浏览器原生解码）。
// 同名字幕自动关联并可切换；续播（打开时取进度，播放中每 10 秒和暂停时保存）；上一集/下一集；倍速；画中画；外部播放器。
// 清晰度：网盘转码好的各档（原画之外）可以切换，切换时保持播放位置；多码率的 HLS 可以选“自动”或固定一档。
// 远端内容（文件名、字幕）不进 artplayer 的 HTML 片段：字幕转成纯文本并开启转义，选择列表和菜单都在 React 里渲染。
import { Select } from "../components/Select";
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import Artplayer from "artplayer";
import type HlsType from "hls.js";
import { Captions, CircleAlert, ExternalLink, FastForward, Gauge, Pause, Play, Rewind, SkipBack, SkipForward } from "lucide-react";
import type { VideoQuality } from "../api";
import { currentLang, useT } from "../i18n";
import { Menu, fmtSize, toast } from "../components/ui";
import { videoExts } from "./index";
import VideoStats from "./VideoStats";
import { findSubtitles, convertSubtitle } from "./subtitles";
import type { PreviewProps } from "./types";
import { Taps, zoneOf } from "./taps";
import { absURL, extOf, fetchBytes, decodeText, fmtDur, hasExt, sameKind } from "./util";

const saveEvery = 10_000;
const qualityKey = "lumibox.video-quality";

/** 记住上次选的清晰度（按画面高度，0 表示原画），下次优先用它。 */
function loadPref(): number | null {
  try { const v = localStorage.getItem(qualityKey); return v === null ? null : Number(v); } catch { return null; }
}
function savePref(h: number) { try { localStorage.setItem(qualityKey, String(h)); } catch { /* 忽略 */ } }

interface Level { index: number; height: number; bitrate: number }

/** 播放出错时再请求一次同一个地址（只要 1 个字节），拿到服务器给的原因（例如网盘的播放地址返回了 403）；拿不到时返回空串。 */
async function failReason(u: string, t: (s: string) => string): Promise<string> {
  try {
    const r = await fetch(u, { headers: { Range: "bytes=0-0" }, credentials: "same-origin" });
    if (r.ok) { r.body?.cancel(); return ""; }
    const j = await r.json().catch(() => null);
    return j?.error?.message ? t(j.error.message) : "HTTP " + r.status;
  } catch { return ""; }
}

/** 加载情况：rate 是浏览器每秒收到的字节（只有 HLS 能算出来，原生播放时为 null）；
 * ahead 是当前位置往后已经缓冲好的秒数；ratio 是每秒能缓冲多少秒的视频（大于 1 就不会卡）。 */
interface Net { rate: number | null; ahead: number | null; ratio: number | null; idle: number; est?: boolean; full?: boolean }
/** 速度按最近这么多个采样（每秒一个）算，不会跳得太厉害。 */
const netWindow = 4;
type FragStats = { stats: { loaded: number; aborted?: boolean } };

/** 当前位置所在的那段缓冲往后还有多少秒。 */
function bufferedAhead(v: HTMLVideoElement): number {
  const b = v.buffered, now = v.currentTime;
  for (let i = 0; i < b.length; i++) if (b.start(i) <= now + 0.5 && b.end(i) > now) return b.end(i) - now;
  return 0;
}
/** 从当前位置到结尾是不是都已经缓冲好了（整个视频下载完时浏览器不再取数据，不能当成卡住）。 */
function bufferedToEnd(v: HTMLVideoElement): boolean {
  const d = v.duration, b = v.buffered, now = v.currentTime;
  if (!Number.isFinite(d) || d <= 0) return false;
  for (let i = 0; i < b.length; i++) if (b.start(i) <= now + 0.5 && b.end(i) >= d - 0.5) return true;
  return false;
}
/** 一共缓冲了多少秒（用来算缓冲增长得多快）。 */
function bufferedTotal(v: HTMLVideoElement): number {
  let s = 0;
  for (let i = 0; i < v.buffered.length; i++) s += v.buffered.end(i) - v.buffered.start(i);
  return s;
}

/** 加载超过这么久还没缓冲到任何画面，就提示可能是线路慢。 */
const slowAfter = 25_000;
// 不在控制台打印 artplayer 的版本横幅。
Artplayer.LOG_VERSION = false;

export default function Video({ item, path, url, siblings, urlOf, progress, open, qualities }: PreviewProps) {
  const t = useT();
  const box = useRef<HTMLDivElement>(null);
  const art = useRef<Artplayer | null>(null);
  const hlsRef = useRef<HlsType | null>(null);
  // 网盘转码的各档；source 是当前播放的来源："" 表示原画，否则是转码档的 key。
  const [quals, setQuals] = useState<VideoQuality[]>([]);
  const [source, setSource] = useState("");
  // 当前 HLS 来源里的多个码率；level 为 -1 表示自动。
  const [levels, setLevels] = useState<Level[]>([]);
  const [level, setLevel] = useState(-1);
  // 播放失败的原因；slow 表示等了很久还没开始。都显示在播放器上，不让人对着转圈干等。
  const [fail, setFail] = useState("");
  const [slow, setSlow] = useState(false);
  const slowTimer = useRef(0);
  const watchSlow = (a: Artplayer) => {
    window.clearTimeout(slowTimer.current);
    setSlow(false);
    slowTimer.current = window.setTimeout(() => { if (art.current === a && !(a.video.buffered.length > 0)) setSlow(true); }, slowAfter);
  };
  // 加载速度：hls.js 每个分片的已收字节（包括还在下载的）加起来，每秒采样一次。
  const [net, setNet] = useState<Net | null>(null);
  const [waiting, setWaiting] = useState(true);
  // 是否显示“详细统计信息”面板（右键菜单或设置里打开）。
  const [stats, setStats] = useState(false);
  // 双击手势的提示：画在播放器自己的元素里，全屏时也看得到；n 每次加一，让提示的动画重新开始。
  const [playerEl, setPlayerEl] = useState<HTMLElement | null>(null);
  const [hint, setHint] = useState<{ kind: "back" | "fwd" | "play" | "pause"; secs: number; n: number } | null>(null);
  const hintTimer = useRef<ReturnType<typeof setTimeout>>(undefined);
  const showHint = (h: { kind: "back" | "fwd" | "play" | "pause"; secs: number }) => {
    clearTimeout(hintTimer.current);
    setHint((o) => ({ ...h, n: (o?.n ?? 0) + 1 }));
    hintTimer.current = setTimeout(() => setHint(null), 700);
  };
  useEffect(() => () => clearTimeout(hintTimer.current), []);
  const bytes = useRef({ done: 0, loading: new Set<FragStats>() });
  // 最近一次收到新数据（字节或缓冲增加）的时间；换来源时重新计时。
  const progressAt = useRef(0);
  // 原画是浏览器直接播放的，看不到收到了多少字节：按文件大小和时长算出平均码率，用缓冲增长的速度估算网速。
  const fileSize = useRef(0);
  fileSize.current = source === "" ? item.size : 0;
  const qualitiesRef = useRef(qualities);
  qualitiesRef.current = qualities;
  const subs = useMemo(() => findSubtitles(item.name, siblings), [item.name, siblings]);
  const [sub, setSub] = useState<string>(""); // 当前字幕文件名，空串表示不显示
  const peers = useMemo(() => sameKind(siblings, (it) => hasExt(it, videoExts)), [siblings]);
  const idx = peers.findIndex((p) => p.name === item.name);
  const prev = idx > 0 ? peers[idx - 1] : null;
  const next = idx >= 0 && idx < peers.length - 1 ? peers[idx + 1] : null;
  const nextRef = useRef(next);
  nextRef.current = next;

  // 建播放器：换文件时重建。
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const isHls = extOf(item.name) === "m3u8";
    const theme = getComputedStyle(document.documentElement).getPropertyValue("--primary").trim() || "#4a7cf0";
    setSource(""); setLevels([]); setLevel(-1); setQuals([]); setFail("");
    const a = new Artplayer({
      container: el,
      url,
      ...(isHls ? { type: "m3u8" } : {}),
      theme,
      lang: currentLang() === "zh-CN" ? "zh-cn" : "en",
      autoplay: true,
      playbackRate: true,
      aspectRatio: true,
      setting: true,
      hotkey: true,
      pip: true,
      fullscreen: true,
      fullscreenWeb: true,
      miniProgressBar: true,
      mutex: true,
      playsInline: true,
      autoPlayback: false,
      airplay: true,
      moreVideoAttr: { preload: "metadata" },
      subtitle: { escape: true, style: { fontSize: "22px" } },
      customType: {
        m3u8: (video: HTMLVideoElement, src: string, player: Artplayer) => {
          import("hls.js").then(({ default: Hls }) => {
            if (art.current !== player) return;
            hlsRef.current?.destroy();
            hlsRef.current = null;
            setLevels([]); setLevel(-1);
            if (Hls.isSupported()) {
              const h = new Hls({ enableWorker: true });
              bytes.current = { done: 0, loading: new Set() };
              h.on(Hls.Events.FRAG_LOADING, (_e, d) => { if (hlsRef.current === h) bytes.current.loading.add(d.frag as unknown as FragStats); });
              h.on(Hls.Events.FRAG_LOADED, (_e, d) => {
                const b = bytes.current, fr = d.frag as unknown as FragStats;
                if (hlsRef.current !== h || !b.loading.delete(fr)) return;
                b.done += fr.stats.loaded;
              });
              h.on(Hls.Events.MANIFEST_PARSED, (_e, d) => {
                if (hlsRef.current !== h) return;
                setLevels(d.levels.map((l, index) => ({ index, height: l.height, bitrate: l.bitrate })).filter((l) => l.height > 0 || l.bitrate > 0));
              });
              h.on(Hls.Events.ERROR, (_e, d) => {
                // 分片取不到时 hls.js 会一直重试、不算致命错误，画面就一直转圈；有 HTTP 错误码时也把原因显示出来。
                const code = (d.response as { code?: number } | undefined)?.code ?? 0;
                if (hlsRef.current !== h || (!d.fatal && code < 400)) return;
                // 服务器发现这一档其实是整段视频（不是播放列表）时会转到视频地址，hls.js 解析不了，交给浏览器直接播。
                if (d.details === Hls.ErrorDetails.MANIFEST_PARSING_ERROR) {
                  h.destroy();
                  hlsRef.current = null;
                  video.src = src;
                  video.play().catch(() => { /* 浏览器不让自动播放时等用户点 */ });
                  return;
                }
                const u = d.url || d.frag?.url || d.context?.url || src;
                failReason(u, t).then((m) => {
                  if (hlsRef.current === h) setFail(m || t("播放失败：{err}", { err: d.details }));
                });
              });
              h.loadSource(src);
              h.attachMedia(video);
              hlsRef.current = h;
            } else if (video.canPlayType("application/vnd.apple.mpegurl")) {
              video.src = src; // Safari 原生支持
            } else {
              player.notice.show = t("浏览器不支持 HLS 播放");
            }
          });
        },
      },
    });
    art.current = a;
    watchSlow(a);
    setWaiting(true); setNet(null);

    // 画面上的点击自己处理（见 taps.ts）。artplayer 自带的是单击暂停、双击全屏，而且双击时先触发一次单击；
    // 在捕获阶段截下点在画面上的 click，不让它到达 artplayer 的处理函数，再按原来的意思补发它要的事件。
    // 拖动调进度、长按倍速走的是 touch 事件，不受影响。iPhone 的原生全屏是系统播放器，网页收不到点击。
    const { $player, $video } = a.template;
    setPlayerEl($player);
    const taps = new Taps<MouseEvent>((act, e) => {
      if (art.current !== a) return;
      if (act.kind === "single") {
        a.emit("click", e); // 控件栏：手机上显示或隐藏，桌面上显示
        if (!Artplayer.utils.isMobile) a.toggle();
        return;
      }
      if (act.kind === "toggle") {
        a.toggle();
        showHint({ kind: a.video.paused ? "pause" : "play", secs: 0 });
        return;
      }
      const d = a.duration;
      const to = Math.max(0, a.currentTime + act.delta);
      a.seek = isFinite(d) && d > 0 ? Math.min(to, Math.max(0, d - 0.5)) : to;
      showHint({ kind: act.zone, secs: act.total });
    });
    const onTap = (e: MouseEvent) => {
      if (e.target !== $video) return;
      e.stopPropagation();
      a.emit("document:click", e); // artplayer 靠它知道播放器有焦点（快捷键要用）
      if (a.isLock) { a.emit("click", e); return; }
      const r = $video.getBoundingClientRect();
      taps.tap(zoneOf(e.clientX - r.left, r.width), e);
    };
    $player.addEventListener("click", onTap, true);
    a.on("video:canplay", () => { window.clearTimeout(slowTimer.current); setSlow(false); });
    a.on("video:waiting", () => setWaiting(true));
    a.on("video:playing", () => setWaiting(false));
    a.on("video:canplay", () => { if (!a.video.paused || a.video.readyState >= 3) setWaiting(false); });
    // 每秒采样一次加载情况。
    const samples: { at: number; bytes: number | null; buf: number }[] = [];
    progressAt.current = performance.now();
    const sampler = setInterval(() => {
      if (art.current !== a) return;
      const v = a.video;
      let got: number | null = null;
      if (hlsRef.current) {
        const b = bytes.current;
        got = b.done;
        for (const fr of b.loading) {
          if (fr.stats.aborted) { b.loading.delete(fr); b.done += fr.stats.loaded; got += fr.stats.loaded; } else got += fr.stats.loaded;
        }
      }
      const now = performance.now(), prev = samples[samples.length - 1];
      const cur = { at: now, bytes: got, buf: bufferedTotal(v) };
      if (prev && ((cur.bytes ?? 0) > (prev.bytes ?? 0) || cur.buf > prev.buf + 0.01)) progressAt.current = now;
      const idle = (now - progressAt.current) / 1000;
      samples.push(cur);
      if (samples.length > netWindow + 1) samples.shift();
      const first = samples[0], last = samples[samples.length - 1];
      const dt = (last.at - first.at) / 1000;
      // 有的浏览器（例如 iOS 的 Safari）明明在播，报告的缓冲却是空的：这时不显示缓冲，免得显示“缓冲 0 秒”误导人。
      const ahead = bufferedAhead(v);
      const unknown = ahead === 0 && v.buffered.length === 0 && v.readyState >= 3;
      if (dt <= 0 || unknown) { setNet({ rate: got === null ? null : 0, ahead: unknown ? null : ahead, ratio: null, idle: unknown ? 0 : idle }); return; }
      let rate = got !== null && first.bytes !== null ? Math.max(0, (last.bytes! - first.bytes) / dt) : null;
      const ratio = Math.max(0, (last.buf - first.buf) / dt);
      let est = false;
      // 缓冲没在增长时（缓冲够了浏览器会暂停下载）不估算，免得显示 0。
      if (rate === null && ratio > 0 && fileSize.current > 0 && Number.isFinite(v.duration) && v.duration > 0) {
        rate = ratio * fileSize.current / v.duration;
        est = true;
      }
      if (bufferedToEnd(v)) { setNet({ rate: null, ahead: Math.max(0, v.duration - v.currentTime), ratio: null, idle: 0, full: true }); return; }
      setNet({ rate, ahead, ratio, idle, est });
    }, 1000);
    a.on("video:error", () => {
      if (hlsRef.current || art.current !== a) return; // HLS 的错误由上面的 hls.js 报
      const src = a.url;
      failReason(src, t).then((m) => {
        if (art.current === a && a.url === src) setFail(m || t("浏览器没法播放这个视频，可能是编码不受支持（例如 HEVC/H.265），可以换个清晰度或用外部播放器"));
      });
    });
    // 右键菜单里的“版本”项是带当前页面地址的外链，去掉，免得把路径带到第三方网站。
    try { a.contextmenu.remove("version"); } catch { /* 没有这一项 */ }
    // 播放器自带的“统计信息”只有版本号和地址这几项，和下面的“详细统计信息”重复，去掉。
    try { a.contextmenu.remove("info"); } catch { /* 没有这一项 */ }
    a.contextmenu.add({ name: "stats", html: t("详细统计信息"), click: (cm) => { setStats(true); cm.show = false; } });
    a.setting.add({ name: "stats", html: t("详细统计信息"), onClick: () => { setStats(true); a.setting.show = false; return t("详细统计信息"); } });
    // 设置面板关上时退回第一层，下次打开不会停在上次的子菜单（如“播放速度”）里。
    a.on("setting", (shown: boolean) => {
      if (shown) return;
      const s = a.setting as unknown as { render?: (o: unknown) => void; option: unknown };
      try { s.render?.(s.option); } catch { /* 面板还没生成 */ }
    });

    // 续播：拿到时长后再跳，离片尾太近就从头开始。
    let lastSaved = -1;
    const save = () => {
      const s = a.currentTime;
      if (!isFinite(s) || s <= 0 || Math.abs(s - lastSaved) < 1) return;
      lastSaved = s;
      const d = a.duration;
      // 看完了就把进度清零，下次从头开始。
      const known = isFinite(d) && d > 0;
      progress.set(path, known && d - s < 15 ? 0 : s, known ? d : 0);
    };
    a.on("ready", () => {
      progress.get(path).then((s) => {
        if (art.current !== a || !s || s < 5) return;
        const d = a.duration;
        if (isFinite(d) && d > 0 && s > d - 15) return;
        a.seek = s;
        a.notice.show = t("从 {time} 继续播放", { time: fmtDur(s) });
      }).catch(() => { /* 取不到进度就从头放 */ });
    });
    const timer = setInterval(() => { if (a.playing) save(); }, saveEvery);
    a.on("video:pause", save);
    a.on("video:ended", () => {
      save();
      const n = nextRef.current;
      if (n) open(n.name);
    });

    // 网盘转码的清晰度：有的话列出来；上次选过某个高度就直接切过去。
    let alive = true;
    qualitiesRef.current?.().then((list) => {
      if (!alive || art.current !== a || !list.length) return;
      setQuals(list);
      const pref = loadPref();
      const hit = pref ? list.find((q) => q.height === pref) : undefined;
      if (!hit) return;
      if (a.isReady) switchTo(a, hit);
      else a.once("ready", () => { if (art.current === a) switchTo(a, hit); });
    });

    return () => {
      alive = false;
      clearInterval(timer);
      clearInterval(sampler);
      window.clearTimeout(slowTimer.current);
      save();
      taps.dispose();
      $player.removeEventListener("click", onTap, true);
      setPlayerEl(null); setHint(null);
      hlsRef.current?.destroy();
      hlsRef.current = null;
      art.current = null;
      a.destroy(false);
    };
    // progress、open 由上层提供，变化不重建播放器。
  }, [url, path, item.name]);

  /** 换一个播放来源（原画或某档转码），保持播放位置和播放状态。 */
  const switchTo = (a: Artplayer, q: VideoQuality | null) => {
    const hls = q ? q.hls : extOf(item.name) === "m3u8";
    hlsRef.current?.destroy();
    hlsRef.current = null;
    setLevels([]); setLevel(-1);
    setSource(q ? q.key : "");
    setFail("");
    setWaiting(true);
    progressAt.current = performance.now();
    watchSlow(a);
    // artplayer 按 option.type 选解码方式；原画按扩展名判断。
    a.option.type = hls ? "m3u8" : "";
    a.switchQuality(q ? q.url : url).then(() => {
      a.notice.show = q ? t("已切换到 {q}", { q: q.label }) : t("已切换到原画");
    }).catch(() => { a.notice.show = t("这个清晰度播放失败"); });
  };
  const pickSource = (key: string) => {
    const a = art.current;
    if (!a) return;
    const q = quals.find((x) => x.key === key) ?? null;
    savePref(q ? q.height : 0);
    switchTo(a, q);
  };
  const pickLevel = (i: number) => {
    const h = hlsRef.current;
    if (!h) return;
    setLevel(i);
    h.currentLevel = i; // -1 是自动
  };
  const levelName = (l: Level) => (l.height ? l.height + "P" : Math.round(l.bitrate / 1000) + " kbps");

  // 字幕：默认选第一个同名字幕。
  useEffect(() => { setSub(subs[0]?.name ?? ""); }, [subs]);
  useEffect(() => {
    const a = art.current;
    if (!a) return;
    if (!sub) { a.subtitle.show = false; return; }
    const ac = new AbortController();
    const subURL = urlOf(sub);
    // 先自己取一次：识别编码、转成纯文本 VTT；再交给 artplayer（它会用同一地址取，返回值由 onVttLoad 换成转好的内容）。
    fetchBytes(subURL, ac.signal).then((buf) => {
      const { text, encoding } = decodeText(buf);
      const vtt = convertSubtitle(text, extOf(sub));
      if (ac.signal.aborted || art.current !== a) return;
      return a.subtitle.switch(subURL, { type: "vtt", encoding, escape: true, onVttLoad: () => vtt }).then(() => { a.subtitle.show = true; });
    }).catch(() => { if (!ac.signal.aborted) toast(t("字幕加载失败"), "err"); });
    return () => ac.abort();
  }, [sub, urlOf, url, t]);

  // 加载情况的文字：HLS 有下载速度；浏览器直接播的只能看出缓冲了多少、缓冲得多快。
  const netParts: string[] = [];
  // 一直没收到数据时不显示一串 0（像是假的），而是说清楚已经等了多久。
  const starved = !!net && !fail && !net.full && net.idle >= 3 && (net.ahead ?? 0) < 1;
  if (starved) netParts.push(t("{s} 秒没有收到数据", { s: String(Math.floor(net!.idle)) }));
  else if (net && !fail) {
    if (net.full) netParts.push(t("已全部下载"));
    else if (net.rate !== null) netParts.push((net.est ? "↓ ≈" : "↓ ") + fmtSize(net.rate) + "/s");
    if (net.ahead !== null) netParts.push(t("缓冲 {s} 秒", { s: String(Math.floor(net.ahead)) }));
    // 缓冲够多时浏览器会暂停下载，这时的加载倍数是 0，没有意义，只在缓冲不多时显示。
    if ((net.rate === null || net.est) && net.ratio !== null && net.ahead !== null && net.ahead < 10) netParts.push(t("加载 {x}×", { x: net.ratio.toFixed(1) }));
  }
  const netTip = t("下载速度是浏览器从服务器收到数据的速度；缓冲是已经下载好、还没播放的时长；加载 2× 表示每秒能缓冲 2 秒的视频，大于 1× 就不会卡。带 ≈ 的下载速度是按视频的平均码率估算的。");

  const abs = absURL(url);
  const players: { name: string; href: string }[] = [
    { name: "PotPlayer", href: "potplayer://" + abs },
    { name: "VLC", href: "vlc://" + abs },
    { name: "IINA", href: "iina://weblink?url=" + encodeURIComponent(abs) },
    { name: "Infuse", href: "infuse://x-callback-url/play?url=" + encodeURIComponent(abs) },
  ];

  return (
    <div className="pv-video">
      <div className="pv-video-stage">
        <div className="pv-video-box" ref={box} />
        {playerEl && hint && createPortal(
          <div key={hint.n} className={"pv-tap-hint " + hint.kind} aria-hidden="true">
            {hint.kind === "back" ? <Rewind /> : hint.kind === "fwd" ? <FastForward /> : hint.kind === "play" ? <Play /> : <Pause />}
            {hint.secs > 0 && <span>{t("{s} 秒", { s: String(hint.secs) })}</span>}
          </div>, playerEl)}
        {stats && (
          <VideoStats video={art.current?.video ?? null} hls={hlsRef.current} name={item.name} size={source === "" ? item.size : 0}
            source={(source === "" ? t("原画") : quals.find((q) => q.key === source)?.label ?? source) + (levels.length > 1 ? " · " + (level < 0 ? t("自动") : levelName(levels.find((l) => l.index === level) ?? levels[0])) : "")}
            net={net} onClose={() => setStats(false)} />
        )}
        {waiting && !fail && netParts.length > 0 && (
          <div className="pv-video-net" role="status" title={netTip}>{starved ? t("正在等服务器从网盘取数据") : t("正在加载")} · {netParts.join(" · ")}</div>
        )}
        {(fail || slow) && (
          <div className={"pv-video-msg" + (fail ? " err" : "")} role={fail ? "alert" : "status"}>
            <CircleAlert aria-hidden="true" />
            <span>{fail || (quals.length
              ? t("视频加载很慢：数据要从网盘经过服务器中转，原画码率高时会很慢。可以在右下角换个低一点的清晰度，或者用外部播放器。")
              : t("视频加载很慢：数据要从网盘经过服务器中转，码率高时会很慢。可以试试用外部播放器。"))}</span>
            {!fail && <button className="btn sm ghost" onClick={() => setSlow(false)}>{t("知道了")}</button>}
          </div>
        )}
      </div>
      {/* 控件的位置不随状态文字和清晰度列表变化：状态文字占剩下的宽度、靠右、太长就截断；
          下拉框宽度固定；窄屏上排成固定的格子，后出现的控件只填进自己的格子。 */}
      <div className="pv-bar pv-vbar">
        <div className="pv-vbar-nav">
          <button className="btn sm ghost" disabled={!prev} onClick={() => prev && open(prev.name)} title={prev?.name}><SkipBack />{t("上一集")}</button>
          <button className="btn sm ghost" disabled={!next} onClick={() => next && open(next.name)} title={next?.name}><SkipForward />{t("下一集")}</button>
          <span className="pv-net muted" title={netParts.length ? netTip : undefined}>{net ? netParts.join(" · ") : ""}</span>
        </div>
        <div className={"pv-vbar-ctl" + (quals.length > 0 || levels.length > 1 ? " has-q" : "")}>
          {quals.length > 0 && (
            <label className="row pv-bar-item pv-vq">
              <Gauge className="muted pv-ic" aria-hidden="true" />
              <span className="sr-only">{t("清晰度")}</span>
              <Select className="select pv-mini" value={source} onChange={(e) => pickSource(e.target.value)} aria-label={t("清晰度")} title={t("清晰度")}>
                <option value="">{t("原画")}</option>
                {quals.map((q) => <option key={q.key} value={q.key}>{q.label}</option>)}
              </Select>
            </label>
          )}
          {levels.length > 1 && (
            <label className="row pv-bar-item pv-vl">
              {quals.length === 0 && <Gauge className="muted pv-ic" aria-hidden="true" />}
              <span className="sr-only">{quals.length ? t("码率") : t("清晰度")}</span>
              <Select className="select pv-mini" value={level} onChange={(e) => pickLevel(Number(e.target.value))} aria-label={quals.length ? t("码率") : t("清晰度")}>
                <option value={-1}>{t("自动")}</option>
                {[...levels].sort((x, y) => y.height - x.height || y.bitrate - x.bitrate).map((l) => <option key={l.index} value={l.index}>{levelName(l)}</option>)}
              </Select>
            </label>
          )}
          <label className="row pv-bar-item pv-vs">
            <Captions className="muted pv-ic" aria-hidden="true" />
            <span className="sr-only">{t("字幕")}</span>
            <Select className="select pv-mini pv-wide" value={sub} onChange={(e) => setSub(e.target.value)} aria-label={t("字幕")}>
              <option value="">{subs.length ? t("不显示字幕") : t("没有找到字幕")}</option>
              {subs.map((s) => <option key={s.name} value={s.name}>{s.name}</option>)}
            </Select>
          </label>
          <Menu className="pv-vx" align="right up" button={(_, toggle) => <button className="btn sm" onClick={toggle}><ExternalLink />{t("外部播放器")}</button>}>
            {(close) => <>
              <div className="menu-label">{t("用本机的播放器打开")}</div>
              {players.map((p) => <a key={p.name} className="menu-item" href={p.href} onClick={close} rel="noreferrer">{p.name}</a>)}
            </>}
          </Menu>
        </div>
      </div>
    </div>
  );
}
