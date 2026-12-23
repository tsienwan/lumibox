// 收文件页 /@r/:id：不需要登录，独立布局，不出现程序名。只能上传，看不到目录里有什么。
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useParams } from "react-router-dom";
import { CircleAlert, CircleCheck, Clock, Link2Off, PackageCheck, RotateCw, Upload, UserRound, X } from "lucide-react";
import { api, uploadTo, type ApiError, type PublicReceive } from "../api";
import { useT } from "../i18n";
import { LinkUnlock } from "../components/LinkUnlock";
import { Empty, LangButton, ThemeButton, fmtSize, fmtSpeed, fmtUnix } from "../components/ui";
import { collectDrop, useUploads } from "./files/uploads";

export function ReceiveView() {
  const t = useT();
  const { id = "" } = useParams();
  const [info, setInfo] = useState<PublicReceive | null>(null);
  const [gone, setGone] = useState("");
  const load = useCallback(() => {
    api.publicReceive(id).then((v) => { setInfo(v); setGone(""); }, (e: ApiError) => { if (e.status === 404) setGone(t("这个链接不存在，或者已经失效。")); else setInfo((old) => { if (!old) setGone(e.message); return old; }); });
  }, [id, t]);
  useEffect(() => { load(); }, [load]);
  useEffect(() => { document.title = info?.title || t("上传文件"); }, [info, t]);
  return (
    <div className="share-page">
      <div className="share-corner"><div className="tool-set"><LangButton /><ThemeButton /></div></div>
      <main className="share-wrap">
        {gone ? <section className="glass share-card"><Empty icon={<Link2Off />} title={t("打不开这个链接")}>{gone}</Empty></section>
          : !info ? <section className="glass share-card"><Empty /></section>
            : !info.unlocked ? <LinkUnlock title={info.title} hint={t("这个链接设了密码，输入密码后上传。")} action={t("继续")} unlock={(p) => api.unlockReceive(id, p)} onDone={load} />
              : <Drop id={id} info={info} reload={load} />}
      </main>
    </div>
  );
}

/** 这几种错误再试一次也一样。 */
const final = new Set(["bad_type", "too_large", "bad_request"]);

