// 我的分享（管理员可以看全部）：状态、访问次数、到期时间；可以修改、删除、复制链接。
import { useCallback, useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { CircleAlert, History, Link2, Lock, Pencil, Plus, QrCode, Share2, Trash2 } from "lucide-react";
import { api, shareLink, type Share } from "../api";
import { useT } from "../i18n";
import { baseName } from "../paths";
import { QRDialog } from "../components/QR";
import { RowActions } from "../components/RowActions";
import { ShareDetails } from "../components/ShareDetails";
import { ShareDialog } from "../components/ShareDialog";
import { ReceiveLinks } from "./ReceiveLinks";
import { Confirm, Empty, PageHead, Pills, copyText, fmtUnix, toast } from "../components/ui";

export function Shares({ admin }: { admin: boolean }) {
  const t = useT();
  const [params, setParams] = useSearchParams();
  const tab = params.get("t") === "receive" ? "receive" : "share";
  const [all, setAll] = useState(false);
  const [creating, setCreating] = useState(false);
  return (
    <>
      <PageHead title={t("分享")} sub={tab === "share" ? t("在文件页选中文件后点“分享”，或在文件的菜单里点“分享”，就能创建链接。") : t("把链接发给别人，不用账号就能往你指定的目录里上传。")}>
        {tab === "receive" && <button className="btn primary" onClick={() => setCreating(true)}><Plus />{t("新建")}</button>}
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          <div className="tab-row">
            <Pills label={t("分享")} value={tab} onChange={(v) => setParams(v === "receive" ? { t: v } : {}, { replace: true })} options={[{ v: "share", label: t("发文件") }, { v: "receive", label: t("收文件") }]} />
            {admin && <Pills label={t("范围")} value={all ? "all" : "mine"} onChange={(v) => setAll(v === "all")} options={[{ v: "mine", label: t("我的") }, { v: "all", label: t("全部") }]} />}
          </div>
          {tab === "share" ? <SentShares all={admin && all} /> : <ReceiveLinks all={admin && all} creating={creating} onCreated={() => setCreating(false)} />}
        </div>
      </div>
    </>
  );
}

function SentShares({ all }: { all: boolean }) {
  const t = useT();
  const [list, setList] = useState<Share[] | null>(null);
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState<Share | null>(null);
  const [deleting, setDeleting] = useState<Share | null>(null);
  const [opened, setOpened] = useState<Share | null>(null);
  const [qr, setQR] = useState<Share | null>(null);
  const reload = useCallback(() => {
    api.shares(all).then((l) => { setList(l ?? []); setErr(""); }, (e) => setErr((e as Error).message));
  }, [all]);
  useEffect(() => { setList(null); reload(); }, [reload]);

  const status = (s: Share) => {
    if (s.disabled) return <span className="badge off">{t("已停用")}</span>;
    if (!s.valid) {
      const why = s.expires_at && s.expires_at * 1000 < Date.now() ? t("已过期") : s.max_access && s.accessed >= s.max_access ? t("次数用完") : t("已失效");
      return <span className="badge crit">{why}</span>;
    }
    return <span className="badge ok">{t("有效")}</span>;
  };

  return (
    <>
      {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
      <section className="glass">
        {list === null ? <Empty /> : list.length === 0 ? (
          <Empty icon={<Share2 />} title={t("还没有分享")}>{t("在文件页选中文件后点“分享”，或在文件的菜单里点“分享”，就能创建链接。")}</Empty>
        ) : (
          <div className="table-wrap">
            <table className="table data">
              <caption className="sr-only">{t("分享列表")}</caption>
              <thead>
                <tr>
                  <th scope="col">{t("内容")}</th>
                  {all && <th scope="col">{t("创建者")}</th>}
                  <th scope="col">{t("状态")}</th>
                  <th scope="col" className="hide-sm">{t("访问次数")}</th>
                  <th scope="col" className="hide-sm">{t("到期时间")}</th>
                  <th scope="col"><span className="sr-only">{t("操作")}</span></th>
                </tr>
              </thead>
              <tbody>
                {list.map((s) => (
                  <tr key={s.id}>
                    <td>
                      <div className="col" style={{ gap: 2, minWidth: 0 }}>
                        <span className="row" style={{ gap: 6, minWidth: 0 }}>
                          {s.has_password && <Lock className="ic-inline" aria-label={t("有密码")} />}
                          <button className="link ellipsis mono" title={s.paths.join("\n")} onClick={() => setOpened(s)}>{s.paths[0]}{s.paths.length > 1 ? " " + t("等 {n} 项", { n: s.paths.length }) : ""}</button>
                        </span>
                        <span className="muted mono ellipsis" style={{ fontSize: 12 }}>/@s/{s.id}{s.remark ? " · " + s.remark : ""}</span>
                      </div>
                    </td>
                    {all && <td>{s.creator ?? ""}</td>}
                    <td>{status(s)}</td>
                    <td className="hide-sm num">{s.max_access ? `${s.accessed} / ${s.max_access}` : s.accessed}</td>
                    <td className="hide-sm num">{s.expires_at ? fmtUnix(s.expires_at) : t("不限")}</td>
                    <td className="right">
                      <RowActions name={s.paths[0]} items={[
                        { label: t("复制链接"), icon: <Link2 />, onClick: () => copyText(shareLink(s.id), t("已复制链接")) },
                        { label: t("二维码"), icon: <QrCode />, onClick: () => setQR(s) },
                        { label: t("访问记录"), icon: <History />, onClick: () => setOpened(s) },
                        { label: t("修改"), icon: <Pencil />, onClick: () => setEditing(s) },
                        { label: t("删除"), icon: <Trash2 />, danger: true, onClick: () => setDeleting(s) },
                      ]} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {opened && <ShareDetails share={opened} status={status(opened)} onClose={() => setOpened(null)} onEdit={() => { setEditing(opened); setOpened(null); }} />}
      {qr && <QRDialog link={shareLink(qr.id)} name={baseName(qr.paths[0]) || qr.id} locked={qr.has_password} onClose={() => setQR(null)} />}
      {editing && <ShareDialog paths={editing.paths} share={editing} all={all} onClose={() => setEditing(null)} onSaved={() => { toast(t("已保存")); reload(); }} />}
      {deleting && (
        <Confirm title={t("删除分享")} action={t("删除")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteShare(deleting.id); toast(t("已删除分享")); reload(); }}>
          <p>{t("删除后链接立即失效，文件本身不受影响。")}</p>
        </Confirm>
      )}
    </>
  );
}
