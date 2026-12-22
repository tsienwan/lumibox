// 右键“详情”：一项的名称、类型、位置、大小、修改时间；文件再带上存储给的校验值，挂载点带上存储类型和状态。
// 管理员看挂载点时，底部可以直接去编辑存储或更换图标。
import { useEffect, useState, type ReactNode } from "react";
import { Copy, ImagePlus, Settings2, Star } from "lucide-react";
import { api, type Item } from "../../api";
import { useT } from "../../i18n";
import { join } from "../../paths";
import { isFavorite, toggleFavorites, useFavorites } from "../../favorites";
import { FileIcon, kindLabel } from "../../fileicon";
import { Modal, copyText, fmtSize, fmtTime } from "../../components/ui";

export function DetailsDialog({ dir, item, admin, canFavorite, onClose, onEditStorage, onChangeIcon }: {
  dir: string; item: Item; admin: boolean; canFavorite?: boolean; onClose: () => void;
  onEditStorage: (path: string) => void; onChangeIcon: (path: string) => void;
}) {
  const t = useT();
  const full = join(dir, item.name);
  const [info, setInfo] = useState<Item>(item);
  // 列表里的项可能不带校验值，文件再问一次服务器；失败就用列表里的信息。
  useEffect(() => {
    if (item.is_dir) return;
    let live = true;
    api.stat(full).then((x) => { if (live) setInfo({ ...item, ...x }); }).catch(() => {});
    return () => { live = false; };
  }, [full]);
  const fav = isFavorite(useFavorites(), full);
  const hashes = Object.entries(info.hashes ?? {});
  const status = info.status === "ok" || !info.status ? t("正常") : info.status === "disabled" ? t("已停用") : t("出错");
  const rows: [string, ReactNode][] = [
    [t("类型"), kindLabel(info)],
    [t("位置"), <span className="mono">{dir}</span>],
  ];
  if (info.mount) {
    rows.push([t("存储类型"), info.driver_name ? t(info.driver_name) : <span className="mono">{info.driver ?? "—"}</span>]);
    rows.push([t("状态"), status]);
  }
  if (!info.is_dir) rows.push([t("大小"), <>{fmtSize(info.size)} <span className="muted">{t("（{n} 字节）", { n: info.size.toLocaleString() })}</span></>]);
  if (fmtTime(info.mtime) !== "—") rows.push([t("修改时间"), fmtTime(info.mtime)]);
  return (
    <Modal title={t("详情")} onClose={onClose} foot={info.mount && admin ? <>
      <button className="btn" onClick={() => onChangeIcon(full)}><ImagePlus />{t("更换图标")}</button>
      <button className="btn primary" onClick={() => onEditStorage(full)}><Settings2 />{t("编辑存储")}</button>
    </> : undefined}>
      <div className="details-head">
        <FileIcon item={info} size={52} />
        <b className="details-name" title={info.name}>{info.name}</b>
        {canFavorite && <button type="button" className={"icon-btn details-fav" + (fav ? " on" : "")} aria-pressed={fav} onClick={() => toggleFavorites([full])}
          aria-label={t("加入收藏")} title={fav ? t("取消收藏") : t("加入收藏")}><Star fill={fav ? "currentColor" : "none"} /></button>}
      </div>
      <dl className="details">
        {rows.map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{v}</dd></div>)}
        {hashes.map(([k, v]) => <div key={k}><dt className="mono">{k.toUpperCase()}</dt><dd className="mono details-hash">{v}</dd></div>)}
        {/* 完整路径只读，不放输入框；旁边一个小按钮复制。 */}
        <div><dt>{t("完整路径")}</dt><dd className="details-path">
          <span className="mono">{full}</span>
          <button type="button" className="icon-btn sm" onClick={() => copyText(full)} aria-label={t("复制完整路径")} title={t("复制完整路径")}><Copy /></button>
        </dd></div>
      </dl>
    </Modal>
  );
}
