// Office 文档：docx 用 docx-preview 渲染进 shadow root；xlsx 用 exceljs 只读渲染（多 sheet 切换）；csv 自己解析；
// xls（旧格式）和 pptx 不在浏览器里解析，给说明和下载。
import { Select } from "../components/Select";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Download, FileSpreadsheet, Presentation, TriangleAlert } from "lucide-react";
import { useT } from "../i18n";
import { Failed, InfoCard, Loading } from "./common";
import type { PreviewProps } from "./types";
import { decodeText, encodings, extOf, fetchBytes } from "./util";

export default function Office(props: PreviewProps) {
  const t = useT();
  const { item, downloadURL } = props;
  const ext = extOf(item.name);
  const dl = <a className="btn primary" href={downloadURL} download={item.name}><Download />{t("下载")}</a>;
  if (ext === "docx") return <Docx {...props} />;
  if (ext === "xlsx") return <Xlsx {...props} />;
  if (ext === "csv") return <Csv {...props} />;
  if (ext === "xls") {
    return (
      <InfoCard icon={<FileSpreadsheet className="pv-card-icon" />} title={t("不支持旧版 Excel 格式")} actions={dl}>
        <p className="dim">{t("浏览器里只能预览 .xlsx 表格。.xls 文件请下载后打开，或另存为 .xlsx。")}</p>
      </InfoCard>
    );
  }
  return (
    <InfoCard icon={<Presentation className="pv-card-icon" />} title={t("演示文稿暂不能在线预览")} actions={dl}>
      <p className="dim">{t("需要部署 Collabora/OnlyOffice 才能高保真预览，现在可以下载后打开。")}</p>
    </InfoCard>
  );
}

/** 取文件内容的小钩子。 */
function useBytes(url: string) {
  const [buf, setBuf] = useState<ArrayBuffer | null>(null);
  const [err, setErr] = useState<unknown>(null);
  useEffect(() => {
    const ac = new AbortController();
    setBuf(null); setErr(null);
    fetchBytes(url, ac.signal).then(setBuf, (e) => { if (!ac.signal.aborted) setErr(e); });
    return () => ac.abort();
  }, [url]);
  return { buf, err };
}

// ---- docx ----

// shadow root 里的样式：去掉 docx-preview 默认的灰底，让页面浮在玻璃上。
const docxCSS = `
:host { display: block; }
.docx-wrapper { background: transparent !important; padding: 24px 0 !important; }
.docx-wrapper > section.docx { box-shadow: 0 18px 40px -24px rgba(0,0,0,.6); border-radius: 4px; margin-bottom: 24px !important; }
img { max-width: 100%; }
`;

/** 渲染完以后再清一遍：去掉脚本、内嵌框架和事件属性，链接只留 http(s)、mailto 和页内锚点。 */
function scrub(root: ParentNode) {
  root.querySelectorAll("script, iframe, frame, object, embed, link, meta, base, form").forEach((el) => el.remove());
  root.querySelectorAll("*").forEach((el) => {
    for (const a of Array.from(el.attributes)) {
      if (/^on/i.test(a.name) || a.name === "srcdoc" || a.name === "formaction") el.removeAttribute(a.name);
    }
  });
  root.querySelectorAll<HTMLAnchorElement>("a[href]").forEach((a) => {
    const h = a.getAttribute("href") ?? "";
    if (h.startsWith("#")) return;
    if (/^(https?:|mailto:)/i.test(h)) { a.target = "_blank"; a.rel = "noopener noreferrer"; return; }
    a.removeAttribute("href");
  });
}

