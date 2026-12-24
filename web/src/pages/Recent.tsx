// 最近：看到一半的、打开过的、新增的。记录都在服务器上，只有本人看得到（见 internal/gateway/recent.go）。
import { useCallback, useEffect, useState, type ReactNode } from "react";
import { Link, useNavigate } from "react-router-dom";
import { CircleAlert, Ellipsis, EyeOff, FolderOpen, History, Star, StarOff, Trash2, X } from "lucide-react";
import { api, type AddedGroup, type ContinueItem, type RecentItem, type RecentReply } from "../api";
import { useT } from "../i18n";
import { FileIcon, kindOf } from "../fileicon";
import { parentOf, urlFromPath } from "../paths";
import { isFavorite, toggleFavorites, useFavorites } from "../favorites";
import { fmtDur, hasExt } from "../previews/util";
import { comicExts } from "../previews";
import { Confirm, ContextMenu, Empty, Menu, PageHead, Pills, fmtUnix, toast, toastErr, useNarrow, useVisibleInterval, type CtxItem } from "../components/ui";

const CONT_MAX = 8; // “继续看”先列这么多，其余的点一下再展开

/** 打开一个文件要去的地方：它所在的目录，并打开预览；目录直接进去。 */
const target = (x: { path: string; name: string; is_dir?: boolean }) =>
  x.is_dir ? { to: urlFromPath(x.path) } : { to: urlFromPath(parentOf(x.path)), state: { focus: x.name, open: true } };

const file = (name: string, is_dir = false) => ({ name, is_dir, size: 0, mtime: "" });

