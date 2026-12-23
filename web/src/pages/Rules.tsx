// 管理：授权规则。主体 × 路径前缀 × 动作 × 允许或拒绝。
import { Select } from "../components/Select";
import { useCallback, useEffect, useState } from "react";
import { Ban, Check, CircleAlert, Info, Pencil, Plus, ShieldCheck, Trash2 } from "lucide-react";
import { api, type AdminUser, type Group, type Rule, type RuleInput, type SubjectKind } from "../api";
import { t, useT } from "../i18n";
import { Confirm, Empty, Modal, PageHead, Pills, toast, toastErr } from "../components/ui";

/** 动作的中文名；服务器新增的动作没有对应名字时显示原名。 */
export function actionLabel(a: string): string {
  const m: Record<string, string> = {
    list: t("浏览"), read: t("读取和下载"), write: t("上传和新建"), rename: t("重命名"), move: t("移动"), copy: t("复制"),
    delete: t("删除"), share: t("分享"), offline: t("离线下载"), archive: t("解压"), webdav: "WebDAV",
  };
  return m[a] ?? a;
}

export function Rules() {
  const t = useT();
  const [rules, setRules] = useState<Rule[] | null>(null);
  const [users, setUsers] = useState<AdminUser[]>([]);
  const [groups, setGroups] = useState<Group[]>([]);
  const [actions, setActions] = useState<string[]>([]);
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState<Rule | "new" | null>(null);
  const [deleting, setDeleting] = useState<Rule | null>(null);
  const reload = useCallback(() => {
    api.rules().then((l) => { setRules(l ?? []); setErr(""); }, (e) => setErr((e as Error).message));
  }, []);
  useEffect(() => {
    reload();
    api.users().then((l) => setUsers(l ?? []), toastErr);
    api.groups().then((l) => setGroups(l ?? []), toastErr);
    api.actions().then((l) => setActions(l ?? []), toastErr);
  }, [reload]);

  const subject = (r: Rule) => {
    switch (r.subject_kind) {
      case "user": return t("用户：{name}", { name: users.find((u) => u.id === r.subject_id)?.name ?? "#" + r.subject_id });
      case "group": return t("组：{name}", { name: groups.find((g) => g.id === r.subject_id)?.name ?? "#" + r.subject_id });
      case "guest": return t("访客");
      default: return t("所有登录用户");
    }
  };
  const sorted = [...(rules ?? [])].sort((a, b) => a.path.localeCompare(b.path) || a.subject_kind.localeCompare(b.subject_kind));

  return (
    <>
      <PageHead title={t("权限")} sub={t("谁能对哪个目录做什么。")}>
        <button className="btn primary" onClick={() => setEditing("new")}><Plus />{t("新建规则")}</button>
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          <div className="note"><Info /><span>
            {t("判定方法：在适用于这个人（本人、所在的组、所有登录用户；没登录时是访客）的规则里，取范围最具体（路径最长）的那些；同样具体时“禁止”优先；一条都没命中就禁止。管理员不受规则限制。想让某个存储只给某些组用，在“存储”页编辑它，设置“谁能访问”。")}
            {" "}{t("在 Lumibox 里改名时规则跟着走。移动到别的目录时，禁止的规则跟着走，允许的不跟，要重新设。")}
          </span></div>
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          <section className="glass">
            {rules === null ? <Empty /> : sorted.length === 0 ? (
              <Empty icon={<ShieldCheck />} title={t("还没有规则")}>{t("没有规则时，除了管理员谁都看不到文件。")}</Empty>
            ) : (
              <div className="table-wrap">
                <table className="table data">
                  <caption className="sr-only">{t("授权规则")}</caption>
                  <thead>
                    <tr>
                      <th scope="col">{t("主体")}</th><th scope="col">{t("范围")}</th><th scope="col">{t("操作权限")}</th><th scope="col">{t("允许还是禁止")}</th>
                      <th scope="col"><span className="sr-only">{t("操作")}</span></th>
                    </tr>
                  </thead>
                  <tbody>
                    {sorted.map((r) => (
                      <tr key={r.id}>
                        <td>{subject(r)}</td>
                        <td className="mono">{r.path}</td>
                        <td><div className="chips">{r.actions.map((a) => <span key={a} className="chip">{actionLabel(a)}</span>)}</div></td>
                        <td>{r.effect === "allow"
                          ? <span className="badge ok"><Check className="ic-inline" aria-hidden="true" />{t("允许")}</span>
                          : <span className="badge crit"><Ban className="ic-inline" aria-hidden="true" />{t("禁止")}</span>}</td>
                        <td className="right">
                          <span className="row" style={{ gap: 4, justifyContent: "flex-end" }}>
                            <button className="icon-btn sm" onClick={() => setEditing(r)} aria-label={t("编辑")} title={t("编辑")}><Pencil /></button>
                            <button className="icon-btn sm" onClick={() => setDeleting(r)} aria-label={t("删除")} title={t("删除")}><Trash2 /></button>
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
      {editing && <RuleForm rule={editing === "new" ? undefined : editing} users={users} groups={groups} actions={actions}
        onClose={() => setEditing(null)} onSaved={() => { setEditing(null); reload(); }} />}
      {deleting && (
        <Confirm title={t("删除规则")} action={t("删除")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteRule(deleting.id); toast(t("已删除")); reload(); }}>
          <p>{t("要删除 {subject} 在 {path} 上的这条规则吗？", { subject: subject(deleting), path: deleting.path })}</p>
        </Confirm>
      )}
    </>
  );
}

/** 动作分组：界面上按这几组排，每组可以整组勾选。 */
const ACTION_GROUPS: { key: string; label: () => string; actions: string[] }[] = [
  { key: "view", label: () => t("查看"), actions: ["list", "read"] },
  { key: "edit", label: () => t("修改"), actions: ["write", "rename", "move", "copy", "delete"] },
  { key: "more", label: () => t("其他"), actions: ["share", "offline", "archive", "webdav"] },
];

/** 把规则路径拆成“哪个存储”和“存储里的子目录”。 */
function splitPath(p: string, mounts: string[]): { mount: string; sub: string } {
  const best = mounts.filter((m) => p === m || p.startsWith(m + "/")).sort((a, b) => b.length - a.length)[0];
  if (!best) return { mount: "/", sub: p === "/" ? "" : p.replace(/^\/+/, "") };
  return { mount: best, sub: p.slice(best.length).replace(/^\/+/, "") };
}

/** 存储的挂载路径加上子目录，得到规则的完整路径。 */
function joinPath(mount: string, sub: string): string {
  const s = sub.trim().replace(/\\/g, "/").split("/").filter(Boolean).join("/");
  if (!s) return mount;
  return (mount === "/" ? "" : mount) + "/" + s;
}

function RuleForm({ rule, users, groups, actions, onClose, onSaved }: { rule?: Rule; users: AdminUser[]; groups: Group[]; actions: string[]; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [f, setF] = useState<RuleInput>({
    subject_kind: rule?.subject_kind ?? "everyone", subject_id: rule?.subject_id ?? 0, path: rule?.path ?? "/",
    actions: rule?.actions ?? ["list", "read"], effect: rule?.effect ?? "allow",
  });
  const [mounts, setMounts] = useState<string[] | null>(null);
  const [scope, setScope] = useState({ mount: "/", sub: "" });
  useEffect(() => {
    api.storages().then((l) => {
      const ms = (l ?? []).map((x) => x.mount_path).sort();
      setMounts(ms);
      setScope(splitPath(rule?.path ?? "/", ms));
    }, (e) => { toastErr(e); setMounts([]); setScope(splitPath(rule?.path ?? "/", [])); });
  }, [rule]);
  const [busy, setBusy] = useState(false);
  const all = actions.length ? actions : ACTION_GROUPS.flatMap((g) => g.actions);
  const known = new Set(ACTION_GROUPS.flatMap((g) => g.actions));
  const extra = all.filter((a) => !known.has(a));
  const groupsShown = extra.length ? [...ACTION_GROUPS, { key: "rest", label: () => t("其他"), actions: extra }] : ACTION_GROUPS;
  const has = (a: string) => f.actions.includes(a);
  const setActs = (list: string[]) => setF((x) => ({ ...x, actions: all.filter((a) => list.includes(a)) }));
  const toggle = (a: string) => setActs(has(a) ? f.actions.filter((y) => y !== a) : [...f.actions, a]);
  const toggleGroup = (acts: string[], on: boolean) => setActs(on ? [...f.actions, ...acts] : f.actions.filter((a) => !acts.includes(a)));
  const presets: { label: string; acts: string[] }[] = [
    { label: t("只读"), acts: ["list", "read"] },
    { label: t("读写"), acts: ["list", "read", "write", "rename", "move", "copy", "delete"] },
    { label: t("全部"), acts: all },
  ];
  const needId = f.subject_kind === "user" || f.subject_kind === "group";
  const fullPath = joinPath(scope.mount, scope.sub);
  const save = async () => {
    setBusy(true);
    const input = { ...f, path: fullPath, subject_id: needId ? f.subject_id : 0 };
    try { if (rule) await api.updateRule(rule.id, input); else await api.createRule(input); toast(t("已保存")); onSaved(); }
    catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const kinds: { v: SubjectKind; label: string }[] = [
    { v: "everyone", label: t("所有登录用户") }, { v: "group", label: t("某个组") }, { v: "user", label: t("某个用户") }, { v: "guest", label: t("访客") },
  ];
  const effects: { v: "allow" | "deny"; label: string; hint: string }[] = [
    { v: "allow", label: t("允许"), hint: t("给他们上面勾选的操作。") },
    { v: "deny", label: t("禁止"), hint: t("收回上面勾选的操作。用来在已经允许的大范围里挖掉一块，比如允许整个存储、禁止其中的“私密”目录。") },
  ];
  return (
    <Modal wide title={rule ? t("编辑规则") : t("新建规则")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || mounts === null || !f.actions.length || (needId && !f.subject_id)} onClick={save}>{t("保存")}</button>
    </>}>
      <div className="rule-form">
        <section className="rf-sec" aria-labelledby="rf-who">
          <h3 id="rf-who" className="rf-title"><span className="rf-no">1</span>{t("对谁")}</h3>
          <Pills label={t("对谁")} value={f.subject_kind} onChange={(v) => setF({ ...f, subject_kind: v, subject_id: 0 })} options={kinds} />
          {needId && (
            <div className="field rf-narrow">
              <label htmlFor="r-id" className="sr-only">{f.subject_kind === "user" ? t("用户") : t("组")}</label>
              <Select id="r-id" className="select" value={f.subject_id} onChange={(e) => setF({ ...f, subject_id: Number(e.target.value) })}>
                <option value={0} disabled>{f.subject_kind === "user" ? t("选择用户") : t("选择组")}</option>
                {(f.subject_kind === "user" ? users : groups).map((x) => <option key={x.id} value={x.id}>{x.name}</option>)}
              </Select>
            </div>
          )}
          {f.subject_kind === "guest" && <p className="hint">{t("没登录就打开网站的人。要在“设置 → 访客”里开启访客访问才会用到。")}</p>}
        </section>

        <section className="rf-sec" aria-labelledby="rf-where">
          <h3 id="rf-where" className="rf-title"><span className="rf-no">2</span>{t("在哪里")}</h3>
          <div className="rf-where">
            <div className="field">
              <label htmlFor="r-m">{t("存储")}</label>
              <Select id="r-m" className="select" value={scope.mount} onChange={(e) => setScope({ ...scope, mount: e.target.value })}>
                <option value="/">{t("全部存储")}</option>
                {(mounts ?? []).map((m) => <option key={m} value={m}>{m}</option>)}
              </Select>
            </div>
            <div className="field">
              <label htmlFor="r-sub">{t("子目录（可选）")}</label>
              <input id="r-sub" className="input mono" value={scope.sub} placeholder={t("留空表示整个存储")} onChange={(e) => setScope({ ...scope, sub: e.target.value })} spellCheck={false} />
            </div>
          </div>
          <p className="rf-path"><span className="muted">{t("生效范围")}</span><code>{fullPath}</code><span className="muted">{fullPath === "/" ? t("所有文件") : t("和它下面的全部内容")}</span></p>
        </section>

        <section className="rf-sec" aria-labelledby="rf-what">
          <div className="rf-head">
            <h3 id="rf-what" className="rf-title"><span className="rf-no">3</span>{t("能做什么")}</h3>
            <div className="rf-presets" role="group" aria-label={t("快速选择")}>
              {presets.map((p) => {
                const on = p.acts.length === f.actions.length && p.acts.every(has);
                return <button key={p.label} type="button" className={"rf-preset" + (on ? " on" : "")} aria-pressed={on} onClick={() => setActs(p.acts)}>{p.label}</button>;
              })}
              <button type="button" className="rf-preset" onClick={() => setActs([])} disabled={!f.actions.length}>{t("清空")}</button>
            </div>
          </div>
          <div className="rf-groups">
            {groupsShown.map((g) => {
              const acts = g.actions.filter((a) => all.includes(a));
              if (!acts.length) return null;
              const n = acts.filter(has).length;
              return (
                <fieldset key={g.key} className="rf-group">
                  <legend className="sr-only">{g.label()}</legend>
                  <label className="check rf-group-head">
                    <input type="checkbox" checked={n === acts.length} ref={(el) => { if (el) el.indeterminate = n > 0 && n < acts.length; }}
                      onChange={(e) => toggleGroup(acts, e.target.checked)} />
                    <span>{g.label()}</span><span className="muted rf-count">{n}/{acts.length}</span>
                  </label>
                  <div className="chips">
                    {acts.map((a) => (
                      <label key={a} className={"chip-check" + (has(a) ? " on" : "")}>
                        <input type="checkbox" checked={has(a)} onChange={() => toggle(a)} />{actionLabel(a)}
                      </label>
                    ))}
                  </div>
                </fieldset>
              );
            })}
          </div>
        </section>

        <section className="rf-sec" aria-labelledby="rf-eff">
          <h3 id="rf-eff" className="rf-title"><span className="rf-no">4</span>{t("允许还是禁止")}</h3>
          <div className="rf-effects" role="radiogroup" aria-labelledby="rf-eff">
            {effects.map((x) => (
              <button key={x.v} type="button" role="radio" aria-checked={f.effect === x.v} className={"rf-effect " + x.v + (f.effect === x.v ? " on" : "")} onClick={() => setF({ ...f, effect: x.v })}>
                {x.v === "allow" ? <Check aria-hidden="true" /> : <Ban aria-hidden="true" />}
                <span className="col" style={{ gap: 2 }}><b>{x.label}</b><span className="muted">{x.hint}</span></span>
              </button>
            ))}
          </div>
        </section>
      </div>
    </Modal>
  );
}
