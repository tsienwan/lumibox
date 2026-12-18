// 视频的“详细统计信息”面板：画面、帧、码率、编码、下载速度、缓冲等，每秒刷新，可以复制下来排查问题。
// 只读播放器和 hls.js 已有的数字，不发请求。文件名等远端内容都按纯文本渲染。
import { useEffect, useRef, useState } from "react";
import type HlsType from "hls.js";
import { X, Copy } from "lucide-react";
import { useT } from "../i18n";
import { fmtSize, toast } from "../components/ui";
import { fmtDur } from "./util";

/** 播放器那边已经算好的加载情况（和 Video.tsx 里的 Net 一致）。 */
export interface StatsNet { rate: number | null; ahead: number | null; ratio: number | null; idle: number; est?: boolean; full?: boolean }

interface Props {
  video: HTMLVideoElement | null;
  hls: HlsType | null;
  name: string;
  size: number;
  /** 当前来源的说明，例如“原画”或转码档的名字。 */
  source: string;
  net: StatsNet | null;
  onClose: () => void;
}

/** 曲线保留最近多少个采样（每秒一个）。 */
const keep = 60;

const readyNames = ["HAVE_NOTHING", "HAVE_METADATA", "HAVE_CURRENT_DATA", "HAVE_FUTURE_DATA", "HAVE_ENOUGH_DATA"];
const netNames = ["EMPTY", "IDLE", "LOADING", "NO_SOURCE"];

function Spark({ data, max }: { data: number[]; max: number }) {
  const w = 120, h = 16;
  const top = Math.max(max, ...data, 1e-9);
  const pts = data.map((v, i) => `${(i / (keep - 1)) * w},${h - (v / top) * (h - 1)}`).join(" ");
  return (
    <svg className="vs-spark" width={w} height={h} viewBox={`0 0 ${w} ${h}`} aria-hidden="true">
      {data.length > 1 && <polyline points={pts} fill="none" />}
    </svg>
  );
}

export default function VideoStats({ video, hls, name, size, source, net, onClose }: Props) {
  const t = useT();
  const [, tick] = useState(0);
  const speeds = useRef<number[]>([]);
  const buffers = useRef<number[]>([]);
  const netRef = useRef(net);
  netRef.current = net;

  // 每秒记一个点并刷新面板。
  useEffect(() => {
    const id = setInterval(() => {
      const n = netRef.current;
      speeds.current = [...speeds.current, n?.rate ?? 0].slice(-keep);
      buffers.current = [...buffers.current, n?.ahead ?? 0].slice(-keep);
      tick((x) => x + 1);
    }, 1000);
    return () => clearInterval(id);
  }, []);

  const v = video;
  const rows: [string, string, React.ReactNode?][] = [];
  rows.push([t("文件名"), name + (size > 0 ? " · " + fmtSize(size) : "")]);
  let mode = t("浏览器直接播放");
  let level: { bitrate: number; width: number; height: number; videoCodec?: string; audioCodec?: string } | undefined;
  if (hls) {
    const i = hls.currentLevel >= 0 ? hls.currentLevel : hls.loadLevel;
    level = hls.levels?.[i];
    mode = "HLS（hls.js）" + (hls.autoLevelEnabled ? " · " + t("自动码率") : "");
  }
  rows.push([t("来源"), source + " · " + mode]);
  if (v) {
    const dpr = window.devicePixelRatio || 1;
    rows.push([t("画面 / 窗口"), `${v.videoWidth}×${v.videoHeight} / ${v.clientWidth}×${v.clientHeight}` + (dpr !== 1 ? `×${dpr}` : "")]);
    const q = v.getVideoPlaybackQuality?.();
    if (q) rows.push([t("丢帧"), t("{d} / {n} 帧", { d: String(q.droppedVideoFrames), n: String(q.totalVideoFrames) })]);
    const avg = !hls && size > 0 && Number.isFinite(v.duration) && v.duration > 0 ? (size * 8) / v.duration : 0;
    const br = level?.bitrate || avg;
    if (br > 0) rows.push([t("码率"), Math.round(br / 1000) + " kbps" + (level ? "" : " · " + t("平均"))]);
    if (level?.videoCodec || level?.audioCodec) rows.push([t("编解码器"), [level.videoCodec, level.audioCodec].filter(Boolean).join(" / ")]);
  }
  const n = net;
  const rate = n?.rate;
  rows.push([t("下载速度"), n?.full ? t("已全部下载") : rate == null ? t("没在下载，或者浏览器不报告") : (n?.est ? "≈" : "") + fmtSize(rate) + "/s" + (rate > 0 ? ` (${Math.round((rate * 8) / 1000)} kbps)` : ""),
    <Spark data={speeds.current} max={0} />]);
  rows.push([t("缓冲"), n?.ahead == null ? "—" : n.ahead.toFixed(1) + " s" + (n.ratio != null && !n.full && n.ahead < 10 ? " · " + t("加载 {x}×", { x: n.ratio.toFixed(1) }) : ""),
    <Spark data={buffers.current} max={30} />]);
  if (n && !n.full && n.idle >= 1) rows.push([t("没收到数据"), t("{s} 秒", { s: String(Math.floor(n.idle)) })]);
  if (v) {
    const ranges: string[] = [];
    for (let i = 0; i < v.buffered.length; i++) ranges.push(fmtDur(v.buffered.start(i)) + "–" + fmtDur(v.buffered.end(i)));
    rows.push([t("已缓冲区间"), ranges.join(", ") || "—"]);
    rows.push([t("播放位置"), fmtDur(v.currentTime) + " / " + (Number.isFinite(v.duration) ? fmtDur(v.duration) : "—") + ` · ${v.playbackRate}× · ` + t("音量 {v}%", { v: String(Math.round(v.volume * 100)) }) + (v.muted ? " · " + t("静音") : "")]);
    rows.push([t("状态"), `${readyNames[v.readyState] ?? v.readyState} / ${netNames[v.networkState] ?? v.networkState}` + (v.paused ? " · " + t("暂停") : "")]);
  }
  rows.push([t("当前时间"), new Date().toLocaleString()]);

  const copy = () => {
    const text = rows.map(([k, val]) => k + ": " + val).join("\n");
    navigator.clipboard?.writeText(text).then(() => toast(t("已复制")), () => toast(t("复制失败")));
  };

  return (
    <div className="vs-panel" role="dialog" aria-label={t("详细统计信息")}>
      <div className="vs-head">
        <b>{t("详细统计信息")}</b>
        <span className="grow" />
        <button className="btn ghost icon sm" onClick={copy} title={t("复制")} aria-label={t("复制")}><Copy /></button>
        <button className="btn ghost icon sm" onClick={onClose} title={t("关闭")} aria-label={t("关闭")}><X /></button>
      </div>
      <table>
        <tbody>
          {rows.map(([k, val, extra]) => (
            <tr key={k}><th>{k}</th><td>{extra}{val}</td></tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
