// 管理：用户和组。
import { Select } from "../components/Select";
import { useCallback, useEffect, useState } from "react";
import { CircleAlert, Pencil, Plus, Trash2, Users as UsersIcon } from "lucide-react";
import { api, type AdminUser, type Group, type UserInput } from "../api";
import { useT } from "../i18n";
import { DirField } from "../components/DirField";
import { CheckChip, Confirm, Empty, Modal, PageHead, Pills, SwitchRow, fmtUnix, toast, toastErr } from "../components/ui";

export function Users() {
  const t = useT();
  const [tab, setTab] = useState<"users" | "groups">("users");
  const [users, setUsers] = useState<AdminUser[] | null>(null);
  const [groups, setGroups] = useState<Group[] | null>(null);
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState<AdminUser | "new" | null>(null);
  const [deleting, setDeleting] = useState<AdminUser | null>(null);
  const [gEditing, setGEditing] = useState<Group | "new" | null>(null);
  const [gDeleting, setGDeleting] = useState<Group | null>(null);
  const reload = useCallback(() => {
    // 用户和组一起换：分开换的话，组名会先写成“#编号”再变过来。哪个读不出来，就留着它原来的。
    let bad = "";
    const fail = (e: unknown) => { bad ||= (e as Error).message; return null; };
    Promise.all([api.users().then((l) => l ?? [], fail), api.groups().then((l) => l ?? [], fail)]).then(([us, gs]) => {
      if (us) setUsers(us);
      if (gs) setGroups(gs);
      setErr(bad);
    });
  }, []);
  useEffect(() => { reload(); }, [reload]);
  const gname = (id: number) => groups?.find((g) => g.id === id)?.name ?? "#" + id;

  return (
    <>
      <PageHead title={t("用户")} sub={t("账号、角色、根目录和所属的组。授权按“权限”页的规则判定。")}>
        <Pills label={t("分类")} value={tab} onChange={setTab} options={[{ v: "users", label: t("用户") }, { v: "groups", label: t("组") }]} />
        {tab === "users"
          ? <button className="btn primary" onClick={() => setEditing("new")}><Plus />{t("新建用户")}</button>
          : <button className="btn primary" onClick={() => setGEditing("new")}><Plus />{t("新建组")}</button>}
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          <section className="glass">
            {(tab === "users" ? users : groups) === null && err ? null : tab === "users" ? (users === null ? <Empty /> : users.length === 0 ? <Empty icon={<UsersIcon />} title={t("没有用户")} /> : (
              <div className="table-wrap">
                <table className="table data">
                  <caption className="sr-only">{t("用户列表")}</caption>
                  <thead>
                    <tr>
                      <th scope="col">{t("用户名")}</th><th scope="col">{t("角色")}</th><th scope="col" className="hide-sm">{t("根目录")}</th>
                      <th scope="col" className="hide-sm">{t("组")}</th><th scope="col" className="hide-sm">{t("安全")}</th><th scope="col">{t("状态")}</th>
                      <th scope="col"><span className="sr-only">{t("操作")}</span></th>
                    </tr>
                  </thead>
                  <tbody>
                    {users.map((u) => (
                      <tr key={u.id}>
                        <td><div className="row" style={{ gap: 10 }}><span className="avatar sm" aria-hidden="true">{u.name.slice(0, 1).toUpperCase()}</span><b className="ellipsis">{u.name}</b></div></td>
                        <td>{u.role === "admin" ? <span className="badge plain accent">{t("管理员")}</span> : <span className="badge plain">{t("普通用户")}</span>}</td>
                        <td className="hide-sm mono">{u.root || "/"}</td>
                        <td className="hide-sm">{(u.groups ?? []).map(gname).join("、") || <span className="muted">—</span>}</td>
                        <td className="hide-sm muted" style={{ fontSize: 12.5 }}>{[u.totp && t("动态码"), u.passkeys > 0 && t("{n} 个 Passkey", { n: u.passkeys })].filter(Boolean).join(" · ") || "—"}</td>
                        <td>{u.disabled ? <span className="badge off">{t("已停用")}</span> : <span className="badge ok">{t("正常")}</span>}</td>
                        <td className="right">
                          <span className="row" style={{ gap: 4, justifyContent: "flex-end" }}>
                            <button className="icon-btn sm" onClick={() => setEditing(u)} aria-label={t("编辑 {name}", { name: u.name })} title={t("编辑")}><Pencil /></button>
                            <button className="icon-btn sm" onClick={() => setDeleting(u)} aria-label={t("删除 {name}", { name: u.name })} title={t("删除")}><Trash2 /></button>
                          </span>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )) : groups === null ? <Empty /> : groups.length === 0 ? <Empty icon={<UsersIcon />} title={t("还没有组")}>{t("把用户放进组，就能一次给一批人授权。")}</Empty> : (
              <div className="table-wrap">
                <table className="table data">
                  <caption className="sr-only">{t("组列表")}</caption>
                  <thead><tr><th scope="col">{t("名称")}</th><th scope="col">{t("成员")}</th><th scope="col"><span className="sr-only">{t("操作")}</span></th></tr></thead>
                  <tbody>
                    {groups.map((g) => {
                      const members = (users ?? []).filter((u) => u.groups?.includes(g.id));
                      return (
                        <tr key={g.id}>
                          <td><b>{g.name}</b></td>
                          <td className="muted">{members.map((u) => u.name).join("、") || "—"}</td>
                          <td className="right">
                            <span className="row" style={{ gap: 4, justifyContent: "flex-end" }}>
                              <button className="icon-btn sm" onClick={() => setGEditing(g)} aria-label={t("编辑 {name}", { name: g.name })} title={t("编辑")}><Pencil /></button>
                              <button className="icon-btn sm" onClick={() => setGDeleting(g)} aria-label={t("删除 {name}", { name: g.name })} title={t("删除")}><Trash2 /></button>
                            </span>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>
        </div>
      </div>
      {editing && <UserForm user={editing === "new" ? undefined : editing} groups={groups} onClose={() => setEditing(null)} onSaved={() => { setEditing(null); reload(); }} />}
      {deleting && (
        <Confirm title={t("删除用户")} action={t("删除")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteUser(deleting.id); toast(t("已删除用户")); reload(); }}>
          <p>{t("要删除用户“{name}”吗？他的分享和应用密码会一起失效，存储里的文件不受影响。", { name: deleting.name })}</p>
        </Confirm>
      )}
      {gEditing && <GroupForm group={gEditing === "new" ? undefined : gEditing} onClose={() => setGEditing(null)} onSaved={() => { setGEditing(null); reload(); }} />}
      {gDeleting && (
        <Confirm title={t("删除组")} action={t("删除")} danger onClose={() => setGDeleting(null)}
          onConfirm={async () => { await api.deleteGroup(gDeleting.id); toast(t("已删除组")); reload(); }}>
          <p>{t("要删除组“{name}”吗？针对这个组的授权规则会一起删除。", { name: gDeleting.name })}</p>
        </Confirm>
      )}
    </>
  );
}

function UserForm({ user, groups, onClose, onSaved }: { user?: AdminUser; groups: Group[] | null; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [f, setF] = useState<UserInput>({
    name: user?.name ?? "", password: "", role: user?.role ?? "user", root: user?.root ?? "/", disabled: user?.disabled ?? false, groups: user?.groups ?? [],
  });
  const [busy, setBusy] = useState(false);
  const set = <K extends keyof UserInput>(k: K, v: UserInput[K]) => setF((x) => ({ ...x, [k]: v }));
  const toggleGroup = (id: number) => set("groups", f.groups.includes(id) ? f.groups.filter((x) => x !== id) : [...f.groups, id]);
  const save = async () => {
    setBusy(true);
    try {
      if (user) await api.updateUser(user.id, f); else await api.createUser(f);
      toast(t("已保存")); onSaved();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const pwdOk = user ? f.password === "" || f.password.length >= 8 : f.password.length >= 8;
  return (
    <Modal wide title={user ? t("编辑用户") : t("新建用户")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || !f.name.trim() || !pwdOk || !f.root.startsWith("/")} onClick={save}>{t("保存")}</button>
    </>}>
      <div className="form-grid">
        <div className="field">
          <label htmlFor="u-n">{t("用户名")}<span className="req">*</span></label>
          <input id="u-n" className="input" value={f.name} onChange={(e) => set("name", e.target.value)} autoComplete="off" autoFocus={!user} />
        </div>
        <div className="field">
          <label htmlFor="u-p">{user ? t("重设密码") : t("密码")}{!user && <span className="req">*</span>}</label>
          <input id="u-p" className="input" type="password" autoComplete="new-password" value={f.password} onChange={(e) => set("password", e.target.value)}
            placeholder={user ? t("留空表示不修改") : ""} />
          <span className="hint" style={!pwdOk && f.password ? { color: "var(--crit)" } : undefined}>{t("至少 8 个字符")}</span>
        </div>
        <div className="field">
          <label htmlFor="u-r">{t("角色")}</label>
          <Select id="u-r" className="select" value={f.role} onChange={(e) => set("role", e.target.value as UserInput["role"])}>
            <option value="user">{t("普通用户")}</option>
            <option value="admin">{t("管理员")}</option>
          </Select>
          {f.role === "admin" && <span className="hint">{t("管理员不受授权规则限制，能管理所有设置。")}</span>}
        </div>
        <DirField half id="u-root" label={t("根目录")} value={f.root} onChange={(p) => set("root", p)} hint={t("用户看到的“全部文件”就是这个目录。")} free global />
        <fieldset className="field full fieldset">
          <legend className="label">{t("所属的组")}</legend>
          {groups === null ? <span className="muted">…</span> : groups.length === 0 ? <span className="muted">{t("还没有组，可以在“组”里新建。")}</span> : (
            <div className="chips">
              {groups.map((g) => <CheckChip key={g.id} checked={f.groups.includes(g.id)} onChange={() => toggleGroup(g.id)}>{g.name}</CheckChip>)}
            </div>
          )}
        </fieldset>
        <div className="full">
          <SwitchRow checked={!f.disabled} onChange={(v) => set("disabled", !v)} label={t("启用")} hint={t("停用后不能登录，已登录的会话也会失效。")} />
        </div>
        {user && <p className="full muted" style={{ fontSize: 12.5 }}>{t("创建于 {time}", { time: fmtUnix(user.created_at) })}</p>}
      </div>
    </Modal>
  );
}

function GroupForm({ group, onClose, onSaved }: { group?: Group; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [name, setName] = useState(group?.name ?? "");
  const [busy, setBusy] = useState(false);
  const save = async () => {
    setBusy(true);
    try { if (group) await api.updateGroup(group.id, name.trim()); else await api.createGroup(name.trim()); toast(t("已保存")); onSaved(); }
    catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal title={group ? t("编辑组") : t("新建组")} onClose={onClose} foot={<>
      <button className="btn primary" disabled={busy || !name.trim()} onClick={save}>{t("保存")}</button>
    </>}>
      <form className="field" onSubmit={(e) => { e.preventDefault(); if (name.trim()) save(); }}>
        <label htmlFor="g-n">{t("名称")}</label>
        <input id="g-n" className="input" value={name} onChange={(e) => setName(e.target.value)} maxLength={60} autoFocus />
      </form>
    </Modal>
  );
}
