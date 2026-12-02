// 预览器共用的界面片段：加载中、失败提示、说明卡片。
import type { ReactNode } from "react";
import { CircleAlert, Download, LoaderCircle } from "lucide-react";
import { useT } from "../i18n";

/** 加载中。 */
export function Loading({ text }: { text?: string }) {
  const t = useT();
  return <div className="pv-center" role="status"><span className="pv-pill glass pv-loading"><LoaderCircle className="spin" /><span>{text ?? t("正在加载…")}</span></span></div>;
}

/** 预览失败时的提示：错误信息加下载按钮。 */
export function Failed({ error, downloadURL, name }: { error: unknown; downloadURL: string; name: string }) {
  const t = useT();
  const msg = error instanceof Error ? error.message : String(error);
  return (
    <div className="pv-center">
      <div className="pv-card glass">
        <CircleAlert className="pv-card-icon crit" />
        <b>{t("没能预览这个文件")}</b>
        <p className="dim pv-err">{msg}</p>
        <a className="btn primary" href={downloadURL} download={name}><Download />{t("下载")}</a>
      </div>
    </div>
  );
}

/** 居中的说明卡片：图标、标题、说明和操作。 */
export function InfoCard({ icon, title, children, actions }: { icon?: ReactNode; title: string; children?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="pv-center">
      <div className="pv-card glass">
        {icon}
        <b>{title}</b>
        {children}
        {actions && <div className="row pv-card-acts">{actions}</div>}
      </div>
    </div>
  );
}
