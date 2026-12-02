// 分享访问页 /@s/:id：不需要登录，独立布局，不出现程序名。密码解锁、浏览、预览和下载按分享的设置决定。
import { Suspense, lazy, useCallback, useEffect, useMemo, useState } from "react";
import { useParams, useSearchParams } from "react-router-dom";
import { ChevronRight, CircleAlert, Clock, Download, FolderOpen, House, Link2Off, Lock, LockOpen, UserRound } from "lucide-react";
import { api, shareFileURL, type ApiError, type Item, type PublicShare, type ShareList } from "../api";
import { useT } from "../i18n";
import { join } from "../paths";
import { Empty, LangButton, Md, ThemeButton, fmtUnix } from "../components/ui";
import { GridView, ListView, sortItems, type SortState } from "../components/FileList";

const PreviewDialog = lazy(() => import("../previews/PreviewDialog").then((m) => ({ default: m.PreviewDialog })));

export function ShareView() {
  const t = useT();
  const { id = "" } = useParams();
  const [params, setParams] = useSearchParams();
  const path = params.get("p") || "/";
  const [info, setInfo] = useState<PublicShare | null>(null);
  const [gone, setGone] = useState("");
  const [list, setList] = useState<ShareList | null>(null);
  const [listErr, setListErr] = useState("");
  const [sort, setSort] = useState<SortState>({ key: "name", desc: false });
  const [view, setView] = useState<"list" | "grid">("list");
  const [preview, setPreview] = useState<string | null>(null);

  const loadInfo = useCallback(() => {
    api.publicShare(id).then(setInfo, (e: ApiError) => setGone(e.status === 404 ? t("这个分享不存在，或者已经失效。") : e.message));
  }, [id, t]);
  useEffect(() => { loadInfo(); }, [loadInfo]);
  const open = !!info && (!info.has_password || info.unlocked);
  useEffect(() => {
    if (!open) return;
    setList(null); setListErr(""); setPreview(null);
    api.shareList(id, path).then(setList, (e) => setListErr((e as Error).message));
  }, [open, id, path]);
  useEffect(() => { document.title = info?.title || t("分享"); }, [info, t]);

  const sorted = useMemo(() => (list ? sortItems(list.items ?? [], sort) : []), [list, sort]);
  const byName = useMemo(() => new Map(sorted.map((x) => [x.name, x])), [sorted]);
  const go = (p: string) => setParams(p === "/" ? {} : { p });
  const fileURL = (name: string, attach = false) => shareFileURL(id, join(path, name), attach);
  const openItem = (it: Item) => {
    if (it.is_dir) go(join(path, it.name));
    else if (info?.allow_preview) setPreview(it.name);
    else if (info?.allow_download) location.href = fileURL(it.name, true);
  };
  const segs = path.split("/").filter(Boolean);
  const pv = preview ? byName.get(preview) : undefined;

  return (
    <div className="share-page">
      <div className="share-corner"><LangButton /><ThemeButton /></div>
      <main className="share-wrap">
        {gone ? (
          <section className="glass share-card"><Empty icon={<Link2Off />} title={t("打不开这个分享")}>{gone}</Empty></section>
        ) : !info ? (
          <section className="glass share-card"><Empty /></section>
        ) : !open ? (
          <ShareUnlock id={id} title={info.title} onDone={loadInfo} />
        ) : (
          <>
            <header className="share-head">
              <div className="col" style={{ gap: 4, minWidth: 0 }}>
                <h1 className="page-title ellipsis">{info.title || t("分享的文件")}</h1>
                <p className="page-sub row" style={{ gap: 14, flexWrap: "wrap" }}>
                  {info.creator && <span className="row" style={{ gap: 5 }}><UserRound className="ic-inline" aria-hidden="true" />{t("来自 {name}", { name: info.creator })}</span>}
                  <span className="row" style={{ gap: 5 }}><Clock className="ic-inline" aria-hidden="true" />{info.expires_at ? t("{time} 失效", { time: fmtUnix(info.expires_at) }) : t("长期有效")}</span>
                  {!info.allow_download && <span>{t("只能在线查看")}</span>}
                </p>
              </div>
              <div className="seg" role="radiogroup" aria-label={t("视图")}>
                <button className={view === "list" ? "on" : ""} role="radio" aria-checked={view === "list"} onClick={() => setView("list")}>{t("列表")}</button>
                <button className={view === "grid" ? "on" : ""} role="radio" aria-checked={view === "grid"} onClick={() => setView("grid")}>{t("网格")}</button>
              </div>
            </header>
            <nav className="lb-crumbs" aria-label={t("当前位置")} style={{ flex: "none" }}>
              <button className={"lb-crumb" + (!segs.length ? " current" : "")} onClick={() => go("/")}><House />{t("全部")}</button>
              {segs.map((s, i) => (
                <span key={i} className="row" style={{ gap: 2, minWidth: 0 }}>
                  <ChevronRight className="sep" aria-hidden="true" />
                  <button className={"lb-crumb" + (i === segs.length - 1 ? " current" : "")} onClick={() => go("/" + segs.slice(0, i + 1).join("/"))}>{s}</button>
                </span>
              ))}
            </nav>
            <section className="glass lb-filebox share-box">
              {listErr ? <Empty icon={<CircleAlert />} title={t("打不开这个目录")}>{listErr}</Empty>
                : !list ? <Empty />
                  : sorted.length === 0 ? <Empty icon={<FolderOpen />} title={t("这个目录是空的")} />
                    : view === "list" ? (
                      <ListView items={sorted} sort={sort} setSort={setSort} open={openItem} label={t("分享的文件")}
                        rowMenu={info.allow_download ? (it) => it.is_dir ? null : <a className="icon-btn sm bare" href={fileURL(it.name, true)} aria-label={t("下载 {name}", { name: it.name })} title={t("下载")}><Download /></a> : undefined} />
                    ) : <GridView items={sorted} sort={sort} open={openItem} label={t("分享的文件")} />}
            </section>
            {list?.readme && <section className="glass md-card readme" aria-label="README"><Md text={list.readme} /></section>}
          </>
        )}
      </main>
      {pv && info && (
        <Suspense fallback={null}>
          <PreviewDialog path={join(path, pv.name)} item={pv} url={fileURL(pv.name)} downloadURL={info.allow_download ? fileURL(pv.name, true) : fileURL(pv.name)}
            siblings={sorted} dir={path} urlOf={(name) => fileURL(name)} canWrite={false}
            progress={{ get: async () => null, set: () => { /* 分享页不记进度 */ } }}
            open={(name) => { const it = byName.get(name); if (it && !it.is_dir) setPreview(name); }}
            onClose={() => setPreview(null)} />
        </Suspense>
      )}
    </div>
  );
}

function ShareUnlock({ id, title, onDone }: { id: string; title: string; onDone: () => void }) {
  const t = useT();
  const [pwd, setPwd] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const submit = async () => {
    setBusy(true); setErr("");
    try { await api.unlockShare(id, pwd); onDone(); } catch (e) { setErr((e as Error).message); setPwd(""); } finally { setBusy(false); }
  };
  return (
    <section className="glass share-card share-lock">
      <span className="lock-ic" aria-hidden="true"><Lock /></span>
      <h1>{title || t("需要密码")}</h1>
      <p className="dim">{t("这个分享设了密码，输入密码后查看。")}</p>
      <form className="col" style={{ gap: 12, width: "100%" }} onSubmit={(e) => { e.preventDefault(); if (pwd) submit(); }}>
        <label htmlFor="sh-pwd" className="sr-only">{t("密码")}</label>
        <input id="sh-pwd" className="input" type="password" autoComplete="off" value={pwd} onChange={(e) => setPwd(e.target.value)} placeholder={t("密码")} autoFocus />
        <button className="btn primary lg block" type="submit" disabled={busy || !pwd}><LockOpen />{t("查看")}</button>
      </form>
      {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
    </section>
  );
}