function Docx({ item, url, downloadURL }: PreviewProps) {
  const host = useRef<HTMLDivElement>(null);
  const { buf, err } = useBytes(url);
  const [done, setDone] = useState(false);
  const [renderErr, setRenderErr] = useState<unknown>(null);

  useEffect(() => {
    const el = host.current;
    if (!buf || !el) return;
    let live = true;
    setDone(false); setRenderErr(null);
    const root = el.shadowRoot ?? el.attachShadow({ mode: "open" });
    root.replaceChildren();
    const css = document.createElement("style");
    css.textContent = docxCSS;
    const styles = document.createElement("div");
    const body = document.createElement("div");
    root.append(styles, css, body);
    import("docx-preview").then(({ renderAsync }) => renderAsync(buf, body, styles, {
      inWrapper: true, ignoreLastRenderedPageBreak: true, useBase64URL: true, renderAltChunks: false,
      renderComments: false, renderChanges: false, experimental: false, breakPages: true,
    })).then(() => {
      if (!live) return;
      scrub(body);
      setDone(true);
    }, (e) => { if (live) setRenderErr(e); });
    return () => { live = false; };
  }, [buf]);

  const e = err ?? renderErr;
  if (e) return <Failed error={e} downloadURL={downloadURL} name={item.name} />;
  return (
    <div className="pv-scroll pv-docx">
      {!done && <div className="pv-overlay-center"><Loading /></div>}
      <div ref={host} />
    </div>
  );
}

// ---- 表格（xlsx、csv 共用） ----

interface Sheet { name: string; rows: string[][]; cols: number; truncated: boolean }

const maxRows = 5000, maxCols = 200;

function colName(i: number): string {
  let s = "";
  for (i += 1; i > 0; i = Math.floor((i - 1) / 26)) s = String.fromCharCode(65 + ((i - 1) % 26)) + s;
  return s;
}

function SheetTable({ sheets, extra }: { sheets: Sheet[]; extra?: ReactNode }) {
  const t = useT();
  const [cur, setCur] = useState(0);
  const sheet = sheets[Math.min(cur, sheets.length - 1)];
  if (!sheet) return <InfoCard title={t("表格是空的")} />;
  return (
    <div className="pv-sheet">
      {(sheet.truncated || extra) && (
        <div className="pv-bar">
          {extra}
          <div className="grow" />
          {sheet.truncated && <span className="muted"><TriangleAlert className="pv-ic" />{t("只显示前 {rows} 行、{cols} 列", { rows: maxRows, cols: maxCols })}</span>}
        </div>
      )}
      <div className="pv-scroll pv-table-box">
        <table className="pv-table">
          <thead>
            <tr><th className="corner" />{Array.from({ length: sheet.cols }, (_, i) => <th key={i}>{colName(i)}</th>)}</tr>
          </thead>
          <tbody>
            {sheet.rows.map((r, i) => (
              <tr key={i}><th>{i + 1}</th>{Array.from({ length: sheet.cols }, (_, j) => <td key={j}>{r[j] ?? ""}</td>)}</tr>
            ))}
          </tbody>
        </table>
      </div>
      {sheets.length > 1 && (
        <div className="pv-tabs" role="tablist">
          {sheets.map((s, i) => (
            <button key={i} role="tab" aria-selected={i === cur} className={"pv-tab" + (i === cur ? " on" : "")} onClick={() => setCur(i)}>{s.name}</button>
          ))}
        </div>
      )}
    </div>
  );
}

function Xlsx({ item, url, downloadURL }: PreviewProps) {
  const { buf, err } = useBytes(url);
  const [sheets, setSheets] = useState<Sheet[] | null>(null);
  const [parseErr, setParseErr] = useState<unknown>(null);

  useEffect(() => {
    if (!buf) return;
    let live = true;
    setSheets(null); setParseErr(null);
    (async () => {
      const { default: ExcelJS } = await import("exceljs");
      const wb = new ExcelJS.Workbook();
      await wb.xlsx.load(buf);
      const out: Sheet[] = [];
      wb.eachSheet((ws) => {
        const rows: string[][] = [];
        let cols = 0;
        const truncated = ws.rowCount > maxRows || ws.columnCount > maxCols;
        const n = Math.min(ws.rowCount, maxRows);
        for (let i = 1; i <= n; i++) {
          const row = ws.getRow(i);
          const cells: string[] = [];
          const m = Math.min(row.cellCount, maxCols);
          for (let j = 1; j <= m; j++) {
            let v = "";
            try { v = cellText(row.getCell(j)); } catch { v = ""; }
            cells.push(v);
          }
          while (cells.length && cells[cells.length - 1] === "") cells.pop();
          cols = Math.max(cols, cells.length);
          rows.push(cells);
        }
        while (rows.length && rows[rows.length - 1].length === 0) rows.pop();
        out.push({ name: ws.name, rows, cols, truncated });
      });
      if (live) setSheets(out);
    })().catch((e) => { if (live) setParseErr(e); });
    return () => { live = false; };
  }, [buf]);

  const e = err ?? parseErr;
  if (e) return <Failed error={e} downloadURL={downloadURL} name={item.name} />;
  if (!sheets) return <Loading />;
  return <SheetTable sheets={sheets} />;
}

