import { Suspense, lazy, useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { NavLink, Navigate, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import {
  CalendarClock, ChevronRight, ChevronsUpDown, Ellipsis, FolderCog, FolderOpen, HardDrive, History, ListChecks, LogIn, LogOut, ScrollText, Search, Settings as SettingsIcon, Share2, ShieldCheck, Trash2, UserRound, Users as UsersIcon,
} from "lucide-react";
import { api, logoURL, type Boot } from "./api";
import { languages, langMode, setLang, useT, type LangMode } from "./i18n";
import { setTheme, useTheme, type ThemeMode } from "./theme";
import { Avatar, Backdrop, Empty, LangButton, Menu, Sheet, SiteLogo, ThemeButton, Toasts, toast, toastErr, useNarrow, useVisibleInterval } from "./components/ui";
import { MiniPlayer } from "./components/MiniPlayer";
import { onNotificationClick } from "./push";
import { ReauthHost } from "./components/Reauth";
import { Login, Setup, redirectTarget } from "./pages/Login";
import { Files } from "./pages/Files";
import { UploadsProvider } from "./pages/files/uploads";
import { SideFavorites, useFavoriteHere } from "./components/Favorites";
import { refreshFavorites, startFavorites } from "./favorites";
import { forgetAll } from "./remember";
import { setRecentOn } from "./recent";
import { setUserRoot } from "./paths";
import { setupApp } from "./pwa";
import { InstallItem, InstallSteps } from "./components/InstallItem";

// 文件页之外的页面按需加载，主包只放登录和文件页。
const Tasks = lazy(() => import("./pages/Tasks").then((m) => ({ default: m.Tasks })));
const Palette = lazy(() => import("./components/Palette"));
const ShareIn = lazy(() => import("./pages/ShareIn").then((m) => ({ default: m.ShareIn })));
const KeysDialog = lazy(() => import("./components/KeysDialog"));
const Recent = lazy(() => import("./pages/Recent").then((m) => ({ default: m.Recent })));
const Shares = lazy(() => import("./pages/Shares").then((m) => ({ default: m.Shares })));
const Trash = lazy(() => import("./pages/Trash").then((m) => ({ default: m.Trash })));
const Storages = lazy(() => import("./pages/Storages").then((m) => ({ default: m.Storages })));
const Users = lazy(() => import("./pages/Users").then((m) => ({ default: m.Users })));
const Rules = lazy(() => import("./pages/Rules").then((m) => ({ default: m.Rules })));
const Metas = lazy(() => import("./pages/Metas").then((m) => ({ default: m.Metas })));
const Schedules = lazy(() => import("./pages/Schedules").then((m) => ({ default: m.Schedules })));
const Activity = lazy(() => import("./pages/Activity").then((m) => ({ default: m.Activity })));
const Settings = lazy(() => import("./pages/Settings").then((m) => ({ default: m.Settings })));
const ReceiveView = lazy(() => import("./pages/ReceiveView").then((m) => ({ default: m.ReceiveView })));
const ShareView = lazy(() => import("./pages/ShareView").then((m) => ({ default: m.ShareView })));

export function App() {
  const nav = useNavigate();
  useEffect(() => onNotificationClick(nav), [nav]);
  const [boot, setBoot] = useState<Boot | null>(null);
  const [fatal, setFatal] = useState("");
  const who = useRef<number | undefined>(undefined);
  const reload = useCallback(() => api.boot().then((b) => {
    // 登录、退出、换人：先清掉上一个人的，放好这个人的收藏，再画主界面。
    if (b.user?.id !== who.current) { who.current = b.user?.id; forgetAll(); startFavorites(!!b.user, b.favorites); }
    setBoot(b);
  }).catch((e) => setFatal(e.message)), []);
  useEffect(() => { reload(); }, [reload]);
  // 登录后定期让服务器换会话令牌（用满一段时间才真的换，见 auth/session.go）；会话已经失效时回到登录页。
  const signedIn = !!boot?.user;
  const refresh = useCallback(() => {
    api.refresh().catch((e) => { if ((e as { status?: number }).status === 401) reload(); });
  }, [reload]);
  useEffect(() => { if (signedIn) refresh(); }, [signedIn, refresh]);
  useVisibleInterval(refresh, 10 * 60_000, signedIn);
  // 标签页标题：设了站点名就用站点名，没设时是 Lumibox。
  useEffect(() => {
    if (!boot) return;
    document.title = boot.site.title || "Lumibox";
    // 浏览器标签的图标：设了站点标志就用它，没设时是 Lumibox 图标。
    // 换了站点标志后也跟着换（页面外壳里的链接是服务器按当时的标志写的）。
    const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    if (icon) {
      const want = boot.site.logo ? logoURL(boot.site.logo) : "/favicon.svg";
      if (icon.getAttribute("href") !== want) { icon.type = boot.site.logo ? "image/png" : "image/svg+xml"; icon.href = want; }
    }
    // 添加到主屏幕用的图标同理。
    const touch = document.querySelector<HTMLLinkElement>('link[rel="apple-touch-icon"]');
    const touchWant = boot.site.logo ? logoURL(boot.site.logo) : "/apple-touch-icon.png";
    if (touch && touch.getAttribute("href") !== touchWant) touch.href = touchWant;
  }, [boot]);

  if (fatal) return <><Backdrop /><div className="lb-empty" style={{ position: "relative", height: "100%" }}><b>{fatal}</b></div></>;
  if (!boot) return <Backdrop />;
  return (
    <>
      <Backdrop />
      <Routes>
        <Route path="/@r/:id" element={<Suspense fallback={null}><ReceiveView /></Suspense>} />
        <Route path="/@s/:id" element={<Suspense fallback={null}><ShareView /></Suspense>} />
        <Route path="/@setup" element={boot.needs_setup ? <Setup boot={boot} onDone={reload} /> : <Navigate to="/" replace />} />
        <Route path="/@login" element={boot.user ? <Navigate to={redirectTarget()} replace /> : boot.needs_setup ? <Navigate to="/@setup" replace /> : <Login boot={boot} onDone={reload} />} />
        <Route path="*" element={boot.needs_setup ? <Navigate to="/@setup" replace /> : !boot.user && !boot.guest ? <ToLogin /> : <Shell boot={boot} reload={reload} />} />
      </Routes>
      <Toasts />
      {boot.user && <ReauthHost />}
    </>
  );
}

function ToLogin() {
  const loc = useLocation();
  const target = loc.pathname + loc.search;
  return <Navigate to={target === "/" ? "/@login" : "/@login?redirect=" + encodeURIComponent(target)} replace />;
}

/** 旧地址 /@admin/settings?s=… 跳到合并后的设置页。 */
function ToSiteSettings() {
  const loc = useLocation();
  const s = new URLSearchParams(loc.search).get("s") || "site";
  return <Navigate to={"/@settings?s=" + encodeURIComponent(s)} replace />;
}

const navCls = ({ isActive }: { isActive: boolean }) => "nav-item" + (isActive ? " active" : "");

/**
 * 管理员的存储出错提醒：每 5 分钟看一次存储状态（例如夸克的 Cookie 失效），返回出错的个数给侧栏显示；
 * 新出错的存储弹一次提示，同一个存储在这个标签页里只提醒一次，恢复后再出错会再提醒。
 */
function useBrokenStorages(admin: boolean) {
  const t = useT();
  const nav = useNavigate();
  const [n, setN] = useState(0);
  useEffect(() => {
    if (!admin) { setN(0); return; }
    let live = true;
    const told = new Set<number>(JSON.parse(sessionStorage.getItem("lb-broken") || "[]"));
    const check = async () => {
      try {
        const bad = (await api.storages()).filter((s) => s.status === "error");
        if (!live) return;
        setN(bad.length);
        for (const s of bad) {
          if (told.has(s.id)) continue;
          told.add(s.id);
          toast(t("存储“{name}”出错了：{err}", { name: s.mount_path, err: t(s.error ?? "") }), "err", { label: t("去看看"), run: () => nav("/@admin/storages") });
        }
        for (const id of [...told]) if (!bad.some((s) => s.id === id)) told.delete(id);
        sessionStorage.setItem("lb-broken", JSON.stringify([...told]));
      } catch { /* 没网或会话过期时下次再看 */ }
    };
    check();
    const timer = window.setInterval(check, 5 * 60_000);
    return () => { live = false; window.clearInterval(timer); };
  }, [admin, t, nav]);
  return n;
}

function Shell({ boot, reload }: { boot: Boot; reload: () => void }) {
  const t = useT();
  const nav = useNavigate();
  const loc = useLocation();
  const user = boot.user;
  const admin = user?.role === "admin";
  const inFiles = !loc.pathname.startsWith("/@");
  const page = (el: ReactNode) => <Suspense fallback={<Empty />}>{el}</Suspense>;
  const needUser = (el: ReactNode) => (user ? page(el) : <ToLogin />);
  const needAdmin = (el: ReactNode) => (admin ? page(el) : user ? <Navigate to="/" replace /> : <ToLogin />);
  const adminItems = [
    { to: "/@admin/storages", icon: <HardDrive />, label: t("存储") },
    { to: "/@admin/users", icon: <UsersIcon />, label: t("用户") },
    { to: "/@admin/rules", icon: <ShieldCheck />, label: t("权限") },
    { to: "/@admin/metas", icon: <FolderCog />, label: t("目录设置") },
    { to: "/@admin/schedules", icon: <CalendarClock />, label: t("定时任务") },
    { to: "/@admin/activity", icon: <ScrollText />, label: t("操作记录") },
  ];
  const inAdmin = loc.pathname.startsWith("/@admin");
  const broken = useBrokenStorages(admin);
  setUserRoot(user?.root ?? "/"); // 选目录时换算路径要用，先于下面的页面
  const narrow = useNarrow();
  const [meOpen, setMeOpen] = useState(false);
  useVisibleInterval(refreshFavorites, 60_000, !!user);
  useEffect(() => setRecentOn(!!boot.recent), [boot.recent]);
  useEffect(() => { if (user) setupApp(); }, [user?.id]);
  const favHere = useFavoriteHere();
  const go = (to: string) => { setMeOpen(false); nav(to); };
  // 快速跳转：开着对话框、预览时不打开，免得跳走后没保存的改动丢了。
  const [jump, setJump] = useState(false);
  const [keys, setKeys] = useState(false);
  const [steps, setSteps] = useState(false);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "?" && !e.ctrlKey && !e.metaKey && !e.defaultPrevented && !(e.target as HTMLElement).closest("input, textarea, select, [contenteditable]") && !document.querySelector("[aria-modal=true]")) { e.preventDefault(); setKeys(true); return; }
      if (!user || !(e.ctrlKey || e.metaKey) || e.shiftKey || e.altKey || e.key.toLowerCase() !== "k") return;
      e.preventDefault();
      if (!document.querySelector("[aria-modal=true]")) setJump(true);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [user?.id]);
  const jumpKey = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘K" : "Ctrl+K";
  const pages = [
    { to: "/", icon: <FolderOpen />, label: t("文件") },
    ...(boot.recent ? [{ to: "/@recent", icon: <History />, label: t("最近") }] : []),
    { to: "/@tasks", icon: <ListChecks />, label: t("任务") },
    { to: "/@shares", icon: <Share2 />, label: t("分享") },
    { to: "/@trash", icon: <Trash2 />, label: t("回收站") },
    { to: "/@settings", icon: <SettingsIcon />, label: t("设置") },
    ...(admin ? adminItems : []),
  ];
  const logout = async () => { try { await api.logout(); } catch (e) { toastErr(e); } reload(); nav("/@login"); };
  const brokenBadge = broken > 0 && <span className="nav-badge" title={t("{n} 个存储出错", { n: broken })} aria-label={t("{n} 个存储出错", { n: broken })}>{broken}</span>;
  return (
    <UploadsProvider>
    <div className="lb-shell">
      {!narrow && <aside className="lb-sidebar">
        {/* 没登录的访客看不到程序名和标识，只看到站点名 */}
        <div className="lb-brand">
          {user ? <><SiteLogo v={boot.site.logo} /><b className="ellipsis grow">{boot.site.title || "Lumibox"}</b></>
            : <>{!!boot.site.logo && <SiteLogo v={boot.site.logo} />}<b className="ellipsis">{boot.site.title || t("文件")}</b></>}
        </div>
        {/* 写明是快速跳转，免得和文件页的“搜索当前目录”分不清 */}
        {user && <button type="button" className="nav-jump" onClick={() => setJump(true)} aria-haspopup="dialog"><Search /><span className="ellipsis grow">{t("快速跳转")}</span><kbd>{jumpKey}</kbd></button>}
        <nav className="nav-main" aria-label={t("主导航")}>
          <NavLink to="/" className={() => "nav-item" + (inFiles && !favHere ? " active" : "")} aria-current={inFiles && !favHere ? "page" : undefined}><FolderOpen /><span>{t("文件")}</span></NavLink>
          {user && <>
            {boot.recent && <NavLink to="/@recent" className={navCls}><History /><span>{t("最近")}</span></NavLink>}
            <NavLink to="/@tasks" className={navCls}><ListChecks /><span>{t("任务")}</span></NavLink>
            <NavLink to="/@shares" className={navCls}><Share2 /><span>{t("分享")}</span></NavLink>
            <NavLink to="/@trash" className={navCls}><Trash2 /><span>{t("回收站")}</span></NavLink>
            <NavLink to="/@settings" className={navCls}><SettingsIcon /><span>{t("设置")}</span></NavLink>
            <SideFavorites />
          </>}
          {admin && <>
            <div className="nav-label">{t("管理")}</div>
            {adminItems.map((x) => <NavLink key={x.to} to={x.to} className={(a) => navCls(a) + " nav-admin"}>{x.icon}<span>{x.label}</span>{x.to === "/@admin/storages" && brokenBadge}</NavLink>)}
            {/* 窄屏底部标签栏放不下管理项，收进“更多” */}
            <Menu className="nav-more" align="right up" button={(open, tg) => (
              <button className={"nav-item" + (inAdmin ? " active" : "")} onClick={tg} aria-haspopup="menu" aria-expanded={open}><Ellipsis /><span>{t("更多")}</span>{brokenBadge}</button>
            )}>
              {(close) => <>
                <div className="menu-label">{t("管理")}</div>
                {adminItems.map((x) => <button key={x.to} className="menu-item" role="menuitem" onClick={() => { close(); nav(x.to); }}>{x.icon}{x.label}{x.to === "/@admin/storages" && brokenBadge}</button>)}
              </>}
            </Menu>
          </>}
        </nav>
        <div className="side-foot">
          {user ? <>
            <Menu className="who-menu" align="up" button={(open, tg) => (
              <button className="who-btn" onClick={tg} aria-haspopup="menu" aria-expanded={open} aria-label={t("账号菜单")} title={t("账号菜单")}>
                <Avatar id={user.id} name={user.name} v={boot.avatar} />
                <span className="who grow ellipsis">{user.name}</span>
                <ChevronsUpDown className="who-chev" aria-hidden="true" />
              </button>
            )}>
              {(close) => <>
                <div className="menu-label">{user.name}{boot.version && <span className="muted"> · {versionLabel(boot.version)}</span>}</div>
                <button className="menu-item" onClick={() => { close(); nav("/@settings"); }}><UserRound />{t("账号设置")}</button>
                <button className="menu-item" onClick={() => { close(); logout(); }}><LogOut />{t("退出登录")}</button>
              </>}
            </Menu>
          </> : (
            <button className="btn primary sm grow" onClick={() => nav("/@login?redirect=" + encodeURIComponent(loc.pathname + loc.search))}><LogIn /><span>{t("登录")}</span></button>
          )}
          <LangButton align="up" />
          <ThemeButton align="up right" />
        </div>
      </aside>}
      <main className={"lb-main" + (inFiles ? "" : " lb-page")}>
        <Routes>
          <Route path="/@recent" element={needUser(<Recent on={!!boot.recent} onOff={reload} />)} />
          <Route path="/@share-in" element={needUser(<ShareIn uid={user?.id ?? 0} />)} />
          <Route path="/@tasks" element={needUser(<Tasks admin={admin} />)} />
          <Route path="/@shares" element={needUser(<Shares admin={admin} />)} />
          <Route path="/@trash" element={needUser(<Trash admin={admin} goTasks={() => nav("/@tasks")} />)} />
          <Route path="/@settings" element={needUser(<Settings boot={boot} onSaved={reload} />)} />
          <Route path="/@me" element={<Navigate to="/@settings" replace />} />
          <Route path="/@admin/settings" element={<ToSiteSettings />} />
          <Route path="/@admin/storages" element={needAdmin(<Storages />)} />
          <Route path="/@admin/users" element={needAdmin(<Users />)} />
          <Route path="/@admin/rules" element={needAdmin(<Rules />)} />
          <Route path="/@admin/metas" element={needAdmin(<Metas />)} />
          <Route path="/@admin/schedules" element={needAdmin(<Schedules />)} />
          <Route path="/@admin/activity" element={needAdmin(<Activity />)} />
          <Route path="/@admin/*" element={<Navigate to="/@admin/storages" replace />} />
          <Route path="*" element={<Files guest={!user} admin={user?.role === "admin"} onFind={() => setJump(true)} />} />
        </Routes>
        <MiniPlayer user={user?.id} />
      </main>
      {narrow && <>
        {/* 手机：底部只放四个标签；设置、管理、语言、主题和账号都收进“我的”，搜索只在文件页顶上 */}
        <nav className="lb-tabbar" aria-label={t("主导航")}>
          <NavLink to="/" className={() => "tab" + (inFiles ? " active" : "")} aria-current={inFiles ? "page" : undefined} title={t("文件")}><FolderOpen /><span className="sr-only">{t("文件")}</span></NavLink>
          {user && <>
            <NavLink to="/@tasks" className={({ isActive }) => "tab" + (isActive ? " active" : "")} title={t("任务")}><ListChecks /><span className="sr-only">{t("任务")}</span></NavLink>
            <NavLink to="/@shares" className={({ isActive }) => "tab" + (isActive ? " active" : "")} title={t("分享")}><Share2 /><span className="sr-only">{t("分享")}</span></NavLink>
          </>}
          <button className={"tab" + (!inFiles && !loc.pathname.startsWith("/@tasks") && !loc.pathname.startsWith("/@shares") ? " active" : "")} onClick={() => setMeOpen(true)} aria-haspopup="dialog" aria-expanded={meOpen} title={user ? t("我的") : t("更多")}>
            {user ? <Avatar id={user.id} name={user.name} v={boot.avatar} size={26} /> : <Ellipsis />}<span className="sr-only">{user ? t("我的") : t("更多")}</span>{brokenBadge}
          </button>
        </nav>
        {meOpen && <Sheet label={user ? t("我的") : t("更多")} onClose={() => setMeOpen(false)}>
          {user ? <>
            <div className="me-card">
              <Avatar id={user.id} name={user.name} v={boot.avatar} size={44} />
              <div className="grow" style={{ minWidth: 0 }}><b className="ellipsis">{user.name}</b><span className="muted">{admin ? t("管理员") : t("普通用户")}{boot.version && " · " + versionLabel(boot.version)}</span></div>
            </div>
            {boot.recent && <button className="sheet-item" onClick={() => go("/@recent")}><History /><span>{t("最近")}</span><ChevronRight className="chev" aria-hidden="true" /></button>}
            <button className="sheet-item" onClick={() => go("/@trash")}><Trash2 /><span>{t("回收站")}</span><ChevronRight className="chev" aria-hidden="true" /></button>
            <button className="sheet-item" onClick={() => go("/@settings")}><SettingsIcon /><span>{t("设置")}</span><ChevronRight className="chev" aria-hidden="true" /></button>
            <InstallItem name={boot.site.title || "Lumibox"} onSteps={() => { setMeOpen(false); setSteps(true); }} />
            {admin && <>
              <div className="menu-label">{t("管理")}</div>
              {adminItems.map((x) => <button key={x.to} className="sheet-item" onClick={() => go(x.to)}>{x.icon}<span>{x.label}</span>{x.to === "/@admin/storages" && brokenBadge}<ChevronRight className="chev" aria-hidden="true" /></button>)}
            </>}
          </> : <button className="sheet-item" onClick={() => go("/@login?redirect=" + encodeURIComponent(loc.pathname + loc.search))}><LogIn /><span>{t("登录")}</span></button>}
          <div className="menu-sep" role="separator" />
          <SheetPrefs />
          {user && <>
            <div className="menu-sep" role="separator" />
            <button className="sheet-item danger" onClick={() => { setMeOpen(false); logout(); }}><LogOut /><span>{t("退出登录")}</span></button>
          </>}
        </Sheet>}
      </>}
      {jump && user && <Suspense fallback={null}><Palette pages={pages} admin={admin} recent={!!boot.recent} onClose={() => setJump(false)} onKeys={() => setKeys(true)} /></Suspense>}
      {steps && <InstallSteps onClose={() => setSteps(false)} />}
      {keys && <Suspense fallback={null}><KeysDialog onClose={() => setKeys(false)} /></Suspense>}
    </div>
    </UploadsProvider>
  );
}

