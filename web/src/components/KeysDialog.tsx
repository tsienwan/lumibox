// 键盘快捷键一览：按 ? 打开，快速跳转里也能找到。
import { useT } from "../i18n";
import { Modal } from "./ui";

export const isMac = /Mac|iPhone|iPad/.test(navigator.platform);

export default function KeysDialog({ onClose }: { onClose: () => void }) {
  const t = useT();
  const mod = isMac ? "⌘" : "Ctrl";
  const alt = isMac ? "⌥" : "Alt";
  const groups: [string, [string[], string][]][] = [
    [t("移动"), [
      [["↑", "↓", "←", "→"], t("移到旁边一项（左右用在网格里）")],
      [["Home", "End", "PgUp", "PgDn"], t("到开头、结尾，翻一页")],
      [[isMac ? "⌫" : "Backspace", alt + " + ↑"], t("回上一级目录")],
      [["/"], t("在当前目录里搜索")],
      [[mod + " + K"], t("快速跳转")],
    ]],
    [t("打开"), [
      [[t("空格")], t("预览，再按一下关掉")],
      [["Enter"], t("打开")],
      [[alt + " + Enter"], t("看详情")],
      [["Shift + F10"], t("打开右键菜单")],
      [["?"], t("看这张表")],
    ]],
    [t("选择"), [
      [["Shift + ↑ ↓"], t("连选，也能配合 Home、End")],
      [[mod + " + A"], t("全选")],
      [["Esc"], t("取消选中")],
    ]],
    [t("整理"), [
      [["F2"], t("重命名")],
      [[isMac ? "⌘ + ⌫" : "Delete"], t("删除")],
      [[mod + " + C / X / V"], t("复制、剪切、粘贴")],
    ]],
  ];
  return (
    <Modal title={t("键盘快捷键")} className="keys-modal" onClose={onClose} foot={<button className="btn primary" onClick={onClose}>{t("知道了")}</button>}>
      <div className="keys">
        {groups.map(([name, rows]) => (
          <section key={name} aria-label={name}>
            <h3>{name}</h3>
            <dl>{rows.map(([ks, what]) => <div key={what}><dt>{ks.map((k) => <kbd key={k}>{k}</kbd>)}</dt><dd>{what}</dd></div>)}</dl>
          </section>
        ))}
      </div>
    </Modal>
  );
}