/** 单元格显示的文字：日期按 Excel 的习惯显示成 年-月-日（exceljs 把日期存成 UTC），其他用它自带的文本。 */
function cellText(cell: { value: unknown; text: string }): string {
  const v = cell.value;
  const d = v instanceof Date ? v : (v && typeof v === "object" && "result" in v && (v as { result: unknown }).result instanceof Date ? (v as { result: Date }).result : null);
  if (d) {
    if (isNaN(d.getTime())) return "";
    const p = (n: number) => String(n).padStart(2, "0");
    const day = `${d.getUTCFullYear()}-${p(d.getUTCMonth() + 1)}-${p(d.getUTCDate())}`;
    const hasTime = d.getUTCHours() || d.getUTCMinutes() || d.getUTCSeconds();
    return hasTime ? `${day} ${p(d.getUTCHours())}:${p(d.getUTCMinutes())}:${p(d.getUTCSeconds())}` : day;
  }
  return cell.text ?? "";
}

/** CSV/TSV 解析：支持引号、引号里的换行和 "" 转义。 */
function parseCsv(text: string, sep: string): { rows: string[][]; truncated: boolean } {
  const rows: string[][] = [];
  let row: string[] = [], field = "", q = false, truncated = false;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (q) {
      if (c === '"') { if (text[i + 1] === '"') { field += '"'; i++; } else q = false; }
      else field += c;
      continue;
    }
    if (c === '"' && field === "") q = true;
    else if (c === sep) { row.push(field); field = ""; }
    else if (c === "\n" || c === "\r") {
      if (c === "\r" && text[i + 1] === "\n") i++;
      row.push(field); field = "";
      rows.push(row.length > maxCols ? (truncated = true, row.slice(0, maxCols)) : row);
      row = [];
      if (rows.length >= maxRows) { truncated = i < text.length - 1; break; }
    } else field += c;
  }
  if (rows.length < maxRows && (field !== "" || row.length)) { row.push(field); rows.push(row.slice(0, maxCols)); }
  return { rows, truncated };
}

function Csv({ item, url, downloadURL }: PreviewProps) {
  const t = useT();
  const { buf, err } = useBytes(url);
  const [enc, setEnc] = useState("");
  const decoded = useMemo(() => (buf ? decodeText(buf, enc || undefined) : null), [buf, enc]);
  const sheet = useMemo<Sheet | null>(() => {
    if (!decoded) return null;
    const head = decoded.text.slice(0, 4096);
    const sep = (head.match(/\t/g)?.length ?? 0) > (head.match(/,/g)?.length ?? 0) ? "\t" : (head.match(/;/g)?.length ?? 0) > (head.match(/,/g)?.length ?? 0) ? ";" : ",";
    const { rows, truncated } = parseCsv(decoded.text, sep);
    return { name: item.name, rows, cols: rows.reduce((m, r) => Math.max(m, r.length), 0), truncated };
  }, [decoded, item.name]);

  if (err) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;
  if (!decoded || !sheet) return <Loading />;
  return (
    <SheetTable sheets={[sheet]} extra={
      <label className="row pv-bar-item">
        <span className="muted">{t("编码")}</span>
        <Select className="select pv-mini" value={enc || decoded.encoding} onChange={(e) => setEnc(e.target.value)}>
          {encodings.map((x) => <option key={x} value={x}>{x.toUpperCase()}</option>)}
        </Select>
      </label>
    } />
  );
}
