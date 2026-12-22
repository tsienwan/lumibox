// 同步的预演：照现在的样子同步一次会新增、更新、删除哪些，不动任何文件。
// 也是一次要删的太多、停下来等人确认时看清单的地方：同意的是看到的这一份，之后变了会再停下来。
import { useEffect, useRef, useState } from "react";
import { CircleAlert, File, Folder, LoaderCircle } from "lucide-react";
import { ApiError, api, type ScheduleParams, type SyncPart, type SyncPreview } from "../api";
import { useT } from "../i18n";
import { Empty, Modal, Pills, fmtSize, toastErr } from "../components/ui";

type Tab = "add" | "update" | "delete" | "errors";

export function SyncPreviewDialog({ id, params, onRun, onClose }: {
  id: number; params: ScheduleParams;
  /** 有这个时底部有“立即运行”；停下来等确认的，同意之后带着那份清单的摘要运行。 */
  onRun?: (approve: string) => Promise<void>;
  onClose: () => void;
}) {
  const t = useT();
  const [looked, setLooked] = useState(0);
  const [res, setRes] = useState<SyncPreview | null>(null);
  const [err, setErr] = useState("");
  const [tab, setTab] = useState<Tab | null>(null);
  const [busy, setBusy] = useState(false);
  const input = useRef(params);
  useEffect(() => {
    const ac = new AbortController();
    api.previewSync(id, input.current, setLooked, ac.signal).then((r) => {
      setRes(r);
      setTab(r.held || (!r.add.files && !r.update.files && r.delete.files) ? "delete" : r.add.files || !r.update.files ? "add" : "update");
    }, (e) => { if (ac.signal.aborted) return; if (e instanceof ApiError && e.code === "aborted") onClose(); else setErr((e as Error).message); });
    return () => ac.abort();
    // 打开时比一次就够，参数变了会重新打开。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id]);
  const run = async () => {
    setBusy(true);
    try { await onRun!(res?.held ? res.digest : ""); } catch (e) { toastErr(e); setBusy(false); }
  };
  const label: Record<Exclude<Tab, "errors">, string> = { add: t("新增"), update: t("更新"), delete: t("删除") };
  const none = res && !res.add.files && !res.update.files && !res.delete.files && !res.dirs && !res.failed && !res.why;
  return (
    <Modal wide title={onRun ? t("看看这次会做什么") : t("预演")} onClose={onClose} foot={<>
      <button className="btn" onClick={onClose}>{onRun ? t("取消") : t("返回")}</button>
      {onRun && res && (res.held
        ? <button className="btn danger" disabled={busy} onClick={run}>{t("同意删这 {n} 个，立即运行", { n: res.delete.files })}</button>
        : <button className="btn primary" disabled={busy} onClick={run}>{t("立即运行")}</button>)}
    </>}>
      {err ? <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>
        : !res ? <div className="sp-wait" role="status"><LoaderCircle className="spin" aria-hidden="true" /><span>{looked ? t("正在比较两边，看过 {n} 项…", { n: looked }) : t("正在比较两边…")}</span></div>
          : none ? <Empty title={t("两边已经一样")}>{t("现在同步的话什么都不用做。")}</Empty> : <>
            <div className="sp-sum">
              {(["add", "update", "delete"] as const).map((k) => (
                <div key={k} className={k === "delete" && res.delete.files ? "del" : ""}><span>{label[k]}</span><b>{t("{n} 个", { n: res[k].files })}</b><span>{fmtSize(res[k].bytes)}</span></div>
              ))}
            </div>
            {res.why && <div className={"note" + (res.held ? " warn" : "")}><CircleAlert /><span>{res.held && !onRun ? t("要删的太多：真的运行时会先停下来等你确认，不会直接删。") : t(res.why)}</span></div>}
            {res.dirs > 0 && <span className="hint">{t("另外新建 {n} 个目录。", { n: res.dirs })}</span>}
            <Pills label={t("看哪一类")} value={tab ?? "add"} onChange={setTab} options={[
              ...(["add", "update", "delete"] as const).map((k) => ({ v: k as Tab, label: label[k] })),
              ...(res.failed ? [{ v: "errors" as Tab, label: t("有问题的 {n}", { n: res.failed }) }] : []),
            ]} />
            {tab === "errors" ? (
              <ul className="sp-list" role="list">
                {res.errors.map((e) => <li key={e.path}><CircleAlert aria-hidden="true" /><span className="sp-path">{e.path}<small className="crit-text">{t(e.error)}</small></span></li>)}
                {res.failed > res.errors.length && <li className="hint">{t("还有 {n} 条没有列出来", { n: res.failed - res.errors.length })}</li>}
              </ul>
            ) : tab && <PartList part={res[tab]} />}
          </>}
    </Modal>
  );
}

function PartList({ part }: { part: SyncPart }) {
  const t = useT();
  if (!part.items.length && !part.more) return <p className="hint">{t("没有")}</p>;
  return (
    <ul className="sp-list" role="list">
      {part.items.map((x) => (
        <li key={x.path}>
          {x.dir ? <Folder aria-hidden="true" /> : <File aria-hidden="true" />}
          <span className="sp-path">{x.path}{x.dir && <small>{t("整个目录，{n} 个文件", { n: x.files })}</small>}</span>
          <span className="sp-size">{fmtSize(x.size)}</span>
        </li>
      ))}
      {part.more > 0 && <li className="hint">{t("还有 {n} 条没有列出来", { n: part.more })}</li>}
    </ul>
  );
}
