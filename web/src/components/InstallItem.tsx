// 手机“我的”面板里的“装到主屏幕”：装不了、已经装了时不出现。
import { MonitorSmartphone } from "lucide-react";
import { useT } from "../i18n";
import { canShareIn, install, useInstall } from "../pwa";
import { Modal, toast } from "./ui";

/** onSteps：浏览器不能直接弹出安装（iPhone）时，改为显示步骤。 */
export function InstallItem({ name, onSteps }: { name: string; onSteps: () => void }) {
  const t = useT();
  const how = useInstall();
  if (!how) return null;
  const go = async () => {
    if (how === "ios") onSteps();
    else if (await install()) toast(canShareIn ? t("装好了。在相册里点“分享”，选 {name} 就能存进来", { name }) : t("装好了"));
  };
  return <button className="sheet-item" onClick={go}><MonitorSmartphone /><span>{t("装到主屏幕")}</span></button>;
}

export function InstallSteps({ onClose }: { onClose: () => void }) {
  const t = useT();
  return (
    <Modal title={t("装到主屏幕")} onClose={onClose} foot={<button className="btn primary" onClick={onClose}>{t("知道了")}</button>}>
      <ol className="install-steps">
        <li>{t("点 Safari 工具栏上的分享按钮")}</li>
        <li>{t("往下找到“添加到主屏幕”，点一下")}</li>
        <li>{t("以后从主屏幕打开，像应用一样全屏显示")}</li>
      </ol>
    </Modal>
  );
}
