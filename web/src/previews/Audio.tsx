// 音频：原生 audio 加自己的界面。同目录音频是播放列表；同名 .lrc 歌词滚动高亮；封面取同名图片或 cover/folder/front；
// 接入系统的媒体控制（MediaSession）；上一首/下一首、循环。
import { useEffect, useMemo, useRef, useState } from "react";
import { ListMusic, Music, Pause, Play, Repeat, Repeat1, SkipBack, SkipForward, Volume2, VolumeX } from "lucide-react";
import { useT } from "../i18n";
import { audioExts } from "./index";
import type { PreviewProps } from "./types";
import { absURL, baseOf, decodeText, extOf, fetchBytes, fmtDur, hasExt, sameKind } from "./util";

interface Line { t: number; text: string }

/** 解析 LRC：一行可以有多个时间标签，支持 [offset:毫秒]。 */
function parseLrc(src: string): Line[] {
  let offset = 0;
  const out: Line[] = [];
  for (const raw of src.replace(/\r\n?/g, "\n").split("\n")) {
    const off = /^\[offset:\s*([+-]?\d+)\s*\]/i.exec(raw.trim());
    if (off) { offset = Number(off[1]) / 1000; continue; }
    const stamps: number[] = [];
    let rest = raw.trim();
    for (;;) {
      const m = /^\[(\d+):(\d{1,2})(?:[.:](\d{1,3}))?\]/.exec(rest);
      if (!m) break;
      stamps.push(Number(m[1]) * 60 + Number(m[2]) + (m[3] ? Number(m[3].padEnd(3, "0")) / 1000 : 0));
      rest = rest.slice(m[0].length);
    }
    // 去掉逐字时间标签 <mm:ss.xx>。
    const text = rest.replace(/<\d+:\d+(?:[.:]\d+)?>/g, "").trim();
    for (const s of stamps) out.push({ t: Math.max(0, s - offset), text });
  }
  return out.sort((a, b) => a.t - b.t);
}

const imgExts = ["jpg", "jpeg", "png", "webp"];
const coverNames = ["cover", "folder", "front", "album"];

type RepeatMode = "off" | "all" | "one";

