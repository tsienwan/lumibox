// 快速跳转：Ctrl+K（Mac 上是 ⌘K）或侧栏顶部的按钮打开，输入几个字就到那个目录、文件、页面或设置。
// 手机上它就是搜索页，由文件页顶栏的放大镜打开：除了直接过去，还能搜当前目录或全部文件，所以那两行排在最上面，键盘上的“搜索”就是第一行。
// 收藏、最近、存储、页面、设置在本地比对；打了两个字以上再搜文件索引，结果接在后面。
import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useLocation, useNavigate } from "react-router-dom";
import { CornerDownLeft, Keyboard, LoaderCircle, Search, X } from "lucide-react";
import { api, type Item as FsItem, type RecentReply, type SearchHit } from "../api";
import { favoriteTarget, shownFavorites, useFavorites } from "../favorites";
import { FileIcon } from "../fileicon";
import { useT } from "../i18n";
import { baseName, join, parentOf, pathFromURL, urlFromPath } from "../paths";
import { settingsSections } from "../pages/Settings";
import { noQuery, searchURL } from "../search";
import { FavIcon, useFavLabel } from "./Favorites";
import { useNarrow } from "./ui";
import "../palette.css";

export interface PalettePage { to: string; label: string; icon: ReactNode }

type Group = "find" | "fav" | "recent" | "root" | "page" | "set" | "file";
interface Entry {
  id: string; group: Group; label: string; sub?: string; to: string; state?: unknown; icon: ReactNode;
  words: string; // 除了名字以外还能搜到它的字
  base: number;  // 同样匹配时谁在前面
}

const MAX_LOCAL = 30, MAX_FILES = 20, MAX_IDLE = 6, MAX_ROOT = 20;

/** 每个词都要对得上：名字开头对上的最前，其次是名字里一个词的开头，再次是名字里任意位置，最后是别的字。 */
function score(words: string[], it: Entry): number {
  const label = it.label.toLowerCase(), rest = it.words.toLowerCase();
  let sum = it.base;
  for (const w of words) {
    const at = label.indexOf(w);
    if (at === 0) sum += label.length === w.length ? 130 : 100;
    else if (at > 0) sum += /[\s\-_./·:]/.test(label[at - 1]) ? 70 : 45;
    else if (rest.includes(w)) sum += 15;
    else return -1;
  }
  return sum;
}

const plain = (name: string, is_dir: boolean): FsItem => ({ name, is_dir, size: 0, mtime: "" });

/** 去一个文件或目录：目录直接进去，文件去它所在的目录并打开预览。 */
const goTo = (x: { path: string; name: string; is_dir: boolean }) =>
  x.is_dir ? { to: urlFromPath(x.path) } : { to: urlFromPath(parentOf(x.path)), state: { focus: x.name, open: true } };

