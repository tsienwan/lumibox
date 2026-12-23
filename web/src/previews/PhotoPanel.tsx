// 照片信息面板：什么时候、用什么拍的。电脑上在右边，图片让出位置；手机上从底部浮起来。
// 坐标只显示数字，要看地图得自己点链接，点了才离开本站。
import { useEffect, useState } from "react";
import { Aperture, Calendar, Camera, ExternalLink, Image as ImageIcon, MapPin, X } from "lucide-react";
import type { Item, PhotoInfo } from "../api";
import { currentLang, useT } from "../i18n";
import { fmtSize, fmtTime } from "../components/ui";
import { Loading } from "./common";

const num = (v: number, d = 1) => String(Math.round(v * 10 ** d) / 10 ** d);

/** 快门：1/125、0.5、30。 */
function shutter(s: number): string {
  if (s >= 0.4) return num(s);
  return "1/" + Math.round(1 / s);
}

/** 拍摄时间按当地的钟点原样显示，不换算成看的人的时区。 */
function takenText(p: PhotoInfo): string {
  const utc = p.zone === "Z";
  const d = new Date(p.taken + "Z");
  return new Intl.DateTimeFormat(currentLang(), { dateStyle: "full", timeStyle: "short", timeZone: utc ? undefined : "UTC" }).format(d) + (p.zone && !utc ? "  UTC" + p.zone : "");
}

export function PhotoPanel({ item, load, dim, onClose }: { item: Item; load: () => Promise<PhotoInfo>; dim: { w: number; h: number } | null; onClose: () => void }) {
  const t = useT();
  const [info, setInfo] = useState<PhotoInfo | null>(null);
  const [err, setErr] = useState("");
  useEffect(() => {
    let live = true;
    setInfo(null); setErr("");
    load().then((r) => { if (live) setInfo(r); }, (e) => { if (live) setErr((e as Error).message); });
    return () => { live = false; };
  }, [item.name, item.size, item.mtime]);

  const w = dim?.w ?? info?.width, h = dim?.h ?? info?.height;
  const camera = info ? [info.make && !info.model?.toLowerCase().startsWith(info.make.toLowerCase()) ? info.make : "", info.model].filter(Boolean).join(" ") : "";
  const shot = info ? [
    info.f_number && "f/" + num(info.f_number), info.exposure && t("{s} 秒", { s: shutter(info.exposure) }), info.iso && "ISO " + info.iso,
    info.focal && num(info.focal) + " mm" + (info.focal_35 && Math.round(info.focal) !== info.focal_35 ? t("（等效 {n} mm）", { n: info.focal_35 }) : ""),
    info.bias && (info.bias > 0 ? "+" : "") + num(info.bias) + " EV",
  ].filter(Boolean).join(" · ") : "";
  const g = info?.gps;
  return (
    <aside className="pv-photo" aria-label={t("照片信息")} onKeyDown={(e) => e.stopPropagation()}>
      <header><b className="grow">{t("照片信息")}</b><button className="icon-btn sm round" onClick={onClose} aria-label={t("收起")} title={t("收起")}><X /></button></header>
      {err ? <p className="muted">{err}</p> : !info ? <Loading /> : (
        <dl>
          <div><dt><Calendar aria-hidden="true" />{info.taken ? t("拍摄时间") : t("修改时间")}</dt><dd>{info.taken ? takenText(info) : fmtTime(item.mtime)}</dd></div>
          {(camera || info.lens) && <div><dt><Camera aria-hidden="true" />{t("相机")}</dt><dd>{camera}{info.lens && <span className="muted">{info.lens}</span>}</dd></div>}
          {shot && <div><dt><Aperture aria-hidden="true" />{t("拍摄参数")}</dt><dd className="num">{shot}</dd></div>}
          <div><dt><ImageIcon aria-hidden="true" />{t("尺寸")}</dt><dd className="num">{w && h ? `${w} × ${h}` + (w * h >= 1e6 ? ` · ${num((w * h) / 1e6)} MP` : "") + " · " : ""}{fmtSize(item.size)}</dd></div>
          {g && <div><dt><MapPin aria-hidden="true" />{t("坐标")}</dt><dd className="num">{g.lat.toFixed(5)}, {g.lon.toFixed(5)}
            {g.alt !== undefined && <span className="muted">{t("海拔 {n} 米", { n: Math.round(g.alt) })}</span>}
            <a href={`https://www.openstreetmap.org/?mlat=${g.lat}&mlon=${g.lon}#map=15/${g.lat}/${g.lon}`} target="_blank" rel="noopener noreferrer">{t("在地图里打开")}<ExternalLink aria-hidden="true" /></a></dd></div>}
          {!info.taken && !camera && <p className="muted">{t("这个文件里没有记录拍摄信息。")}</p>}
        </dl>
      )}
    </aside>
  );
}