/** on 是启动信息里就知道的“开没开着”：没读到记录之前按它画标题右边的“更多”，不会晚一步冒出来。 */
export function Recent({ on, onOff }: { on: boolean; onOff: () => void }) {
  const t = useT();
  const nav = useNavigate();
  const favs = useFavorites();
  const narrow = useNarrow();
  const [data, setData] = useState<RecentReply | null>(null);
  const [err, setErr] = useState("");
  const [tab, setTab] = useState<"opened" | "added">("opened");
  const [all, setAll] = useState(false);
  const [confirm, setConfirm] = useState<"clear" | "off" | null>(null);
  const [ctx, setCtx] = useState<{ x: number; y: number; title: string; sub: string; items: CtxItem[] } | null>(null);

  const load = useCallback(() => api.recent().then((r) => { setData(r); setErr(""); }, (e) => setErr((e as Error).message)), []);
  useEffect(() => { load(); }, [load]);
  useVisibleInterval(load, 60_000);

  const remove = (b: Parameters<typeof api.removeRecent>[0]) => api.removeRecent(b).then(setData, toastErr);
  const open = (x: { path: string; name: string; is_dir?: boolean }) => { const g = target(x); nav(g.to, { state: g.state }); };
  const menuFor = (x: { path: string; name: string; is_dir?: boolean }, drop: CtxItem): CtxItem[] => [
    { label: t("打开"), icon: <FolderOpen />, onClick: () => open(x) },
    { label: t("打开所在目录"), icon: <FolderOpen />, onClick: () => nav(urlFromPath(parentOf(x.path)), { state: { focus: x.name } }) },
    isFavorite(favs, x.path)
      ? { label: t("取消收藏"), icon: <StarOff />, onClick: () => toggleFavorites([x.path]) }
      : { label: t("加入收藏"), icon: <Star />, onClick: () => toggleFavorites([x.path]) },
    { label: "", sep: true },
    drop,
  ];
  const show = (title: string, sub: string, items: CtxItem[]) => ({
    ctx: (e: React.MouseEvent) => { e.preventDefault(); setCtx({ x: e.clientX, y: e.clientY, title, sub, items }); },
    more: (e: React.MouseEvent) => { const r = e.currentTarget.getBoundingClientRect(); setCtx({ x: r.right - 180, y: r.bottom + 4, title, sub, items }); },
  });
  const contMenu = (x: ContinueItem) => show(x.name, x.path, menuFor(x, { label: t("从继续看里移除"), icon: <X />, onClick: () => remove({ kind: "continue", paths: [x.path] }) }));
  const openedMenu = (x: RecentItem) => show(x.name, x.path, menuFor(x, { label: t("从最近里移除"), icon: <X />, onClick: () => remove({ kind: "opened", paths: [x.path] }) }));
  const addedMenu = (g: AddedGroup) => {
    const drop: CtxItem = { label: t("从最近里移除"), icon: <X />, onClick: () => remove({ kind: "added", dir: g.dir, from: g.from, at: g.at }) };
    return g.n === 1 ? show(g.items[0].name, g.items[0].path, menuFor(g.items[0], drop))
      : show(t("{name} 等 {n} 项", { name: g.items[0].name, n: g.n }), g.dir, [{ label: t("打开所在目录"), icon: <FolderOpen />, onClick: () => nav(urlFromPath(g.dir), { state: { focus: g.items[0].name } }) }, { label: "", sep: true }, drop]);
  };

  const empty = !!data && !data.continue.length && !data.opened.length && !data.added.length;
  const cont = data ? (all || narrow ? data.continue : data.continue.slice(0, CONT_MAX)) : []; // 手机上是横着滑的一条，不占地方，全列
  const where = (p: string) => (p === "/" ? t("全部文件") : p);

  return (
    <>
      <PageHead title={t("最近")} sub={t("只有你自己看得到。")}>
        {(data ? data.on : on) && <Menu button={(o, tg) => <button className="icon-btn" onClick={tg} aria-haspopup="menu" aria-expanded={o} aria-label={t("更多")} title={t("更多")}><Ellipsis /></button>}>
          {(close) => <>
            <button className="menu-item" role="menuitem" disabled={!data || empty} onClick={() => { close(); setConfirm("clear"); }}><Trash2 />{t("清除记录")}</button>
            <button className="menu-item" role="menuitem" onClick={() => { close(); setConfirm("off"); }}><EyeOff />{t("关掉“最近”")}</button>
          </>}
        </Menu>}
      </PageHead>
      <div className="lb-content">
        <div className="stack wide">
          {err && <div className="note crit" role="alert"><CircleAlert /><span>{err}</span></div>}
          {!data ? (err ? null : <section className="glass"><Empty /></section>) : !data.on ? (
            <section className="glass"><Empty icon={<EyeOff />} title={t("“最近”已经关掉")}>{t("可以在“设置 → 账号”里再打开。")}</Empty></section>
          ) : empty ? (
            <section className="glass"><Empty icon={<History />} title={t("还没有记录")}>{t("看到一半的视频、打开过和新传的文件会出现在这里。")}</Empty></section>
          ) : <>
            {data.continue.length > 0 && <section aria-labelledby="h-cont">
              <div className="recent-head"><h2 id="h-cont">{t("继续看")}</h2></div>
              <ul className="cont-list" role="list">
                {cont.map((x) => {
                  const g = target(x), m = contMenu(x);
                  const pct = x.total > 0 ? Math.min(100, Math.max(2, (x.pos / x.total) * 100)) : 0;
                  return (
                    <li key={x.path} className="cont-card glass" onContextMenu={m.ctx}>
                      <Link to={g.to} state={g.state} draggable={false} className="cont-link" title={x.path}>
                        <FileIcon item={file(x.name)} />
                        <span className="cont-text">
                          <b className="ellipsis">{x.name}</b>
                          <span className="muted ellipsis">{where(parentOf(x.path))}</span>
                        </span>
                        <span className="cont-pos">
                          {pct > 0 && <span className="bar" role="progressbar" aria-label={t("看到哪里了")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(pct)}><i style={{ width: pct + "%" }} /></span>}
                          <span className="muted num">{posText(t, x)}</span>
                        </span>
                      </Link>
                      <button className="icon-btn sm bare cont-more" onClick={m.more} aria-haspopup="menu" aria-label={t("“{name}”的更多操作", { name: x.name })} title={t("更多")}><Ellipsis /></button>
                    </li>
                  );
                })}
              </ul>
              {data.continue.length > cont.length && <button className="btn sm recent-all" onClick={() => setAll(true)}>{t("还有 {n} 项", { n: data.continue.length - cont.length })}</button>}
            </section>}
            <section aria-label={tab === "opened" ? t("最近打开") : t("最近新增")}>
              <div className="recent-head">
                <Pills value={tab} onChange={setTab} label={t("看哪一种")} options={[{ v: "opened", label: t("最近打开") }, { v: "added", label: t("最近新增") }]} />
              </div>
              <div className="glass">
                {tab === "opened" ? (
                  !data.opened.length ? <Empty icon={<History />} title={t("还没有打开过文件")} /> : (
                    <ul className="rows" role="list">
                      {data.opened.map((x) => <Row key={x.path} x={x} icon={<FileIcon item={file(x.name, x.is_dir)} />} title={x.name} sub={where(parentOf(x.path))} go={target(x)} menu={openedMenu(x)} />)}
                    </ul>
                  )
                ) : !data.added.length ? <Empty icon={<History />} title={t("还没有新增的文件")}>{t("传上来的、离线下载好的和收文件链接收到的会出现在这里。")}</Empty> : (
                  <ul className="rows" role="list">
                    {data.added.map((g) => {
                      const x = g.items[0];
                      return g.n === 1
                        ? <Row key={g.dir + g.at} x={x} icon={<FileIcon item={file(x.name, x.is_dir)} />} title={x.name} sub={where(g.dir)} go={target(x)} menu={addedMenu(g)} />
                        : <Row key={g.dir + g.at} x={x} icon={<FileIcon item={file("", true)} />} title={t("{name} 等 {n} 项", { name: x.name, n: g.n })} sub={where(g.dir)} go={{ to: urlFromPath(g.dir), state: { focus: x.name, open: false } }} menu={addedMenu(g)} />;
                    })}
                  </ul>
                )}
              </div>
            </section>
          </>}
        </div>
      </div>
      {ctx && <ContextMenu x={ctx.x} y={ctx.y} label={t("更多操作")} title={ctx.title} sub={ctx.sub} items={ctx.items} onClose={() => setCtx(null)} />}
      {confirm === "clear" && (
        <Confirm title={t("清除记录")} action={t("清除")} danger onClose={() => setConfirm(null)} onConfirm={async () => { setData(await api.clearRecent()); toast(t("已清除")); }}>
          <p>{t("打开过的、新增的和看到哪里了都会清掉，视频下次从头开始放。文件不受影响。")}</p>
        </Confirm>
      )}
      {confirm === "off" && (
        <Confirm title={t("关掉“最近”")} action={t("关掉")} onClose={() => setConfirm(null)} onConfirm={async () => { await api.setRecent(false); onOff(); nav("/", { replace: true }); toast(t("已关掉，可以在“设置 → 账号”里再打开")); }}>
          <p>{t("不再记录打开过和新增的文件，已有的记录一起清掉。视频仍然会接着上次的位置放。")}</p>
        </Confirm>
      )}
    </>
  );
}

