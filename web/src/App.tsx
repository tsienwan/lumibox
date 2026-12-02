import { Suspense, lazy, useCallback, useEffect, useState, type ReactNode } from "react";
import { NavLink, Navigate, Route, Routes, useLocation, useNavigate } from "react-router-dom";
import {
  Ellipsis, FolderCog, FolderOpen, HardDrive, ListChecks, LogIn, LogOut, Settings as SettingsIcon, Share2, ShieldCheck, UserRound, Users as UsersIcon,
} from "lucide-react";
import { api, logoURL, type Boot } from "./api";
import { useT } from "./i18n";
import { Avatar, Backdrop, Empty, LangButton, Menu, SiteLogo, ThemeButton, Toasts, toastErr } from "./components/ui";
import { Login, Setup, redirectTarget } from "./pages/Login";
import { Files } from "./pages/Files";

// 文件页之外的页面按需加载，主包只放登录和文件页。
const Tasks = lazy(() => import("./pages/Tasks").then((m) => ({ default: m.Tasks })));
const Shares = lazy(() => import("./pages/Shares").then((m) => ({ default: m.Shares })));
const Storages = lazy(() => import("./pages/Storages").then((m) => ({ default: m.Storages })));
const Users = lazy(() => import("./pages/Users").then((m) => ({ default: m.Users })));
const Rules = lazy(() => import("./pages/Rules").then((m) => ({ default: m.Rules })));
const Metas = lazy(() => import("./pages/Metas").then((m) => ({ default: m.Metas })));
const Settings = lazy(() => import("./pages/Settings").then((m) => ({ default: m.Settings })));
const ShareView = lazy(() => import("./pages/ShareView").then((m) => ({ default: m.ShareView })));

