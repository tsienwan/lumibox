// 文本和代码：自动识别编码（可手动切换），highlight.js 高亮；能写时可以切到 CodeMirror 编辑，Ctrl+S 保存。
import { Select } from "../components/Select";
import { lazy, Suspense, useEffect, useMemo, useState, type ReactNode } from "react";
import { Copy, FileWarning, Pencil, WrapText } from "lucide-react";
import { useT } from "../i18n";
import { fmtSize, toast, toastErr } from "../components/ui";
import { Failed, InfoCard, Loading } from "./common";
import { highlight, langOfFile } from "./highlight";
import { useHost } from "./host";
import type { PreviewProps } from "./types";
import { decodeText, encodings, fetchBytes } from "./util";

const Editor = lazy(() => import("./Editor"));

/** 超过这个大小先提示再打开。 */
const bigFile = 2 << 20;
/** 超过这个长度不做高亮，直接显示纯文本。 */
const maxHighlight = 512 << 10;

export default function Text(props: PreviewProps) {
  const { item, url, downloadURL, canWrite, save } = props;
  const t = useT();
  const host = useHost();
  const [force, setForce] = useState(false);
  const [bytes, setBytes] = useState<Uint8Array | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [enc, setEnc] = useState<string>("");
  const [wrap, setWrap] = useState(false);
  const [editing, setEditing] = useState(false);
  const [dirty, setDirty] = useState(false);
  const tooBig = item.size > bigFile && !force;

  useEffect(() => {
    if (tooBig) return;
    const ac = new AbortController();
    setBytes(null); setErr(null); setEnc(""); setEditing(false);
    fetchBytes(url, ac.signal).then((b) => setBytes(new Uint8Array(b)), (e) => { if (!ac.signal.aborted) setErr(e); });
    return () => ac.abort();
  }, [url, tooBig]);

  const decoded = useMemo(() => (bytes ? decodeText(bytes, enc || undefined) : null), [bytes, enc]);

  useEffect(() => {
    host.setDirty(editing && dirty ? () => true : null);
    return () => host.setDirty(null);
  }, [host, editing, dirty]);

  if (tooBig) {
    return (
      <InfoCard icon={<FileWarning className="pv-card-icon warn" />} title={t("文件较大")}
        actions={<><button className="btn primary" onClick={() => setForce(true)}>{t("继续打开")}</button><a className="btn" href={downloadURL} download={item.name}>{t("下载")}</a></>}>
        <p className="dim">{t("这个文件有 {size}，在浏览器里打开可能会卡顿。", { size: fmtSize(item.size) })}</p>
      </InfoCard>
    );
  }
  if (err) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;
  if (!decoded) return <Loading />;

  const onSave = async (text: string) => {
    if (!save) return;
    try {
      const blob = new Blob([text], { type: "text/plain;charset=utf-8" });
      await save(blob);
      setBytes(new Uint8Array(await blob.arrayBuffer()));
      setEnc("utf-8");
      setDirty(false);
      toast(t("已保存"));
    } catch (e) {
      toastErr(e);
      throw e;
    }
  };
  const leaveEdit = () => {
    if (dirty && !confirm(t("有没保存的改动，确定离开吗？"))) return;
    setDirty(false);
    setEditing(false);
  };
  const copy = async () => {
    try { await navigator.clipboard.writeText(decoded.text); toast(t("已复制")); } catch (e) { toastErr(e); }
  };

  return (
    <div className="pv-text">
      <div className="pv-bar">
        <label className="row pv-bar-item">
          <span className="muted">{t("编码")}</span>
          <Select className="select pv-mini" value={enc || decoded.encoding} disabled={editing} onChange={(e) => setEnc(e.target.value)}>
            {encodings.map((x) => <option key={x} value={x}>{x.toUpperCase()}</option>)}
          </Select>
        </label>
        <span className="muted num">{t("{n} 行", { n: countLines(decoded.text) })}</span>
        <div className="grow" />
        {!editing && <button className={"icon-btn sm" + (wrap ? " on" : "")} onClick={() => setWrap((w) => !w)} aria-pressed={wrap} aria-label={t("自动换行")} title={t("自动换行")}><WrapText /></button>}
        {!editing && <button className="icon-btn sm" onClick={copy} aria-label={t("复制全部")} title={t("复制全部")}><Copy /></button>}
        {canWrite && save && !editing && <button className="btn sm" onClick={() => setEditing(true)}><Pencil />{t("编辑")}</button>}
        {editing && <button className="btn sm ghost" onClick={leaveEdit}>{t("退出编辑")}</button>}
      </div>
      {editing && decoded.encoding !== "utf-8" && <div className="note warn pv-bar-note"><FileWarning /><span>{t("这个文件原来是 {enc} 编码，保存后会变成 UTF-8。", { enc: decoded.encoding.toUpperCase() })}</span></div>}
      {editing ? (
        <Suspense fallback={<Loading />}>
          <Editor text={decoded.text} name={item.name} onSave={onSave} onDirty={setDirty} />
        </Suspense>
      ) : (
        <CodeView text={decoded.text} lang={langOfFile(item.name)} wrap={wrap} />
      )}
    </div>
  );
}

function countLines(s: string): number {
  let n = 1;
  for (let i = s.indexOf("\n"); i >= 0; i = s.indexOf("\n", i + 1)) n++;
  return n;
}

/** 只读的代码视图：行号加高亮（太长时不高亮）。 */
export function CodeView({ text, lang, wrap }: { text: string; lang: string | null; wrap: boolean }) {
  const [html, setHtml] = useState<ReactNode | null>(null);
  useEffect(() => {
    let live = true;
    setHtml(null);
    if (text.length <= maxHighlight) highlight(text, lang).then((r) => { if (live) setHtml(r); });
    return () => { live = false; };
  }, [text, lang]);
  const gutter = useMemo(() => {
    const n = countLines(text);
    const out: string[] = new Array(n);
    for (let i = 0; i < n; i++) out[i] = String(i + 1);
    return out.join("\n");
  }, [text]);
  return (
    <div className={"pv-code" + (wrap ? " wrap" : "")}>
      {!wrap && <pre className="pv-gutter" aria-hidden="true">{gutter}</pre>}
      <pre className="pv-src hljs"><code>{html ?? text}</code></pre>
    </div>
  );
}
