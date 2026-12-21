// “只能访问的目录”：全部目录，或者指定一个或多个目录。可以输入路径，也可以从目录树里点选。
// 重复的、被已选目录包含的不让加；新加的目录包含已选的子目录时把它们合并掉，并说清楚合并了什么。
import { useState } from "react";
import { CircleAlert, Folder, FolderOpen, Info, X } from "lucide-react";
import { useT } from "../i18n";
import { DirPicker, type DirMark } from "../pages/files/dialogs";
import { Pills } from "./ui";
import { addScope, checkScope, maxScopes, scopeCovers, type ScopeCheck, type ScopeState } from "../scopes";

/** 一条提示：warn 表示这次没加进去，info 表示加进去了但顺带合并了别的目录。 */
type Note = { tone: "warn" | "info"; text: string } | null;

export function ScopeField({ id, value, onChange }: { id: string; value: ScopeState; onChange: (v: ScopeState) => void }) {
  const t = useT();
  const [picking, setPicking] = useState(false);
  const [note, setNote] = useState<Note>(null);
  const { list, draft } = value;
  const set = (v: Partial<ScopeState>) => onChange({ ...value, ...v });

  const q = (p: string) => "“" + p + "”";
  /** 加不进去的原因；能加时返回 null。 */
  const why = (c: ScopeCheck): string | null => {
    switch (c.kind) {
      case "bad": return t("路径要以 / 开头，不能包含 ..");
      case "root": return t("要能访问全部目录，请选上面的“全部目录”。");
      case "dup": return t("{path}已经选过了。", { path: q(c.path) });
      case "in": return t("{path}已经包含在{by}里，不用再选。", { path: q(c.path), by: q(c.by) });
      case "full": return t("最多只能选 {n} 个目录。", { n: maxScopes });
      default: return null;
    }
  };
  /** 合并的说明：before 为真时是添加之前的预告。 */
  const merged = (c: Extract<ScopeCheck, { kind: "merge" }>, before: boolean) =>
    c.replaces.length === 1
      ? before ? t("{path}包含已选的{sub}，添加后会合并成一项。", { path: q(c.path), sub: q(c.replaces[0]) })
               : t("已添加{path}，它包含的{sub}合并进来了。", { path: q(c.path), sub: q(c.replaces[0]) })
      : before ? t("{path}包含已选的 {n} 个目录，添加后会合并成一项。", { path: q(c.path), n: c.replaces.length })
               : t("已添加{path}，它包含的 {n} 个已选目录合并进来了。", { path: q(c.path), n: c.replaces.length });

  const add = (c: ScopeCheck, clearDraft: boolean) => {
    const w = why(c);
    if (w) { setNote({ tone: "warn", text: w }); return; }
    onChange({ ...value, list: addScope(list, c), draft: clearDraft ? "" : draft });
    setNote(c.kind === "merge" ? { tone: "info", text: merged(c, false) } : null);
  };
  const remove = (p: string) => { set({ list: list.filter((d) => d !== p) }); setNote(null); };

  // 输入框里的内容随打随检查。
  const dc = draft.trim() ? checkScope(list, draft) : null;
  const draftWhy = dc && why(dc);

  // 目录树：已选的打勾，被已选目录包含的标“已包含”。点已选的取消，点别的按同样的规则添加。
  const marks = (p: string): DirMark => list.includes(p) ? "on" : list.some((d) => scopeCovers(d, p)) ? "in" : undefined;
  const pick = (p: string) => {
    if (list.includes(p)) { remove(p); return; }
    add(checkScope(list, p), false);
  };

  return (
    <div className="field scope-field">
      <span className="label" id={id + "-l"}>{t("只能访问的目录")}</span>
      <Pills label={t("只能访问的目录")} value={value.all ? "all" : "some"} onChange={(v) => { set({ all: v === "all" }); setNote(null); }}
        options={[{ v: "all", label: t("全部目录") }, { v: "some", label: t("指定目录") }]} />
      {value.all ? <span className="hint">{t("能访问你自己能访问的全部目录。")}</span> : <>
        {list.length > 0
          ? <ul className="scope-list" aria-labelledby={id + "-l"}>
              {list.map((p) => (
                <li key={p}>
                  <Folder aria-hidden="true" /><span className="mono ellipsis grow" title={p}>{p}</span>
                  <button type="button" className="icon-btn sm" onClick={() => remove(p)} aria-label={t("移除 {path}", { path: p })} title={t("移除")}><X /></button>
                </li>
              ))}
            </ul>
          : <span className="hint">{t("还没有选目录：输入路径后点“添加”，或者点“选择”从目录树里点选。")}</span>}
        <form className="row" style={{ gap: 8 }} onSubmit={(e) => { e.preventDefault(); if (dc) add(dc, true); }}>
          <input id={id} className="input mono grow" value={draft} onChange={(e) => { set({ draft: e.target.value }); setNote(null); }}
            placeholder="/" spellCheck={false} aria-describedby={id + "-n"} />
          <button type="submit" className="btn" disabled={!dc || !!draftWhy}>{t("添加")}</button>
          <button type="button" className="btn" aria-expanded={picking} aria-controls={id + "-tree"} onClick={() => setPicking((v) => !v)}>
            <FolderOpen />{picking ? t("收起") : t("选择")}
          </button>
        </form>
        <div id={id + "-n"} aria-live="polite">
          {draftWhy ? <div className="note warn"><CircleAlert /><span>{draftWhy}</span></div>
            : dc?.kind === "merge" ? <div className="note"><Info /><span>{merged(dc, true)}</span></div>
            : note && <div className={"note" + (note.tone === "warn" ? " warn" : "")}>{note.tone === "warn" ? <CircleAlert /> : <Info />}<span>{note.text}</span></div>}
        </div>
        {picking && <div id={id + "-tree"}><DirPicker value="" onChange={pick} marks={marks} /></div>}
        <span className="hint">{t("可以选多个目录。选了上级目录，下面的子目录就不用再选；点已选的目录可以取消。")}</span>
      </>}
    </div>
  );
}