export default function Audio({ item, dir, url, siblings, urlOf, open }: PreviewProps) {
  const t = useT();
  const audio = useRef<HTMLAudioElement>(null);
  const [playing, setPlaying] = useState(false);
  const [time, setTime] = useState(0);
  const [dur, setDur] = useState(0);
  const [vol, setVol] = useState(1);
  const [muted, setMuted] = useState(false);
  const [repeat, setRepeat] = useState<RepeatMode>("all");
  const [lines, setLines] = useState<Line[] | null>(null);
  const [showList, setShowList] = useState(false);
  const [failed, setFailed] = useState(false);

  const peers = useMemo(() => sameKind(siblings, (it) => hasExt(it, audioExts)), [siblings]);
  const idx = peers.findIndex((p) => p.name === item.name);
  const base = baseOf(item.name).toLowerCase();
  const title = baseOf(item.name);
  const album = dir.split("/").filter(Boolean).pop() ?? "";

  const cover = useMemo(() => {
    const imgs = siblings.filter((it) => !it.is_dir && imgExts.includes(extOf(it.name)));
    const same = imgs.find((it) => baseOf(it.name).toLowerCase() === base);
    if (same) return same.name;
    for (const n of coverNames) {
      const hit = imgs.find((it) => baseOf(it.name).toLowerCase() === n && ["jpg", "jpeg", "png"].includes(extOf(it.name)));
      if (hit) return hit.name;
    }
    return null;
  }, [siblings, base]);
  const lrc = useMemo(() => siblings.find((it) => !it.is_dir && extOf(it.name) === "lrc" && baseOf(it.name).toLowerCase() === base)?.name ?? null, [siblings, base]);

  useEffect(() => {
    setLines(null);
    if (!lrc) return;
    const ac = new AbortController();
    fetchBytes(urlOf(lrc), ac.signal).then((b) => setLines(parseLrc(decodeText(b).text)), () => { if (!ac.signal.aborted) setLines([]); });
    return () => ac.abort();
  }, [lrc, urlOf]);

  const step = (d: number) => {
    if (!peers.length || idx < 0) return;
    const n = idx + d;
    if (n < 0 || n >= peers.length) {
      if (repeat === "off") return;
      open(peers[(n + peers.length) % peers.length].name);
    } else open(peers[n].name);
  };
  const stepRef = useRef(step);
  stepRef.current = step;

  // 换曲目：重新开始播放。
  useEffect(() => {
    setTime(0); setDur(0); setFailed(false);
    const a = audio.current;
    if (a) a.play().catch(() => setPlaying(false));
  }, [url]);

  useEffect(() => {
    const a = audio.current;
    if (a) { a.volume = vol; a.muted = muted; }
  }, [vol, muted]);

  // 系统媒体控制。
  useEffect(() => {
    if (!("mediaSession" in navigator)) return;
    const ms = navigator.mediaSession;
    ms.metadata = new MediaMetadata({ title, album, artwork: cover ? [{ src: absURL(urlOf(cover)) }] : [] });
    const set = (a: MediaSessionAction, h: MediaSessionActionHandler | null) => { try { ms.setActionHandler(a, h); } catch { /* 浏览器不支持这个动作 */ } };
    set("play", () => void audio.current?.play());
    set("pause", () => audio.current?.pause());
    set("previoustrack", () => stepRef.current(-1));
    set("nexttrack", () => stepRef.current(1));
    set("seekto", (d) => { if (audio.current && d.seekTime != null) audio.current.currentTime = d.seekTime; });
    return () => {
      for (const a of ["play", "pause", "previoustrack", "nexttrack", "seekto"] as MediaSessionAction[]) set(a, null);
      ms.metadata = null;
    };
  }, [title, album, cover, urlOf]);

  const active = useMemo(() => {
    if (!lines?.length) return -1;
    let lo = 0, hi = lines.length - 1, ans = -1;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (lines[mid].t <= time + 0.15) { ans = mid; lo = mid + 1; } else hi = mid - 1;
    }
    return ans;
  }, [lines, time]);

  // 当前歌词滚到中间（只滚歌词框，不滚页面）。
  const lyricBox = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const box = lyricBox.current;
    const el = box?.querySelector<HTMLElement>(`[data-i="${active}"]`);
    if (!box || !el) return;
    box.scrollTo({ top: el.offsetTop - box.clientHeight / 2 + el.clientHeight / 2, behavior: "smooth" });
  }, [active]);

  const toggle = () => {
    const a = audio.current;
    if (!a) return;
    if (a.paused) void a.play(); else a.pause();
  };
  const seek = (s: number) => { if (audio.current) audio.current.currentTime = s; };

  // 空格播放/暂停。
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null;
      if (e.defaultPrevented || (el && (/^(INPUT|TEXTAREA|SELECT|BUTTON|A)$/.test(el.tagName) || el.isContentEditable))) return;
      if (e.key === " ") { e.preventDefault(); toggle(); }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  const RepeatIcon = repeat === "one" ? Repeat1 : Repeat;
  const repeatLabel = repeat === "off" ? t("不循环") : repeat === "all" ? t("列表循环") : t("单曲循环");

  return (
    <div className="pv-audio">
      <audio ref={audio} src={url} preload="metadata" autoPlay loop={repeat === "one"}
        onPlay={() => setPlaying(true)} onPause={() => setPlaying(false)}
        onTimeUpdate={(e) => setTime(e.currentTarget.currentTime)}
        onLoadedMetadata={(e) => setDur(e.currentTarget.duration)}
        onDurationChange={(e) => setDur(e.currentTarget.duration)}
        onError={() => setFailed(true)}
        onEnded={() => step(1)} />
      <div className="pv-audio-main">
        <div className="pv-cover glass">
          {cover ? <img src={urlOf(cover)} alt="" draggable={false} /> : <Music aria-hidden="true" />}
        </div>
        <div className="pv-audio-side">
          <div className="pv-audio-title">
            <b>{title}</b>
            {album && <span className="muted">{album}</span>}
          </div>
          {failed && <div className="note crit">{t("浏览器无法播放这个音频，可以下载后用本机的播放器打开。")}</div>}
          {showList ? (
            <div className="pv-playlist" role="listbox" aria-label={t("播放列表")}>
              {peers.map((p, i) => (
                <button key={p.name} role="option" aria-selected={i === idx} className={"pv-track" + (i === idx ? " on" : "")} onClick={() => open(p.name)}>
                  <span className="num muted">{i + 1}</span><span className="ellipsis">{baseOf(p.name)}</span>
                </button>
              ))}
            </div>
          ) : (
            <div className="pv-lyrics" ref={lyricBox} aria-live="off">
              {lines === null && lrc ? <p className="muted">{t("正在加载歌词…")}</p> : null}
              {lines !== null && lines.length === 0 ? <p className="muted">{t("歌词读取失败")}</p> : null}
              {!lrc && <p className="muted">{t("没有歌词")}</p>}
              {lines?.map((l, i) => (
                <p key={i} data-i={i} className={i === active ? "on" : ""} onClick={() => seek(l.t)}>{l.text || "♪"}</p>
              ))}
            </div>
          )}
        </div>
      </div>
      <div className="pv-audio-bar glass">
        <div className="pv-seek">
          <span className="num muted">{fmtDur(time)}</span>
          <input type="range" className="pv-range" min={0} max={dur || 0} step={0.1} value={Math.min(time, dur || 0)} onChange={(e) => seek(Number(e.target.value))} aria-label={t("播放进度")} />
          <span className="num muted">{fmtDur(dur)}</span>
        </div>
        <div className="pv-audio-ctl">
          <button className={"icon-btn sm" + (repeat !== "off" ? " on" : "")} onClick={() => setRepeat((r) => (r === "off" ? "all" : r === "all" ? "one" : "off"))} aria-label={repeatLabel} title={repeatLabel}><RepeatIcon /></button>
          <button className="icon-btn" onClick={() => step(-1)} disabled={peers.length < 2} aria-label={t("上一首")} title={t("上一首")}><SkipBack /></button>
          <button className="icon-btn primary pv-play" onClick={toggle} aria-label={playing ? t("暂停") : t("播放")} title={playing ? t("暂停") : t("播放")}>{playing ? <Pause /> : <Play />}</button>
          <button className="icon-btn" onClick={() => step(1)} disabled={peers.length < 2} aria-label={t("下一首")} title={t("下一首")}><SkipForward /></button>
          <button className={"icon-btn sm" + (showList ? " on" : "")} onClick={() => setShowList((s) => !s)} aria-pressed={showList} aria-label={t("播放列表")} title={t("播放列表")}><ListMusic /></button>
        </div>
        <div className="pv-vol">
          <button className="icon-btn sm bare" onClick={() => setMuted((m) => !m)} aria-label={muted ? t("取消静音") : t("静音")} title={muted ? t("取消静音") : t("静音")}>{muted || vol === 0 ? <VolumeX /> : <Volume2 />}</button>
          <input type="range" className="pv-range" min={0} max={1} step={0.01} value={muted ? 0 : vol} onChange={(e) => { setVol(Number(e.target.value)); setMuted(false); }} aria-label={t("音量")} />
        </div>
      </div>
    </div>
  );
}
