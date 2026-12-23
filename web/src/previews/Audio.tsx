// 音频预览：播放由 player.ts 管，这里是它的大界面。同目录音频是播放列表；同名 .lrc 歌词滚动高亮；封面取同名图片或 cover/folder/front。
import { useEffect, useMemo, useRef, useState } from "react";
import { ListMusic, Music, Pause, Play, SkipBack, SkipForward, Volume2, VolumeX } from "lucide-react";
import { useT } from "../i18n";
import { ModeButton } from "../components/MiniPlayer";
import { attach, play, seek, setVolume, step, toggle, useClock, usePlayer, type Track } from "../player";
import { audioExts } from "./index";
import type { PreviewProps } from "./types";
import { baseOf, decodeText, extOf, fetchBytes, fmtDur, hasExt, sameKind } from "./util";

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

const title = (name: string) => baseOf(name);

export default function Audio({ item, path, dir, url, siblings, urlOf, open, inFiles, progress }: PreviewProps) {
  const t = useT();
  const { queue, at, playing, failed, vol, muted } = usePlayer();
  const { time, dur } = useClock();
  const [lines, setLines] = useState<Line[] | null>(null);
  const [showList, setShowList] = useState(false);

  const album = dir.split("/").filter(Boolean).pop() ?? "";
  const tracks = useMemo(() => {
    const imgs = siblings.filter((it) => !it.is_dir && imgExts.includes(extOf(it.name)));
    const same = new Map(imgs.map((it) => [baseOf(it.name).toLowerCase(), it.name]));
    const whole = coverNames.map((n) => imgs.find((it) => baseOf(it.name).toLowerCase() === n && extOf(it.name) !== "webp")?.name).find(Boolean);
    return sameKind(siblings, (it) => hasExt(it, audioExts)).map((p): Track => {
      const pic = same.get(baseOf(p.name).toLowerCase()) ?? whole;
      return { path: dir.replace(/\/$/, "") + "/" + p.name, name: p.name, title: title(p.name), dir, url: urlOf(p.name), cover: pic && urlOf(pic), inFiles, progress };
    });
  }, [siblings, dir]);
  const idx = tracks.findIndex((p) => p.name === item.name);
  const cover = tracks[idx]?.cover;

  // 打开就放；从播放条点回来时接着放，不从头开始。一首放完换到下一首时，预览跟着换。
  useEffect(() => { play(idx >= 0 ? tracks : [{ path, name: item.name, title: title(item.name), dir, url, progress }], Math.max(0, idx)); return attach("view"); }, []);
  const cur = queue[at];
  useEffect(() => { if (cur && cur.path !== path && cur.dir === dir && tracks.some((x) => x.path === cur.path)) open(cur.name); }, [cur?.path]);

  const base = baseOf(item.name).toLowerCase();
  const lrc = useMemo(() => siblings.find((it) => !it.is_dir && extOf(it.name) === "lrc" && baseOf(it.name).toLowerCase() === base)?.name ?? null, [siblings, base]);

  useEffect(() => {
    setLines(null);
    if (!lrc) return;
    const ac = new AbortController();
    fetchBytes(urlOf(lrc), ac.signal).then((b) => setLines(parseLrc(decodeText(b).text)), () => { if (!ac.signal.aborted) setLines([]); });
    return () => ac.abort();
  }, [lrc]);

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

  return (
    <div className="pv-audio">
      <div className="pv-audio-main">
        <div className="pv-cover glass">
          {cover ? <img src={cover} alt="" draggable={false} /> : <Music aria-hidden="true" />}
        </div>
        <div className="pv-audio-side">
          <div className="pv-audio-title">
            <b>{title(item.name)}</b>
            {album && <span className="muted">{album}</span>}
          </div>
          {failed && <div className="note crit">{t("浏览器无法播放这个音频，可以下载后用本机的播放器打开。")}</div>}
          {showList ? (
            <div className="pv-playlist" role="listbox" aria-label={t("播放列表")}>
              {tracks.map((p, i) => (
                <button key={p.name} role="option" aria-selected={i === idx} className={"pv-track" + (i === idx ? " on" : "")} onClick={() => play(tracks, i)}>
                  <span className="num muted">{i + 1}</span><span className="ellipsis">{p.title}</span>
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
          <ModeButton />
          <button className="icon-btn bare" onClick={() => step(-1)} disabled={queue.length < 2} aria-label={t("上一首")} title={t("上一首")}><SkipBack /></button>
          <button className="icon-btn primary pv-play" onClick={toggle} aria-label={playing ? t("暂停") : t("播放")} title={playing ? t("暂停") : t("播放")}>{playing ? <Pause /> : <Play />}</button>
          <button className="icon-btn bare" onClick={() => step(1)} disabled={queue.length < 2} aria-label={t("下一首")} title={t("下一首")}><SkipForward /></button>
          <button className={"icon-btn sm" + (showList ? " on" : "")} onClick={() => setShowList((s) => !s)} aria-pressed={showList} aria-label={t("播放列表")} title={t("播放列表")}><ListMusic /></button>
        </div>
        <div className="pv-vol">
          <button className="icon-btn sm bare" onClick={() => setVolume(vol, !muted)} aria-label={muted ? t("取消静音") : t("静音")} title={muted ? t("取消静音") : t("静音")}>{muted || vol === 0 ? <VolumeX /> : <Volume2 />}</button>
          <input type="range" className="pv-range" min={0} max={1} step={0.01} value={muted ? 0 : vol} onChange={(e) => setVolume(Number(e.target.value))} aria-label={t("音量")} />
        </div>
      </div>
    </div>
  );
}
