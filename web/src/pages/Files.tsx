import { Suspense, lazy, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import {
  ArrowDown, ArrowUp, Check, ChevronDown, ChevronLeft, ChevronRight, Folder, Plus, X, CircleAlert, ClipboardCopy, ClipboardPaste, Copy, CloudDownload, Download, Ellipsis, ExternalLink, Eye, FileArchive, FolderArchive, FolderInput, FolderOpen, FolderDown, FolderPlus, FolderUp, House, LayoutGrid, Lock, Link as LinkIcon, List as ListIcon, LoaderCircle, LogIn, Pencil, PencilLine, RefreshCw, Search, Share2, ChartPie, CopyMinus, ImagePlus, Images, Inbox, Info, ListChecks, Scissors, Settings2, Terminal, Trash2, Upload, UploadCloud, Star, StarOff,
} from "lucide-react";
import { LinksDialog } from "./files/LinksDialog";
import { DetailsDialog } from "./files/DetailsDialog";
import { api, archiveURL, hasThumb, saveContent, signedURL, thumbURL, type ApiError, type Item, type ListReply } from "../api";
import { useT } from "../i18n";
import { baseName, isArchive, join, parentOf, pathFromURL, splitExt, urlFromPath } from "../paths";
import { ContextMenu, Empty, Md, Sheet, SheetItems, copyText, fmtSize, fmtTime, toast, toastErr, type CtxItem, Menu, useNarrow } from "../components/ui";
import { GridView, ListView, parseSort, sortItems, type DragHandlers, type SortState } from "../components/FileList";
import { ReceiveDialog } from "../components/ReceiveDialog";
import { ShareDialog } from "../components/ShareDialog";
import { BatchRenameDialog, CompressDialog, CopyMoveDialog, DecompressDialog, DeleteDialog, NameDialog, OfflineDialog, TransferConfirm } from "./files/dialogs";
import { UnlockForm, VaultUnlockForm } from "../components/Unlock";
import { useVaultIdle } from "./files/vault";
import { UsageDialog } from "./files/UsageDialog";
import { DupsDialog } from "./files/DupsDialog";
import { PhotosView } from "./files/PhotosView";
import { stopIn } from "../player";
import { DRAG_TYPE, setClip, useClip } from "./files/clipboard";
import { ArchiveView } from "./files/ArchiveView";
import { FavStrip } from "../components/Favorites";
import { favoritesOutdated, isFavorite, refreshFavorites, toggleFavorites, useFavorites } from "../favorites";
import { noteOpened, openedAfter } from "../recent";
import { recall, remember } from "../remember";
import { noQuery, parseSearch, searchURL } from "../search";
import { SearchView } from "./files/SearchView";
import { canPickFolder, collectDrop, fromDirInput, useUploadsContext, type PendingFile } from "./files/uploads";

export { pathFromURL, urlFromPath };

// 预览浮层和各个预览器按需加载，不进主包。
// 编辑存储的对话框和存储页共用，只有管理员会用到，按需加载。
const StorageQuickEdit = lazy(() => import("./Storages").then((m) => ({ default: m.StorageQuickEdit })));
const PreviewDialog = lazy(() => import("../previews/PreviewDialog").then((m) => ({ default: m.PreviewDialog })));

type View = "list" | "grid";

/** 上一次读到的目录能做什么、有没有照片可看、目录设置里的视图：换目录时工具栏先照着画，读到后再更新，按钮不会先消失再冒出来。 */
interface LastDir { write: boolean; perms?: string[]; photos?: boolean; view?: View }
const LAST = "files.last";
/** 这份权限里有没有这一项。服务器没给 perms 时按 write 推断。 */
const allows = (d: Pick<ListReply, "write" | "perms"> | null | undefined, a: string) => {
  if (!d) return false;
  if (d.perms) return d.perms.includes(a) || (a === "write" && d.write);
  return d.write && ["write", "rename", "delete", "copy", "move"].includes(a);
};

function load<T>(k: string): T | null {
  try { const v = localStorage.getItem(k); return v ? (JSON.parse(v) as T) : null; } catch { return null; }
}
function save(k: string, v: unknown) { try { localStorage.setItem(k, JSON.stringify(v)); } catch { /* 忽略 */ } }

type Dialog =
  | { kind: "mkdir" } | { kind: "rename"; item: Item } | { kind: "delete"; names: string[] }
  | { kind: "copy" | "move" | "batch"; names: string[] } | { kind: "share"; names: string[]; self?: boolean } | { kind: "receive"; path: string } | { kind: "offline" }
  | { kind: "decompress"; name: string } | { kind: "compress"; names: string[] } | { kind: "archive"; item: Item } | { kind: "details"; item: Item } | { kind: "storage"; path: string; mode: "edit" | "icon" }
  | { kind: "usage" | "dups"; path: string } | { kind: "links"; names: string[] }
  | { kind: "xfer"; mode: "copy" | "move"; from: string; names: string[]; to: string; fromClip?: boolean };

interface ArchivePreview { archive: string; item: Item; inner: string; siblings: Item[]; innerDir: string }

/** 只有触屏、没有鼠标（手机、平板）：这时没有双击和悬停。 */
const touchOnly = () => typeof matchMedia === "function" && matchMedia("(hover: none) and (pointer: coarse)").matches;

const isMedia = (name: string) => /\.(jpe?g|jfif|png|gif|webp|bmp|heic|heif|avif|tiff?|mp4|mov|m4v|mkv|webm|avi|3gp|mts|m2ts|wmv|flv)$/i.test(name);

/** 有没有可能翻出照片来：里面有照片、视频，或者有子目录。 */
const hasPhotos = (items: Item[]) => items.some((x) => x.is_dir || isMedia(x.name));

/** 不能改名、移动、删除的条目：挂载点和虚拟目录。 */
const fixed = (it: Item) => !!(it.mount || it.virtual);

export function Files({ guest = false, admin = false, onFind }: { guest?: boolean; admin?: boolean; onFind: () => void }) {
  const t = useT();
  const loc = useLocation();
  const nav = useNavigate();
  const path = pathFromURL(loc.pathname);

  const [data, setData] = useState<ListReply | null>(null);
  const [error, setError] = useState<{ msg: string; code: string; status: number } | null>(null);
  const [loading, setLoading] = useState(false);
  // 用户自己点过的排序和视图记在本机，优先于目录设置里的默认值。
  const [userSort, setUserSort] = useState<SortState | null>(() => load("lumibox.sort"));
  const [userView, setUserView] = useState<View | null>(() => load("lumibox.view"));
  const [sel, setSel] = useState<Set<string>>(new Set());
  const anchor = useRef(""); // 连选的起点
  const cursor = useRef({ i: -1, name: "" }); // 键盘移到了哪一项
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [preview, setPreview] = useState<string | null>(null);
  const [arcPreview, setArcPreview] = useState<ArchivePreview | null>(null);
  const [ctx, setCtx] = useState<{ x: number; y: number; names: string[] } | null>(null);
  const [dragging, setDragging] = useState(false);
  const [focusName, setFocusName] = useState<string | undefined>();
  const [query, setQuery] = useState("");
  const search = useMemo(() => parseSearch(loc.search), [loc.search]);
  // 手机布局：picking 是从“更多”里进入的多选（还没选任何一项时也保持多选状态），mSearch 是没登录的访客把顶栏展开成搜索框（登录了的打开搜索页），sheet 是底部弹出的菜单。
  const narrow = useNarrow();
  const [picking, setPicking] = useState(false);
  const [mSearch, setMSearch] = useState(false);
  const [sheet, setSheet] = useState<"more" | "add" | null>(null);
  const selecting = narrow && (picking || sel.size > 0);
  const fileInput = useRef<HTMLInputElement>(null);
  const dirInput = useRef<HTMLInputElement>(null);
  const box = useRef<HTMLElement>(null);

  const dataPath = useRef(""); // data 是哪个目录的列表
  // 最近一次请求的编号：先点 A 再快速点 B，A 的结果晚到时不能显示在 B 下面。
  const reqSeq = useRef(0);
  const refresh = useCallback(async (force = false) => {
    const seq = ++reqSeq.current;
    setLoading(true);
    try {
      const r = await api.list(path, force);
      if (seq !== reqSeq.current) return;
      dataPath.current = path;
      setData(r); setError(null);
      if (force || favoritesOutdated(path, r.items)) refreshFavorites(); // 改名、移动、删除、恢复、解锁之后都会强制刷新
    } catch (e) {
      if (seq !== reqSeq.current) return;
      const ae = e as ApiError;
      setData(null); setError({ msg: ae.message, code: ae.code ?? "", status: ae.status ?? 0 });
      if (ae.status === 404) refreshFavorites();
    } finally { if (seq === reqSeq.current) setLoading(false); }
  }, [path]);

  useEffect(() => { setSel(new Set()); setPicking(false); anchor.current = ""; cursor.current = { i: -1, name: "" }; setFocusName(undefined); setData(null); setError(null); setPreview(null); refresh(); }, [refresh]);

  // 放在 effect 里：页面已经关掉（退出登录、换人）之后才到的回应不会再记进去。
  useEffect(() => { if (data) remember(LAST, { write: data.write, perms: data.perms, photos: hasPhotos(data.items), view: data.meta?.view === "grid" ? "grid" : "list" } satisfies LastDir); }, [data]);

  const leaveSearch = useRef(() => {});
  leaveSearch.current = () => { if (search) nav(urlFromPath(path), { replace: true }); };
  // 加密库锁上了：收起所有能看到内容的东西（列表、预览、对话框、搜索结果），换成解锁框。
  const vaultRoot = useRef<string | undefined>(undefined);
  vaultRoot.current = data?.vault?.path ?? vaultRoot.current;
  const quiet = useCallback(() => { if (vaultRoot.current) stopIn(vaultRoot.current); }, []);
  // 库里的音乐只在库里放：离开之后没有页面盯着它什么时候锁上。
  useEffect(() => { const v = vaultRoot.current; if (v && path !== v && !path.startsWith(v + "/")) quiet(); }, [path]);
  useEffect(() => quiet, []);
  const vaultLocked = useCallback(() => {
    quiet();
    reqSeq.current++;
    setPreview(null); setArcPreview(null); setDialog(null); setCtx(null); setSel(new Set()); leaveSearch.current();
    setData(null); setError({ msg: "", code: "vault_locked", status: 403 });
    window.setTimeout(refreshFavorites, 300); // 等服务器也锁上，再把里面的收藏收起来
  }, []);
  useVaultIdle(data?.vault, vaultLocked);
  const root = vaultRoot.current;
  const inVault = data ? !!data.vault : !error && !!root && (path === root || path.startsWith(root + "/")); // 没读到时，还在刚才那个加密库里才画“锁定”
  const lockVault = () => { const vp = data?.vault?.path; if (vp) api.vaultLock(vp).catch(() => {}); vaultLocked(); };

  // 从搜索结果跳过来：选中并滚动到那一项；双击过来的还要直接打开它。
  const jump = loc.state as { focus?: string; open?: boolean } | null;
  const wanted = jump?.focus;
  const wantOpen = !!jump?.open;
  useEffect(() => {
    // 刚跳过来的那一下 data 还是上一个目录的，等新目录读完再处理。
    if (!wanted || !data || dataPath.current !== path) return;
    const it = data.items.find((x) => x.name === wanted);
    if (it) {
      setSel(new Set([wanted])); setFocusName(wanted);
      if (wantOpen && !it.is_dir) openRef.current(it);
    } else toast(t("没有找到“{name}”，可能已经移走或删除了", { name: wanted }), "err");
    nav(loc.pathname + loc.search, { replace: true, state: null });
  }, [wanted, wantOpen, data, path, nav, loc.pathname, loc.search, t]);

  const items = data?.items ?? null;
  const meta = data?.meta;
  const sort = userSort ?? parseSort(meta?.sort) ?? { key: "name", desc: false };
  const view: View = userView ?? (meta?.view === "grid" || meta?.view === "list" ? meta.view : "list");
  const setSort = (s: SortState) => { setUserSort(s); save("lumibox.sort", s); };
  // 照片视图写在地址里，只对这个目录有效：换个目录又是平常的列表，也不会一进大目录就到处找照片。
  const [photoTick, setPhotoTick] = useState(0);
  const photos = !guest && !error && !search && new URLSearchParams(loc.search).get("view") === "photos";
  // 还没读到这个目录时，工具栏照上一个目录的画。刚打开网站没有上一个：管理员在哪里都什么都能做，最上层又都是目录，可以直接画；
  // 别的情况不知道会有哪几个按钮，整条先不露出来（最多一秒，见 .toolbar.soon），不让后到的按钮把搜索框挤开。
  const last = recall<LastDir>(LAST) ?? (admin ? { write: true, perms: ["write", "offline"], photos: path === "/" || undefined } as LastDir : undefined);
  const known = !!data || !!error || last?.photos !== undefined;
  const canPhotos = !guest && (photos || (items ? hasPhotos(items) : !error && !!last?.photos));
  const setPhotos = (on: boolean) => { if (on !== photos) { setSel(new Set()); setPicking(false); nav(loc.pathname + (on ? "?view=photos" : ""), { replace: !on }); } };
  const setView = (v: View) => { setPhotos(false); setUserView(v); save("lumibox.view", v); };
  const refreshAll = () => { refresh(true); setPhotoTick((n) => n + 1); };
  // 只用来高亮：自己没点过视图、目录又还没读到时，先照上一个目录的；没有上一个就都不亮，不先亮“列表”再跳到“网格”。
  const shownView = photos ? "photos" : userView ?? (data || error ? view : last?.view);

  const sorted = useMemo(() => (items ? sortItems(items, sort) : []), [items, sort.key, sort.desc]);
  const byName = useMemo(() => new Map(sorted.map((x) => [x.name, x])), [sorted]);

  // can、thumbOf、onMenu 是普通函数，不要包 useCallback：依赖不同的几个 useCallback 会各自抓着别的渲染留下的变量，
  // 一环扣一环，每打开一次目录就把当时的整份列表多留一份，页面开久了内存一直涨。列表的行没有用 memo，包了也不省事；
  // 以后要给行加 memo，回调改成从 ref 里取最新的值。
  /** 当前目录上能不能做某个动作；没读到之前什么都不能做。 */
  const can = (a: string) => allows(data, a);
  /** 工具栏上要不要画这个按钮：没读到之前照上一个目录的画，点了不执行。不变淡，不然每进一个目录都闪一下。打不开、锁着时不画。 */
  const may = (a: string) => allows(data ?? (error ? null : last), a);
  const wait = !data || undefined;
  const writable = can("write");
  const canReceive = !guest && can("share") && writable;
  // 撤销删除：提示还在的时候人可能已经去了别的目录，所以刷新的是当时所在的目录。
  const refreshNow = useRef(refresh);
  refreshNow.current = refresh;
  const undoDelete = async (ids: number[]) => {
    try {
      const r = await api.restoreTrash(ids);
      if (r.failed.length) toast(t("{n} 项没有恢复：{err}", { n: r.failed.length, err: t(r.failed[0].error) }), "err");
      else toast(t("已恢复 {n} 项", { n: r.restored.length }));
      refreshNow.current(true);
    } catch (e) { toastErr(e); }
  };
  const goTasks = guest ? undefined : () => nav("/@tasks");

  const editStorage = (p: string) => setDialog({ kind: "storage", path: p, mode: "edit" });
  const changeIcon = (p: string) => setDialog({ kind: "storage", path: p, mode: "icon" });
  const fileURL = (it: Item, attach = false) => signedURL(join(path, it.name), it.sign, attach);
  const thumbOf = (it: Item) => (hasThumb(it) ? thumbURL(join(path, it.name), it) : undefined);
  const segs = path.split("/").filter(Boolean);
  // ---- 收藏 ----
  const favs = useFavorites();
  const favItem = (paths: string[], label = t("加入收藏")): CtxItem => paths.every((p) => isFavorite(favs, p))
    ? { label: t("取消收藏"), icon: <StarOff />, onClick: () => toggleFavorites(paths) }
    : { label, icon: <Star />, onClick: () => toggleFavorites(paths) };
  const selItems = sorted.filter((x) => sel.has(x.name));

  // ---- 剪切 / 复制 / 粘贴（可以跨存储） ----
  const clip = useClip();
  const toClip = (mode: "cut" | "copy", names: string[]) => {
    setClip({ mode, dir: path, names });
    toast(mode === "cut" ? t("已剪切 {n} 项，到目标目录粘贴", { n: names.length }) : t("已复制 {n} 项，到目标目录粘贴", { n: names.length }));
  };
  // 剪切后还在原目录时不显示粘贴（移动到原处没有意义）。
  const mayPaste = !!clip && may("write") && !(clip.mode === "cut" && clip.dir === path);
  const canPaste = mayPaste && writable;
  const paste = () => {
    if (!clip || !writable) return;
    setDialog({ kind: "xfer", mode: clip.mode === "cut" ? "move" : "copy", from: clip.dir, names: clip.names, to: path, fromClip: true });
  };

  // ---- 拖到文件夹或路径上：移动，按住 Ctrl 复制 ----
  const dragSrc = useRef<{ dir: string; names: string[] } | null>(null);
  const dropTo = (to: string, e: React.DragEvent) => {
    const src = dragSrc.current;
    dragSrc.current = null;
    if (!src || to === src.dir) return;
    setDialog({ kind: "xfer", mode: e.ctrlKey || e.altKey || e.metaKey ? "copy" : "move", from: src.dir, names: src.names, to });
  };
  const acceptsDrop = (to: string, e: React.DragEvent) => {
    const src = dragSrc.current;
    if (!src || !e.dataTransfer.types.includes(DRAG_TYPE) || to === src.dir) return false;
    return !src.names.some((n) => { const p = join(src.dir, n); return to === p || to.startsWith(p + "/"); });
  };
  const drag: DragHandlers | undefined = guest ? undefined : {
    start: (it, e) => {
      const names = sel.has(it.name) ? [...sel] : [it.name];
      if (!(can("move") || can("copy")) || names.some((n) => { const x = byName.get(n); return !x || fixed(x); })) return false;
      dragSrc.current = { dir: path, names };
      e.dataTransfer.setData(DRAG_TYPE, JSON.stringify(dragSrc.current));
      e.dataTransfer.effectAllowed = "copyMove";
      return true;
    },
    accepts: (it, e) => acceptsDrop(join(path, it.name), e),
    drop: (it, e) => dropTo(join(path, it.name), e),
    end: () => { dragSrc.current = null; },
  };
  const crumbDrop = (to: string) => guest ? {} : {
    onDragOver: (e: React.DragEvent<HTMLButtonElement>) => { if (acceptsDrop(to, e)) { e.preventDefault(); e.currentTarget.classList.add("drop-target"); } },
    onDragLeave: (e: React.DragEvent<HTMLButtonElement>) => e.currentTarget.classList.remove("drop-target"),
    onDrop: (e: React.DragEvent<HTMLButtonElement>) => { e.currentTarget.classList.remove("drop-target"); if (acceptsDrop(to, e)) { e.preventDefault(); dropTo(to, e); } },
  };

  const open = (it: Item) => {
    if (it.is_dir) nav(urlFromPath(join(path, it.name)));
    else if (isArchive(it.name)) setDialog({ kind: "archive", item: it });
    else setPreview(it.name);
  };
  const openRef = useRef(open);
  openRef.current = open;

  const click = (e: React.MouseEvent, idx: number) => {
    const name = sorted[idx].name;
    const plain = !e.metaKey && !e.ctrlKey && !e.shiftKey;
    // 触屏和手机布局上没有双击：点一下就打开；在多选时，点一下是加选或取消（和常见的手机文件管理一样）。
    if (plain && (touchOnly() || narrow)) {
      if (sel.size > 0 || selecting) toggle(name);
      else open(sorted[idx]);
      return;
    }
    const start = sorted.findIndex((x) => x.name === anchor.current);
    cursor.current = { i: idx, name };
    // 单击文件夹不勾选也不进入（双击才进入）；要选文件夹用勾选框，或按住 Ctrl / Shift 点。
    if (sorted[idx].is_dir && plain) return;
    setSel((prev) => {
      const next = new Set(e.metaKey || e.ctrlKey ? prev : []);
      const from = e.shiftKey ? start : -1;
      if (from >= 0) {
        const [a, b] = [Math.min(from, idx), Math.max(from, idx)];
        for (let i = a; i <= b; i++) next.add(sorted[i].name);
      } else if ((e.metaKey || e.ctrlKey) && prev.has(name)) {
        next.delete(name);
      } else {
        next.add(name);
      }
      return next;
    });
    if (!e.shiftKey) anchor.current = name;
  };
  const toggle = (name: string) => setSel((prev) => { const n = new Set(prev); if (n.has(name)) n.delete(name); else n.add(name); return n; });
  const allSelected = sorted.length > 0 && sel.size === sorted.length;
  // 手机上长按一项：进入多选并选中它。
  const press = (idx: number) => { const name = sorted[idx]?.name; if (name) setSel((prev) => new Set(prev).add(name)); };
  const endPick = () => { setPicking(false); setSel(new Set()); };

  // ---- 后台任务结束后刷新 ----
  // 复制、移动、批量重命名、解压、离线下载都是后台任务，提交后跟着看：每结束一个就刷新一次列表，全部结束就停。
  const refreshRef = useRef(refresh);
  refreshRef.current = refresh;
  const watchTimer = useRef<number | null>(null);
  const watchTasks = useCallback(() => {
    if (watchTimer.current !== null) return;
    let last = -1, rounds = 0;
    const tick = async () => {
      watchTimer.current = null;
      let active = 0;
      try { active = ((await api.tasks()) ?? []).filter((x) => x.state === "waiting" || x.state === "running").length; } catch { active = 0; }
      if (last >= 0 && active < last || active === 0) refreshRef.current(true);
      last = active;
      // 最多跟 30 分钟；之后的变化等用户手动刷新。
      if (active > 0 && ++rounds < 1200) watchTimer.current = window.setTimeout(tick, 1500);
    };
    watchTimer.current = window.setTimeout(tick, 800);
  }, []);
  useEffect(() => () => { if (watchTimer.current !== null) clearTimeout(watchTimer.current); }, []);

  // ---- 上传 ----
  const pathRef = useRef(path);
  pathRef.current = path;
  const upTimer = useRef<number | null>(null);
  const uploads = useUploadsContext();
  useEffect(() => uploads.onDone((dir) => {
    // 传完的文件在当前目录（或它的子目录）里时，合并成一次刷新。
    const cur = pathRef.current;
    if (dir !== cur && !dir.startsWith(cur === "/" ? "/" : cur + "/")) return;
    if (upTimer.current !== null) clearTimeout(upTimer.current);
    upTimer.current = window.setTimeout(() => { upTimer.current = null; refreshRef.current(true); }, 600);
  }), [uploads.onDone]);
  useEffect(() => () => { if (upTimer.current !== null) clearTimeout(upTimer.current); }, []);
  const enqueue = (list: PendingFile[]) => {
    if (!list.length) return;
    if (!writable) { toast(t("这里不能上传"), "err"); return; }
    uploads.show();
    uploads.enqueue(path, list).catch(toastErr);
  };

  // ---- 右键菜单 ----
  const onMenu = (it: Item, x: number, y: number) => {
    // 在已经选中的几项之一上右键：菜单作用于全部选中的项（和桌面的文件管理器一样）；
    // 在没选中的项上右键或点“⋯”：只作用于这一项，不改动选择。
    setCtx({ x, y, names: sel.size > 1 && sel.has(it.name) ? [...sel] : [it.name] });
  };

  // 在列表空白处右键：当前目录的菜单（新建、上传、粘贴、全选、视图……）。
  const onBlankMenu = (e: React.MouseEvent) => {
    // 行和格子自己的右键菜单已经处理过（preventDefault）；输入框里保留浏览器的菜单。
    if (e.defaultPrevented || search || (e.target as HTMLElement).closest("input, textarea, .selbar, [data-name]")) return;
    e.preventDefault();
    setCtx({ x: e.clientX, y: e.clientY, names: [] });
  };
  // 对一个目录的整理：看看什么占了空间，找出重复的文件。都是后台任务，访客没有。
  const cleanupItems = (dir: string): CtxItem[] => (guest || !data ? [] : [
    { label: t("占用分析"), icon: <ChartPie />, onClick: () => setDialog({ kind: "usage", path: dir }) },
    { label: t("找重复文件"), icon: <CopyMinus />, onClick: () => setDialog({ kind: "dups", path: dir }) },
  ]);
  const dirMenuItems = (): CtxItem[] => {
    const out: CtxItem[] = [];
    const sep = () => out.push({ label: "", sep: true });
    if (writable) {
      out.push({ label: t("新建文件夹"), icon: <FolderPlus />, onClick: () => setDialog({ kind: "mkdir" }) });
      out.push({ label: t("上传文件"), icon: <Upload />, onClick: () => fileInput.current?.click() });
      if (canPickFolder) out.push({ label: t("上传文件夹"), icon: <FolderUp />, onClick: () => dirInput.current?.click() });
    }
    if (can("offline")) out.push({ label: t("离线下载"), icon: <CloudDownload />, onClick: () => setDialog({ kind: "offline" }) });
    sep();
    if (canPaste && clip) out.push({ label: t("粘贴 {n} 项", { n: clip.names.length }), icon: <ClipboardPaste />, hint: "Ctrl+V", onClick: paste });
    sep();
    if (sorted.length) out.push({ label: t("全选"), icon: <ListChecks />, hint: "Ctrl+A", onClick: () => setSel(new Set(sorted.map((x) => x.name))) });
    out.push(view === "list"
      ? { label: t("网格视图"), icon: <LayoutGrid />, onClick: () => setView("grid") }
      : { label: t("列表视图"), icon: <ListIcon />, onClick: () => setView("list") });
    out.push({ label: t("刷新"), icon: <RefreshCw />, onClick: refreshAll });
    sep();
    out.push({ label: t("复制这个目录的链接"), icon: <LinkIcon />, onClick: () => copyText(location.origin + urlFromPath(path), t("已复制链接")) });
    if (!guest && path !== "/" && can("share")) out.push({ label: t("分享这个目录"), icon: <Share2 />, onClick: () => setDialog({ kind: "share", names: [], self: true }) });
    if (canReceive && path !== "/") out.push({ label: t("收文件链接"), icon: <Inbox />, onClick: () => setDialog({ kind: "receive", path }) });
    if (!guest && path !== "/") out.push(favItem([path], t("收藏这个目录")));
    out.push(...cleanupItems(path));
    const items: CtxItem[] = [];
    for (const x of out) {
      if (x.sep && (items.length === 0 || items[items.length - 1].sep)) continue;
      items.push(x);
    }
    while (items.length > 0 && items[items.length - 1].sep) items.pop();
    return items;
  };

  const menuItems = (names: string[]): CtxItem[] => {
    const its = names.map((n) => byName.get(n)).filter((x): x is Item => !!x);
    const one = its.length === 1 ? its[0] : null;
    const anyFixed = its.some(fixed);
    const out: CtxItem[] = [];
    const sep = () => out.push({ label: "", sep: true });
    if (one) {
      out.push({ label: t("打开"), icon: one.is_dir ? <FolderOpen /> : isArchive(one.name) ? <FileArchive /> : <Eye />, onClick: () => open(one) });
      out.push({ label: t("在新标签打开"), icon: <ExternalLink />, href: one.is_dir ? urlFromPath(join(path, one.name)) : fileURL(one), target: "_blank" });
      if (!one.is_dir) {
        out.push({ label: t("下载"), icon: <Download />, href: fileURL(one, true) });
        out.push({ label: t("复制链接"), icon: <LinkIcon />, onClick: () => copyText(location.origin + fileURL(one), t("已复制链接")) });
      }
    }
    if (its.length > 1 && its.every((x) => !x.is_dir)) out.push({ label: t("下载 {n} 个文件", { n: its.length }), icon: <Download />, onClick: () => downloadAll(its) });
    if ((one?.is_dir || its.length > 1) && canZip(its)) out.push({ label: t("打包下载"), icon: <FolderDown />, onClick: () => zipDownload(names) });
    if (canZip(its)) out.push({ label: t("复制下载命令"), icon: <Terminal />, onClick: () => setDialog({ kind: "links", names }) });
    sep();
    if (one && can("rename") && !anyFixed) out.push({ label: t("重命名"), icon: <Pencil />, onClick: () => setDialog({ kind: "rename", item: one }) });
    if (its.length > 1 && can("rename") && !anyFixed) out.push({ label: t("批量重命名"), icon: <PencilLine />, onClick: () => setDialog({ kind: "batch", names }) });
    if (can("copy") && !anyFixed) out.push({ label: t("复制到…"), icon: <Copy />, onClick: () => setDialog({ kind: "copy", names }) });
    if (can("move") && !anyFixed) out.push({ label: t("移动到…"), icon: <FolderInput />, onClick: () => setDialog({ kind: "move", names }) });
    if (can("move") && !anyFixed) out.push({ label: t("剪切"), icon: <Scissors />, hint: "Ctrl+X", onClick: () => toClip("cut", names) });
    if (can("copy") && !anyFixed) out.push({ label: t("复制"), icon: <ClipboardCopy />, hint: "Ctrl+C", onClick: () => toClip("copy", names) });
    if (one && !one.is_dir && isArchive(one.name) && can("archive")) out.push({ label: t("解压到…"), icon: <FileArchive />, onClick: () => setDialog({ kind: "decompress", name: one.name }) });
    if (can("copy") && can("read") && !anyFixed && !(one && !one.is_dir && isArchive(one.name))) out.push({ label: t("压缩到…"), icon: <FolderArchive />, onClick: () => setDialog({ kind: "compress", names }) });
    if (!guest && can("share") && !anyFixed) out.push({ label: t("分享"), icon: <Share2 />, onClick: () => setDialog({ kind: "share", names }) });
    if (one?.is_dir && canReceive) out.push({ label: t("收文件链接"), icon: <Inbox />, onClick: () => setDialog({ kind: "receive", path: join(path, one.name) }) });
    if (!guest && its.length) out.push(favItem(names.map((n) => join(path, n))));
    if (one?.is_dir) out.push(...cleanupItems(join(path, one.name)));
    sep();
    if (can("delete") && !anyFixed) out.push({ label: t("删除"), icon: <Trash2 />, danger: true, onClick: () => setDialog({ kind: "delete", names }) });
    sep();
    // 挂载点（存储）给管理员直接去改存储设置和图标。
    if (one?.mount && !one.virtual && admin) {
      out.push({ label: t("编辑存储"), icon: <Settings2 />, onClick: () => editStorage(join(path, one.name)) });
      out.push({ label: t("更换图标"), icon: <ImagePlus />, onClick: () => changeIcon(join(path, one.name)) });
    }
    if (one) out.push({ label: t("详情"), icon: <Info />, hint: "Alt+Enter", onClick: () => setDialog({ kind: "details", item: one }) });
    // 去掉开头、结尾和连续的分隔线（中间那组操作可能一项都没有）。
    const items: CtxItem[] = [];
    for (const x of out) {
      if (x.sep && (items.length === 0 || items[items.length - 1].sep)) continue;
      items.push(x);
    }
    while (items.length > 0 && items[items.length - 1].sep) items.pop();
    return items;
  };

  // 打包下载：服务器按当前权限核对一遍、给出几分钟内有效的地址，再交给浏览器下载（边读边打包，不占页面内存）。
  // 文件夹没有签名，只能按当前目录的读取权限估计；选中的文件带签名就说明能读。最终以服务器的判定为准。
  const canZip = (its: Item[]) => its.length > 0 && (can("read") || its.some((x) => !!x.sign));
  const zipDownload = async (names: string[]) => {
    try {
      const r = await api.zip(names.map((n) => join(path, n)));
      if (r.skipped > 0) toast(t("有 {n} 项没有下载权限或需要密码，没有打进包里", { n: r.skipped }));
      const a = document.createElement("a");
      a.href = r.url; a.download = r.name; a.rel = "noopener";
      document.body.appendChild(a); a.click(); a.remove();
    } catch (e) { toastErr(e); }
  };

  // 一次下载多个文件：逐个触发浏览器下载，间隔一点免得被当成弹窗拦掉。
  const downloadAll = (its: Item[]) => {
    its.forEach((it, i) => setTimeout(() => {
      const a = document.createElement("a");
      a.href = fileURL(it, true); a.download = it.name; a.rel = "noopener";
      document.body.appendChild(a); a.click(); a.remove();
    }, i * 400));
  };

  const rowMenu = (it: Item) => (
    <button className="icon-btn sm bare" aria-haspopup="menu" aria-label={t("更多操作")} title={t("更多操作")}
      onClick={(e) => { e.stopPropagation(); const r = e.currentTarget.getBoundingClientRect(); onMenu(it, r.right - 190, r.bottom + 4); }}><Ellipsis /></button>
  );

  // ---- 搜索 ----
  // 条件都在地址栏里（见 search.ts）；清空关键词又没有别的条件时，回到这个目录。
  const runSearch = (q: string) => {
    q = q.trim();
    const next = { ...(search ?? noQuery), q };
    if (q || next.type || next.size || next.time) nav(searchURL(path, next), { state: { from } });
    else nav(urlFromPath(path));
  };
  // 从搜索页搜全部文件时范围是最上层，取消要回到原来那个目录。
  const from = (loc.state as { from?: string } | null)?.from;
  const endSearch = () => { setQuery(""); setMSearch(false); if (search) nav(urlFromPath(from ?? path)); };
  useEffect(() => { setQuery(search?.q ?? ""); if (!search) setMSearch(false); }, [search, path]);

  // ---- 键盘 ----
  const searchInput = useRef<HTMLInputElement>(null);
  const indexOf = useMemo(() => new Map(sorted.map((x, i) => [x.name, i])), [sorted]);
  // 键盘从哪一项出发：焦点在哪一行就是哪一行，否则是上次点的、移到的那一项。那一项已经不在了（刚删掉）时返回它原来的位置，gone 为真。
  const here = (): { i: number; gone?: boolean } => {
    const row = document.activeElement?.closest<HTMLElement>("[data-name]");
    const i = indexOf.get(row && box.current?.contains(row) ? row.dataset.name! : cursor.current.name);
    return i !== undefined ? { i } : { i: Math.min(cursor.current.i, sorted.length - 1), gone: true };
  };
  // 把选中和焦点移到第 to 项；extend（按住 Shift）时从起点连选到这里。
  const moveTo = (to: number, extend: boolean) => {
    const start = extend ? indexOf.get(anchor.current) ?? here().i : -1;
    const name = sorted[to].name;
    if (start >= 0) {
      anchor.current = sorted[start].name;
      setSel(new Set(sorted.slice(Math.min(start, to), Math.max(start, to) + 1).map((x) => x.name)));
    } else {
      anchor.current = name;
      setSel(new Set([name]));
    }
    cursor.current = { i: to, name };
    setFocusName(name); // 还没画出来的行由列表滚过去再给焦点
    requestAnimationFrame(() => {
      const el = box.current?.querySelector<HTMLElement>(`[data-name="${CSS.escape(name)}"]`);
      el?.scrollIntoView({ block: "nearest" });
      el?.querySelector<HTMLElement>("button.link")?.focus({ preventScroll: true });
    });
  };
  // 按键要移到哪一项；不是移动用的键返回 -1。网格一行有几格、一屏有几行，都看画出来的样子。
  const keyTarget = (key: string): number => {
    const last = sorted.length - 1, { i, gone } = here();
    const grid = view === "grid";
    const cols = grid ? Math.max(1, Number(box.current?.querySelector<HTMLElement>("[data-cols]")?.dataset.cols) || 1) : 1;
    if (key === "Home") return 0;
    if (key === "End") return last;
    if (key === "PageDown" || key === "PageUp") {
      const row = box.current?.querySelector<HTMLElement>("[data-name]"), pane = box.current?.querySelector<HTMLElement>(".lb-filelist");
      const page = Math.max(1, Math.floor((pane?.clientHeight ?? 0) / (row?.offsetHeight || 52)) - 1) * cols;
      return Math.min(last, Math.max(0, i + (key === "PageDown" ? page : -page)));
    }
    const step = key === "ArrowDown" ? cols : key === "ArrowUp" ? -cols : grid && key === "ArrowRight" ? 1 : grid && key === "ArrowLeft" ? -1 : 0;
    if (!step) return -1;
    if (i < 0) return step > 0 ? 0 : last;
    if (gone) return i;
    if (i + step < 0) return cols > 1 && step < -1 ? i : 0;
    // 最后一行没排满时，从上一行往下移到最后一项；已经在最后一行就不动。
    if (i + step > last) return cols > 1 && step > 1 && Math.floor(i / cols) === Math.floor(last / cols) ? i : last;
    return i + step;
  };
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const at = e.target as HTMLElement;
      if (e.defaultPrevented || dialog || preview || ctx || arcPreview || at.closest("input:not([type=checkbox]), textarea, select, [role=dialog], [role=menu], [role=listbox]")
        || document.querySelector("[aria-modal=true]")) return;
      const bare = !e.ctrlKey && !e.metaKey && !e.altKey;
      if (e.key === "/" && bare) { e.preventDefault(); searchInput.current?.focus(); return; }
      // 看搜索结果时，列表里的按键由结果自己处理；这里只管移进去和退出来。
      if (search) {
        if (bare && e.key === "ArrowDown") { e.preventDefault(); box.current?.querySelector<HTMLElement>("button.hit")?.focus(); }
        else if (bare && (e.key === "Backspace" || e.key === "Escape")) { e.preventDefault(); nav(urlFromPath(path)); }
        return;
      }
      if (photos && !(e.key === "Backspace" && bare || e.key === "ArrowUp" && e.altKey)) return; // 列表没有显示，选中、删除之类的快捷键不能用
      if (e.metaKey && e.key === "Backspace") { if (sel.size && can("delete") && !selItems.some(fixed)) { e.preventDefault(); setDialog({ kind: "delete", names: [...sel] }); } return; }
      if ((e.key === "Backspace" && bare || e.key === "ArrowUp" && e.altKey) && path !== "/") {
        // 回到上级之后停在刚才的目录上，接着用方向键。
        e.preventDefault(); nav(urlFromPath(parentOf(path)), { state: { focus: baseName(path) } }); return;
      }
      if (bare && sorted.length) {
        const to = keyTarget(e.key);
        if (to >= 0) { e.preventDefault(); moveTo(to, e.shiftKey); return; }
      }
      // 空格预览：焦点在某一行的名字上就是那一项，否则是选中的那一项。别的按钮、勾选框上的空格照常。
      if (e.key === " " && bare) {
        const link = at.closest("[data-name] button.link");
        if (!link && at.closest("button, a, input, label, summary, [role=button], [tabindex]")) return;
        const it = sorted[link ? here().i : sel.size === 1 ? indexOf.get([...sel][0]) ?? -1 : -1];
        if (!it) return;
        e.preventDefault();
        if (it.is_dir) setDialog({ kind: "details", item: it });
        else open(it);
        return;
      }
      // 焦点在按钮上时回车由按钮自己处理（名字按钮就是打开）。
      if (e.key === "Enter" && bare && sel.size === 1 && !at.closest("button, a")) {
        const it = sorted.find((x) => sel.has(x.name));
        if (it) { e.preventDefault(); open(it); }
        return;
      }
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "a") { e.preventDefault(); setSel(new Set(sorted.map((x) => x.name))); }
      else if ((e.ctrlKey || e.metaKey) && (e.key.toLowerCase() === "x" || e.key.toLowerCase() === "c") && sel.size) {
        // 页面上选中了文字时让浏览器照常复制文字。
        if (window.getSelection()?.toString()) return;
        const cut = e.key.toLowerCase() === "x";
        if (selItems.some(fixed) || !can(cut ? "move" : "copy")) return;
        e.preventDefault();
        toClip(cut ? "cut" : "copy", [...sel]);
      }
      else if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "v" && canPaste) { e.preventDefault(); paste(); }
      else if (e.key === "Escape") setSel(new Set());
      else if (e.key === "Delete" && sel.size && can("delete") && !selItems.some(fixed)) setDialog({ kind: "delete", names: [...sel] });
      else if (e.key === "Enter" && e.altKey && sel.size === 1) { const it = sorted.find((x) => sel.has(x.name)); if (it) { e.preventDefault(); setDialog({ kind: "details", item: it }); } }
      else if (e.key === "F2" && sel.size === 1 && can("rename")) { const it = sorted.find((x) => sel.has(x.name)); if (it && !fixed(it)) setDialog({ kind: "rename", item: it }); }
      else if ((e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey))) {
        // 焦点不在某一行上时，菜单出现在列表中间；什么都没选时是当前目录的菜单。
        e.preventDefault();
        const r = box.current?.getBoundingClientRect();
        setCtx({ x: r ? r.left + r.width / 2 - 90 : 200, y: r ? r.top + 80 : 200, names: [...sel] });
      }
    };
    // 有的浏览器松开空格时还会点一下按钮，打开就成了两次。
    const onUp = (e: KeyboardEvent) => { if (e.key === " " && (e.target as HTMLElement).closest?.("[data-name] button.link")) e.preventDefault(); };
    document.addEventListener("keydown", onKey);
    document.addEventListener("keyup", onUp);
    return () => { document.removeEventListener("keydown", onKey); document.removeEventListener("keyup", onUp); };
  }, [dialog, preview, ctx, arcPreview, sorted, sel, data, canPaste, clip, path, view, search, indexOf]);

  const single = selItems.length === 1 ? selItems[0] : null;
  const selFixed = selItems.some(fixed);
  const pvItem = preview ? byName.get(preview) : undefined;
  const progress = useMemo(() => guest
    ? { get: async () => null, set: () => { /* 访客不记进度 */ } }
    : {
      get: (p: string) => api.getProgress(p).then((r) => r.seconds ?? null, () => null),
      set: (p: string, pos: number, total?: number) => { api.setProgress(p, pos, total).catch(() => { /* 记进度失败不打扰用户 */ }); },
    }, [guest]);
  const pvPath = pvItem && !guest ? join(path, pvItem.name) : "";
  useEffect(() => {
    if (!pvPath) return;
    const id = window.setTimeout(() => noteOpened(pvPath), openedAfter);
    return () => window.clearTimeout(id);
  }, [pvPath]);
  const extras = !!(meta?.header || meta?.readme);

  return (
    <>
      {narrow ? (selecting && !search ? (
        // 手机多选：顶栏换成“取消、已选几项、全选”，操作在底部
        <header className="m-bar">
          <button className="icon-btn m-btn" onClick={endPick} aria-label={t("取消选择")} title={t("取消选择")}><X /></button>
          <b className="m-title grow" aria-live="polite">{sel.size ? t("已选 {n} 项", { n: sel.size }) : t("选择项目")}</b>
          <button className="btn sm bare m-txt" onClick={() => setSel(allSelected ? new Set() : new Set(sorted.map((x) => x.name)))}>{allSelected ? t("取消全选") : t("全选")}</button>
        </header>
      ) : mSearch || search ? (
        <header className="m-bar">
          <form className="searchbox m-search grow" role="search" onSubmit={(e) => { e.preventDefault(); (document.activeElement as HTMLElement | null)?.blur(); runSearch(query); }}>
            <Search aria-hidden="true" />
            <input ref={searchInput} className="input" type="search" enterKeyHint="search" autoFocus={mSearch} value={query} onChange={(e) => { setQuery(e.target.value); if (!e.target.value && search?.q) runSearch(""); }}
              placeholder={t("搜索当前目录")} aria-label={t("搜索当前目录及子目录")} />
          </form>
          <button className="btn sm bare m-txt" onClick={endSearch}>{t("取消")}</button>
        </header>
      ) : (
        // 手机顶栏：返回上一级、当前目录名（点开是上级目录列表）、搜索、更多
        <header className="m-bar">
          {segs.length > 0 && <button className="icon-btn m-btn" onClick={() => nav(urlFromPath(parentOf(path)))} aria-label={t("返回上一级")} title={t("返回上一级")}><ChevronLeft /></button>}
          {segs.length > 0 ? (
            <Menu className="m-title-wrap grow" align="down" button={(open, tg) => (
              <button className="m-title m-title-btn" onClick={tg} aria-haspopup="menu" aria-expanded={open} aria-label={t("当前位置：{path}", { path })}>
                <span className="ellipsis">{segs[segs.length - 1]}</span><ChevronDown aria-hidden="true" />
              </button>
            )}>
              {(close) => <>
                <button className="menu-item" role="menuitem" onClick={() => { close(); nav("/"); }}><House />{t("全部文件")}</button>
                {segs.slice(0, -1).map((s, i) => (
                  <button key={i} className="menu-item" role="menuitem" style={{ paddingLeft: 10 + (i + 1) * 12 }} onClick={() => { close(); nav(urlFromPath("/" + segs.slice(0, i + 1).join("/"))); }}><Folder /><span className="ellipsis">{s}</span></button>
                ))}
                <div className="menu-item m-here" aria-current="page" style={{ paddingLeft: 10 + segs.length * 12 }}><FolderOpen /><span className="ellipsis">{segs[segs.length - 1]}</span><Check className="tick" /></div>
              </>}
            </Menu>
          ) : <b className="m-title grow">{t("全部文件")}</b>}
          {loading && <LoaderCircle className="spin m-spin" aria-label={t("加载中")} />}
          <div className="tool-set">
            <button className="icon-btn m-btn" onClick={() => (guest ? setMSearch(true) : onFind())} aria-label={t("搜索")} title={t("搜索")}><Search /></button>
            <button className="icon-btn m-btn" onClick={() => setSheet("more")} aria-haspopup="dialog" aria-label={t("更多")} title={t("更多")}>
              <Ellipsis />{mayPaste && <span className="m-dot" aria-hidden="true" />}
            </button>
          </div>
        </header>
      )) : <header className="lb-topbar">
        <nav className="lb-crumbs" aria-label={t("当前位置")}>
          <button className={"lb-crumb" + (segs.length === 0 ? " current" : "")} onClick={() => nav("/")} {...crumbDrop("/")} aria-current={segs.length === 0 ? "page" : undefined}><House />{t("全部文件")}</button>
          {segs.map((s, i) => (
            <span key={i} className="row" style={{ gap: 2, minWidth: 0 }}>
              <ChevronRight className="sep" aria-hidden="true" />
              <button className={"lb-crumb" + (i === segs.length - 1 ? " current" : "")} title={s} {...crumbDrop("/" + segs.slice(0, i + 1).join("/"))} aria-current={i === segs.length - 1 ? "page" : undefined}
                onClick={() => nav(urlFromPath("/" + segs.slice(0, i + 1).join("/")))}>{s}</button>
            </span>
          ))}
        </nav>
        <div className={"toolbar" + (known ? "" : " soon")}>
          <form className="searchbox" role="search" onSubmit={(e) => { e.preventDefault(); runSearch(query); }}>
            <Search aria-hidden="true" />
            <input ref={searchInput} className="input" type="search" value={query} onChange={(e) => { setQuery(e.target.value); if (!e.target.value && search?.q) runSearch(""); }}
              onKeyDown={(e) => { if (e.key === "Escape") { (e.target as HTMLInputElement).blur(); } }}
              placeholder={t("搜索当前目录")} aria-label={t("搜索当前目录及子目录")} title={t("在当前目录及子目录里搜索，按回车开始；在列表里按 / 跳到这里")} />
          </form>
          <div className="seg" role="radiogroup" aria-label={t("视图")}>
            <button className={shownView === "list" ? "on" : ""} role="radio" aria-checked={shownView === "list"} onClick={() => setView("list")} aria-label={t("列表")} title={t("列表")}><ListIcon /></button>
            <button className={shownView === "grid" ? "on" : ""} role="radio" aria-checked={shownView === "grid"} onClick={() => setView("grid")} aria-label={t("网格")} title={t("网格")}><LayoutGrid /></button>
            {canPhotos && <button className={photos ? "on" : ""} role="radio" aria-checked={photos} onClick={() => setPhotos(true)} aria-label={t("照片")} title={t("照片：连同子目录，按月份看")}><Images /></button>}
          </div>
          {mayPaste && clip && (
            <button className="btn paste-btn" aria-disabled={wait} onClick={paste} title={t("粘贴 {n} 项到这里（Ctrl+V）", { n: clip.names.length })}>
              <ClipboardPaste /><span className="lbl">{t("粘贴")}</span><span className="badge plain">{clip.names.length}</span>
            </button>
          )}
          <div className="tool-set">
            {inVault && <button className="icon-btn" aria-disabled={wait} onClick={() => { if (data) lockVault(); }} aria-label={t("锁定加密库")} title={t("锁定加密库")}><Lock /></button>}
            <button className="icon-btn" onClick={refreshAll} aria-label={t("刷新")} title={t("刷新")}>{loading ? <LoaderCircle className="spin" /> : <RefreshCw />}</button>
            {may("offline") && <button className="icon-btn" aria-disabled={wait} onClick={() => { if (data) setDialog({ kind: "offline" }); }} aria-label={t("离线下载")} title={t("离线下载")}><CloudDownload /></button>}
            {may("write") && <button className="icon-btn" aria-disabled={wait} onClick={() => { if (data) setDialog({ kind: "mkdir" }); }} aria-label={t("新建文件夹")} title={t("新建文件夹")}><FolderPlus /></button>}
          </div>
          {may("write") && (
            <Menu align="right down" button={(open, tg) => <button className="icon-btn primary" aria-disabled={wait} onClick={() => { if (data || open) tg(); }} aria-haspopup="menu" aria-label={t("上传")} title={t("上传")}><Upload /></button>}>
              {(close) => <>
                <button className="menu-item" role="menuitem" onClick={() => { close(); fileInput.current?.click(); }}><Upload />{t("上传文件")}</button>
                {canPickFolder && <button className="menu-item" role="menuitem" onClick={() => { close(); dirInput.current?.click(); }}><FolderUp />{t("上传文件夹")}</button>}
              </>}
            </Menu>
          )}
        </div>
      </header>}
      <input ref={fileInput} type="file" multiple hidden onChange={(e) => { enqueue([...(e.target.files ?? [])].map((file) => ({ file, rel: "" }))); e.target.value = ""; }} />
      <input ref={(el) => { dirInput.current = el; if (el) el.webkitdirectory = true; }} type="file" multiple hidden onChange={(e) => { enqueue(fromDirInput([...(e.target.files ?? [])])); e.target.value = ""; }} />

      <div className={"lb-content files-content" + (extras ? " has-extras" : "")}>
        {!guest && path === "/" && !search && !selecting && <FavStrip />}
        {meta?.header && !search && <section className="glass md-card" aria-label={t("目录说明")}><Md text={meta.header} /></section>}
        <section ref={box} className={(narrow ? "lb-filebox m-box" : "glass lb-filebox") + (sel.size > 0 && !search && !narrow ? " has-selbar" : "")} aria-busy={loading}
          onContextMenu={onBlankMenu}
          // 点列表里的空白处取消选中（点到文件、表头、按钮、勾选框、选中工具栏时不算）。
          onClick={(e) => {
            if (sel.size && !(e.target as HTMLElement).closest("[data-name], button, a, input, label, textarea, select, .selbar, .lb-gridbar, .lb-filehead, [role=columnheader]")) setSel(new Set());
          }}
          onDragEnter={(e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); setDragging(true); } }}
          onDragOver={(e) => { if (e.dataTransfer.types.includes("Files")) e.preventDefault(); }}
          onDragLeave={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node)) setDragging(false); }}
          onDrop={(e) => {
            e.preventDefault(); setDragging(false);
            if (!writable) { toast(t("这里不能上传"), "err"); return; }
            collectDrop(e.dataTransfer).then(enqueue, toastErr);
          }}>
          {dragging && <div className="lb-drop"><UploadCloud /><span>{writable ? t("松开即可上传到这里") : t("这里不能上传")}</span></div>}
          {sel.size > 0 && !search && !narrow && (
            <div className="selbar float" role="toolbar" aria-label={t("选中的项目")}>
              <span aria-live="polite" aria-atomic="true"><b>{sel.size}</b> {t("项已选择")}</span>
              <span className="grow" />
              {single && !single.is_dir && <a className="btn sm" title={t("下载")} aria-label={t("下载")} href={fileURL(single, true)}><Download /><span className="lbl">{t("下载")}</span></a>}
              {(single?.is_dir || selItems.length > 1) && canZip(selItems) && <button className="btn sm" title={t("打包下载")} aria-label={t("打包下载")} onClick={() => zipDownload([...sel])}><FolderDown /><span className="lbl">{t("打包下载")}</span></button>}
              {single && can("rename") && !selFixed && <button className="btn sm" title={t("重命名")} aria-label={t("重命名")} onClick={() => setDialog({ kind: "rename", item: single })}><Pencil /><span className="lbl">{t("重命名")}</span></button>}
              {selItems.length > 1 && can("rename") && !selFixed && <button className="btn sm" title={t("批量重命名")} aria-label={t("批量重命名")} onClick={() => setDialog({ kind: "batch", names: [...sel] })}><PencilLine /><span className="lbl">{t("批量重命名")}</span></button>}
              {can("copy") && !selFixed && <button className="btn sm" title={t("复制到…")} aria-label={t("复制到…")} onClick={() => setDialog({ kind: "copy", names: [...sel] })}><Copy /><span className="lbl">{t("复制到…")}</span></button>}
              {can("move") && !selFixed && <button className="btn sm" title={t("移动到…")} aria-label={t("移动到…")} onClick={() => setDialog({ kind: "move", names: [...sel] })}><FolderInput /><span className="lbl">{t("移动到…")}</span></button>}
              {can("move") && !selFixed && <button className="btn sm" title={t("剪切")} aria-label={t("剪切")} onClick={() => toClip("cut", [...sel])}><Scissors /><span className="lbl">{t("剪切")}</span></button>}
              {!guest && can("share") && !selFixed && <button className="btn sm" title={t("分享")} aria-label={t("分享")} onClick={() => setDialog({ kind: "share", names: [...sel] })}><Share2 /><span className="lbl">{t("分享")}</span></button>}
              {can("delete") && !selFixed && <button className="btn sm danger" title={t("删除")} aria-label={t("删除")} onClick={() => setDialog({ kind: "delete", names: [...sel] })}><Trash2 /><span className="lbl">{t("删除")}</span></button>}
            </div>
          )}
          {search ? (
            <SearchView query={search} path={path} guest={guest} admin={admin} goTasks={goTasks} onUndo={undoDelete} onTask={watchTasks} onStorage={(p, mode) => setDialog({ kind: "storage", path: p, mode })} />
          ) : error?.code === "vault_locked" ? (
            <VaultUnlockForm path={path} onUnlocked={() => refresh(true)} />
          ) : error?.code === "password_required" ? (
            <UnlockForm path={path} onUnlocked={() => refresh(true)} />
          ) : error ? (
            <Empty icon={<CircleAlert />} title={t("打不开这个目录")}>
              {error.msg}
              <span className="row" style={{ justifyContent: "center", marginTop: 6 }}>
                <button className="btn sm" onClick={() => refresh(true)}><RefreshCw />{t("重试")}</button>
                {guest && (error.status === 401 || error.status === 403) && <button className="btn sm primary" onClick={() => nav("/@login?redirect=" + encodeURIComponent(loc.pathname))}><LogIn />{t("登录")}</button>}
              </span>
            </Empty>
          ) : items === null ? (
            <Empty />
          ) : photos ? (
            <PhotosView path={path} tick={photoTick} days={data?.trash_days} progress={progress} onRemoved={() => refresh(true)} goTrash={() => nav("/@trash")}
              onReveal={(dir, name) => nav(urlFromPath(dir), { state: { focus: name } })} />
          ) : sorted.length === 0 ? (
            <Empty icon={<FolderOpen />} title={segs.length === 0 && !guest ? t("还没有挂载任何存储") : t("这个目录是空的")}>
              {segs.length === 0 && !guest ? t("到“存储”里添加本地目录或对象存储。") : writable ? t("把文件拖到这里，或者点右上角的上传。") : ""}
            </Empty>
          ) : view === "list" ? (
            <ListView items={sorted} sel={sel} sort={sort} setSort={setSort} allSelected={allSelected} label={t("文件")} thumb={thumbOf}
              selectAll={() => setSel(allSelected ? new Set() : new Set(sorted.map((x) => x.name)))}
              click={click} toggle={toggle} open={open} onMenu={onMenu} rowMenu={rowMenu} focusName={focusName} drag={drag}
              compact={narrow} selecting={selecting} press={narrow ? press : undefined} />
          ) : (
            <GridView items={sorted} sel={sel} sort={sort} click={click} toggle={toggle} open={open} allSelected={allSelected} thumb={thumbOf}
              selectAll={() => setSel(allSelected ? new Set() : new Set(sorted.map((x) => x.name)))} onMenu={onMenu} focusName={focusName} label={t("文件")} drag={drag}
              compact={narrow} selecting={selecting} press={narrow ? press : undefined} />
          )}
        </section>
        {meta?.readme && !search && <section className="glass md-card readme" aria-label="README"><Md text={meta.readme} /></section>}
      </div>


      {ctx && <ContextMenu x={ctx.x} y={ctx.y} items={ctx.names.length ? menuItems(ctx.names) : dirMenuItems()} onClose={() => setCtx(null)} label={ctx.names.length ? t("文件操作") : t("当前目录")}
        title={ctx.names.length === 1 ? ctx.names[0] : ctx.names.length ? t("已选 {n} 项", { n: ctx.names.length }) : segs[segs.length - 1] ?? t("全部文件")}
        sub={ctx.names.length === 1 ? (() => { const it = byName.get(ctx.names[0]); return it ? (it.is_dir ? fmtTime(it.mtime) : fmtSize(it.size) + " · " + fmtTime(it.mtime)) : undefined; })() : undefined} />}

      {narrow && !selecting && !search && !photos && (may("write") || may("offline")) && (
        <button className="m-fab" aria-disabled={wait} onClick={() => { if (data) setSheet("add"); }} aria-haspopup="dialog" aria-label={t("新建或上传")} title={t("新建或上传")}><Plus /></button>
      )}
      {narrow && selecting && !search && (
        // 手机多选的操作栏：盖住底部标签栏，常用的几项直接放出来，其余的在“更多”里
        <div className="m-selbar" role="toolbar" aria-label={t("选中的项目")}>
          {single && !single.is_dir
            ? <a className="m-act" href={fileURL(single, true)} aria-disabled={!sel.size || undefined}><Download /><span>{t("下载")}</span></a>
            : <button className="m-act" disabled={!sel.size || !canZip(selItems)} aria-label={t("打包下载")} title={t("打包下载")} onClick={() => zipDownload([...sel])}><FolderDown /><span aria-hidden="true">{t("下载")}</span></button>}
          <button className="m-act" disabled={!sel.size || !can("move") || selFixed} onClick={() => setDialog({ kind: "move", names: [...sel] })}><FolderInput /><span>{t("移动")}</span></button>
          {!guest && <button className="m-act" disabled={!sel.size || !can("share") || selFixed} onClick={() => setDialog({ kind: "share", names: [...sel] })}><Share2 /><span>{t("分享")}</span></button>}
          <button className="m-act danger" disabled={!sel.size || !can("delete") || selFixed} onClick={() => setDialog({ kind: "delete", names: [...sel] })}><Trash2 /><span>{t("删除")}</span></button>
          <button className="m-act" disabled={!sel.size} onClick={(e) => { const r = e.currentTarget.getBoundingClientRect(); setCtx({ x: r.left, y: r.top, names: [...sel] }); }}><Ellipsis /><span>{t("更多")}</span></button>
        </div>
      )}
      {sheet === "add" && (
        <Sheet label={t("新建或上传")} onClose={() => setSheet(null)}>
          <SheetItems onClose={() => setSheet(null)} items={[
            ...(writable ? [
              { label: t("上传文件"), icon: <Upload />, onClick: () => fileInput.current?.click() },
              ...(canPickFolder ? [{ label: t("上传文件夹"), icon: <FolderUp />, onClick: () => dirInput.current?.click() }] : []),
              { label: t("新建文件夹"), icon: <FolderPlus />, onClick: () => setDialog({ kind: "mkdir" }) },
            ] : []),
            ...(can("offline") ? [{ label: t("离线下载"), icon: <CloudDownload />, onClick: () => setDialog({ kind: "offline" }) }] : []),
            ...(canPaste && clip ? [{ label: "", sep: true }, { label: t("粘贴 {n} 项", { n: clip.names.length }), icon: <ClipboardPaste />, onClick: paste }] : []),
          ]} />
        </Sheet>
      )}
      {sheet === "more" && (
        <Sheet label={t("更多")} title={segs[segs.length - 1] ?? t("全部文件")} sub={data ? t("共 {n} 项", { n: sorted.length }) : undefined} onClose={() => setSheet(null)}>
          <SheetItems onClose={() => setSheet(null)} items={[
            ...(sorted.length ? [{ label: t("选择"), icon: <ListChecks />, onClick: () => setPicking(true) }] : []),
            ...(canPaste && clip ? [{ label: t("粘贴 {n} 项", { n: clip.names.length }), icon: <ClipboardPaste />, onClick: paste }] : []),
            { label: t("刷新"), icon: <RefreshCw />, onClick: refreshAll },
            ...(data?.vault ? [{ label: t("锁定加密库"), icon: <Lock />, onClick: lockVault }] : []),
            { label: t("复制这个目录的链接"), icon: <LinkIcon />, onClick: () => copyText(location.origin + urlFromPath(path), t("已复制链接")) },
            ...(!guest && path !== "/" && can("share") ? [{ label: t("分享这个目录"), icon: <Share2 />, onClick: () => setDialog({ kind: "share", names: [], self: true }) }] : []),
            ...(canReceive && path !== "/" ? [{ label: t("收文件链接"), icon: <Inbox />, onClick: () => setDialog({ kind: "receive", path }) }] : []),
            ...(!guest && path !== "/" ? [favItem([path], t("收藏这个目录"))] : []),
            ...cleanupItems(path),
          ]} />
          <div className="menu-sep" role="separator" />
          <div className="pref-row">
            <span className="pref-label">{t("视图")}</span>
            <div className="seg pref-seg" role="radiogroup" aria-label={t("视图")}>
              <button className={shownView === "list" ? "on" : ""} role="radio" aria-checked={shownView === "list"} onClick={() => setView("list")}><ListIcon /><span>{t("列表")}</span></button>
              <button className={shownView === "grid" ? "on" : ""} role="radio" aria-checked={shownView === "grid"} onClick={() => setView("grid")}><LayoutGrid /><span>{t("网格")}</span></button>
              {canPhotos && <button className={photos ? "on" : ""} role="radio" aria-checked={photos} onClick={() => setPhotos(true)}><Images /><span>{t("照片")}</span></button>}
            </div>
          </div>
          <div className="pref-row">
            <span className="pref-label">{t("排序")}</span>
            <div className="seg pref-seg" role="radiogroup" aria-label={t("排序")}>
              {([["name", t("名称")], ["size", t("大小")], ["mtime", t("修改时间")]] as const).map(([k, label]) => (
                <button key={k} className={sort.key === k ? "on" : ""} role="radio" aria-checked={sort.key === k}
                  title={sort.key === k ? t("再点一下切换升序、降序") : undefined}
                  onClick={() => setSort({ key: k, desc: sort.key === k ? !sort.desc : false })}>
                  <span>{label}</span>{sort.key === k && (sort.desc ? <ArrowDown aria-label={t("降序")} /> : <ArrowUp aria-label={t("升序")} />)}
                </button>
              ))}
            </div>
          </div>
        </Sheet>
      )}

      {pvItem && (
        <Suspense fallback={null}>
          <PreviewDialog
            path={join(path, pvItem.name)} item={pvItem} url={fileURL(pvItem)} downloadURL={fileURL(pvItem, true)}
            siblings={sorted} dir={path} urlOf={(name) => signedURL(join(path, name), byName.get(name)?.sign)}
            thumbOf={(name) => { const it = byName.get(name); return it ? thumbOf(it) : undefined; }}
            canWrite={writable} save={writable ? async (blob) => { await saveContent(join(path, pvItem.name), blob); refresh(true); } : undefined}
            progress={progress} open={(name) => { const it = byName.get(name); if (it) open(it); }}
            photo={() => api.photo(join(path, pvItem.name))} inFiles
            qualities={() => api.videoStreams(join(path, pvItem.name)).then((r) => r.streams ?? [], () => [])}
            onClose={() => {
              setPreview(null);
              // 看着看着翻到了别的文件：选中和焦点跟过去，关掉以后接着删除、改名的就是刚看的这个。
              const i = indexOf.get(pvItem.name);
              if (i !== undefined && !touchOnly() && !narrow && cursor.current.name !== pvItem.name) moveTo(i, false);
            }} />
        </Suspense>
      )}
      {arcPreview && (
        <Suspense fallback={null}>
          <PreviewDialog
            path={arcPreview.archive + "/" + arcPreview.inner} item={arcPreview.item}
            url={archiveURL(arcPreview.archive, arcPreview.inner)} downloadURL={archiveURL(arcPreview.archive, arcPreview.inner)}
            siblings={arcPreview.siblings} dir={join(arcPreview.archive, arcPreview.innerDir)}
            urlOf={(name) => archiveURL(arcPreview.archive, arcPreview.innerDir ? arcPreview.innerDir + "/" + name : name)}
            canWrite={false} progress={{ get: async () => null, set: () => { /* 压缩包里的文件不记进度 */ } }}
            open={(name) => {
              const it = arcPreview.siblings.find((x) => x.name === name);
              if (it) setArcPreview({ ...arcPreview, item: it, inner: arcPreview.innerDir ? arcPreview.innerDir + "/" + name : name });
            }}
            onClose={() => setArcPreview(null)} />
        </Suspense>
      )}

      {dialog?.kind === "storage" && <Suspense fallback={null}>
        <StorageQuickEdit path={dialog.path} mode={dialog.mode} onClose={() => setDialog(null)}
          onSaved={() => { setDialog(null); refresh(true); }} />
      </Suspense>}
      {dialog?.kind === "links" && <LinksDialog paths={dialog.names.map((n) => join(path, n))} onClose={() => setDialog(null)} />}
      {dialog?.kind === "details" && <DetailsDialog dir={path} item={dialog.item} admin={admin} guest={guest} canFavorite={!guest} onClose={() => setDialog(null)}
        onEditStorage={editStorage} onChangeIcon={changeIcon} onChanged={() => refresh(true)} />}
      {dialog?.kind === "mkdir" && <NameDialog title={t("新建文件夹")} initial="" action={t("新建")} onClose={() => setDialog(null)}
        onSubmit={async (name) => { await api.mkdir(path, name); toast(t("已新建文件夹")); refresh(true); }} />}
      {dialog?.kind === "rename" && <NameDialog title={t("重命名")} initial={dialog.item.name} action={t("保存")} onClose={() => setDialog(null)}
        onSubmit={async (name) => { await api.rename(join(path, dialog.item.name), name); setSel(new Set(narrow ? [] : [name])); setFocusName(name); refresh(true); }} />}
      {dialog?.kind === "delete" && <DeleteDialog names={dialog.names} mode={data?.delete} days={data?.trash_days} onClose={() => setDialog(null)}
        onConfirm={async (permanent) => {
          const { failed, trashed } = await api.remove(dialog.names.map((n) => join(path, n)), permanent);
          if (failed.length) toast(t("{n} 项没有删除：{err}", { n: failed.length, err: t(failed[0].error) }), "err");
          else if (trashed.length && !guest) toast(t("已移到回收站"), "ok", { label: t("撤销"), run: () => undoDelete(trashed) });
          else toast(trashed.length ? t("已移到回收站") : t("已删除"));
          setSel(new Set()); refresh(true);
        }} />}
      {(dialog?.kind === "copy" || dialog?.kind === "move") && <CopyMoveDialog mode={dialog.kind} dir={path} names={dialog.names} goTasks={goTasks}
        onClose={() => { setDialog(null); watchTasks(); }} />}
      {dialog?.kind === "xfer" && <TransferConfirm mode={dialog.mode} from={dialog.from} names={dialog.names} to={dialog.to} goTasks={goTasks}
        onDone={() => { if (dialog.fromClip && dialog.mode === "move") setClip(null); setSel(new Set()); watchTasks(); }}
        onClose={() => setDialog(null)} />}
      {dialog?.kind === "batch" && <BatchRenameDialog dir={path} names={sorted.filter((x) => dialog.names.includes(x.name)).map((x) => x.name)}
        existing={sorted.map((x) => x.name)} goTasks={goTasks} onClose={() => { setDialog(null); watchTasks(); }} />}
      {dialog?.kind === "share" && <ShareDialog paths={dialog.self ? [path] : dialog.names.map((n) => join(path, n))} onClose={() => setDialog(null)} />}
      {dialog?.kind === "receive" && <ReceiveDialog path={dialog.path} onClose={() => setDialog(null)} />}
      {dialog?.kind === "usage" && <UsageDialog path={dialog.path} days={data?.trash_days} onClose={() => setDialog(null)} onChanged={() => refresh(true)}
        goTrash={() => nav("/@trash")} onOpen={(dir, focus) => { setDialog(null); nav(urlFromPath(dir), focus ? { state: { focus } } : undefined); }} />}
      {dialog?.kind === "dups" && <DupsDialog path={dialog.path} days={data?.trash_days} onClose={() => setDialog(null)} onChanged={() => refresh(true)}
        goTrash={() => nav("/@trash")} onOpen={(dir, focus) => { setDialog(null); nav(urlFromPath(dir), { state: { focus } }); }} />}
      {dialog?.kind === "offline" && <OfflineDialog dir={path} goTasks={goTasks} onClose={() => { setDialog(null); watchTasks(); }} />}
      {dialog?.kind === "compress" && <CompressDialog dir={path} names={dialog.names} initial={dialog.names.length > 1 ? segs[segs.length - 1] ?? t("压缩包") : byName.get(dialog.names[0])?.is_dir ? dialog.names[0] : splitExt(dialog.names[0])[0]} goTasks={goTasks} onClose={() => { setDialog(null); watchTasks(); }} />}
      {dialog?.kind === "decompress" && <DecompressDialog path={join(path, dialog.name)} dir={path} goTasks={goTasks} onClose={() => { setDialog(null); watchTasks(); }} />}
      {dialog?.kind === "archive" && (
        <ArchiveView path={join(path, dialog.item.name)} item={dialog.item} download={fileURL(dialog.item, true)} canExtract={can("archive")}
          onExtract={() => setDialog({ kind: "decompress", name: dialog.item.name })}
          onPreview={(p) => setArcPreview({ archive: join(path, dialog.item.name), ...p })}
          onClose={() => setDialog(null)} />
      )}
    </>
  );
}
