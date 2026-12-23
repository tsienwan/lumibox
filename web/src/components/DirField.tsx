// 表单里选目录：DirField 选一个，DirList 选多个。都是点开对话框，在目录树上点选；
// 对话框里的搜索框也能粘贴路径，所以不用另外给一个手写的输入框。
import { useState } from "react";
import { Folder, FolderOpen, FolderPlus, X } from "lucide-react";
import { useT } from "../i18n";
import { addScope, checkScope, scopeCovers, type ScopeCheck } from "../scopes";
import { DirPicker, type DirMark } from "./DirPicker";
import { Modal } from "./ui";

interface PickOpts {
  /** 可以选还不存在的目录。 */
  free?: boolean;
  /** 给不给新建文件夹，默认给。 */
  create?: boolean;
  /** 路径从整个网盘算起（管理页里的设置），不写就是从登录用户的根目录算起。 */
  global?: boolean;
}

/** 选一个目录的对话框。 */
export function DirDialog({ title, value, action, onClose, onPick, ...opts }: PickOpts & { title: string; value: string; action?: string; onClose: () => void; onPick: (p: string) => void }) {
  const t = useT();
  const [dir, setDir] = useState(value);
  return (
    <Modal wide title={title} onClose={onClose} className="dir-modal" foot={<>
      <span className="dir-now" aria-live="polite">{dir ? <PathText path={dir} /> : t("还没有选")}</span>
      <button type="button" className="btn primary" disabled={!dir} onClick={() => { onPick(dir); onClose(); }}>{action ?? t("选这个目录")}</button>
    </>}>
      <DirPicker value={dir} initial={value || "/"} onChange={setDir} focus {...opts} />
    </Modal>
  );
}

/** 路径的显示：根目录写成“全部文件”，长路径换行，不截断。 */
function PathText({ path }: { path: string }) {
  const t = useT();
  return path === "/" ? <span className="dir-path">{t("全部文件")}</span> : <span className="dir-path mono">{path}</span>;
}

export function DirField({ id, label, value, onChange, hint, required, disabled, half, title = label, ...opts }: PickOpts & {
  id: string; label: string; value: string; onChange: (p: string) => void; hint?: string; required?: boolean; disabled?: boolean;
  /** 在两列的表单里只占一列。 */
  half?: boolean;
  /** 对话框的标题，默认和字段名一样。 */
  title?: string;
}) {
  const t = useT();
  const [picking, setPicking] = useState(false);
  return (
    <div className={"field" + (half ? "" : " full")}>
      <label id={id + "-l"} htmlFor={id}>{label}{required && <span className="req">*</span>}</label>
      <button type="button" id={id} className="input dir-btn" disabled={disabled} aria-haspopup="dialog" aria-labelledby={id + "-l " + id} onClick={() => setPicking(true)}>
        <FolderOpen aria-hidden="true" />
        {value ? <PathText path={value} /> : <span className="dir-path muted">{t("还没有选")}</span>}
        {!disabled && <span className="dir-go">{t("选择")}</span>}
      </button>
      {hint && <span className="hint">{hint}</span>}
      {picking && <DirDialog title={title} value={value} onClose={() => setPicking(false)} onPick={onChange} {...opts} />}
    </div>
  );
}

/**
 * 选多个目录：列出已选的，点“添加目录”在目录树上勾选。
 * 重复的、被已选目录包含的不让加；新加的目录包含已选的子目录时把它们合并掉，并说清楚。
 * rootWhy 是不能选根目录的原因。
 */
export function DirList({ id, label, list, onChange, max = Infinity, rootWhy, empty, ...opts }: PickOpts & {
  id: string; label: string; list: string[]; onChange: (l: string[]) => void; max?: number; rootWhy: string; empty: string;
}) {
  const t = useT();
  const [picking, setPicking] = useState(false);
  return (
    <>
      {list.length > 0 ? (
        <ul className="scope-list" aria-label={label}>
          {list.map((p) => (
            <li key={p}>
              <Folder aria-hidden="true" /><span className="mono dir-path">{p}</span>
              <button type="button" className="icon-btn sm bare" onClick={() => onChange(list.filter((d) => d !== p))} aria-label={t("移除 {path}", { path: p })} title={t("移除")}><X /></button>
            </li>
          ))}
        </ul>
      ) : <span className="hint">{empty}</span>}
      <button type="button" id={id} className="btn dir-add" aria-haspopup="dialog" onClick={() => setPicking(true)}><FolderPlus />{t("添加目录")}</button>
      {picking && <DirsDialog title={label} value={list} max={max} rootWhy={rootWhy} onClose={() => setPicking(false)} onPick={onChange} {...opts} />}
    </>
  );
}

function DirsDialog({ title, value, max, rootWhy, onClose, onPick, ...opts }: PickOpts & {
  title: string; value: string[]; max: number; rootWhy: string; onClose: () => void; onPick: (l: string[]) => void;
}) {
  const t = useT();
  const [list, setList] = useState(value);
  const [note, setNote] = useState("");
  const q = (p: string) => "“" + p + "”";
  const say = (c: ScopeCheck): string => {
    switch (c.kind) {
      case "bad": return t("路径要以 / 开头，不能包含 ..");
      case "root": return rootWhy;
      case "in": return t("{path}已经包含在{by}里，不用再选。", { path: q(c.path), by: q(c.by) });
      case "full": return t("最多只能选 {n} 个目录。", { n: max });
      case "merge": return c.replaces.length === 1
        ? t("已添加{path}，它包含的{sub}合并进来了。", { path: q(c.path), sub: q(c.replaces[0]) })
        : t("已添加{path}，它包含的 {n} 个已选目录合并进来了。", { path: q(c.path), n: c.replaces.length });
      default: return "";
    }
  };
  const marks = (p: string): DirMark => (list.includes(p) ? "on" : list.some((d) => scopeCovers(d, p)) ? "in" : undefined);
  const pick = (p: string) => {
    if (list.includes(p)) { setList(list.filter((d) => d !== p)); setNote(""); return; }
    const c = checkScope(list, p, max);
    setList(addScope(list, c));
    setNote(say(c));
  };
  return (
    <Modal wide title={title} onClose={onClose} className="dir-modal" foot={<>
      <span className="dir-now" aria-live="polite">{note || (list.length ? t("选了 {n} 个目录，再点一下取消", { n: list.length }) : t("点目录选中，可以选多个"))}</span>
      <button type="button" className="btn primary" onClick={() => { onPick(list); onClose(); }}>{t("完成")}</button>
    </>}>
      <DirPicker value="" onChange={pick} marks={marks} focus {...opts} />
    </Modal>
  );
}
