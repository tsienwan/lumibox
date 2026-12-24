// 右键“详情”：一项的名称、类型、位置、大小、修改时间；文件再带上存储给的校验值，挂载点带上存储类型和状态。
// 管理员看挂载点时，底部可以直接去编辑存储或更换图标。
import { useEffect, useState, type ReactNode } from "react";
import { Copy, Hash, ImagePlus, Settings2, Star } from "lucide-react";
import { api, type FileHashes, type Item } from "../../api";
import { useT } from "../../i18n";
import { join } from "../../paths";
import { isFavorite, toggleFavorites, useFavorites } from "../../favorites";
import { FileIcon, kindLabel } from "../../fileicon";
import { Modal, copyText, fmtSize, fmtTime, toastErr } from "../../components/ui";
import { useTask } from "./cleanup";
import { VersionList } from "./VersionList";

export function DetailsDialog({ dir, item, admin, guest, canFavorite, onClose, onEditStorage, onChangeIcon, onChanged }: {
  dir: string; item: Item; admin: boolean; guest: boolean; canFavorite?: boolean; onClose: () => void;
  onEditStorage: (path: string) => void; onChangeIcon: (path: string) => void; onChanged: () => void;
}) {
  const t = useT();
  const full = join(dir, item.name);
  const [info, setInfo] = useState<Item>(item);
  const [rev, setRev] = useState(0); // 换回了旧版本，重新取一次信息
  // 列表里的项可能不带校验值，文件再问一次服务器；失败就用列表里的信息。
  useEffect(() => {
    if (item.is_dir) return;
    let live = true;
    api.stat(full).then((x) => { if (live) setInfo({ ...item, ...x }); }).catch(() => {});
    return () => { live = false; };
  }, [full, rev]);
  const fav = isFavorite(useFavorites(), full);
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
        {!info.is_dir && <Hashes key={rev} path={full} item={info} can={!guest && !!info.sign} />}
        {/* 完整路径只读，不放输入框；旁边一个小按钮复制。 */}
        <div><dt>{t("完整路径")}</dt><dd className="details-path">
          <span className="mono">{full}</span>
          <button type="button" className="icon-btn sm" onClick={() => copyText(full)} aria-label={t("复制完整路径")} title={t("复制完整路径")}><Copy /></button>
        </dd></div>
      </dl>
      {!info.is_dir && <VersionList path={full} item={info} onRestored={() => { setRev((n) => n + 1); onChanged(); }} />}
    </Modal>
  );
}

/** 校验值：存储给了的和算过的直接显示，还缺 SHA-256 或 MD5 时可以算；大文件在后台算，关掉对话框也接着算。 */
function Hashes({ path, item, can }: { path: string; item: Item; can: boolean }) {
  const t = useT();
  const [got, setGot] = useState<FileHashes | null>(null);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!can) return;
    let live = true;
    api.hashes(path).then((x) => { if (live) setGot(x); }, () => { if (live) setFailed(true); });
    return () => { live = false; };
  }, [path, can]);
  const task = useTask(got?.task ?? 0, (x) => {
    if (x.state === "failed") toastErr(new Error(x.error));
    api.hashes(path).then(setGot).catch(() => setGot((g) => g && { ...g, task: 0 }));
  });
  const run = async () => { setBusy(true); try { setGot(await api.hash(path)); } catch (e) { toastErr(e); } finally { setBusy(false); } };
  const hs = { ...item.hashes, ...got?.hashes };
  const rows = Object.entries(hs).sort(([a], [b]) => (a === "sha256" ? -1 : b === "sha256" ? 1 : a < b ? -1 : 1));
  const names: Record<string, string> = { sha256: "SHA-256", sha1: "SHA-1" };
  const name = (k: string) => names[k] ?? k.toUpperCase();
  const pct = task && task.total_bytes > 0 ? Math.floor((task.done_bytes / task.total_bytes) * 100) : 0;
  return <>
    {rows.map(([k, v]) => <div key={k}><dt>{name(k)}</dt><dd className="details-path">
      <span className="mono details-hash">{k === "sha256" || k === "md5" || k === "sha1" ? v.toLowerCase() : v}</span>
      <button type="button" className="icon-btn sm" onClick={() => copyText(v)} aria-label={t("复制 {name}", { name: name(k) })} title={t("复制 {name}", { name: name(k) })}><Copy /></button>
    </dd></div>)}
    {/* 没读到之前先占住这一行，按钮不能点；读不出来就去掉。 */}
    {can && (got || !failed) && (!hs.sha256 || !hs.md5) && <div><dt>{t("校验值")}</dt><dd className="details-calc" aria-live="polite">
      {got && got.task > 0
        ? <><span className="bar" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct} aria-label={t("正在算校验值")}><i style={{ width: pct + "%" }} /></span><span className="num muted">{pct}%</span><button className="btn sm" onClick={() => api.cancelTask(got.task).catch(toastErr)}>{t("停止")}</button></>
        : <button className="btn sm" onClick={run} disabled={busy || !got} aria-busy={busy}><Hash />{hs.md5 ? t("计算 SHA-256") : hs.sha256 ? t("计算 MD5") : t("计算 SHA-256 和 MD5")}</button>}
    </dd></div>}
  </>;
}
