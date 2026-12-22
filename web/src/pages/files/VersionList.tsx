// 详情里的“历史版本”：文件每次被覆盖留下的旧内容，可以预览、下载、换回、删掉。没有历史版本时什么都不显示。
import { Suspense, lazy, useCallback, useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { Download, Eye, Trash2, Undo2 } from "lucide-react";
import { api, versionURL, type FileVersion, type Item } from "../../api";
import { useT } from "../../i18n";
import { Confirm, fmtSize, fmtUnix, toast, toastErr } from "../../components/ui";

const PreviewDialog = lazy(() => import("../../previews/PreviewDialog").then((m) => ({ default: m.PreviewDialog })));

export function VersionList({ path, item, onRestored }: { path: string; item: Item; onRestored: () => void }) {
  const t = useT();
  const [list, setList] = useState<FileVersion[]>([]);
  const [canRemove, setCanRemove] = useState(false);
  const [busy, setBusy] = useState(false);
  const [view, setView] = useState<FileVersion | null>(null);
  const [removing, setRemoving] = useState<FileVersion | null>(null);
  // 没有修改权限的人看不到历史版本，接口会拒绝，这里当作没有。
  const load = useCallback(() => api.versions(path).then((r) => { setList(r.items); setCanRemove(r.remove); }, () => setList([])), [path]);
  useEffect(() => { load(); }, [load]);
  if (!list.length) return null;

  const restore = async (v: FileVersion) => {
    setBusy(true);
    try {
      await api.restoreVersion(path, v.id);
      toast(t("已换回 {time} 的版本，换下来的内容也留着", { time: fmtUnix(v.mtime) }));
      onRestored();
      await load();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const old = (v: FileVersion): Item => ({ ...item, size: v.size, mtime: new Date(v.mtime * 1000).toISOString(), sign: undefined, hashes: undefined });
  return (
    <section className="versions" aria-label={t("历史版本")}>
      <h3>{t("历史版本")}</h3>
      <ul role="list">
        {list.map((v) => (
          <li key={v.id}>
            <span className="versions-main num">
              <b>{fmtUnix(v.mtime)}</b>
              <span className="muted">{fmtSize(v.size)}<span className="versions-at"> · {t("{time} 被覆盖", { time: fmtUnix(v.at) })}</span></span>
            </span>
            <button className="icon-btn sm bare" onClick={() => setView(v)} aria-label={t("预览")} title={t("预览")}><Eye /></button>
            <a className="icon-btn sm bare" href={versionURL(path, v.id, true)} aria-label={t("下载")} title={t("下载")}><Download /></a>
            {canRemove && <button className="icon-btn sm bare" disabled={busy} onClick={() => restore(v)} aria-label={t("换回这个版本")} title={t("换回这个版本")}><Undo2 /></button>}
            {canRemove && <button className="icon-btn sm bare" disabled={busy} onClick={() => setRemoving(v)} aria-label={t("删除这个版本")} title={t("删除这个版本")}><Trash2 /></button>}
          </li>
        ))}
      </ul>
      {/* 对话框带背景模糊，里面的浮层会被它框住，所以挂到页面最外层。 */}
      {view && createPortal(
        <Suspense fallback={null}>
          <PreviewDialog path={path} item={old(view)} url={versionURL(path, view.id)} downloadURL={versionURL(path, view.id, true)}
            siblings={[]} dir="/" urlOf={() => ""} canWrite={false} progress={{ get: async () => null, set: () => { /* 旧版本不记进度 */ } }}
            open={() => { /* 没有上一个、下一个 */ }} onClose={() => setView(null)} />
        </Suspense>, document.body,
      )}
      {removing && createPortal(
        <Confirm title={t("删除这个版本")} action={t("删除")} danger onClose={() => setRemoving(null)}
          onConfirm={async () => { await api.removeVersion(path, removing.id); await load(); }}>
          <p>{t("要删除 {time} 的版本吗？删除后不能恢复，现在的文件不受影响。", { time: fmtUnix(removing.mtime) })}</p>
        </Confirm>, document.body,
      )}
    </section>
  );
}
