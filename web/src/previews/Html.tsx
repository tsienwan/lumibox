// 网页文件：只放进完全沙箱化的 iframe（不允许脚本，也不算同源），不在本站上下文里执行任何东西。
import { ShieldCheck } from "lucide-react";
import { useT } from "../i18n";
import type { PreviewProps } from "./types";

export default function Html({ url, item }: PreviewProps) {
  const t = useT();
  return (
    <div className="pv-html">
      <div className="note pv-html-note"><ShieldCheck /><span>{t("已在沙箱中打开，脚本被禁用")}</span></div>
      <iframe className="pv-html-frame" src={url} sandbox="" referrerPolicy="no-referrer" title={item.name} />
    </div>
  );
}
