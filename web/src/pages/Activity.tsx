// 操作记录：谁在什么时候从哪里做了什么，只有管理员能看（见 gateway/activity.go）。
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { ChevronRight, CircleAlert, FileText, HardDrive, History, KeyRound, ListChecks, ScrollText, Search, Settings as SettingsIcon, Share2, UsersRound } from "lucide-react";
import { useSearchParams } from "react-router-dom";
import { api, type ActivityEvent, type AdminUser } from "../api";
import { useT } from "../i18n";
import { recall, remember } from "../remember";
import { DaysDialog } from "../components/DaysDialog";
import { Select } from "../components/Select";
import { Empty, Modal, PageHead, fmtUnix, toast } from "../components/ui";
import { taskKinds } from "./Tasks";

type T = (s: string, vars?: Record<string, string | number>) => string;

/** 每种动作怎么称呼。新增动作时这里也要加，TestEveryWriteIsLogged 会检查。 */
const actions = (t: T): Record<string, string> => ({
  "auth.setup": t("创建管理员账号"), "auth.login": t("登录"), "auth.fail": t("验证没有通过"), "auth.logout": t("退出登录"),
  "auth.password": t("修改自己的密码"), "auth.totp_on": t("开启两步验证"), "auth.totp_off": t("关闭两步验证"), "auth.recovery": t("重新生成恢复码"),
  "auth.passkey_add": t("添加 Passkey"), "auth.passkey_remove": t("删除 Passkey"), "auth.app_add": t("新建应用密码"), "auth.app_update": t("修改应用密码"), "auth.app_remove": t("吊销应用密码"),
  "auth.token_add": t("新建 API 令牌"), "auth.token_update": t("修改 API 令牌"), "auth.token_remove": t("吊销 API 令牌"), "auth.oidc_link": t("绑定单点登录"), "auth.oidc_unlink": t("解绑单点登录"),
  "auth.session_revoke": t("让设备退出登录"),
  "file.upload": t("上传"), "file.receive": t("用收文件链接上传"), "file.mkdir": t("新建文件夹"), "file.rename": t("重命名"), "file.copy": t("复制"), "file.move": t("移动"), "file.extract": t("解压"), "file.compress": t("压缩"),
  "file.offline": t("离线下载"), "file.trash": t("移到回收站"), "file.delete": t("删除"), "file.restore": t("从回收站恢复"), "file.purge": t("彻底删除"), "file.empty": t("清空回收站"),
  "file.version_restore": t("换回历史版本"), "file.version_remove": t("删除历史版本"),
  "share.create": t("创建分享"), "share.update": t("修改分享"), "share.delete": t("删除分享"),
  "share.receive_create": t("创建收文件链接"), "share.receive_update": t("修改收文件链接"), "share.receive_delete": t("删除收文件链接"),
  "user.create": t("新建用户"), "user.update": t("修改用户"), "user.delete": t("删除用户"), "user.group_save": t("保存用户组"), "user.group_delete": t("删除用户组"),
  "user.rule_save": t("保存权限规则"), "user.rule_delete": t("删除权限规则"), "user.meta_save": t("保存目录设置"), "user.meta_delete": t("删除目录设置"),
  "storage.create": t("添加存储"), "storage.update": t("修改存储"), "storage.delete": t("删除存储"),
  "setting.save": t("修改设置"), "setting.index_build": t("建立索引"), "setting.index_clear": t("清空索引"), "setting.revoke_links": t("作废全部链接"),
  "setting.schedule": t("保存定时任务"), "setting.schedule_delete": t("删除定时任务"), "setting.schedule_run": t("立即运行定时任务"),
  "setting.backup": t("下载备份"), "setting.restore": t("上传备份准备还原"), "setting.upgrade": t("升级程序"),
  "task.cancel": t("取消任务"), "task.retry": t("重试任务"),
  "task.pause": t("暂停下载"), "task.resume": t("继续下载"),
});