export default function Palette({ pages, admin, recent, onClose, onKeys }: { pages: PalettePage[]; admin: boolean; recent: boolean; onClose: () => void; onKeys: () => void }) {
  const t = useT();
  const nav = useNavigate();
  const favs = useFavorites();
  const favLabel = useFavLabel();
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const [last, setLast] = useState<RecentReply | null>(null);
  const [root, setRoot] = useState<FsItem[]>([]);
  const [ready, setReady] = useState(false); // 等“最近”和最上一层的目录都读完再列出来，免得刚打开时列表跳一下；读得慢就不等
  const [files, setFiles] = useState<{ q: string; hits: SearchHit[] }>({ q: "", hits: [] });
  const wrap = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const narrow = useNarrow();
  const { pathname } = useLocation();
  const here = pathname.startsWith("/@") ? "/" : pathFromURL(pathname);
  const word = q.trim();

  // 打开的那一下取一次；取不到就少几类结果，不打扰。
  useEffect(() => {
    const id = window.setTimeout(() => setReady(true), 300);
    Promise.all([
      api.list("/").then((r) => setRoot(r.items), () => {}),
      recent ? api.recent().then(setLast, () => {}) : undefined,
    ]).then(() => setReady(true));
    const prev = document.activeElement as HTMLElement | null;
    return () => { window.clearTimeout(id); if (prev && document.contains(prev)) prev.focus({ preventScroll: true }); };
  }, [recent]);

  // 手机键盘弹出来时网页不会变矮，下面几行会压在键盘底下、滑也滑不上来：里面这一层跟着看得见的那一块变矮，外面仍盖满整屏，后面的页面不会露出来。
  useEffect(() => {
    const vv = window.visualViewport, el = wrap.current;
    if (!narrow || !vv || !el) return;
    const fit = () => {
      const up = vv.scale === 1 && document.documentElement.clientHeight - vv.height > 80;
      el.style.paddingTop = up ? vv.offsetTop + "px" : "";
      el.style.paddingBottom = up ? document.documentElement.clientHeight - vv.offsetTop - vv.height + "px" : "";
    };
    fit();
    vv.addEventListener("resize", fit); vv.addEventListener("scroll", fit);
    return () => { vv.removeEventListener("resize", fit); vv.removeEventListener("scroll", fit); el.removeAttribute("style"); };
  }, [narrow]);

  // 搜文件索引：两个字以上，停下来 200 毫秒再查；晚到的旧结果不要。
  const deep = [...word].length >= 2;
  useEffect(() => {
    if (!deep) return;
    let live = true;
    const id = window.setTimeout(() => {
      api.search({ q: word, scope: "/", limit: String(MAX_FILES + 5) }).then((r) => { if (live) setFiles({ q: word, hits: r.hits }); }, () => { if (live) setFiles({ q: word, hits: [] }); });
    }, 200);
    return () => { live = false; window.clearTimeout(id); };
  }, [word, deep]);
  const searching = deep && files.q !== word;

  const local = useMemo(() => {
    const out: Entry[] = [];
    const seen = new Set<string>(); // 同一个路径只列一次：收藏里有的，最近里不再列
    for (const f of shownFavorites(favs)) {
      if (f.state === "missing" || f.state === "denied") continue;
      const g = favoriteTarget(f);
      seen.add(f.path);
      out.push({ id: "fav:" + f.id, group: "fav", label: favLabel(f), sub: f.state === "locked" ? t("已锁定，打开后解锁") : parentOf(f.path), to: g.to, state: g.state, icon: <FavIcon f={f} />, words: f.path, base: 9 });
    }
    const file = (x: { path: string; name: string; is_dir: boolean }, base: number) => {
      // 最上一层的目录在下面“存储”里列，占了“最近”的位置那边就没有了。
      if (seen.has(x.path) || (x.is_dir && parentOf(x.path) === "/")) return;
      seen.add(x.path);
      out.push({ id: "recent:" + x.path, group: "recent", label: x.name, sub: parentOf(x.path), ...goTo(x), icon: <FileIcon item={plain(x.name, x.is_dir)} />, words: x.path, base });
    };
    if (last) {
      // 先按时间排好的在前；打开过、新增过文件的目录也能直接去。
      const all = [
        ...last.continue.map((x) => ({ ...x, is_dir: false })), ...last.opened,
        ...last.added.flatMap((g) => g.items),
      ].sort((a, b) => b.at - a.at);
      for (const x of all) file(x, 6);
      for (const d of new Set(all.map((x) => parentOf(x.path)))) if (d !== "/") file({ path: d, name: d.slice(d.lastIndexOf("/") + 1), is_dir: true }, 7);
    }
    for (const it of root) {
      const p = join("/", it.name);
      if (it.is_dir && !seen.has(p)) out.push({ id: "root:" + p, group: "root", label: it.name, sub: it.driver_name ? t(it.driver_name) : undefined, to: urlFromPath(p), icon: <FileIcon item={it} size={narrow ? 34 : 24} />, words: p + " " + (it.driver ?? ""), base: 8 });
    }
    if (matchMedia("(hover: hover)").matches) out.push({ id: "keys", group: "page", label: t("键盘快捷键"), sub: "?", to: "", icon: <Keyboard />, words: "keyboard shortcuts keys", base: 1 });
    for (const p of pages) out.push({ id: "page:" + p.to, group: "page", label: p.label, to: p.to, icon: p.icon, words: p.to, base: 5 });
    const s = settingsSections(t, admin);
    for (const x of [...s.mine, ...s.site]) out.push({ id: "set:" + x.v, group: "set", label: x.label, to: "/@settings?s=" + x.v, icon: x.icon, words: t("设置") + " settings " + x.v, base: 4 });
    return out;
  }, [favs, last, root, pages, admin, narrow, t, favLabel]);

  const names: Record<Group, string> = { find: "", fav: t("收藏"), recent: t("最近"), root: admin ? t("存储") : t("目录"), page: t("页面"), set: t("设置"), file: t("文件") };
  const shown = useMemo(() => {
    if (!word) {
      const of = (g: Group, n = MAX_IDLE) => local.filter((x) => x.group === g).slice(0, n);
      // 手机上页面在底部和“我的”里都有，这里不再列一遍；打几个字照样搜得到。
      return narrow ? [...of("fav"), ...of("root", MAX_ROOT), ...of("recent")] : [...of("fav"), ...of("recent"), ...of("root", MAX_ROOT), ...of("page", 20)];
    }
    const words = word.toLowerCase().split(/\s+/);
    // 先按分数挑出最像的，再按组排：组的先后由组里最高分的那一条决定，最像的总在第一行。
    const hits = local.map((it) => ({ it, s: score(words, it) })).filter((x) => x.s >= 0).sort((a, b) => b.s - a.s).slice(0, MAX_LOCAL).map((x) => x.it);
    const out = [...new Set(hits.map((x) => x.group))].flatMap((g) => hits.filter((x) => x.group === g));
    // 文件索引的结果晚一点才到，接在最后，不把已经列出来的顶开；还在查的时候先留着上一次还对得上的。
    const have = new Set(out.map((x) => x.to + JSON.stringify(x.state ?? "")));
    if (deep) for (const h of files.hits) {
      if (files.q !== word && !h.name.toLowerCase().includes(word.toLowerCase())) continue;
      const g = goTo(h);
      if (have.has(g.to + JSON.stringify(g.state ?? "")) || out.length >= hits.length + MAX_FILES) continue;
      out.push({ id: "file:" + h.path, group: "file", label: h.name, sub: parentOf(h.path), ...g, icon: <FileIcon item={plain(h.name, h.is_dir)} />, words: "", base: 0 });
    }
    const find = (scope: string, group: Group): Entry => ({
      id: "search:" + scope, group, label: scope === "/" ? t("在全部文件里搜索“{q}”", { q: word }) : t("在“{dir}”里搜索“{q}”", { dir: baseName(scope), q: word }),
      to: searchURL(scope, { ...noQuery, q: word }), state: { from: here }, icon: <Search />, words: "", base: 0,
    });
    if (!narrow) return [...out, find("/", "file")];
    return [...(here === "/" ? [] : [find(here, "find")]), find("/", "find"), ...out];
  }, [local, word, deep, files, narrow, here, t]);

  useEffect(() => { setActive(0); list.current?.scrollTo({ top: 0 }); }, [q]);
  useEffect(() => { list.current?.querySelector<HTMLElement>(`[data-i="${active}"]`)?.scrollIntoView({ block: "nearest" }); }, [active]);

  const go = (it: Entry | undefined) => {
    if (!it) return;
    onClose();
    if (it.id === "keys") { onKeys(); return; }
    nav(it.to, it.state ? { state: it.state } : undefined);
  };
  const onKey = (e: KeyboardEvent) => {
    if (e.nativeEvent.isComposing) return; // 输入法选字时的回车和方向键
    const n = shown.length || 1;
    if (e.key === "Escape") { e.preventDefault(); onClose(); }
    else if (e.key === "ArrowDown") { e.preventDefault(); setActive((a) => (a + 1) % n); }
    else if (e.key === "ArrowUp") { e.preventDefault(); setActive((a) => (a - 1 + n) % n); }
    else if (e.key === "Enter") { e.preventDefault(); if (narrow && !word) input.current?.blur(); else go(shown[active]); }
    else if (e.key === "Tab") e.preventDefault();
    e.stopPropagation();
  };

  // 相邻的同一组放在一起。手机上没打字时，收藏和存储排成两列小卡片。
  const parts: { group: Group; from: number; items: Entry[] }[] = [];
  if (ready || word) shown.forEach((it, i) => { const p = parts[parts.length - 1]; if (p?.group === it.group) p.items.push(it); else parts.push({ group: it.group, from: i, items: [it] }); });
  const tiles = (g: Group) => narrow && !word && (g === "fav" || g === "root");
  const title = narrow ? t("搜索") : t("快速跳转");
  return createPortal(
    <div className="pal-wrap" ref={wrap} onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="pal" role="dialog" aria-modal="true" aria-label={title} onKeyDown={onKey}>
        <div className="pal-input">
          <div className="pal-field">
            {searching ? <LoaderCircle className="spin" aria-hidden="true" /> : <Search aria-hidden="true" />}
            <input ref={input} autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder={narrow ? t("搜索文件、页面或设置") : t("去哪个目录、文件、页面或设置")} aria-label={title} role="combobox" aria-expanded="true" aria-controls="pal-list" aria-activedescendant={shown.length ? "pal-" + active : undefined}
              autoComplete="off" autoCorrect="off" autoCapitalize="off" spellCheck={false} enterKeyHint={narrow ? "search" : "go"} />
            {narrow && q && <button type="button" className="pal-clear" onClick={() => { setQ(""); input.current?.focus(); }} aria-label={t("清空")}><X /></button>}
          </div>
          {narrow && <button type="button" className="pal-close" onClick={onClose}>{t("取消")}</button>}
        </div>
        {/* 手指一滑列表就收起键盘，多看几行 */}
        <div className="pal-list" id="pal-list" role="listbox" aria-label={title} ref={list} onTouchMove={() => input.current?.blur()}>
          {parts.map((p) => (
            <div key={p.group + p.from} className={"pal-part" + (tiles(p.group) ? " tiles" : "")} role="group" aria-label={names[p.group] || undefined}>
              {names[p.group] && <div className="pal-group" role="presentation">{names[p.group]}</div>}
              {p.items.map((it, k) => {
                const i = p.from + k;
                return (
                  <div key={it.id} id={"pal-" + i} data-i={i} role="option" aria-selected={i === active} className={"pal-item" + (i === active ? " on" : "")} title={it.sub} onPointerMove={(e) => e.pointerType !== "touch" && i !== active && setActive(i)} onClick={() => go(it)}>
                    <span className="pal-icon" aria-hidden="true">{it.icon}</span>
                    <span className="pal-text">
                      <span className="pal-label">{it.label}</span>
                      {it.sub && <span className="pal-sub">{it.sub === "/" ? t("全部文件") : it.sub}</span>}
                    </span>
                    <CornerDownLeft className="pal-enter" aria-hidden="true" />
                  </div>
                );
              })}
            </div>
          ))}
        </div>
      </div>
    </div>,
    document.body,
  );
}
