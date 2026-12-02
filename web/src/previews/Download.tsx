// 兜底：文件信息卡、下载按钮、复制链接。
import { Copy, Download as DownloadIcon } from "lucide-react";
import { useT } from "../i18n";
import { FileIcon } from "../fileicon";
import { fmtSize, fmtTime, toast, toastErr } from "../components/ui";
import type { PreviewProps } from "./types";
import { absURL } from "./util";

export default function Download({ item, path, downloadURL }: PreviewProps) {
  const t = useT();
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(absURL(downloadURL));
      toast(t("链接已复制"));
    } catch (e) {
      toastErr(e);
    }
  };
  return (
    <div className="pv-center">
      <div className="pv-card glass pv-info">
        <span className="pv-info-icon"><FileIcon item={item} /></span>
        <b className="pv-info-name">{item.name}</b>
        <dl className="pv-meta">
          <dt>{t("大小")}</dt><dd className="num">{fmtSize(item.size)}</dd>
          <dt>{t("修改时间")}</dt><dd className="num">{fmtTime(item.mtime)}</dd>
          <dt>{t("位置")}</dt><dd className="pv-path">{path}</dd>
        </dl>
        <p className="muted">{t("这种文件不能在线预览，可以下载后打开。")}</p>
        <div className="row pv-card-acts">
          <a className="btn primary" href={downloadURL} download={item.name}><DownloadIcon />{t("下载")}</a>
          <button className="btn" onClick={copy}><Copy />{t("复制链接")}</button>
        </div>
      </div>
    </div>
  );
}
