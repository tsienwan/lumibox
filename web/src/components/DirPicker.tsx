// 目录浏览：逐级展开的目录树，加上搜索（也能粘贴路径）和新建文件夹。
// 全站选目录都用它：复制、移动、解压的对话框里直接摆着，表单里由 DirField、DirList 打开成对话框。
// 能看到哪些目录由服务器的列目录和搜索接口决定，这里不另外判断。
import { useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Check, ChevronDown, ChevronRight, CircleAlert, CornerDownRight, Folder, FolderLock, FolderOpen, FolderPlus, House, LoaderCircle, Search, X } from "lucide-react";
import { api, type ApiError } from "../api";
import { useT } from "../i18n";
import { baseName, fromGlobal, join, parentOf, toGlobal } from "../paths";
import { normScope } from "../scopes";
import { UnlockForm, VaultUnlockForm } from "./Unlock";
import { Modal, toastErr } from "./ui";

type Node = "loading" | { dirs: string[]; write: boolean } | { error: string; code?: string };

/** 锁着的目录：空闲锁定的加密库、设了密码的目录。它自己可以选，里面的要解锁以后才看得到。 */
const locked = (n?: Node): n is { error: string; code?: string } => !!n && typeof n === "object" && "error" in n && (n.code === "vault_locked" || n.code === "password_required");

/** 目录在多选目录树里的状态：on 是选中了，in 是被选中的上级目录包含了。 */
export type DirMark = "on" | "in" | undefined;

const maxHits = 30;
const byName = (a: string, b: string) => a.localeCompare(b, undefined, { numeric: true });

/**
 * value 是选中的路径；多选时用 marks 标出每个目录的状态，点击照样交给 onChange。
 * free：可以选还不存在的路径（例如先给一个目录设好规则，以后再建）。
 * create：给不给新建文件夹。
 * focus：打开时把焦点放在目录树上。不放在搜索框里，免得手机一打开就弹出键盘；在树上直接打字会进搜索框。
 * global：value 和 onChange 用从整个网盘算起的路径（管理页里的设置），不写就是从登录用户的根目录算起。
 */