export function App() {
  const [boot, setBoot] = useState<Boot | null>(null);
  const [fatal, setFatal] = useState("");
  const reload = useCallback(() => api.boot().then(setBoot).catch((e) => setFatal(e.message)), []);
  useEffect(() => { reload(); }, [reload]);
  // 标签页标题：设了站点名就用站点名；没设时登录后显示 Lumibox，登录前什么都不露（服务器给的是零宽字符）。
  useEffect(() => {
    if (!boot) return;
    document.title = boot.site.title || (boot.user ? "Lumibox" : "​");
    // 浏览器标签的图标：设了站点标志就用它；没设时登录后用 Lumibox 图标，登录前是空白（不露程序的标识）。
    // 换了站点标志后也跟着换（页面外壳里的链接是服务器按当时的标志写的）。
    const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    if (icon) {
      const want = boot.site.logo ? logoURL(boot.site.logo) : boot.user ? "/favicon.svg" : "/blank.svg";
      if (icon.getAttribute("href") !== want) { icon.type = boot.site.logo ? "image/png" : "image/svg+xml"; icon.href = want; }
    }
    // 添加到主屏幕用的图标同理，只在登录后放。
    let touch = document.querySelector<HTMLLinkElement>('link[rel="apple-touch-icon"]');
    const touchWant = boot.site.logo ? logoURL(boot.site.logo) : boot.user ? "/apple-touch-icon.png" : "";
    if (!touchWant) touch?.remove();
    else {
      if (!touch) { touch = document.createElement("link"); touch.rel = "apple-touch-icon"; document.head.appendChild(touch); }
      if (touch.getAttribute("href") !== touchWant) touch.href = touchWant;
    }
  }, [boot]);

  if (fatal) return <><Backdrop /><div className="lb-empty" style={{ position: "relative", height: "100%" }}><b>{fatal}</b></div></>;
  if (!boot) return <Backdrop />;
  return (
    <>
      <Backdrop />
      <Routes>
        <Route path="/@s/:id" element={<Suspense fallback={null}><ShareView /></Suspense>} />
        <Route path="/@setup" element={boot.needs_setup ? <Setup boot={boot} onDone={reload} /> : <Navigate to="/" replace />} />
        <Route path="/@login" element={boot.user ? <Navigate to={redirectTarget()} replace /> : boot.needs_setup ? <Navigate to="/@setup" replace /> : <Login boot={boot} onDone={reload} />} />
        <Route path="*" element={boot.needs_setup ? <Navigate to="/@setup" replace /> : !boot.user && !boot.guest ? <ToLogin /> : <Shell boot={boot} reload={reload} />} />
      </Routes>
      <Toasts />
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
  ];
  const inAdmin = loc.pathname.startsWith("/@admin");
  return (
    <div className="lb-shell">
      <aside className="lb-sidebar">
        {/* 没登录的访客看不到程序名和标识，只看到站点名 */}
        <div className="lb-brand">
          {user ? <><SiteLogo v={boot.site.logo} /><b className="ellipsis">{boot.site.title || "Lumibox"}</b></>
            : <>{!!boot.site.logo && <SiteLogo v={boot.site.logo} />}<b className="ellipsis">{boot.site.title || t("文件")}</b></>}
        </div>
        <nav className="nav-main" aria-label={t("主导航")}>
          <NavLink to="/" className={() => "nav-item" + (inFiles ? " active" : "")} aria-current={inFiles ? "page" : undefined}><FolderOpen /><span>{t("文件")}</span></NavLink>
          {user && <>
            <NavLink to="/@tasks" className={navCls}><ListChecks /><span>{t("任务")}</span></NavLink>
            <NavLink to="/@shares" className={navCls}><Share2 /><span>{t("分享")}</span></NavLink>
            <NavLink to="/@settings" className={navCls}><SettingsIcon /><span>{t("设置")}</span></NavLink>
          </>}
          {admin && <>
            <div className="nav-label">{t("管理")}</div>
            {adminItems.map((x) => <NavLink key={x.to} to={x.to} className={(a) => navCls(a) + " nav-admin"}>{x.icon}<span>{x.label}</span></NavLink>)}
            {/* 窄屏底部标签栏放不下管理项，收进“更多” */}
            <Menu className="nav-more" align="right up" button={(open, tg) => (
              <button className={"nav-item" + (inAdmin ? " active" : "")} onClick={tg} aria-haspopup="menu" aria-expanded={open}><Ellipsis /><span>{t("更多")}</span></button>
            )}>
              {(close) => <>
                <div className="menu-label">{t("管理")}</div>
                {adminItems.map((x) => <button key={x.to} className="menu-item" role="menuitem" onClick={() => { close(); nav(x.to); }}>{x.icon}{x.label}</button>)}
              </>}
            </Menu>
          </>}
        </nav>
        <div className="side-foot">
          {user ? <>
            <Menu align="up" button={(_, tg) => <button className="icon-btn bare" style={{ width: "auto", padding: 0 }} onClick={tg} aria-label={t("账号")}><Avatar id={user.id} name={user.name} v={boot.avatar} /></button>}>
              {(close) => <>
                <div className="menu-label">{user.name}{boot.version && <span className="muted"> · v{boot.version}</span>}</div>
                <button className="menu-item" onClick={() => { close(); nav("/@settings"); }}><UserRound />{t("账号设置")}</button>
                <button className="menu-item" onClick={async () => { close(); try { await api.logout(); } catch (e) { toastErr(e); } reload(); nav("/@login"); }}><LogOut />{t("退出登录")}</button>
              </>}
            </Menu>
            <div className="who grow ellipsis" style={{ fontWeight: 600, fontSize: 13 }}>{user.name}</div>
          </> : (
            <button className="btn primary sm grow" onClick={() => nav("/@login?redirect=" + encodeURIComponent(loc.pathname + loc.search))}><LogIn /><span>{t("登录")}</span></button>
          )}
          <LangButton align="up" />
          <ThemeButton align="up right" />
        </div>
      </aside>
      <main className={"lb-main" + (inFiles ? "" : " lb-page")}>
        <Routes>
          <Route path="/@tasks" element={needUser(<Tasks admin={admin} />)} />
          <Route path="/@shares" element={needUser(<Shares admin={admin} />)} />
          <Route path="/@settings" element={needUser(<Settings boot={boot} onSaved={reload} />)} />
          <Route path="/@me" element={<Navigate to="/@settings" replace />} />
          <Route path="/@admin/settings" element={<ToSiteSettings />} />
          <Route path="/@admin/storages" element={needAdmin(<Storages />)} />
          <Route path="/@admin/users" element={needAdmin(<Users />)} />
          <Route path="/@admin/rules" element={needAdmin(<Rules />)} />
          <Route path="/@admin/metas" element={needAdmin(<Metas />)} />
          <Route path="/@admin/*" element={<Navigate to="/@admin/storages" replace />} />
          <Route path="*" element={<Files guest={!user} admin={user?.role === "admin"} />} />
        </Routes>
      </main>
    </div>
  );
}
