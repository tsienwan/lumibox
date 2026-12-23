// 管理：目录设置（元信息）。访问类（密码、隐藏）和展示类（readme、header、默认排序、默认视图），逐字段继承。
import { Select } from "../components/Select";
import { useCallback, useEffect, useState, type ReactNode } from "react";
import { CircleAlert, FolderCog, Info, Pencil, Plus, Trash2 } from "lucide-react";
import { api, type MetaField, type MetaRecord } from "../api";
import { useT } from "../i18n";
import { Presets, splitLines, type Preset } from "../components/Presets";
import { Confirm, Empty, Modal, PageHead, toast, toastErr } from "../components/ui";

type Key = "password" | "hide" | "readme" | "header" | "sort" | "view";

export function Metas() {
  const t = useT();
  const [list, setList] = useState<MetaRecord[] | null>(null);
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState<MetaRecord | "new" | null>(null);
  const [deleting, setDeleting] = useState<MetaRecord | null>(null);
  const reload = useCallback(() => {
    api.metas().then((l) => { setList(l ?? []); setErr(""); }, (e) => setErr((e as Error).message));
  }, []);
  useEffect(() => { reload(); }, [reload]);
  const labels: Record<Key, string> = {
    password: t("密码"), hide: t("隐藏"), readme: t("readme"), header: t("header"), sort: t("默认排序"), view: t("默认视图"),
  };
  const keys: Key[] = ["password", "hide", "readme", "header", "sort", "view"];
  const sorted = [...(list ?? [])].sort((a, b) => a.path.localeCompare(b.path));

  return (
    <>
      <PageHead title={t("目录设置")} sub={t("按目录设置访问密码、隐藏规则、说明文字和默认的排序、视图。")}>
        <button className="btn primary" onClick={() => setEditing("new")}><Plus />{t("新建")}</button>
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          <div className="note"><Info /><span>
            {t("逐字段继承：每个字段从当前目录往上找，取最近一个设置了这个字段的上级目录。子目录只设了 readme 时，上级目录的密码照样生效。勾上“只作用于本目录”的字段不往下继承。")}
            {" "}{t("隐藏只影响列表显示，知道路径的人仍然能访问；要禁止访问请用“权限”。")}
            {" "}{t("在 Lumibox 里给目录改名、移动时，这些设置跟着走；在别处（网盘的客户端、电脑上）改的跟不上，要到这里改路径。")}
          </span></div>
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          <section className="glass">
            {list === null ? <Empty /> : sorted.length === 0 ? <Empty icon={<FolderCog />} title={t("还没有目录设置")} /> : (
              <div className="table-wrap">
                <table className="table data">
                  <caption className="sr-only">{t("目录设置")}</caption>
                  <thead><tr><th scope="col">{t("路径")}</th><th scope="col">{t("设置了")}</th><th scope="col"><span className="sr-only">{t("操作")}</span></th></tr></thead>
                  <tbody>
                    {sorted.map((m) => (
                      <tr key={m.path}>
                        <td className="mono">{m.path}</td>
                        <td>
                          <div className="chips">
                            {keys.filter((k) => m[k]).map((k) => (
                              <span key={k} className="chip">{labels[k]}{m[k]!.self && <span className="muted"> · {t("仅本目录")}</span>}</span>
                            ))}
                          </div>
                        </td>
                        <td className="right">
                          <span className="row" style={{ gap: 4, justifyContent: "flex-end" }}>
                            <button className="icon-btn sm" onClick={() => setEditing(m)} aria-label={t("编辑 {name}", { name: m.path })} title={t("编辑")}><Pencil /></button>
                            <button className="icon-btn sm" onClick={() => setDeleting(m)} aria-label={t("删除 {name}", { name: m.path })} title={t("删除")}><Trash2 /></button>
                          </span>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </div>
      </div>
      {editing && <MetaForm meta={editing === "new" ? undefined : editing} onClose={() => setEditing(null)} onSaved={() => { setEditing(null); reload(); }} />}
      {deleting && (
        <Confirm title={t("删除目录设置")} action={t("删除")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteMeta(deleting.path); toast(t("已删除")); reload(); }}>
          <p>{t("要删除 {path} 上的全部目录设置吗？子目录会改为继承更上级的设置。", { path: deleting.path })}</p>
        </Confirm>
      )}
    </>
  );
}

/** 常用的隐藏规则。写法要让浏览器和服务器的正则都认。 */
const hidePresets = (t: ReturnType<typeof useT>): Preset[] => [
  { label: t("点开头的文件"), items: ["^\\."] },
  { label: t("临时文件和没下载完的"), items: ["\\.(tmp|temp|part|crdownload)$", "^~\\$"] },
  { label: t("系统自动生成的"), items: ["^([Tt]humbs\\.db|[Dd]esktop\\.ini|\\.DS_Store|__MACOSX|@eaDir|#recycle|\\$RECYCLE\\.BIN|System Volume Information)$"] },
];

interface FieldState<T> { on: boolean; value: T; self: boolean }
const fs = <T,>(f: MetaField<T> | undefined, d: T): FieldState<T> => ({ on: !!f, value: f?.value ?? d, self: f?.self ?? false });

function MetaForm({ meta, onClose, onSaved }: { meta?: MetaRecord; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [path, setPath] = useState(meta?.path ?? "/");
  const hadPassword = !!meta?.password;
  // 已有密码时不回显，输入框留空表示保留原密码。
  const [password, setPassword] = useState(fs(meta?.password ? { ...meta.password, value: "" } : undefined, ""));
  const [hide, setHide] = useState(fs(meta?.hide ? { ...meta.hide, value: (meta.hide.value ?? []).join("\n") } : undefined, ""));
  const [readme, setReadme] = useState(fs(meta?.readme, ""));
  const [header, setHeader] = useState(fs(meta?.header, ""));
  const [sort, setSort] = useState(fs(meta?.sort, "name"));
  const [view, setView] = useState(fs(meta?.view, "list"));
  const [busy, setBusy] = useState(false);

  const badRegex = hide.on ? splitLines(hide.value).find((s) => { try { new RegExp(s); return false; } catch { return true; } }) : undefined;
  const save = async () => {
    setBusy(true);
    const m: MetaRecord = { path: path.trim() };
    if (password.on) m.password = { value: password.value, self: password.self };
    if (hide.on) m.hide = { value: splitLines(hide.value), self: hide.self };
    if (readme.on) m.readme = { value: readme.value, self: readme.self };
    if (header.on) m.header = { value: header.value, self: header.self };
    if (sort.on) m.sort = { value: sort.value, self: sort.self };
    if (view.on) m.view = { value: view.value, self: view.self };
    try { await api.saveMeta(m); toast(t("已保存")); onSaved(); } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const [sk, sd] = sort.value.split(":");
  const pwdMissing = password.on && !hadPassword && !password.value;

  return (
    <Modal wide title={meta ? t("编辑目录设置") : t("新建目录设置")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || !path.startsWith("/") || pwdMissing} onClick={save}>{t("保存")}</button>
    </>}>
      <div className="field">
        <label htmlFor="m-path">{t("目录")}</label>
        <input id="m-path" className="input mono" value={path} onChange={(e) => setPath(e.target.value)} disabled={!!meta} spellCheck={false} />
      </div>
      <MetaSection id="m-pwd" title={t("访问密码")} state={password} set={setPassword}>
        <input id="m-pwd" className="input" type="password" autoComplete="new-password" value={password.value} onChange={(e) => setPassword({ ...password, value: e.target.value })}
          placeholder={hadPassword ? t("已设置，留空表示不修改") : ""} />
      </MetaSection>
      <MetaSection id="m-hide" title={t("隐藏规则")} state={hide} set={setHide} hint={t("每行一个正则表达式，按名字匹配。只影响列表显示。")}>
        <Presets options={hidePresets(t)} list={splitLines(hide.value)} onChange={(l) => setHide({ ...hide, value: l.join("\n") })} />
        <textarea id="m-hide" className="textarea mono" rows={3} value={hide.value} onChange={(e) => setHide({ ...hide, value: e.target.value })} spellCheck={false} placeholder={"^\\.\n\\.tmp$"} />
        {badRegex && <span className="hint" style={{ color: "var(--crit)" }}>{t("这一行不是有效的正则：{re}", { re: badRegex })}</span>}
      </MetaSection>
      <MetaSection id="m-header" title={t("header（列表上方，Markdown）")} state={header} set={setHeader}>
        <textarea id="m-header" className="textarea mono" rows={4} value={header.value} onChange={(e) => setHeader({ ...header, value: e.target.value })} />
      </MetaSection>
      <MetaSection id="m-readme" title={t("readme（列表下方，Markdown）")} state={readme} set={setReadme}>
        <textarea id="m-readme" className="textarea mono" rows={6} value={readme.value} onChange={(e) => setReadme({ ...readme, value: e.target.value })} />
      </MetaSection>
      <MetaSection id="m-sort" title={t("默认排序")} state={sort} set={setSort}>
        <div className="row">
          <Select id="m-sort" className="select" value={sk} onChange={(e) => setSort({ ...sort, value: e.target.value + (sd ? ":" + sd : "") })}>
            <option value="name">{t("名称")}</option><option value="size">{t("大小")}</option><option value="mtime">{t("修改时间")}</option>
          </Select>
          <Select className="select" aria-label={t("顺序")} value={sd ?? ""} onChange={(e) => setSort({ ...sort, value: sk + (e.target.value ? ":" + e.target.value : "") })}>
            <option value="">{t("升序")}</option><option value="desc">{t("降序")}</option>
          </Select>
        </div>
      </MetaSection>
      <MetaSection id="m-view" title={t("默认视图")} state={view} set={setView}>
        <Select id="m-view" className="select" value={view.value} onChange={(e) => setView({ ...view, value: e.target.value })}>
          <option value="list">{t("列表")}</option><option value="grid">{t("网格")}</option>
        </Select>
      </MetaSection>
    </Modal>
  );
}

function MetaSection<T>({ id, title, hint, state, set, children }: { id: string; title: string; hint?: string; state: FieldState<T>; set: (s: FieldState<T>) => void; children: ReactNode }) {
  const t = useT();
  return (
    <fieldset className={"meta-sec" + (state.on ? " on" : "")}>
      <legend className="sr-only">{title}</legend>
      <div className="row" style={{ gap: 12, flexWrap: "wrap" }}>
        <label className="row grow" style={{ gap: 10, cursor: "pointer" }}>
          <input type="checkbox" className="switch" checked={state.on} onChange={(e) => set({ ...state, on: e.target.checked })} aria-controls={id} />
          <b>{title}</b>
          {!state.on && <span className="muted" style={{ fontSize: 12.5 }}>{t("未设置（继承上级）")}</span>}
        </label>
        {state.on && <label className="check" style={{ fontSize: 13 }}><input type="checkbox" checked={state.self} onChange={(e) => set({ ...state, self: e.target.checked })} />{t("只作用于本目录")}</label>}
      </div>
      {state.on && <div className="col" style={{ gap: 6 }}>{children}{hint && <span className="hint">{hint}</span>}</div>}
    </fieldset>
  );
}
