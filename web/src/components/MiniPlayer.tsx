// 底部常驻的小播放条：关掉音频预览之后接着放，换目录、换页面都在。电脑上在内容下面占一行，手机上在标签栏上面。
import { useEffect } from "react";
import { useNavigate } from "react-router-dom";
import { ArrowRightToLine, Music, Pause, Play, Repeat, Repeat1, Shuffle, SkipBack, SkipForward, X } from "lucide-react";
import { t as tr, useT } from "../i18n";
import { attach, playModes, seek, setMode, step, stop, toggle, useClock, usePlayer, type PlayMode } from "../player";
import { urlFromPath } from "../paths";

const icons = { all: Repeat, one: Repeat1, shuffle: Shuffle, off: ArrowRightToLine };
const modeName = (m: PlayMode) => ({ all: tr("列表循环"), one: tr("单曲循环"), shuffle: tr("随机播放"), off: tr("顺序播放，放完停") })[m];

/** 播放方式：点一下换下一种。 */
export function ModeButton({ className = "icon-btn sm" }: { className?: string }) {
  const { mode } = usePlayer();
  const Icon = icons[mode], label = modeName(mode);
  return <button className={className} onClick={() => setMode(playModes[(playModes.indexOf(mode) + 1) % playModes.length])} aria-label={label} title={label}><Icon /></button>;
}

const clock = (s: number) => { s = Math.floor(s); const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = String(s % 60).padStart(2, "0"); return h ? `${h}:${String(m).padStart(2, "0")}:${x}` : `${m}:${x}`; };

export function MiniPlayer({ user }: { user?: number }) {
  const t = useT();
  const nav = useNavigate();
  const { queue, at, playing } = usePlayer();
  const cur = queue[at];
  useEffect(() => attach("bar"), []);
  useEffect(() => () => stop(), [user]); // 登出、换人登录
  if (!cur) return null;
  const show = () => nav(urlFromPath(cur.dir), { state: { focus: cur.name, open: true } });
  const info = <>
    <span className="mp-cover">{cur.cover ? <img src={cur.cover} alt="" /> : <Music aria-hidden="true" />}</span>
    <span className="mp-text"><b className="ellipsis">{cur.title}</b><span className="muted ellipsis">{cur.dir.split("/").filter(Boolean).pop() ?? ""}</span></span>
  </>;
  return (
    <section className="mp" aria-label={t("正在播放")}>
      <Seek />
      {cur.inFiles ? <button className="mp-info" onClick={show} title={t("打开播放页：歌词和播放列表")}>{info}</button> : <div className="mp-info">{info}</div>}
      <div className="mp-ctl">
        <button className="icon-btn sm bare mp-prev" onClick={() => step(-1)} disabled={queue.length < 2} aria-label={t("上一首")} title={t("上一首")}><SkipBack /></button>
        <button className="icon-btn primary" onClick={toggle} aria-label={playing ? t("暂停") : t("播放")} title={playing ? t("暂停") : t("播放")}>{playing ? <Pause /> : <Play />}</button>
        <button className="icon-btn sm bare" onClick={() => step(1)} disabled={queue.length < 2} aria-label={t("下一首")} title={t("下一首")}><SkipForward /></button>
      </div>
      <div className="mp-end">
        <Clock />
        <ModeButton className="icon-btn sm bare" />
        <button className="icon-btn sm bare" onClick={stop} aria-label={t("停止播放")} title={t("停止播放")}><X /></button>
      </div>
    </section>
  );
}

// 时间一秒变几次，单独画，不带着整条一起重画。
function Seek() {
  const t = useT();
  const { time, dur } = useClock();
  return <input type="range" className="mp-seek" min={0} max={dur || 0} step={0.1} value={Math.min(time, dur || 0)} style={{ "--at": (dur ? (time / dur) * 100 : 0) + "%" } as React.CSSProperties} onChange={(e) => seek(Number(e.target.value))} aria-label={t("播放进度")} aria-valuetext={clock(time)} />;
}
function Clock() {
  const { time, dur } = useClock();
  return <span className="mp-time muted num">{clock(time)} / {clock(dur)}</span>;
}
