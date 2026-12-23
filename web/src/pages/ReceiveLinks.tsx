// 收文件链接的列表，放在“分享”页的第二个标签里。
import { useCallback, useEffect, useState } from "react";
import { CircleAlert, Inbox, Link2, Lock, Pencil, QrCode, Trash2 } from "lucide-react";
import { api, receiveLink, type ReceiveLink } from "../api";
import { useT } from "../i18n";
import { baseName } from "../paths";
import { QRDialog } from "../components/QR";
import { ReceiveDialog } from "../components/ReceiveDialog";
import { Confirm, Empty, copyText, fmtSize, fmtUnix, toast } from "../components/ui";

type T = (s: string, vars?: Record<string, string | number>) => string;

/** 现在为什么不能用；能用时返回空。 */
function why(t: T, l: ReceiveLink): string {
  if (l.disabled) return t("已停用");
  if (l.expires_at && l.expires_at * 1000 < Date.now()) return t("已过期");
  if (!l.valid) return t("已失效：创建的人对这个目录没有权限了");
  return l.full ? t("已经收满了") : "";
}

export function ReceiveLinks({ all, creating, onCreated }: { all: boolean; creating: boolean; onCreated: () => void }) {
  const t = useT();
  const [list, setList] = useState<ReceiveLink[] | null>(null);
  const [err, setErr] = useState("");
  const [editing, setEditing] = useState<ReceiveLink | null>(null);
  const [deleting, setDeleting] = useState<ReceiveLink | null>(null);
  const [qr, setQR] = useState<ReceiveLink | null>(null);
  const reload = useCallback(() => { api.receiveLinks(all).then((r) => { setList(r.items); setErr(""); }, (e) => setErr((e as Error).message)); }, [all]);
  useEffect(() => { setList(null); reload(); }, [reload]);
  const until = (l: ReceiveLink) => (l.expires_at ? t("{time} 截止", { time: fmtUnix(l.expires_at) }) : t("长期有效"));
  const got = (l: ReceiveLink) => {
    const n = l.max_files ? t("已收 {n} / {max} 个文件", { n: l.files, max: l.max_files }) : t("已收 {n} 个文件", { n: l.files });
    const size = l.max_total ? `${fmtSize(l.bytes)} / ${fmtSize(l.max_total)}` : fmtSize(l.bytes);
    return [n, size, l.last_at ? t("最近一次 {time}", { time: fmtUnix(l.last_at) }) : ""].filter(Boolean).join(" · ");
  };
  return (
    <>
      {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
      <section className="glass" aria-label={t("收文件")}>
        {list === null ? (err ? null : <Empty />) : !list.length ? <Empty icon={<Inbox />} title={t("还没有收文件链接")}>{t("把链接发给别人，不用账号就能往你指定的目录里上传。")}</Empty> : (
          <ul className="rows" role="list">
            {list.map((l) => {
              const off = why(t, l), name = l.title || l.path;
              return (
                <li key={l.id} className="rows-item sched">
                  <span className="rows-ic line" aria-hidden="true"><Inbox /></span>
                  <div className="rows-main">
                    <b className="row" style={{ gap: 6 }}>{l.has_password && <Lock className="ic-inline" aria-label={t("有密码")} />}<span>{name}</span></b>
                    <span className="muted">{[l.title ? l.path : "", all ? t("来自 {name}", { name: l.creator ?? "" }) : "", off ? "" : until(l)].filter(Boolean).join(" · ")}</span>
                    <span className="muted">{got(l)}</span>
                    {off && <span className={l.disabled ? "muted" : "crit-text"}>{off}</span>}
                  </div>
                  <div className="rows-acts">
                    <button className="btn sm" onClick={() => copyText(receiveLink(l.id), t("已复制链接"))}><Link2 />{t("复制链接")}</button>
                    <button className="icon-btn sm" onClick={() => setQR(l)} aria-label={t("{action}：{name}", { action: t("二维码"), name })} title={t("二维码")}><QrCode /></button>
                    <button className="icon-btn sm" onClick={() => setEditing(l)} aria-label={t("修改 {name}", { name })} title={t("修改")}><Pencil /></button>
                    <button className="icon-btn sm" onClick={() => setDeleting(l)} aria-label={t("删除 {name}", { name })} title={t("删除")}><Trash2 /></button>
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </section>
      {qr && <QRDialog link={receiveLink(qr.id)} name={qr.title || baseName(qr.path) || qr.id} locked={qr.has_password} onClose={() => setQR(null)} />}
      {(creating || editing) && <ReceiveDialog key={editing?.id} link={editing ?? undefined} all={all} onSaved={reload} onClose={() => { setEditing(null); onCreated(); }} />}
      {deleting && (
        <Confirm title={t("删除收文件链接")} action={t("删除")} danger onClose={() => setDeleting(null)}
          onConfirm={async () => { await api.deleteReceive(deleting.id); toast(t("已删除")); reload(); }}>
          <p>{t("删除后链接立即失效，已经收到的文件都留着。")}</p>
        </Confirm>
      )}
    </>
  );
}