function Drop({ id, info, reload }: { id: string; info: PublicReceive; reload: () => void }) {
  const t = useT();
  const input = useRef<HTMLInputElement>(null);
  const [over, setOver] = useState(false);
  const send = useCallback((_dir: string, file: File, onProgress: (n: number) => void) => uploadTo(id, file, onProgress), [id]);
  const { ups, enqueue, resume, cancel } = useUploads(reload, { send, keep: true });
  const add = (files: File[]) => { if (files.length) enqueue("", files.map((file) => ({ file, rel: "" }))); };

  const shown = useMemo(() => ups.filter((u) => u.state !== "canceled"), [ups]);
  const active = shown.filter((u) => u.state === "run" || u.state === "wait");
  const ok = shown.filter((u) => u.state === "ok");
  const failed = shown.filter((u) => u.state === "err").length;
  const total = shown.reduce((s, u) => s + (u.state === "err" ? 0 : u.size), 0);
  const loaded = shown.reduce((s, u) => s + (u.state === "err" ? 0 : u.state === "ok" ? u.size : u.loaded), 0);
  const speed = active.reduce((s, u) => s + u.speed, 0);
  const limits = [
    info.max_size ? t("单个文件不超过 {size}", { size: fmtSize(info.max_size) }) : "",
    info.exts?.length ? t("只收 {list}", { list: info.exts.join(", ") }) : "",
    info.left_files !== undefined && info.left_bytes !== undefined ? t("还能收 {n} 个文件、{size}", { n: info.left_files, size: fmtSize(info.left_bytes) })
      : info.left_files !== undefined ? t("还能收 {n} 个文件", { n: info.left_files })
        : info.left_bytes !== undefined ? t("还能收 {size}", { size: fmtSize(info.left_bytes) }) : "",
  ].filter(Boolean);
  // 收满之后不再给选文件的按钮；正在传的照常显示。
  const full = info.full && !active.length;

  return (
    <div className="recv">
      <header className="recv-head">
        <h1 className="page-title">{info.title || t("上传文件")}</h1>
        <p className="page-sub row">
          {info.creator && <span className="row"><UserRound className="ic-inline" aria-hidden="true" />{t("交给 {name}", { name: info.creator })}</span>}
          {!!info.expires_at && <span className="row"><Clock className="ic-inline" aria-hidden="true" />{t("{time} 截止", { time: fmtUnix(info.expires_at) })}</span>}
        </p>
      </header>
      {full ? <section className="glass"><Empty icon={<PackageCheck />} title={t("已经收满了")}>{t("还要传的话，请联系给你链接的人。")}</Empty></section> : (
        <section className={"glass recv-drop" + (over ? " over" : "")} aria-label={t("上传文件")}
          onDragOver={(e) => { if ([...e.dataTransfer.types].includes("Files")) { e.preventDefault(); setOver(true); } }}
          onDragLeave={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node)) setOver(false); }}
          onDrop={(e) => { e.preventDefault(); setOver(false); collectDrop(e.dataTransfer).then((l) => add(l.map((x) => x.file).filter((f) => f.name))); }}>
          <button type="button" className="btn primary lg" onClick={() => input.current?.click()}><Upload />{t("选择文件")}</button>
          <span className="dim recv-tip">{t("或者把文件拖到这里")}</span>
          {limits.length > 0 && <span className="muted recv-limits">{limits.map((x) => <span key={x}>{x}</span>)}</span>}
          <input ref={input} type="file" multiple hidden accept={info.exts?.length ? info.exts.map((x) => "." + x).join(",") : undefined}
            onChange={(e) => { add([...(e.target.files ?? [])]); e.target.value = ""; }} />
        </section>
      )}
      {shown.length > 0 && (
        <section className="glass recv-list" aria-label={t("上传")}>
          <div className="recv-sum" role="status">
            <b>{active.length ? t("正在上传 {n} 个文件", { n: active.length }) : failed ? t("{n} 个文件上传失败", { n: failed }) : t("已经传好 {n} 个文件", { n: ok.length })}</b>
            <span className="muted num">{active.length ? `${fmtSize(loaded)} / ${fmtSize(total)} · ${fmtSpeed(speed)}` : failed ? "" : t("可以关掉这个页面了")}</span>
          </div>
          <ul role="list">
            {shown.map((u) => {
              const pct = u.size ? Math.min(100, (u.loaded / u.size) * 100) : 0;
              return (
                <li key={u.id} className={"up-item" + (u.state === "err" ? " err" : "")}>
                  <div className="row">
                    {u.state === "ok" ? <CircleCheck style={{ color: "var(--ok)" }} /> : u.state === "err" ? <CircleAlert style={{ color: "var(--crit)" }} /> : <Upload className="muted" />}
                    <span className="grow ellipsis" title={u.name}>{u.name}</span>
                    <span className="muted num" style={{ fontSize: 12 }}>{u.state === "run" ? `${Math.floor(pct)}%` : u.state === "wait" ? t("等待中") : fmtSize(u.size)}</span>
                    {u.state === "err" && !final.has(u.code ?? "") && <button className="icon-btn sm bare" onClick={() => resume(u.id)} aria-label={t("重试")} title={t("重试")}><RotateCw /></button>}
                    {u.state !== "ok" && <button className="icon-btn sm bare" onClick={() => cancel(u.id)} aria-label={t("取消")} title={t("取消")}><X /></button>}
                  </div>
                  {u.state === "err" ? <span style={{ color: "var(--crit)", fontSize: 12 }}>{u.error}</span>
                    : u.state !== "ok" && <div className="bar" role="progressbar" aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.floor(pct)} aria-label={u.name}><i style={{ width: pct + "%" }} /></div>}
                </li>
              );
            })}
          </ul>
        </section>
      )}
    </div>
  );
}
