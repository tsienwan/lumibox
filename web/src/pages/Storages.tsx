import { Select } from "../components/Select";
import { useEffect, useRef, useState } from "react";
import { ChevronDown, CircleAlert, Copy, Dices, Eye, EyeOff, HardDrive, Lock, Pencil, Plus, Trash2, TriangleAlert } from "lucide-react";
import { IconPicker } from "../components/IconPicker";
import { StorageIcon } from "../components/StorageIcon";
import { api, type ApiError, type DriverInfo, type Field, type Group, type Quota, type Storage, type StorageInput, type UsageReport } from "../api";
import { UsageBars } from "../components/UsageBars";
import { DirField } from "../components/DirField";
import { NamedDirs } from "../components/NamedDirs";
import { useT } from "../i18n";
import { baseName, join, parentOf } from "../paths";
import { recall, remember } from "../remember";
import { CheckChip, Confirm, Modal, Pills, SwitchRow, copyText, toast, toastErr } from "../components/ui";


/** 选择存储类型时的分组和先后；服务器给的 category 不在这里的归到“其他”。 */
/** 随机凭据：24 字节（192 位）随机数，编成 32 个 URL 安全字符。 */
function randomSecret(): string {
  const b = crypto.getRandomValues(new Uint8Array(24));
  return btoa(String.fromCharCode(...b)).replace(/\+/g, "-").replace(/\//g, "_");
}

const DRIVER_GROUPS = [
  { key: "local", label: "本地", hint: "这台服务器上的目录" },
  { key: "cloud", label: "网盘", hint: "个人网盘和云端硬盘" },
  { key: "object", label: "对象存储", hint: "S3 及兼容的对象存储服务" },
  { key: "protocol", label: "网络协议", hint: "通过 FTP、SFTP、SMB、WebDAV 等连接" },
  { key: "virtual", label: "组合与加密", hint: "建在其他存储之上" },
  { key: "other", label: "其他", hint: "" },
];

// 上次查到的用量，按存储编号记：再进来先画旧的（写着“更新于”几点），新的到了只换数字。上限始终用现在的设置，不从这里取。
const USAGE = "storages.usage";
const lastUsage = () => recall<Record<string, UsageReport>>(USAGE) ?? {};
/** 存储改过或删掉之后旧的用量不算数：可能换了桶或账号。 */
function dropUsage(id: number) { const n = { ...lastUsage() }; delete n[String(id)]; remember(USAGE, n); }

export function Storages() {
  const t = useT();
  const [list, setList] = useState<Storage[] | null>(null);
  const [drivers, setDrivers] = useState<DriverInfo[]>([]);
  const [editing, setEditing] = useState<null | { driver: DriverInfo; storage?: Storage }>(null);
  const [picking, setPicking] = useState(false);
  const [deleting, setDeleting] = useState<Storage | null>(null);
  const [iconFor, setIconFor] = useState<Storage | null>(null);

  const [groupNames, setGroupNames] = useState<Record<number, string>>({});
  const [usage, setUsage] = useState(lastUsage);
  const [asking, setAsking] = useState(true); // 正在查用量
  const seq = useRef(0); // 查用量可能要几秒：中间改了存储，或者已经离开这一页，晚到的旧结果不能要
  const loadUsage = (refresh = false) => {
    const n = ++seq.current;
    setAsking(true);
    api.storageUsage(refresh).then((u) => { if (n === seq.current) { remember(USAGE, u); setUsage(u); } }, (e) => { if (n === seq.current) toastErr(e); })
      .finally(() => { if (n === seq.current) setAsking(false); });
  };
  const reload = (names?: Promise<unknown>) => {
    const n = ++seq.current;
    setUsage(lastUsage()); setAsking(true);
    Promise.all([api.storages(), names]).then(([l]) => {
      if (n !== seq.current) return;
      setList(l);
      if (l?.some((s) => s.quota?.show)) loadUsage(); else setAsking(false);
    }, (e) => { if (n === seq.current) { toastErr(e); setAsking(false); } });
  };
  useEffect(() => {
    // 类型名和组名一起等：列表先到的话，会先写成编号、“编辑”是灰的，随后又换掉。这两个读不出来时照样列出存储，退回编号。
    reload(Promise.all([
      api.drivers().then(setDrivers, toastErr),
      api.groups().then((l) => setGroupNames(Object.fromEntries((l ?? []).map((g) => [g.id, g.name]))), toastErr),
    ]));
    return () => { seq.current++; };
  }, []);
  const drv = (slug: string) => drivers.find((d) => d.slug === slug);
  const typeNames = Object.fromEntries(drivers.map((d) => [d.slug, t(d.name)]));

  return (
    <>
      <header className="lb-topbar">
        <div className="grow">
          <h1 className="page-title">{t("存储")}</h1>
          <p className="page-sub">{t("把本地目录、对象存储挂到同一棵目录树上。凭据加密保存，保存后不再显示。")}</p>
        </div>
        <button className="btn primary" onClick={() => setPicking(true)}><Plus />{t("添加存储")}</button>
      </header>
      <div className="lb-content">
        <div className="stack">
          {list === null ? <section className="glass"><div className="lb-empty">…</div></section> : list.length === 0 ? (
            <section className="glass"><div className="lb-empty"><HardDrive /><b>{t("还没有存储")}</b><span>{t("点右上角“添加存储”开始。")}</span></div></section>
          ) : (
            <ul className="st-cards" role="list">
              {list.map((s) => {
                const d = drv(s.driver);
                const shared = (s.groups ?? []).length > 0;
                return (
                  <li className={"glass st-card" + (s.status === "disabled" ? " off" : "")} key={s.id}>
                    <div className="st-head">
                      <button className="st-icon" onClick={() => setIconFor(s)} title={t("更换图标")} aria-label={t("更换图标")}>
                        <StorageIcon slug={s.driver} icon={s.icon} />
                        <span className="st-icon-edit" aria-hidden="true"><Pencil /></span>
                      </button>
                      <div className="st-main">
                        <div className="st-title">
                          <span className="t mono ellipsis">{s.mount_path}</span>
                          {s.status === "ok" ? <span className="badge ok">{t("正常")}</span>
                            : s.status === "disabled" ? <span className="badge off">{t("已停用")}</span>
                              : <span className="badge crit">{t("出错")}</span>}
                        </div>
                        <div className="s">
                          <span>{d ? t(d.name) : s.driver}</span>
                          {s.remark && <span>{s.remark}</span>}
                          {shared && <span><Lock className="ic-inline" aria-hidden="true" />{t("只限：{groups}", { groups: s.groups.map((id) => groupNames[id] ?? "#" + id).join("、") })}</span>}
                        </div>
                      </div>
                      <div className="st-acts">
                        <button className="icon-btn sm bare" onClick={() => d && setEditing({ driver: d, storage: s })} disabled={!d} aria-label={t("编辑")} title={t("编辑")}><Pencil /></button>
                        <button className="icon-btn sm bare" onClick={() => setDeleting(s)} aria-label={t("删除")} title={t("删除")}><Trash2 /></button>
                      </div>
                    </div>
                    {s.error && <div className="st-err"><CircleAlert />{t(s.error)}</div>}
                    {s.quota?.show && !s.disabled && <UsageBars quota={s.quota} usage={usage[String(s.id)]} busy={asking} onRefresh={() => loadUsage(true)} />}
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      </div>

      {picking && (
        <Modal title={t("选择存储类型")} onClose={() => setPicking(false)} wide className="drv-modal">
          {DRIVER_GROUPS.map((g) => {
            const ds = drivers.filter((d) => (DRIVER_GROUPS.some((x) => x.key === d.category) ? d.category : "other") === g.key);
            if (!ds.length) return null;
            return (
              <section className="drv-group" key={g.key} aria-labelledby={"dg-" + g.key}>
                <h3 id={"dg-" + g.key} className="drv-group-title">{t(g.label)}<span className="muted">{t(g.hint)}</span></h3>
                <div className="drv-grid">
                  {ds.map((d) => (
                    // 卡片宽度按最长的名字定（见 .drv-modal），名字一行放得下，所有卡片一样大。
                    <button key={d.slug} className="drv-card" title={t(d.name)} onClick={() => { setPicking(false); setEditing({ driver: d }); }}>
                      <StorageIcon slug={d.slug} />
                      <span className="drv-text">
                        <b className="ellipsis">{t(d.name)}</b>
                        <span className="drv-sub mono ellipsis">{d.slug}</span>
                      </span>
                    </button>
                  ))}
                </div>
              </section>
            );
          })}
        </Modal>
      )}
      {iconFor && <IconDialog storage={iconFor} typeNames={typeNames} onClose={() => setIconFor(null)} onSaved={() => { setIconFor(null); reload(); }} />}
      {editing && <StorageForm driver={editing.driver} storage={editing.storage} typeNames={typeNames} onClose={() => setEditing(null)}
        onBack={editing.storage ? undefined : () => { setEditing(null); setPicking(true); }} onSaved={() => { setEditing(null); reload(); }} />}
      {deleting && (
        <Modal title={t("删除存储")} onClose={() => setDeleting(null)} foot={<>
          <button className="btn" onClick={() => setDeleting(null)}>{t("取消")}</button>
          <button className="btn danger-solid" onClick={async () => {
            try { await api.deleteStorage(deleting.id); dropUsage(deleting.id); toast(t("已删除存储")); setDeleting(null); reload(); } catch (e) { toastErr(e); }
          }}><Trash2 />{t("删除")}</button>
        </>}>
          <p>{t("要删除挂载在 {path} 的存储吗？", { path: deleting.mount_path })}</p>
          <div className="note"><CircleAlert /><span>{t("只删除这里的配置和保存的凭据，不会删除存储里的文件。")}</span></div>
        </Modal>
      )}
    </>
  );
}

// 文件页右键“编辑存储”“更换图标”：按挂载路径找到存储，就地弹出同一个对话框，不离开文件页。
export function StorageQuickEdit({ path, mode, onClose, onSaved }: { path: string; mode: "edit" | "icon"; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [found, setFound] = useState<null | { storage: Storage; drivers: DriverInfo[] }>(null);
  useEffect(() => {
    Promise.all([api.storages(), api.drivers()]).then(([list, drivers]) => {
      const storage = list.find((x) => x.mount_path === path);
      if (!storage) { toastErr(new Error(t("没找到这个存储"))); onClose(); return; }
      setFound({ storage, drivers });
    }).catch((e) => { toastErr(e); onClose(); });
  }, [path]);
  if (!found) return null;
  const typeNames = Object.fromEntries(found.drivers.map((d) => [d.slug, t(d.name)]));
  const driver = found.drivers.find((d) => d.slug === found.storage.driver);
  if (mode === "icon" || !driver) return <IconDialog storage={found.storage} typeNames={typeNames} onClose={onClose} onSaved={onSaved} />;
  return <StorageForm driver={driver} storage={found.storage} typeNames={typeNames} onClose={onClose} onSaved={onSaved} />;
}

/** 只改图标：从列表里点存储的图标打开，保存时其他设置原样提交（凭据留空表示不修改）。 */
function IconDialog({ storage, typeNames, onClose, onSaved }: { storage: Storage; typeNames: Record<string, string>; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [icon, setIcon] = useState(storage.icon ?? "");
  const [busy, setBusy] = useState(false);
  const save = async () => {
    setBusy(true);
    try {
      await api.updateStorage(storage.id, {
        mount_path: storage.mount_path, driver: storage.driver, config: storage.config, remark: storage.remark, icon,
        order: storage.order, cache_ttl: storage.cache_ttl, disabled: storage.disabled, groups: storage.groups ?? [],
      });
      toast(t("图标已更新"));
      onSaved();
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal wide title={t("更换图标")} onClose={onClose} foot={<>
      <span className="grow muted mono ellipsis" style={{ fontSize: 13 }}>{storage.mount_path}</span>
      <button className="btn primary" disabled={busy || icon === (storage.icon ?? "")} onClick={save}>{t("保存")}</button>
    </>}>
      <IconPicker value={icon} slug={storage.driver} typeNames={typeNames} onChange={setIcon} />
    </Modal>
  );
}

function StorageForm({ driver, storage, typeNames, onClose, onSaved, onBack }: { driver: DriverInfo; storage?: Storage; typeNames: Record<string, string>; onClose: () => void; onSaved: () => void; onBack?: () => void }) {
  const t = useT();
  const [icon, setIcon] = useState(storage?.icon ?? "");
  const [iconOpen, setIconOpen] = useState(false);
  // 挂载路径分成“放在哪个目录下”和“名字”两部分填。名字里写了 / 的照样当成多级目录；整个网盘就是这一个存储时名字是 /。
  const [parent, setParent] = useState(storage ? parentOf(storage.mount_path) : "/");
  const [mountName, setMountName] = useState(storage ? baseName(storage.mount_path) || "/" : t(driver.name).replace(/\s+/g, ""));
  const mountSegs = mountName.trim().split(/[/\\]/).filter(Boolean);
  const mount = !mountName.trim() ? "" : mountSegs.length ? join(parent, mountSegs.join("/")) : parent;
  const [remark, setRemark] = useState(storage?.remark ?? "");
  const trashKind = storage?.trash_kind ?? driver.trash;
  const [trash, setTrash] = useState(storage?.trash ? storage.trash === "on" : trashKind === "move");
  const [ttl, setTtl] = useState(String(storage?.cache_ttl ?? 60));
  const [proxy, setProxy] = useState(storage?.proxy ?? "");
  const [proxyUser, setProxyUser] = useState(storage?.proxy_user ?? "");
  const [proxyPass, setProxyPass] = useState("");
  const [disabled, setDisabled] = useState(storage?.disabled ?? false);
  const [limit, setLimit] = useState<number[]>(storage?.groups ?? []);
  const [limited, setLimited] = useState((storage?.groups ?? []).length > 0);
  const [groups, setGroups] = useState<Group[] | null>(null);
  useEffect(() => { api.groups().then((l) => setGroups(l ?? []), toastErr); }, []);
  const [quota, setQuota] = useState<Quota>(storage?.quota ?? { show: false, capacity: 0, class_a: 0, class_b: 0 });
  const [cfg, setCfg] = useState<Record<string, unknown>>(() => {
    const init: Record<string, unknown> = {};
    for (const f of driver.fields) {
      if (f.secret) { init[f.name] = !storage && f.generate === "auto" ? randomSecret() : ""; continue; }
      const v = storage?.config[f.name];
      init[f.name] = v !== undefined ? v : f.type === "bool" ? f.default === "true" : f.default ?? "";
    }
    return init;
  });
  const [busy, setBusy] = useState(false);
  const set = (k: string, v: unknown) => setCfg((c) => ({ ...c, [k]: v }));
  // 能随机生成的凭据默认明文显示，方便当场记下；用户自己输入的口令仍然隐藏。
  const [shown, setShown] = useState<Set<string>>(() => new Set(storage ? [] : driver.fields.filter((f) => f.generate === "auto").map((f) => f.name)));
  const toggleShown = (k: string, on?: boolean) => setShown((s) => { const n = new Set(s); (on ?? !n.has(k)) ? n.add(k) : n.delete(k); return n; });
  const genFields = driver.fields.filter((f) => f.generate);

  const [missing, setMissing] = useState(""); // 目录还不存在：服务器的说明，等用户确认要不要新建
  const save = async (createDir = false) => {
    setBusy(true);
    const config: Record<string, unknown> = {};
    for (const f of driver.fields) {
      const v = cfg[f.name];
      if (f.type === "number") config[f.name] = v === "" ? undefined : Number(v);
      else config[f.name] = v;
    }
    const input: StorageInput = { mount_path: mount, driver: driver.slug, config, remark, icon, order: storage?.order ?? 0, cache_ttl: Number(ttl) || 0, disabled, groups: limited ? limit : [], quota,
      proxy: proxy.trim(), proxy_user: proxyUser.trim(), proxy_password: proxyPass, create_dir: createDir || undefined,
      // 和这类存储的默认一样时存成空：以后默认变了会跟着变。
      trash: trashKind !== "move" && trashKind !== "copy" ? storage?.trash ?? "" : trash === (trashKind === "move") ? "" : trash ? "on" : "off" };
    try {
      const s = storage ? await api.updateStorage(storage.id, input) : await api.createStorage(input);
      if (storage) dropUsage(storage.id);
      if (s.status === "error") toast(t("已保存，但存储没有加载成功：{err}", { err: t(s.error ?? "") }), "err");
      else toast(t("已保存"));
      onSaved();
    } catch (e) {
      if ((e as ApiError).code === "dir_missing") setMissing((e as ApiError).message); else toastErr(e);
    } finally { setBusy(false); }
  };

  const input = (f: Field) => {
    const id = "f-" + f.name;
    const v = cfg[f.name];
    if (f.type === "bool") return (
      <label className="row full" style={{ gap: 12, cursor: "pointer" }} key={f.name}>
        <input type="checkbox" className="switch" checked={!!v} onChange={(e) => set(f.name, e.target.checked)} />
        <span className="col" style={{ gap: 0 }}><span style={{ fontWeight: 560 }}>{t(f.label)}</span>{f.help && <span className="muted" style={{ fontSize: 12.5 }}>{t(f.help)}</span>}</span>
      </label>
    );
    if (f.type === "dir") return <DirField key={f.name} id={id} label={t(f.label)} value={String(v ?? "")} onChange={(p) => set(f.name, p)} required={f.required} hint={f.help ? t(f.help) : undefined} free global />;
    if (f.type === "dirs") return (
      <div className="field full" key={f.name}>
        <span className="label">{t(f.label)}{f.required && <span className="req">*</span>}</span>
        <NamedDirs id={id} label={t(f.label)} value={String(v ?? "")} onChange={(s) => set(f.name, s)} />
        {f.help && <span className="hint">{t(f.help)}</span>}
      </div>
    );
    const isSet = f.secret && storage?.secrets_set.includes(f.name);
    return (
      <div className={"field" + (f.type === "text" || f.help ? " full" : "")} key={f.name}>
        <label htmlFor={id}>{t(f.label)}{f.required && <span className="req">*</span>}</label>
        {f.options ? (
          <Select id={id} className="select" value={String(v)} onChange={(e) => set(f.name, e.target.value)}>
            {f.options.map((o) => <option key={o} value={o}>{o}</option>)}
          </Select>
        ) : f.type === "text" ? (
          <textarea id={id} className="textarea mono" value={String(v ?? "")} onChange={(e) => set(f.name, e.target.value)} />
        ) : f.generate ? (
          <div className="secret-gen">
            <input id={id} className="input mono" type={shown.has(f.name) ? "text" : "password"} autoComplete="new-password" spellCheck={false}
              placeholder={isSet ? t("已保存，留空表示不修改") : f.generate === "auto" ? t("留空会自动生成") : ""} value={String(v ?? "")} onChange={(e) => set(f.name, e.target.value)} />
            <button type="button" className="icon-btn sm" onClick={() => toggleShown(f.name)} aria-label={shown.has(f.name) ? t("隐藏") : t("显示")} title={shown.has(f.name) ? t("隐藏") : t("显示")}>{shown.has(f.name) ? <EyeOff /> : <Eye />}</button>
            <button type="button" className="icon-btn sm" disabled={!v} onClick={() => copyText(String(v))} aria-label={t("复制")} title={t("复制")}><Copy /></button>
            {/* 编辑已有存储时不给生成按钮：换口令或盐会让原来的密文解不开。 */}
            {!isSet && <button type="button" className="btn sm" onClick={() => { set(f.name, randomSecret()); toggleShown(f.name, true); }}><Dices />{t("随机生成")}</button>}
          </div>
        ) : (
          <input id={id} className={"input" + (f.secret ? " mono" : "")} type={f.secret ? "password" : f.type === "number" ? "number" : "text"}
            autoComplete={f.secret ? "new-password" : "off"} spellCheck={false}
            placeholder={isSet ? t("已保存，留空表示不修改") : ""} value={String(v ?? "")} onChange={(e) => set(f.name, e.target.value)} />
        )}
        {isSet && <span className="secret-set">✓ {t("已保存（加密存储，不再显示）")}</span>}
        {f.help && <span className="hint">{t(f.help)}</span>}
      </div>
    );
  };

  return (
    <Modal wide title={storage ? t("编辑存储") : t("添加{name}", { name: t(driver.name) })} onClose={onClose} onBack={onBack} backLabel={t("重新选择存储类型")} foot={<>
      {/* 停用的存储不挂载、文件不显示，但设置和凭据都留着，随时能再打开。 */}
      <label className="foot-switch" title={t("停用后这个存储不挂载、文件不显示，设置和凭据都保留，随时可以再启用")}>
        <input type="checkbox" className="switch" checked={!disabled} onChange={(e) => setDisabled(!e.target.checked)} />
        <span className="col" style={{ gap: 0 }}>
          <span style={{ fontWeight: 560 }}>{t("启用这个存储")}</span>
          <span className="muted" style={{ fontSize: 12 }}>{disabled ? t("停用中：不挂载，文件不显示") : t("关掉后不挂载，设置会保留")}</span>
        </span>
      </label>
      <button className="btn primary" disabled={busy || !mount.startsWith("/") || (limited && !limit.length)} onClick={() => save()}>{t("保存")}</button>
    </>}>
      {missing && <Confirm title={t("新建这个目录吗？")} action={t("新建并保存")} onClose={() => setMissing("")} onConfirm={() => save(true)}>
        <p style={{ overflowWrap: "anywhere" }}>{missing}</p>
        <div className="note warn"><TriangleAlert /><span>{t("它本来应该已经在的话，先别新建：检查路径有没有写错、硬盘或挂进来的目录有没有挂上。不然文件会写到别的地方。")}</span></div>
      </Confirm>}
      <div className="form-grid">
        <h3 className="form-sec first">{t("基本信息")}</h3>
        <div className="field">
          <label htmlFor="mp">{t("名称")}<span className="req">*</span></label>
          <input id="mp" className="input" value={mountName} onChange={(e) => setMountName(e.target.value)} spellCheck={false} autoComplete="off" />
          <span className="hint dir-path">{mount ? t("挂载路径：{path}", { path: mount }) : t("在文件列表里显示的名字")}</span>
        </div>
        <DirField half id="mp-in" label={t("放在哪个目录下")} value={parent} onChange={setParent} free global create={false} />
        <div className="field full">
          <label htmlFor="rk">{t("备注")}</label>
          <input id="rk" className="input" value={remark} onChange={(e) => setRemark(e.target.value)} />
        </div>
        <div className="field full">
          <span className="label">{t("图标")}</span>
          <button type="button" className={"icon-field" + (iconOpen ? " open" : "")} onClick={() => setIconOpen(!iconOpen)} aria-expanded={iconOpen}>
            <StorageIcon slug={driver.slug} icon={icon} size={30} />
            <span className="grow">{icon ? t("自定义图标") : t("默认图标（跟随存储类型）")}</span>
            <span className="muted">{iconOpen ? t("收起") : t("更换")}</span>
            <ChevronDown className="chev" />
          </button>
          {iconOpen && <IconPicker value={icon} slug={driver.slug} typeNames={typeNames} onChange={setIcon} />}
        </div>
        {driver.fields.length > 0 && <h3 className="form-sec">{t("连接设置")}</h3>}
        {driver.fields.map(input)}
        {!storage && genFields.length > 0 && (
          <div className="note warn full"><TriangleAlert /><span>{t("{names}保存后不再显示，服务器也找不回来。请先复制下来，存进密码管理器之类安全的地方：丢了就再也解不开这些数据。", { names: genFields.map((f) => t(f.label)).join(t("、")) })}</span></div>
        )}
        <h3 className="form-sec">{t("高级")}</h3>
        <div className="field full">
          <label htmlFor="ttl">{t("目录缓存")}</label>
          <div className="inline-num">
            <input id="ttl" className="input" type="number" min={0} value={ttl} onChange={(e) => setTtl(e.target.value)} />
            <span>{t("秒")}</span>
            <span className="hint">{t("0 表示不缓存")}</span>
          </div>
        </div>
        {(trashKind === "move" || trashKind === "copy") && (
          <div className="full">
            <SwitchRow checked={trash} onChange={setTrash} label={t("删除的文件先放进回收站")}
              hint={trashKind === "copy" ? t("这类存储移动文件要整份复制，删除大文件会比较慢，还会多占空间，产生请求费用。") : t("放在这个存储自己的 .lumibox-trash 目录里，过期后自动清理。关掉后删除就不能恢复，覆盖文件也不留历史版本。")} />
          </div>
        )}
        {/* 只有走 HTTP 的对象存储和网盘会用它；SFTP、FTP、SMB 这类直接连接的协议用不上 */}
        {(driver.category === "cloud" || driver.category === "object" || !!storage?.proxy) && (
          <>
            <div className="field full">
              <label htmlFor="proxy">{t("出口代理")}</label>
              <input id="proxy" className="input mono" value={proxy} onChange={(e) => setProxy(e.target.value)} placeholder="socks5h://192.0.2.10:1080" autoComplete="off" spellCheck={false} />
              <span className="hint">{t("这个存储的所有出站请求（接口调用、服务器代取的下载和视频）都经这个代理发出，例如让它从线路更好的另一台服务器出去。支持 http、https、socks5、socks5h，内网和公网上的代理都可以。留空表示直接连。")}</span>
            </div>
            {proxy.trim() !== "" && (
              <>
                <div className="field">
                  <label htmlFor="proxy-user">{t("代理用户名")}</label>
                  <input id="proxy-user" className="input" value={proxyUser} onChange={(e) => setProxyUser(e.target.value)} autoComplete="off" spellCheck={false} />
                </div>
                <div className="field">
                  <label htmlFor="proxy-pass">{t("代理密码")}</label>
                  <input id="proxy-pass" className="input mono" type="password" value={proxyPass} onChange={(e) => setProxyPass(e.target.value)} autoComplete="new-password" spellCheck={false}
                    placeholder={storage?.proxy_password_set ? t("已保存，留空表示不修改") : ""} />
                  {storage?.proxy_password_set && <span className="secret-set">✓ {t("已保存（加密存储，不再显示）")}</span>}
                </div>
                <div className="field full"><span className="hint">{t("代理要求认证时填写，不要求就留空；清空用户名表示不用认证。密码加密存进凭据库，保存后不再显示。也可以直接把账号密码写进地址，例如 socks5h://用户名:密码@192.0.2.10:1080，特殊字符要按 URL 编码。")}</span></div>
              </>
            )}
          </>
        )}
        <h3 className="form-sec">{t("访问和用量")}</h3>
        <QuotaFields driver={driver} quota={quota} onChange={setQuota} />
        <fieldset className="field full fieldset">
          <legend className="label">{t("谁能访问")}</legend>
          <Pills label={t("谁能访问")} value={limited ? "groups" : "all"} onChange={(v) => setLimited(v === "groups")}
            options={[{ v: "all", label: t("不限组") }, { v: "groups", label: t("只限指定的组") }]} />
          {limited && (groups === null ? <span className="hint">…</span> : groups.length === 0 ? (
            <span className="hint">{t("还没有组，先到“用户”页新建组。")}</span>
          ) : (
            <div className="chips">
              {groups.map((g) => {
                const on = limit.includes(g.id);
                return (
                  <CheckChip key={g.id} checked={on} onChange={() => setLimit(on ? limit.filter((x) => x !== g.id) : [...limit, g.id])}>{g.name}</CheckChip>
                );
              })}
            </div>
          ))}
          <span className="hint">{limited
            ? t("只有这些组的成员（和管理员）能看到这个存储；其他人和访客一律看不到，权限规则也放不开。组里的人能做什么，仍然按“权限”页的规则。")
            : t("谁能看到、能做什么，完全按“权限”页的规则。")}</span>
        </fieldset>
      </div>
    </Modal>
  );
}

const GiB = 1024 ** 3;
// Cloudflare R2 的免费额度（按账户、按月）：10 GB 存储、100 万次 A 类操作、1000 万次 B 类操作。
const R2_FREE: Quota = { show: true, capacity: 10 * GiB, class_a: 1_000_000, class_b: 10_000_000 };

/** 存储表单里的“用量和额度”：要不要在存储页显示用量，以及对照的上限。 */
function QuotaFields({ driver, quota, onChange }: { driver: DriverInfo; quota: Quota; onChange: (q: Quota) => void }) {
  const t = useT();
  const r2 = driver.slug === "cloudflare-r2";
  const ops = r2 || driver.category === "object";
  const num = (v: string) => Math.max(0, Math.round(Number(v) || 0));
  const toggle = (on: boolean) => {
    if (on && r2 && !quota.capacity && !quota.class_a && !quota.class_b) onChange(R2_FREE);
    else onChange({ ...quota, show: on });
  };
  return (
    <fieldset className="field full fieldset">
      <legend className="label">{t("用量和额度")}</legend>
      <label className="row" style={{ gap: 12, cursor: "pointer" }}>
        <input type="checkbox" className="switch" checked={quota.show} onChange={(e) => toggle(e.target.checked)} />
        <span style={{ fontWeight: 560 }}>{t("在存储页显示用量")}</span>
      </label>
      {quota.show && (
        <div className="form-grid" style={{ marginTop: 8 }}>
          <div className="field">
            <label htmlFor="q-cap">{t("容量上限（GB）")}</label>
            <input id="q-cap" className="input" type="number" min={0} step="any" value={quota.capacity ? +(quota.capacity / GiB).toFixed(2) : ""}
              placeholder={t("用存储报告的总容量")} onChange={(e) => onChange({ ...quota, capacity: Math.round((Number(e.target.value) || 0) * GiB) })} />
          </div>
          {ops && <>
            <div className="field">
              <label htmlFor="q-a">{t("每月 A 类操作上限")}</label>
              <input id="q-a" className="input" type="number" min={0} value={quota.class_a || ""} placeholder={t("不设")} onChange={(e) => onChange({ ...quota, class_a: num(e.target.value) })} />
            </div>
            <div className="field">
              <label htmlFor="q-b">{t("每月 B 类操作上限")}</label>
              <input id="q-b" className="input" type="number" min={0} value={quota.class_b || ""} placeholder={t("不设")} onChange={(e) => onChange({ ...quota, class_b: num(e.target.value) })} />
            </div>
          </>}
        </div>
      )}
      <span className="hint">{r2
        ? t("默认填的是 R2 的免费额度：每月 10 GB 存储、100 万次 A 类操作（写入、列目录）、1000 万次 B 类操作（读取），按整个账户计算。要看到实际用量，还要填上面的“用量查询令牌”。")
        : t("网盘一般会报告已用空间和总容量；不报告用量的存储只能看到你设的上限。用量每 10 分钟最多查询一次。")}</span>
    </fieldset>
  );
}
