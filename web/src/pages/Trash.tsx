// 回收站：删除的文件先放在这里，可以放回原处、彻底删除、清空。只列出自己本来有权限的（见 gateway/trash.go）。
import { useCallback, useEffect, useRef, useState } from "react";
import { CircleAlert, History, LockKeyhole, Search, Trash2, Undo2 } from "lucide-react";
import { api, type TrashItem } from "../api";
import { useT } from "../i18n";
import { FileIcon } from "../fileicon";
import { parentOf } from "../paths";
import { taskToast } from "./files/dialogs";
import { Confirm, Empty, Modal, PageHead, fmtSize, fmtUnix, toast, toastErr } from "../components/ui";

export function Trash({ admin, goTasks }: { admin: boolean; goTasks: () => void }) {
  const t = useT();
  const [list, setList] = useState<TrashItem[] | null>(null);
  const [next, setNext] = useState(0);
  const [locked, setLocked] = useState(false);
  const [days, setDays] = useState(30);
  const [err, setErr] = useState("");
  const [q, setQ] = useState("");
  const [sel, setSel] = useState<Set<number>>(new Set());
  const [busy, setBusy] = useState(false);
  const [dialog, setDialog] = useState<{ kind: "purge"; ids: number[] } | { kind: "empty" } | { kind: "days" } | null>(null);
  const seq = useRef(0);

  const load = useCallback(async (query: string, before = 0) => {
    const n = ++seq.current;
    try {
      const r = await api.trash(query, before);
      if (n !== seq.current) return;
      setList((old) => (before ? [...(old ?? []), ...r.items] : r.items));
      setNext(r.next); setLocked(r.locked); setDays(r.days); setErr("");
    } catch (e) { if (n === seq.current) setErr((e as Error).message); }
  }, []);
  // 边输入边筛选，停下来 250 毫秒再查。
  useEffect(() => {
    const id = window.setTimeout(() => { setSel(new Set()); load(q.trim()); }, q ? 250 : 0);
    return () => clearTimeout(id);
  }, [q, load]);

  const items = list ?? [];
  const reload = () => { setSel(new Set()); load(q.trim()); };
  const toggle = (id: number) => setSel((s) => { const n = new Set(s); n.has(id) ? n.delete(id) : n.add(id); return n; });
  const all = items.length > 0 && sel.size === items.length;

  const restore = async (ids: number[]) => {
    setBusy(true);
    try {
      const r = await api.restoreTrash(ids);
      if (r.failed.length) toast(t("{n} 项没有恢复：{err}", { n: r.failed.length, err: t(r.failed[0].error) }), "err");
      else toast(r.restored.length === 1 ? t("已恢复到 {path}", { path: r.restored[0] }) : t("已恢复 {n} 项", { n: r.restored.length }));
      reload();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const left = (it: TrashItem) => {
    if (!days) return "";
    const d = Math.ceil((it.deleted_at + days * 86400 - Date.now() / 1000) / 86400);
    return d > 0 ? t("{n} 天后清理", { n: d }) : t("即将清理");
  };

  return (
    <>
      <PageHead title={t("回收站")} sub={days ? t("删除的文件先放在这里，{n} 天后自动清理。", { n: days }) : t("删除的文件先放在这里，不会自动清理。")}>
        <div className="searchbox short" role="search">
          <Search aria-hidden="true" />
          <input className="input" type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("按名字筛选")} aria-label={t("按名字筛选")} />
        </div>
        {admin && <button className="btn" onClick={() => setDialog({ kind: "days" })}><History />{t("保留时间")}</button>}
        <button className="btn danger" disabled={!items.length || !!q.trim()} onClick={() => setDialog({ kind: "empty" })}><Trash2 />{t("清空")}</button>
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          <section className="glass" aria-label={t("回收站")}>
            {list === null ? (err ? null : <Empty />) : !items.length ? (
              q.trim() ? <Empty icon={<Search />} title={t("没有名字里带“{q}”的内容", { q: q.trim() })} />
                : <Empty icon={<Trash2 />} title={t("回收站是空的")}>{t("自带回收站的网盘，删除的文件在网盘自己的回收站里。")}</Empty>
            ) : <>
              <div className="card-head rows-head">
                <label className="check">
                  <input type="checkbox" checked={all} ref={(el) => { if (el) el.indeterminate = sel.size > 0 && !all; }}
                    onChange={() => setSel(all ? new Set() : new Set(items.map((x) => x.id)))} />
                  <span>{sel.size ? t("已选 {n} 项", { n: sel.size }) : t("全选")}</span>
                </label>
                <span className="grow" />
                <button className="btn sm" disabled={!sel.size || busy} onClick={() => restore([...sel])}><Undo2 />{t("恢复")}</button>
                <button className="btn sm danger" disabled={!sel.size || busy} onClick={() => setDialog({ kind: "purge", ids: [...sel] })}>{t("彻底删除")}</button>
              </div>
              <ul className="rows" role="list">
                {items.map((it) => (
                  <li key={it.id} className="rows-item">
                    <label className="check rows-check"><input type="checkbox" checked={sel.has(it.id)} onChange={() => toggle(it.id)} aria-label={it.name} /></label>
                    <span className="rows-ic" aria-hidden="true"><FileIcon item={{ name: it.name, is_dir: it.is_dir, size: it.size, mtime: "" }} size={26} /></span>
                    <div className="rows-main">
                      <b className="ellipsis" title={it.name}>{it.name}</b>
                      <span className="muted ellipsis" title={it.path}>{it.lost ? t("不清楚原来的位置，会恢复到 {path}", { path: parentOf(it.path) }) : t("原来在 {path}", { path: parentOf(it.path) })}</span>
                    </div>
                    <div className="rows-side num">
                      <span>{fmtUnix(it.deleted_at)}{it.by && <span className="muted wide-only"> · {it.by}</span>}</span>
                      <span className="muted">{!it.is_dir && <span className="wide-only">{fmtSize(it.size)}{days > 0 && " · "}</span>}{left(it)}</span>
                    </div>
                    <div className="rows-acts">
                      <button className="icon-btn sm" disabled={busy} onClick={() => restore([it.id])} aria-label={t("恢复")} title={t("恢复")}><Undo2 /></button>
                      <button className="icon-btn sm wide-only" disabled={busy} onClick={() => setDialog({ kind: "purge", ids: [it.id] })} aria-label={t("彻底删除")} title={t("彻底删除")}><Trash2 /></button>
                    </div>
                  </li>
                ))}
              </ul>
              {next > 0 && <div className="rows-more"><button className="btn sm" onClick={() => load(q.trim(), next)}>{t("显示更多")}</button></div>}
            </>}
          </section>
          {locked && <p className="muted rows-note"><LockKeyhole className="ic-inline" />{t("设了密码的目录和锁着的加密库里还有删除的内容，到那里解锁之后才会显示。")}</p>}
        </div>
      </div>
      {dialog?.kind === "purge" && (
        <Confirm title={t("彻底删除")} action={t("彻底删除")} danger onClose={() => setDialog(null)} onConfirm={async () => {
          const r = await api.purgeTrash(dialog.ids);
          if (r.failed.length) toast(t("{n} 项没有删除：{err}", { n: r.failed.length, err: t(r.failed[0].error) }), "err");
          else toast(t("已彻底删除"));
          reload();
        }}>
          <p>{dialog.ids.length === 1 ? t("要彻底删除“{name}”吗？", { name: items.find((x) => x.id === dialog.ids[0])?.name ?? "" }) : t("要彻底删除这 {n} 项吗？", { n: dialog.ids.length })}</p>
          <div className="note warn"><CircleAlert /><span>{t("彻底删除后不能恢复。")}</span></div>
        </Confirm>
      )}
      {dialog?.kind === "empty" && (
        <Confirm title={t("清空回收站")} action={t("清空")} danger onClose={() => setDialog(null)} onConfirm={async () => { await api.emptyTrash(); taskToast(goTasks); }}>
          <p>{admin ? t("所有人删除的内容都会彻底删除，不能恢复。") : t("你能看到的内容都会彻底删除，不能恢复。")}</p>
        </Confirm>
      )}
      {dialog?.kind === "days" && <DaysDialog days={days} onClose={() => setDialog(null)} onSaved={(d) => { setDays(d); setDialog(null); toast(t("已保存")); }} />}
    </>
  );
}

function DaysDialog({ days, onClose, onSaved }: { days: number; onClose: () => void; onSaved: (days: number) => void }) {
  const t = useT();
  const [v, setV] = useState(String(days));
  const [busy, setBusy] = useState(false);
  const n = Number(v);
  const bad = v.trim() === "" || !Number.isInteger(n) || n < 0 || n > 3650;
  const save = async () => {
    setBusy(true);
    try { onSaved((await api.putSettings("trash", { days: n })).days); } catch (e) { toastErr(e); setBusy(false); }
  };
  return (
    <Modal title={t("保留时间")} onClose={onClose} foot={<button className="btn primary" disabled={bad || busy} onClick={save}>{t("保存")}</button>}>
      <form className="field" onSubmit={(e) => { e.preventDefault(); if (!bad) save(); }}>
        <label htmlFor="trash-days">{t("删除多少天后自动清理")}</label>
        <div className="inline-num">
          <input id="trash-days" className="input" type="number" min={0} max={3650} value={v} onChange={(e) => setV(e.target.value)} />
          <span>{t("天")}</span>
          <span className="hint">{t("0 表示不自动清理")}</span>
        </div>
      </form>
    </Modal>
  );
}
