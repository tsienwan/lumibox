// 收藏的三处展示：侧栏的一组、首页（手机上是文件页顶部）的一条，和“整理收藏”对话框。
// 侧栏和首页用鼠标直接拖动排序；手机上在“整理收藏”里拖左边的把手。
import { useRef, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { CircleOff, FolderOpen, GripVertical, ListOrdered, Lock, Star, StarOff, Unlink2, X } from "lucide-react";
import type { Favorite } from "../api";
import { useT } from "../i18n";
import { FileIcon } from "../fileicon";
import { parentOf, pathFromURL, urlFromPath } from "../paths";
import { favoriteTarget, orderFavorites, removeFavorite, shownFavorites, useFavorites } from "../favorites";
import { ContextMenu, Modal, type CtxItem } from "./ui";

const SIDE_MAX = 8; // 侧栏最多直接列出几项，再多的在“整理收藏”里

/**
 * 拖动排序：按住移动超过几个像素才算拖，拖到哪一项上就换到哪个位置，松手才保存。
 * touch 为真时手指也能拖（只给专门的把手用，别处手指滑动是滚动页面）。
 */
function useSort(ids: number[], save: (ids: number[]) => void, axis: "x" | "y" = "y") {
  const [live, setLive] = useState<number[] | null>(null);
  const [drag, setDrag] = useState<number | null>(null);
  const from = useRef<{ id: number; x: number; y: number } | null>(null);
  const moved = useRef(false);
  const order = live ?? ids;
  const end = (keep: boolean) => {
    if (keep && moved.current && live) save(live);
    from.current = null; setDrag(null); setLive(null);
    // 松手带出来的点击紧跟着就到；没有带出点击时也要复原，不然下一次点击会被吞掉。
    window.setTimeout(() => { moved.current = false; }, 50);
  };
  const grip = (id: number, touch = false) => ({
    onPointerDown: (e: React.PointerEvent) => {
      moved.current = false;
      if (e.button !== 0 || (e.pointerType === "touch" && !touch)) return;
      from.current = { id, x: e.clientX, y: e.clientY };
    },
    onPointerMove: (e: React.PointerEvent) => {
      const f = from.current;
      if (!f) return;
      if (!moved.current) {
        if (Math.hypot(e.clientX - f.x, e.clientY - f.y) < 6) return;
        moved.current = true;
        (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
        setDrag(f.id); setLive(ids);
        return;
      }
      const over = document.elementsFromPoint(e.clientX, e.clientY).map((x) => (x as HTMLElement).closest<HTMLElement>("[data-sort]")).find(Boolean);
      const to = Number(over?.dataset.sort);
      if (!over || to === f.id || !order.includes(to)) return;
      // 过了那一项的中线才换：两项宽度不一样时，不会换过去又立刻换回来。
      const r = over.getBoundingClientRect(), i = order.indexOf(to);
      const past = axis === "x" ? e.clientX - r.left - r.width / 2 : e.clientY - r.top - r.height / 2;
      if (i > order.indexOf(f.id) ? past < 0 : past > 0) return;
      const next = order.filter((x) => x !== f.id);
      next.splice(i, 0, f.id);
      setLive(next);
    },
    onPointerUp: () => end(true),
    onPointerCancel: () => end(false),
    // 拖完松手带出来的那一下点击不算打开。
    onClickCapture: (e: React.MouseEvent) => { if (moved.current) { e.preventDefault(); e.stopPropagation(); moved.current = false; } },
  });
  return { order, drag, grip };
}

/** 现在不能直接用的收藏：说明原因，并换成别的图标（不只靠颜色区分）。 */
function useTrouble() {
  const t = useT();
  return (f: Favorite) => f.state === "missing" ? t("原来的位置没有了") : f.state === "denied" ? t("没有权限") : f.state === "locked" ? t("已锁定，打开后解锁") : "";
}

export function FavIcon({ f }: { f: Favorite }): ReactNode {
  if (f.state === "missing") return <span className="ficon fav-off" aria-hidden="true"><Unlink2 /></span>;
  if (f.state === "denied") return <span className="ficon fav-off" aria-hidden="true"><CircleOff /></span>;
  if (f.state === "locked") return <span className="ficon fav-off" aria-hidden="true"><Lock /></span>;
  return <FileIcon item={{ name: f.name, is_dir: f.is_dir, size: 0, mtime: "" }} />;
}

export function useFavLabel() {
  const t = useT();
  return (f: Favorite) => f.name || t("全部文件");
}

/** 右键（手机上长按）一项收藏的菜单。 */
function useFavMenu(organize: () => void) {
  const t = useT();
  const nav = useNavigate();
  const label = useFavLabel();
  const [at, setAt] = useState<{ f: Favorite; x: number; y: number } | null>(null);
  const open = (f: Favorite) => (e: React.MouseEvent) => { e.preventDefault(); setAt({ f, x: e.clientX, y: e.clientY }); };
  const items = (f: Favorite): CtxItem[] => [
    ...(f.state === "denied" ? [] : [
      { label: t("打开"), icon: <FolderOpen />, onClick: () => { const g = favoriteTarget(f); nav(g.to, { state: g.state }); } },
      ...(f.is_dir || f.state !== "ok" ? [] : [{ label: t("打开所在目录"), icon: <FolderOpen />, onClick: () => nav(urlFromPath(parentOf(f.path)), { state: { focus: f.name } }) }]),
      { label: "", sep: true },
    ]),
    { label: t("取消收藏"), icon: <StarOff />, onClick: () => removeFavorite(f) },
    { label: t("整理收藏"), icon: <ListOrdered />, onClick: organize },
  ];
  const menu = at && <ContextMenu x={at.x} y={at.y} label={t("收藏")} title={label(at.f)} sub={at.f.path} items={items(at.f)} onClose={() => setAt(null)} />;
  return { open, menu };
}

/** 一项收藏的链接；没有权限的点不开。 */
function FavLink({ f, className, children, ...rest }: { f: Favorite; className: string; children: ReactNode } & Record<string, unknown>) {
  const why = useTrouble()(f);
  const title = [f.path, why].filter(Boolean).join(" · ");
  if (f.state === "denied") return <span className={className + " off"} title={title} {...rest}>{children}</span>;
  const g = favoriteTarget(f);
  return <Link to={g.to} state={g.state} draggable={false} className={className + (f.state === "missing" ? " off" : "")} title={title} {...rest}>{children}</Link>;
}

/** 现在打开的目录是不是某一项收藏（侧栏里高亮它，“文件”就不再高亮）。 */
export function useFavoriteHere(): boolean {
  const loc = useLocation();
  const favs = useFavorites();
  if (loc.pathname.startsWith("/@")) return false;
  const here = pathFromURL(loc.pathname);
  return shownFavorites(favs).slice(0, SIDE_MAX).some((f) => f.is_dir && f.path === here);
}

/** 侧栏里的收藏。一项都没有时不占位置。 */
export function SideFavorites() {
  const t = useT();
  const loc = useLocation();
  const all = shownFavorites(useFavorites());
  const [organizing, setOrganizing] = useState(false);
  const menu = useFavMenu(() => setOrganizing(true));
  const label = useFavLabel();
  const why = useTrouble();
  const list = all.slice(0, SIDE_MAX);
  const sort = useSort(list.map((f) => f.id), (ids) => orderFavorites([...ids, ...all.slice(SIDE_MAX).map((f) => f.id)]));
  const here = loc.pathname.startsWith("/@") ? "" : pathFromURL(loc.pathname);
  const byID = new Map(list.map((f) => [f.id, f]));
  return <>
    {all.length > 0 && <section aria-label={t("收藏")}>
      <div className="nav-label fav-head"><span>{t("收藏")}</span>
        <button className="icon-btn xs bare" onClick={() => setOrganizing(true)} aria-label={t("整理收藏")} title={t("整理收藏")}><ListOrdered /></button>
      </div>
      {sort.order.map((id) => byID.get(id)).filter((f): f is Favorite => !!f).map((f) => (
        <div key={f.id} data-sort={f.id} className={"fav-row" + (sort.drag === f.id ? " dragging" : "")} {...sort.grip(f.id)} onContextMenu={menu.open(f)}>
          <FavLink f={f} className={"nav-item" + (f.is_dir && f.path === here ? " active" : "")} aria-current={f.is_dir && f.path === here ? "page" : undefined}>
            <FavIcon f={f} /><span className="ellipsis">{label(f)}</span>{why(f) && <span className="sr-only">{why(f)}</span>}
          </FavLink>
          {(f.state === "missing" || f.state === "denied") && <button className="icon-btn xs bare fav-x" onPointerDown={(e) => e.stopPropagation()} onClick={() => removeFavorite(f)} aria-label={t("取消收藏 {name}", { name: label(f) })} title={t("取消收藏")}><X /></button>}
        </div>
      ))}
      {all.length > list.length && <button className="nav-item fav-more" onClick={() => setOrganizing(true)}><Star /><span>{t("还有 {n} 项", { n: all.length - list.length })}</span></button>}
    </section>}
    {menu.menu}
    {organizing && <FavoritesDialog onClose={() => setOrganizing(false)} />}
  </>;
}

/** 首页的一条收藏；手机上在文件页顶部，左右滑动。 */
export function FavStrip() {
  const t = useT();
  const all = shownFavorites(useFavorites());
  const [organizing, setOrganizing] = useState(false);
  const menu = useFavMenu(() => setOrganizing(true));
  const label = useFavLabel();
  const why = useTrouble();
  const sort = useSort(all.map((f) => f.id), orderFavorites, "x");
  const byID = new Map(all.map((f) => [f.id, f]));
  return <>
    {all.length > 0 && <section className="fav-strip" aria-label={t("收藏")}>
      <div className="fav-scroll">
        {sort.order.map((id) => byID.get(id)).filter((f): f is Favorite => !!f).map((f) => (
          <div key={f.id} data-sort={f.id} className={"fav-chip" + (sort.drag === f.id ? " dragging" : "")} {...sort.grip(f.id)} onContextMenu={menu.open(f)}>
            <FavLink f={f} className="fav-link">
              <FavIcon f={f} />
              <span className="fav-text"><span className="ellipsis">{label(f)}</span>{why(f) && <span className="ellipsis fav-why">{why(f)}</span>}</span>
            </FavLink>
            {(f.state === "missing" || f.state === "denied") && <button className="icon-btn xs bare" onPointerDown={(e) => e.stopPropagation()} onClick={() => removeFavorite(f)} aria-label={t("取消收藏 {name}", { name: label(f) })} title={t("取消收藏")}><X /></button>}
          </div>
        ))}
      </div>
      <button className="icon-btn sm bare" onClick={() => setOrganizing(true)} aria-label={t("整理收藏")} title={t("整理收藏")}><ListOrdered /></button>
    </section>}
    {menu.menu}
    {organizing && <FavoritesDialog onClose={() => setOrganizing(false)} />}
  </>;
}

/** 整理收藏：全部列出来，拖动或用方向键排序、逐项去掉。 */
export function FavoritesDialog({ onClose }: { onClose: () => void }) {
  const t = useT();
  const all = shownFavorites(useFavorites());
  const label = useFavLabel();
  const why = useTrouble();
  const ids = all.map((f) => f.id);
  const sort = useSort(ids, orderFavorites);
  const byID = new Map(all.map((f) => [f.id, f]));
  const step = (id: number, d: number, e: React.KeyboardEvent) => {
    const i = ids.indexOf(id), to = i + d;
    if (to < 0 || to >= ids.length) return;
    e.preventDefault();
    const next = [...ids];
    next.splice(i, 1); next.splice(to, 0, id);
    orderFavorites(next);
  };
  return (
    <Modal title={t("整理收藏")} onClose={onClose} foot={<button className="btn primary" onClick={onClose}>{t("完成")}</button>}>
      {all.length === 0 ? <p className="muted">{t("还没有收藏。在文件或文件夹上点右键（手机上点“⋯”），选“加入收藏”。")}</p> : (
        <ul className="fav-list">
          {sort.order.map((id) => byID.get(id)).filter((f): f is Favorite => !!f).map((f) => (
            <li key={f.id} data-sort={f.id} className={sort.drag === f.id ? "dragging" : ""}>
              <button className="fav-grip" {...sort.grip(f.id, true)} aria-label={t("移动 {name}：拖动，或按上下方向键", { name: label(f) })} title={t("拖动排序")}
                onKeyDown={(e) => { if (e.key === "ArrowUp") step(f.id, -1, e); else if (e.key === "ArrowDown") step(f.id, 1, e); }}><GripVertical /></button>
              <span onClick={f.state === "denied" ? undefined : onClose} className="grow" style={{ display: "flex", minWidth: 0 }}>
                <FavLink f={f} className="fav-link">
                  <FavIcon f={f} />
                  <span className="fav-text"><span className="ellipsis">{label(f)}</span><span className="ellipsis fav-why">{why(f) || f.path}</span></span>
                </FavLink>
              </span>
              <button className="icon-btn sm bare" onClick={() => removeFavorite(f)} aria-label={t("取消收藏 {name}", { name: label(f) })} title={t("取消收藏")}><X /></button>
            </li>
          ))}
        </ul>
      )}
    </Modal>
  );
}