export function DirPicker({ value, onChange, initial = "/", marks, free, create = true, global, focus }: {
  value: string; onChange: (p: string) => void; initial?: string; marks?: (p: string) => DirMark; free?: boolean; create?: boolean; global?: boolean; focus?: boolean;
}) {
  const t = useT();
  // 里面一律用登录用户看到的路径，和接口一致；进出时换算。
  const inner = (p: string) => (global && p ? fromGlobal(p) : p);
  const outer = (p: string) => (global ? toGlobal(p) : p);
  const sel = inner(value) ?? "";
  const [nodes, setNodes] = useState<Record<string, Node>>({});
  const [open, setOpen] = useState<Set<string>>(() => new Set(["/", ...above(inner(initial) ?? "/")]));
  const loaded = useRef(new Set<string>());
  const load = (p: string, again = false): Promise<void> => {
    if (loaded.current.has(p) && !again) return Promise.resolve();
    loaded.current.add(p);
    if (!again) setNodes((n) => ({ ...n, [p]: "loading" }));
    return api.list(p, again).then(
      (r) => setNodes((n) => ({ ...n, [p]: { dirs: r.items.filter((x) => x.is_dir).map((x) => x.name).sort(byName), write: r.write } })),
      (e) => setNodes((n) => ({ ...n, [p]: { error: (e as Error).message, code: (e as ApiError).code } })),
    );
  };
  useEffect(() => { open.forEach((p) => load(p)); }, [open]);
  // 选中的目录也读一下：要知道里面能不能新建文件夹、有没有下一级。
  useEffect(() => { if (sel) load(sel); }, [sel]);
  const toggle = (p: string, force?: boolean) => setOpen((s) => {
    const n = new Set(s);
    if (force ?? !n.has(p)) n.add(p); else n.delete(p);
    return n;
  });

  // ---- 解锁 ----
  const [unlocking, setUnlocking] = useState<string | null>(null);
  const unlocked = () => {
    const p = unlocking!;
    setUnlocking(null);
    toggle(p, true);
    // 同一个加密库里读过、也被挡住的一起重读
    for (const [d, n] of Object.entries(nodes)) if (locked(n)) load(d, true);
  };

  // 从搜索结果里选中、刚打开时，把选中的那一行滚到看得见的地方。只滚目录树自己，不带动外面的对话框。
  const tree = useRef<HTMLDivElement>(null);
  const reveal = useRef(inner(initial) ?? "");
  const [query, setQuery] = useState("");
  const search = useRef<HTMLInputElement>(null);
  useEffect(() => { if (focus) tree.current?.querySelector<HTMLElement>(".tree-name")?.focus({ preventScroll: true }); }, []);
  useEffect(() => {
    const box = tree.current;
    if (!box || !reveal.current || query) return;
    const row = Array.from(box.querySelectorAll<HTMLElement>("[data-dir]")).find((x) => x.dataset.dir === reveal.current);
    if (!row) return;
    reveal.current = "";
    if (row.offsetTop < box.scrollTop || row.offsetTop + row.offsetHeight > box.scrollTop + box.clientHeight) box.scrollTop = row.offsetTop - box.clientHeight / 2;
  }, [nodes, open, query]);

  const mark = (p: string): DirMark => (marks ? marks(outer(p)) : sel === p ? "on" : undefined);
  /** 点树上的一行：单选时选中并展开，再点一次收起；多选时只切换选中。 */
  const click = (p: string) => {
    if (!marks) toggle(p, sel === p ? undefined : true);
    onChange(outer(p));
  };

  // ---- 搜索、粘贴路径 ----
  const text = query.trim();
  const typed = text.startsWith("/") || text.startsWith("\\") ? normScope(text) : undefined; // undefined 是在搜名字，null 是路径不合法
  const typedIn = typed ? inner(typed) : null;
  const [found, setFound] = useState<{ q: string; paths: string[]; indexed: number } | null>(null);
  useEffect(() => {
    if (!text || typed !== undefined) { setFound(null); return; }
    let live = true;
    const timer = window.setTimeout(() => {
      api.search({ q: text, scope: "/", type: "dir", limit: String(maxHits) }).then(
        (r) => { if (live) setFound({ q: text, paths: r.hits.map((h) => h.path), indexed: r.indexed }); },
        () => { if (live) setFound({ q: text, paths: [], indexed: 0 }); },
      );
    }, 200);
    return () => { live = false; clearTimeout(timer); };
  }, [text, typed]);
  // 输入路径时读它的上级目录：看它在不在，顺便列出名字对得上的。
  const typedDir = typedIn ? parentOf(typedIn) : "";
  useEffect(() => { if (typedDir) load(typedDir); }, [typedDir]);

  const known = Object.entries(nodes).flatMap(([p, n]) => (typeof n === "object" && "dirs" in n ? n.dirs.map((d) => join(p, d)) : []));
  let hits: string[] = [];
  let note = "";
  let extra = ""; // 还不存在、但可以照样选的路径
  const waiting = typed === undefined ? !!text && found?.q !== text : !!typedIn && nodes[typedDir] === "loading";
  if (typed === undefined) {
    const low = text.toLowerCase();
    hits = [...new Set([...known.filter((p) => baseName(p).toLowerCase().includes(low)), ...(found?.paths ?? [])])].slice(0, maxHits);
    if (!waiting && found?.indexed === 0) note = t("还没有建立搜索索引，只找了展开过的目录。");
  } else if (typed === null) {
    note = t("路径要以 / 开头，不能包含 ..");
  } else if (typedIn === "/") {
    hits = ["/"];
  } else {
    const n = typedIn ? nodes[typedDir] : undefined;
    const low = baseName(typedIn ?? "").toLowerCase();
    const same = typedIn ? known.filter((p) => parentOf(p) === typedDir && baseName(p).toLowerCase().startsWith(low)) : [];
    // 完全对上的排在最前面；以 / 结尾时接着列它下面的目录。
    hits = same.sort((a, b) => Number(b === typedIn) - Number(a === typedIn) || byName(a, b)).slice(0, maxHits);
    if (!waiting && !hits.includes(typedIn ?? "")) {
      if (free) extra = typed;
      else note = n && typeof n === "object" && "error" in n ? n.error : t("没有这个目录。");
    }
  }
  /** 选中一条结果：单选时回到目录树上它所在的位置，多选时留在结果里接着选。 */
  const pick = (p: string) => {
    onChange(outer(p));
    if (marks) return;
    setOpen((s) => new Set([...s, "/", ...above(p)]));
    reveal.current = p;
    setQuery("");
  };
  const pickExtra = () => { onChange(extra); if (!marks) setQuery(""); };

  // ---- 新建文件夹 ----
  const [naming, setNaming] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const here = nodes[sel];
  const canCreate = !!sel && !!here && typeof here === "object" && "write" in here && here.write;
  const nameOk = !!naming?.trim() && !/[/\\]/.test(naming);
  const mkdir = async () => {
    if (!nameOk || busy) return;
    setBusy(true);
    try {
      const it = await api.mkdir(sel, naming!.trim());
      await load(sel, true);
      setNaming(null);
      pick(join(sel, it?.name || naming!.trim()));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };

  const arrows = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key.length === 1 && e.key !== " " && !e.ctrlKey && !e.metaKey && !e.altKey) { search.current?.focus(); return; }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const rows = Array.from(e.currentTarget.querySelectorAll<HTMLElement>(".tree-name"));
    const i = rows.indexOf(document.activeElement as HTMLElement);
    const to = rows[i + (e.key === "ArrowDown" ? 1 : -1)];
    if (i < 0 || !to) return;
    e.preventDefault();
    to.focus();
  };

  const render = (p: string, label: ReactNode, depth: number): ReactNode => {
    const isOpen = open.has(p);
    const node = nodes[p];
    const m = mark(p);
    const dirs = typeof node === "object" && "dirs" in node ? node.dirs : null;
    const leaf = dirs?.length === 0;
    return (
      <li key={p} role="treeitem" aria-expanded={leaf ? undefined : isOpen} aria-selected={m === "on"} aria-level={depth + 1}>
        <div data-dir={p} className={"tree-row" + (m === "on" ? " on" : "") + (m === "in" ? " inside" : "")} style={{ paddingLeft: 6 + depth * 18 }}>
          {leaf ? <span className="tree-tog" aria-hidden="true" /> : (
            <button type="button" className="tree-tog" tabIndex={-1} onClick={() => toggle(p)} aria-label={isOpen ? t("收起") : t("展开")}>
              {node === "loading" && isOpen ? <LoaderCircle className="spin" /> : isOpen ? <ChevronDown /> : <ChevronRight />}
            </button>
          )}
          <button type="button" className="tree-name" onClick={() => click(p)}
            onKeyDown={(e) => {
              if (e.key === "ArrowRight") { e.preventDefault(); toggle(p, true); }
              else if (e.key === "ArrowLeft") { e.preventDefault(); toggle(p, false); }
            }}>
            {p === "/" ? <House /> : locked(node) ? <FolderLock /> : isOpen && !leaf ? <FolderOpen /> : <Folder />}<span className="grow">{label}</span>
            {m === "on" && <Check className="tree-check" aria-hidden="true" />}
            {m === "in" && <span className="tree-in">{t("已包含")}</span>}
          </button>
        </div>
        {isOpen && dirs && dirs.length > 0 && <ul role="group">{dirs.map((name) => render(join(p, name), name, depth + 1))}</ul>}
        {isOpen && locked(node) ? (
          <div className="tree-lock" style={{ paddingLeft: 30 + depth * 18 }}>
            <span>{node.code === "vault_locked" ? t("加密库锁着，解锁后才能看里面、往里放东西") : t("这个目录设了密码，解锁后才能看里面、往里放东西")}</span>
            <button type="button" className="btn sm" onClick={() => setUnlocking(p)}>{t("解锁")}</button>
          </div>
        ) : isOpen && node && typeof node === "object" && "error" in node && <div className="tree-err" style={{ paddingLeft: 30 + depth * 18 }}>{node.error}</div>}
      </li>
    );
  };

  const hit = (p: string, on: () => void, icon: ReactNode, name: string, sub: string, m: DirMark) => (
    <li key={p}>
      <div className={"tree-row found" + (m === "on" ? " on" : "") + (m === "in" ? " inside" : "")}>
        <button type="button" className="tree-name" aria-pressed={marks ? m === "on" : undefined} onClick={on}>
          {icon}<span className="grow"><b>{name}</b>{sub && <span className="tree-sub">{sub}</span>}</span>
          {m === "on" && <Check className="tree-check" aria-hidden="true" />}
          {m === "in" && <span className="tree-in">{t("已包含")}</span>}
        </button>
      </div>
    </li>
  );

  // 选中的在目录树上看不到（还不存在，或者上级锁着）时，把路径写出来；看得到的树上已经标着了。
  const up = sel && sel !== "/" ? nodes[parentOf(sel)] : undefined;
  const unseen = !!value && !marks && !text && (sel ? !!up && up !== "loading" && !("dirs" in up && up.dirs.includes(baseName(sel))) : true);

  return (
    <div className="dir-pick">
      {naming === null ? (
        <div className="dir-bar">
          <div className="dir-find">
            <Search aria-hidden="true" />
            <input ref={search} className="input" value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t("搜索目录，或粘贴路径")} aria-label={t("搜索目录，或粘贴路径")}
              spellCheck={false} autoComplete="off" enterKeyHint="go"
              onKeyDown={(e) => {
                if (e.key === "Escape" && query) { e.preventDefault(); setQuery(""); }
                else if (e.key === "Enter") {
                  e.preventDefault();
                  if (!text || e.nativeEvent.isComposing) return;
                  if (extra) pickExtra(); else if (hits.length && (typed === undefined || hits[0] === typedIn)) pick(hits[0]);
                } else if (e.key === "ArrowDown") { const b = tree.current?.querySelector<HTMLElement>(".tree-name"); if (b) { e.preventDefault(); b.focus(); } }
              }} />
            {query && <button type="button" className="icon-btn sm bare" onClick={() => setQuery("")} aria-label={t("清空")} title={t("清空")}><X /></button>}
          </div>
          {create && !marks && <button type="button" className="btn dir-new" disabled={!canCreate} onClick={() => setNaming("")} aria-label={t("新建文件夹")}
            title={canCreate ? t("在“{name}”里新建文件夹", { name: baseName(sel) || t("全部文件") }) : t("先选一个能写入的目录")}><FolderPlus /><span className="lbl">{t("新建文件夹")}</span></button>}
        </div>
      ) : (
        <div className="dir-bar">
          <input className="input grow" value={naming} autoFocus onChange={(e) => setNaming(e.target.value)} spellCheck={false} autoComplete="off" maxLength={200}
            placeholder={t("在“{name}”里新建文件夹", { name: baseName(sel) || t("全部文件") })} aria-label={t("在“{name}”里新建文件夹", { name: baseName(sel) || t("全部文件") })}
            onKeyDown={(e) => {
              if (e.key === "Escape") { e.preventDefault(); setNaming(null); }
              else if (e.key === "Enter" && !e.nativeEvent.isComposing) { e.preventDefault(); mkdir(); }
            }} />
          <button type="button" className="btn" disabled={busy} onClick={() => setNaming(null)}>{t("取消")}</button>
          <button type="button" className="btn primary" disabled={!nameOk || busy} onClick={mkdir}>{t("新建")}</button>
        </div>
      )}
      <div className="tree glass-inset" ref={tree} onKeyDown={arrows}>
        {!text ? <ul role="tree" aria-label={t("选择目录")} aria-multiselectable={!!marks}>{render("/", t("全部文件"), 0)}</ul> : <>
          <ul aria-label={t("找到的目录")}>
            {hits.map((p) => hit(p, () => pick(p), p === "/" ? <House /> : <Folder />, baseName(p) || t("全部文件"), p === "/" ? "" : outer(parentOf(p)), mark(p)))}
            {extra && hit(extra, pickExtra, <CornerDownRight />, extra, t("现在还没有这个目录，也可以先选上"), marks ? marks(extra) : value === extra ? "on" : undefined)}
          </ul>
          {waiting ? <div className="tree-note"><LoaderCircle className="spin" aria-hidden="true" />{t("正在找…")}</div>
            : note ? <div className="tree-note" role="status"><CircleAlert aria-hidden="true" /><span>{note}</span></div>
            : !hits.length && !extra && <div className="tree-note" role="status">{t("没有找到这样的目录")}</div>}
        </>}
      </div>
      {unseen && <p className="dir-now">{t("已选：{path}", { path: value })}</p>}
      {/* 选目录常常在表单里：解锁的提交不能冒泡出去，把外面的表单也提交了 */}
      {unlocking !== null && (
        <Modal title={t("解锁“{name}”", { name: baseName(unlocking) || t("全部文件") })} onClose={() => setUnlocking(null)} className="dir-unlock">
          <div onSubmit={(e) => e.stopPropagation()}>
            {locked(nodes[unlocking]) && (nodes[unlocking] as { code?: string }).code === "password_required"
              ? <UnlockForm path={unlocking} onUnlocked={unlocked} /> : <VaultUnlockForm path={unlocking} onUnlocked={unlocked} />}
          </div>
        </Modal>
      )}
    </div>
  );
}

/** 一个目录的所有上级（不含根目录和它自己）。 */
function above(p: string): string[] {
  const segs = p.split("/").filter(Boolean);
  return segs.slice(0, -1).map((_, i) => "/" + segs.slice(0, i + 1).join("/"));
}