/** “我的”面板里的主题和语言：直接排成分段按钮，点一下就生效。 */
function SheetPrefs() {
  const t = useT();
  const mode = useTheme();
  const lang = langMode();
  const themes: { v: ThemeMode; label: string }[] = [
    { v: "system", label: t("跟随系统") },
    { v: "light", label: t("浅色") },
    { v: "dark", label: t("深色") },
  ];
  const langs: { v: LangMode; label: string }[] = [{ v: "system", label: t("跟随浏览器") }, ...languages.map((l) => ({ v: l.code as LangMode, label: l.label }))];
  return <>
    <div className="pref-row">
      <span className="pref-label">{t("主题")}</span>
      <div className="seg pref-seg" role="radiogroup" aria-label={t("主题")}>
        {themes.map((o) => <button key={o.v} className={o.v === mode ? "on" : ""} role="radio" aria-checked={o.v === mode} onClick={() => setTheme(o.v)}><span>{o.label}</span></button>)}
      </div>
    </div>
    <div className="pref-row">
      <span className="pref-label">{t("语言")}</span>
      <div className="seg pref-seg" role="radiogroup" aria-label={t("语言")}>
        {langs.map((o) => <button key={o.v} className={o.v === lang ? "on" : ""} role="radio" aria-checked={o.v === lang} onClick={() => setLang(o.v)}><span>{o.label}</span></button>)}
      </div>
    </div>
  </>;
}

// versionLabel 显示版本号：正式版注入的是标签名（已经带 v），只有纯数字开头时才补 v；开发版是 dev，原样显示。
function versionLabel(v: string) {
  return /^\d/.test(v) ? "v" + v : v;
}