const groups = (t: T): Record<string, { label: string; icon: ReactNode }> => ({
  auth: { label: t("登录和账号"), icon: <KeyRound /> }, file: { label: t("文件"), icon: <FileText /> }, share: { label: t("分享"), icon: <Share2 /> },
  user: { label: t("用户和权限"), icon: <UsersRound /> }, storage: { label: t("存储"), icon: <HardDrive /> },
  setting: { label: t("设置和维护"), icon: <SettingsIcon /> }, task: { label: t("任务"), icon: <ListChecks /> },
});

const vias = (t: T): Record<string, string> => ({
  web: t("网页"), token: t("API 令牌"), mcp: t("AI 客户端"), webdav: "WebDAV", share: t("分享链接"), system: t("程序自己"),
});

/** detail 里的固定值怎么说。 */
const details = (t: T): Record<string, Record<string, string>> => ({
  "auth.login": { totp: t("密码加动态码"), passkey: "Passkey", oidc: t("单点登录") },
  "auth.fail": {
    password: t("密码不对"), name: t("用户名不存在"), code: t("动态码不对"), passkey: t("Passkey 验证没有通过"), oidc: t("单点登录失败"),
    token: t("API 令牌无效"), app: t("应用密码不对"), folder: t("目录密码不对"), share: t("分享密码不对"), receive: t("收文件链接的密码不对"),
  },
  "user.update": { password: t("重设了密码") },
  "user.rule_save": { allow: t("允许"), deny: t("禁止") }, "user.rule_delete": { allow: t("允许"), deny: t("禁止") },
  "setting.schedule": { enabled: t("启用"), disabled: t("停用") }, "file.trash": { sync: t("定时同步") },
  "setting.save": { webhook: "Webhook", telegram: "Telegram", feishu: t("飞书"), email: t("邮件"), push: t("手机和电脑") },
  "storage.update": { enabled: t("启用"), disabled: t("停用") },
});

const sections = (t: T): Record<string, string> => ({
  site: t("站点"), logo: t("站点标志"), guest: t("访客"), login: t("登录有效期"), links: t("签名链接"), tasks: t("任务并发"), index: t("搜索索引"),
  notify: t("通知"), trash: t("回收站保留时间"), activity: t("操作记录保留时间"), versions: t("历史版本"), limits: t("限速"), traffic: t("每月额度"), oidc: t("单点登录"), offline: t("离线下载"), update: t("升级方式"),
});

/** 对象是哪些：一个写名字，多个写第一个和总数。 */
function objects(t: T, e: ActivityEvent): string {
  const name = (s: string) => (e.action === "setting.save" ? sections(t)[s] ?? s : e.action.startsWith("setting.schedule") ? t(s) : s);
  if (!e.targets.length) return e.n > 1 ? t("{n} 项", { n: e.n }) : "";
  if (e.n <= 1) return name(e.targets[0]);
  // 批量重命名和离线下载记的是目录，个数是里面的项数。
  if (e.targets.length === 1 && (e.action === "file.rename" || e.action === "file.offline")) return t("{path}（{n} 项）", { path: e.targets[0], n: e.n });
  if (e.action === "auth.fail") return name(e.targets[0]);
  return t("{name} 等 {n} 项", { name: name(e.targets[0]), n: e.n });
}

/** 应用密码、API 令牌改了什么。detail 是 JSON，只有改过的几项（见 gateway/token.go 的 credentialChange）。 */
function changes(t: T, detail: string): string {
  let c: { name?: string; paths?: (string[] | null)[]; read_only?: boolean; allow_settings?: boolean; expires_at?: number[] };
  try { c = JSON.parse(detail); } catch { return detail; }
  // 每一项都是整句的词条，“全部”“不过期”写在句子里：拿别处的标签拼起来，英文读不通。
  const folders = ([old, now]: (string[] | null)[]) => {
    const list = (l: string[] | null) => l?.join(", ") || "—";
    return old?.includes("/") ? t("目录：全部 → {b}", { b: list(now) }) : now?.includes("/") ? t("目录：{a} → 全部", { a: list(old) }) : t("目录：{a} → {b}", { a: list(old), b: list(now) });
  };
  const expiry = ([old, now]: number[]) =>
    !old ? t("有效期：不过期 → {b}", { b: fmtUnix(now) }) : !now ? t("有效期：{a} → 不过期", { a: fmtUnix(old) }) : t("有效期：{a} → {b}", { a: fmtUnix(old), b: fmtUnix(now) });
  return [
    c.name && t("改名为 {name}", { name: c.name }),
    c.paths && folders(c.paths),
    c.read_only !== undefined && (c.read_only ? t("改成只读") : t("取消只读")),
    c.allow_settings !== undefined && (c.allow_settings ? t("改成允许修改设置") : t("不再允许修改设置")),
    c.expires_at && expiry(c.expires_at),
  ].filter(Boolean).join(" · ");
}

