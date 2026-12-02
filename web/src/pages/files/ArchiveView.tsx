// 压缩包浏览：服务器列出包内目录，前端拼成树逐级浏览；包内文件可以下载，能预览的直接预览；可以解压到存储。
import { useEffect, useMemo, useState } from "react";
import { ChevronRight, CircleAlert, Download, Eye, FileArchive, FolderInput, House } from "lucide-react";
import { api, archiveURL, type ArchiveEntry, type Item } from "../../api";
import { useT } from "../../i18n";
import { FileIcon } from "../../fileicon";
import { previewers } from "../../previews";
import { Empty, Modal, fmtSize, fmtTime } from "../../components/ui";

interface Node { name: string; path: string; inner: string; is_dir: boolean; size: number; mtime: string }

const norm = (p: string) => p.replace(/\\/g, "/").replace(/^\/+|\/+$/g, "");

/** 把扁平的条目整理成“目录 → 子项”。没有单独列出的中间目录也补上。 */
function buildTree(entries: ArchiveEntry[]): Map<string, Node[]> {
  const kids = new Map<string, Map<string, Node>>();
  const add = (n: Node) => {
    const i = n.path.lastIndexOf("/");
    const parent = i < 0 ? "" : n.path.slice(0, i);
    if (!kids.has(parent)) kids.set(parent, new Map());
    const m = kids.get(parent)!;
    if (!m.has(n.name) || n.inner) m.set(n.name, n);
  };
  for (const e of entries) {
    const p = norm(e.path);
    if (!p) continue;
    const segs = p.split("/");
    for (let i = 1; i < segs.length; i++) {
      const dp = segs.slice(0, i).join("/");
      add({ name: segs[i - 1], path: dp, inner: "", is_dir: true, size: 0, mtime: "" });
    }
    add({ name: segs[segs.length - 1], path: p, inner: e.path, is_dir: e.is_dir, size: e.size, mtime: e.mtime });
  }
  const out = new Map<string, Node[]>();
  for (const [k, m] of kids) {
    out.set(k, [...m.values()].sort((a, b) => (a.is_dir !== b.is_dir ? (a.is_dir ? -1 : 1) : a.name.localeCompare(b.name, undefined, { numeric: true }))));
  }
  return out;
}

const asItem = (n: Node): Item => ({ name: n.name, size: n.size, mtime: n.mtime, is_dir: n.is_dir });

/** 包内能直接预览（只靠在线地址就能工作）的文件。 */
function canPreview(it: Item): boolean {
  return previewers.some((p) => p.inArchive && p.key !== "download" && p.match(it));
}

export function ArchiveView({ path, item, download, canExtract, onExtract, onPreview, onClose }: {
  path: string; item: Item; download: string; canExtract: boolean; onExtract: () => void;
  onPreview: (p: { item: Item; inner: string; siblings: Item[]; innerDir: string }) => void; onClose: () => void;
}) {
  const t = useT();
  const [entries, setEntries] = useState<ArchiveEntry[] | null>(null);
  const [err, setErr] = useState("");
  const [cwd, setCwd] = useState("");
  useEffect(() => {
    api.archive(path).then((r) => setEntries(r.entries ?? []), (e) => setErr((e as Error).message));
  }, [path]);
  const tree = useMemo(() => buildTree(entries ?? []), [entries]);
  const list = tree.get(cwd) ?? [];
  const segs = cwd ? cwd.split("/") : [];
  const total = entries?.filter((e) => !e.is_dir).length ?? 0;

  const innerOf = (n: Node) => n.inner || n.path;
  const preview = (n: Node) => {
    const files = list.filter((x) => !x.is_dir);
    onPreview({ item: asItem(n), inner: innerOf(n), siblings: files.map(asItem), innerDir: cwd });
  };

  return (
    <Modal wide title={item.name} onClose={onClose} foot={<>
      <span className="grow muted" style={{ fontSize: 13 }}>{entries ? t("{n} 个文件 · {size}", { n: total, size: fmtSize(item.size) }) : ""}</span>
      <a className="btn" href={download} download={item.name}><Download />{t("下载压缩包")}</a>
      {canExtract && <button className="btn primary" onClick={onExtract}><FolderInput />{t("解压到…")}</button>}
    </>}>
      <nav className="lb-crumbs" aria-label={t("压缩包内位置")} style={{ flex: "none" }}>
        <button className={"lb-crumb" + (!segs.length ? " current" : "")} onClick={() => setCwd("")}><FileArchive />{t("根目录")}</button>
        {segs.map((s, i) => (
          <span key={i} className="row" style={{ gap: 2, minWidth: 0 }}>
            <ChevronRight className="sep" aria-hidden="true" />
            <button className={"lb-crumb" + (i === segs.length - 1 ? " current" : "")} onClick={() => setCwd(segs.slice(0, i + 1).join("/"))}>{s}</button>
          </span>
        ))}
      </nav>
      <div className="arc-list glass-inset">
        {err ? <Empty icon={<CircleAlert />} title={t("打不开这个压缩包")}>{err}</Empty>
          : entries === null ? <Empty />
            : list.length === 0 ? <Empty icon={<House />} title={t("这里是空的")} />
              : (
                <ul role="list">
                  {cwd && (
                    <li className="arc-row">
                      <button className="arc-name" onClick={() => setCwd(segs.slice(0, -1).join("/"))}><span className="ficon dir"><House /></span><span>..</span></button>
                    </li>
                  )}
                  {list.map((n) => {
                    const it = asItem(n);
                    const pv = !n.is_dir && canPreview(it);
                    return (
                      <li key={n.path} className="arc-row">
                        <button className="arc-name" onClick={() => (n.is_dir ? setCwd(n.path) : pv ? preview(n) : undefined)} disabled={!n.is_dir && !pv} title={n.name}>
                          <FileIcon item={it} /><span className="ellipsis">{n.name}</span>
                        </button>
                        <span className="meta num">{n.is_dir ? "" : fmtSize(n.size)}</span>
                        <span className="meta num c-time">{n.mtime ? fmtTime(n.mtime) : ""}</span>
                        <span className="row" style={{ gap: 2 }}>
                          {pv && <button className="icon-btn sm bare" onClick={() => preview(n)} aria-label={t("预览 {name}", { name: n.name })} title={t("预览")}><Eye /></button>}
                          {!n.is_dir && <a className="icon-btn sm bare" href={archiveURL(path, innerOf(n))} download={n.name} aria-label={t("下载 {name}", { name: n.name })} title={t("下载")}><Download /></a>}
                        </span>
                      </li>
                    );
                  })}
                </ul>
              )}
      </div>
    </Modal>
  );
}
