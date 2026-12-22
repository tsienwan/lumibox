// 二维码：用 qrcode-generator 在浏览器里画，不请求任何外部服务。
import { useEffect, useState } from "react";
import { Download, Link2 } from "lucide-react";
import { useT } from "../i18n";
import { Modal, copyText, toast } from "./ui";

const QUIET = 4; // 四周留白的格数，少了扫不出来

interface Cells { n: number; dark: (row: number, col: number) => boolean }

async function encode(text: string): Promise<Cells> {
  const qr = (await import("qrcode-generator")).default(0, "M");
  qr.addData(text);
  qr.make();
  return { n: qr.getModuleCount(), dark: (r, c) => qr.isDark(r, c) };
}

/** 画成 SVG，大小由样式 .qr 决定。label 给读屏用。 */
export function QR({ text, label }: { text: string; label: string }) {
  const [shape, setShape] = useState<{ n: number; d: string } | null>(null);
  useEffect(() => {
    let live = true;
    encode(text).then(({ n, dark }) => {
      let d = "";
      for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) if (dark(r, c)) d += `M${c} ${r}h1v1h-1z`;
      if (live) setShape({ n, d });
    });
    return () => { live = false; };
  }, [text]);
  if (!shape) return <div className="qr" aria-hidden="true" />;
  const size = shape.n + QUIET * 2;
  return (
    <svg className="qr" viewBox={`${-QUIET} ${-QUIET} ${size} ${size}`} role="img" aria-label={label} shapeRendering="crispEdges">
      <rect x={-QUIET} y={-QUIET} width={size} height={size} fill="#fff" />
      <path d={shape.d} fill="#000" />
    </svg>
  );
}

/** 存成 PNG 图片，边长约 1000 像素。 */
async function saveImage(text: string, name: string) {
  const { n, dark } = await encode(text);
  const k = Math.ceil(1000 / (n + QUIET * 2)), side = (n + QUIET * 2) * k;
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = side;
  const g = canvas.getContext("2d")!;
  g.fillStyle = "#fff"; g.fillRect(0, 0, side, side);
  g.fillStyle = "#000";
  for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) if (dark(r, c)) g.fillRect((c + QUIET) * k, (r + QUIET) * k, k, k);
  const blob = await new Promise<Blob | null>((done) => canvas.toBlob(done, "image/png"));
  if (!blob) throw new Error("");
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = name.replace(/[\\/:*?"<>|]/g, "_") + ".png";
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 60_000);
}

/** 一个链接的二维码：手机扫一下就打开。name 是存成图片时的文件名。 */
export function QRDialog({ link, name, locked, onClose }: { link: string; name: string; locked?: boolean; onClose: () => void }) {
  const t = useT();
  return (
    <Modal title={t("二维码")} onClose={onClose} foot={<>
      <button className="btn" onClick={() => copyText(link, t("已复制链接"))}><Link2 />{t("复制链接")}</button>
      <button className="btn primary" onClick={() => saveImage(link, name).catch(() => toast(t("图片没有存下来"), "err"))}><Download />{t("存成图片")}</button>
    </>}>
      <div className="qr-box">
        <QR text={link} label={t("{link} 的二维码", { link })} />
        <span>{locked ? t("用手机扫一下就能打开，打开后还要输入密码。") : t("用手机扫一下就能打开。")}</span>
        <span className="muted mono">{link}</span>
      </div>
    </Modal>
  );
}