/** 一句话说明这条记录。 */
function describe(t: T, e: ActivityEvent): string {
  const what = objects(t, e);
  if (e.action === "auth.app_update" || e.action === "auth.token_update") return [what, changes(t, e.detail)].filter(Boolean).join(" · ");
  const detail = details(t)[e.action]?.[e.detail] ?? (e.action.startsWith("task.") ? taskKinds(t)[e.detail] : undefined) ?? e.detail;
  if (["file.rename", "file.copy", "file.move", "file.extract", "file.compress"].includes(e.action) && detail) return what + " → " + detail;
  if (e.action === "file.offline" && detail) return detail + " → " + what;
  if (e.action === "auth.fail" && e.n > 1) return [detail, what, t("连续 {n} 次", { n: e.n })].filter(Boolean).join(" · ");
  return [what, detail].filter(Boolean).join(" · ");
}

export function Activity() {
  const t = useT();
  const [list, setList] = useState<ActivityEvent[] | null>(null);
  const [next, setNext] = useState(0);
  const [days, setDays] = useState<number | null>(null); // 没读到之前不能说“一直保留”，也不能拿去当“保留时间”的当前值
  const [err, setErr] = useState("");
  const [q, setQ] = useState("");
  const [params] = useSearchParams();
  const [group, setGroup] = useState(params.get("g") ?? ""); // 通知里的链接会带上类别
  const [user, setUser] = useState("");
  const [users, setUsers] = useState<AdminUser[]>([]);
  const [dialog, setDialog] = useState<"days" | ActivityEvent | null>(null);
  const seq = useRef(0);
  const text = q.trim();
  const putDays = (d: number) => { remember("activity.days", d); setDays(d); };

  const load = useCallback(async (before = 0) => {
    const n = ++seq.current;
    try {
      const r = await api.activity({ q: text, group, user, before });
      if (n !== seq.current) return;
      setList((old) => (before ? [...(old ?? []), ...r.items] : r.items));
      setNext(r.next); putDays(r.days); setErr("");
    } catch (e) { if (n === seq.current) setErr((e as Error).message); }
  }, [text, group, user]);
  // 边输入边筛选，停下来 250 毫秒再查。
  useEffect(() => {
    const id = window.setTimeout(() => load(), text ? 250 : 0);
    return () => clearTimeout(id);
  }, [load, text]);
  useEffect(() => { api.users().then((l) => setUsers(l ?? []), () => undefined); }, []);

  const items = list ?? [];
  const keep = days ?? recall<number>("activity.days"); // 副标题先照上次的写；一次都没读到过时空着，占住这一行
  const act = actions(t), grp = groups(t), via = vias(t);
  const who = (e: ActivityEvent) => e.user || (e.via === "system" ? "" : t("没有账号"));
  const from = (e: ActivityEvent) => via[e.via] ?? e.via;

  return (
    <>
      <PageHead title={t("操作记录")} sub={keep === undefined ? "\u00a0" : keep ? t("谁在什么时候做了什么，保留 {n} 天。", { n: keep }) : t("谁在什么时候做了什么，一直保留。")}>
        <div className="searchbox short line" role="search">
          <Search aria-hidden="true" />
          <input className="input" type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("搜路径、名字、IP")} aria-label={t("搜路径、名字、IP")} />
        </div>
        <Select className="filter" value={group} onChange={(e) => setGroup(e.target.value)} aria-label={t("操作")}>
          <option value="">{t("所有操作")}</option>
          {Object.entries(grp).map(([k, g]) => <option key={k} value={k}>{g.label}</option>)}
        </Select>
        <Select className="filter" value={user} onChange={(e) => setUser(e.target.value)} aria-label={t("用户")}>
          <option value="">{t("所有人")}</option>
          {users.map((u) => <option key={u.id} value={u.id}>{u.name}</option>)}
          <option value="0">{t("没有账号")}</option>
        </Select>
        <button className="btn" disabled={days === null} onClick={() => setDialog("days")}><History />{t("保留时间")}</button>
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          <section className="glass" aria-label={t("操作记录")}>
            {list === null ? (err ? null : <Empty />) : !items.length ? (
              text || group || user ? <Empty icon={<Search />} title={t("没有符合条件的记录")} /> : <Empty icon={<ScrollText />} title={t("还没有操作记录")} />
            ) : <>
              <ul className="rows" role="list">
                {items.map((e) => (
                  <li key={e.id}>
                    <button className="rows-item rows-btn" onClick={() => setDialog(e)}>
                      <span className={"rows-ic line" + (e.action === "auth.fail" ? " crit" : "")} aria-hidden="true">{e.action === "auth.fail" ? <CircleAlert /> : grp[e.action.split(".")[0]]?.icon}</span>
                      <span className="rows-main">
                        <b className="ellipsis">{act[e.action] ?? e.action}</b>
                        {describe(t, e) && <span className="muted ellipsis">{describe(t, e)}</span>}
                      </span>
                      <span className="rows-side num">
                        <span>{fmtUnix(e.at)}</span>
                        <span className="muted">{[who(e), from(e)].filter(Boolean).join(" · ")}</span>
                      </span>
                      <span className="rows-acts" aria-hidden="true"><ChevronRight className="chev" /></span>
                    </button>
                  </li>
                ))}
              </ul>
              {next > 0 && <div className="rows-more"><button className="btn sm" onClick={() => load(next)}>{t("显示更多")}</button></div>}
            </>}
          </section>
        </div>
      </div>
      {dialog === "days" && days !== null && <DaysDialog section="activity" label={t("记录保留多少天")} zero={t("0 表示一直保留")} days={days}
        onClose={() => setDialog(null)} onSaved={(d) => { putDays(d); setDialog(null); toast(t("已保存")); }} />}
      {dialog && dialog !== "days" && <Detail e={dialog} title={act[dialog.action] ?? dialog.action} who={who(dialog)} from={from(dialog)} onClose={() => setDialog(null)} />}
    </>
  );
}

function Detail({ e, title, who, from, onClose }: { e: ActivityEvent; title: string; who: string; from: string; onClose: () => void }) {
  const t = useT();
  const many = e.targets.length > 1;
  const line = describe(t, e);
  const row = (k: string, v: string, mono = false) => v && <li><span className="muted">{k}</span><span className={"grow wrap" + (mono ? " mono" : "")}>{v}</span></li>;
  return (
    <Modal title={title} onClose={onClose} foot={<button className="btn primary" onClick={onClose}>{t("关闭")}</button>}>
      <ul className="kv-list facts">
        {row(t("时间"), fmtUnix(e.at))}
        {row(t("用户"), who)}
        {row(t("来自"), e.client ? from + " · " + e.client : from)}
        {row(t("IP 地址"), e.ip, true)}
        {row(t("内容"), line)}
      </ul>
      {many && <div className="field">
        <span className="label">{e.n > e.targets.length ? t("共 {n} 项，记下了前 {m} 项", { n: e.n, m: e.targets.length }) : t("共 {n} 项", { n: e.n })}</span>
        <ul className="path-list" role="list">{e.targets.map((p, i) => <li key={i}>{p}</li>)}</ul>
      </div>}
    </Modal>
  );
}
