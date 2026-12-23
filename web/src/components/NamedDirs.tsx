// 存储配置里“一行一个目录，可以另起名字”的字段（type 是 dirs）：在目录树上选目录，名字写在旁边。
// 存的格式不变：每行一个从整个网盘算起的路径，另起了名字的写成 名字:路径。
import { useState } from "react";
import { Folder, FolderPlus, X } from "lucide-react";
import { useT } from "../i18n";
import { baseName } from "../paths";
import { DirDialog } from "./DirField";
import { splitLines } from "./Presets";

interface Row { name: string; path: string }

const parse = (s: string): Row[] => splitLines(s).map((line) => {
  const i = line.indexOf(":");
  return i >= 0 && line[i + 1] === "/" ? { name: line.slice(0, i), path: line.slice(i + 1) } : { name: "", path: line };
});
const format = (rows: Row[]): string => rows.map((r) => (r.name.trim() ? r.name.trim() + ":" : "") + r.path).join("\n");

export function NamedDirs({ id, label, value, onChange }: { id: string; label: string; value: string; onChange: (s: string) => void }) {
  const t = useT();
  const [picking, setPicking] = useState(false);
  const rows = parse(value);
  const set = (l: Row[]) => onChange(format(l));
  const shown = (r: Row) => r.name.trim() || baseName(r.path);
  /** 名字撞了就在后面加数字，省得保存时才报错。 */
  const add = (path: string) => {
    const names = new Set(rows.map(shown));
    const base = baseName(path);
    let name = "";
    for (let n = 2; names.has(name || base); n++) name = base + " " + n;
    set([...rows, { name, path }]);
  };
  return (
    <>
      {rows.length > 0 && (
        <ul className="scope-list named" aria-label={label}>
          {rows.map((r, i) => (
            <li key={i}>
              <Folder aria-hidden="true" /><span className="mono dir-path">{r.path}</span>
              <input className="input" value={r.name} placeholder={baseName(r.path)} spellCheck={false} maxLength={100} title={t("显示的名字，不填就用原来的")}
                aria-label={t("{path} 显示的名字", { path: r.path })}
                onChange={(e) => set(rows.map((x, j) => (j === i ? { ...x, name: e.target.value.replace(/[:/\\]/g, "") } : x)))} />
              <button type="button" className="icon-btn sm bare" onClick={() => set(rows.filter((_, j) => j !== i))} aria-label={t("移除 {path}", { path: r.path })} title={t("移除")}><X /></button>
            </li>
          ))}
        </ul>
      )}
      <button type="button" id={id} className="btn dir-add" aria-haspopup="dialog" onClick={() => setPicking(true)}><FolderPlus />{t("添加目录")}</button>
      {picking && <DirDialog title={label} value="" action={t("添加")} free global onClose={() => setPicking(false)} onPick={(p) => { if (p !== "/") add(p); }} />}
    </>
  );
}