function Row({ x, icon, title, sub, go, menu }: {
  x: RecentItem; icon: ReactNode; title: string; sub: string; go: { to: string; state?: unknown };
  menu: { ctx: (e: React.MouseEvent) => void; more: (e: React.MouseEvent) => void };
}) {
  const t = useT();
  return (
    <li className="rows-item recent-row" onContextMenu={menu.ctx}>
      <span className="rows-ic" aria-hidden="true">{icon}</span>
      <div className="rows-main">
        <Link to={go.to} state={go.state} draggable={false} className="ellipsis recent-link" title={x.path}>{title}</Link>
        <span className="muted ellipsis">{sub}</span>
      </div>
      <div className="rows-side num"><span className="muted">{fmtUnix(x.at)}</span></div>
      <div className="rows-acts"><button className="icon-btn sm bare" onClick={menu.more} aria-haspopup="menu" aria-label={t("“{name}”的更多操作", { name: title })} title={t("更多")}><Ellipsis /></button></div>
    </li>
  );
}

/** 看到哪里了：文档和漫画是页，电子书是百分比，视频和音频是时间。 */
function posText(t: ReturnType<typeof useT>, x: ContinueItem) {
  const f = file(x.name), kind = kindOf(f);
  if (kind === "book" && !hasExt(f, comicExts)) return Math.floor(x.total ? (x.pos / x.total) * 100 + 0.001 : 0) + "%";
  if (kind === "doc" || kind === "book") return x.total ? t("第 {n} / {total} 页", { n: Math.round(x.pos), total: Math.round(x.total) }) : t("第 {n} 页", { n: Math.round(x.pos) });
  return x.total ? fmtDur(x.pos) + " / " + fmtDur(x.total) : t("看到 {time}", { time: fmtDur(x.pos) });
}
