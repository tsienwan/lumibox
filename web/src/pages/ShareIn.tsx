// 手机系统“分享”菜单交来的文件：选一个目录，点一下就开始传。默认是上次用的目录。
import { useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { CircleAlert, FolderOpen, Share2, Upload } from "lucide-react";
import { api } from "../api";
import { Empty, PageHead, fmtSize, toastErr } from "../components/ui";
import { FileIcon } from "../fileicon";
import { useT } from "../i18n";
import { baseName, urlFromPath } from "../paths";
import { forgetShared, sharedFiles } from "../pwa";
import { DirPicker } from "../components/DirPicker";
import { useUploadsContext } from "./files/uploads";

export function ShareIn({ uid }: { uid: number }) {
  const t = useT();
  const nav = useNavigate();
  const uploads = useUploadsContext();
  const key = "lumibox.sharein." + uid;
  const [files, setFiles] = useState<File[] | null>(null);
  const [dir, setDir] = useState(() => { try { return localStorage.getItem(key) || "/"; } catch { return "/"; } });
  const [start] = useState(dir);
  const [no, setNo] = useState<string | null>(""); // 这个目录为什么不能传；空字符串是还在查，null 是能传
  useEffect(() => { let live = true; sharedFiles().then((f) => { if (live) setFiles(f); }); return () => { live = false; }; }, []);
  useEffect(() => {
    let live = true;
    setNo("");
    api.list(dir).then((r) => { if (live) setNo(r.write ? null : t("这个目录里不能上传，选别的目录。")); }, (e) => { if (live) setNo((e as Error).message); });
    return () => { live = false; };
  }, [dir, t]);
  const total = (files ?? []).reduce((s, f) => s + f.size, 0);
  const go = () => {
    if (!files) return;
    try { localStorage.setItem(key, dir); } catch { /* 存不下就下次再选 */ }
    forgetShared();
    uploads.show();
    uploads.enqueue(dir, files.map((file) => ({ file, rel: "" }))).catch(toastErr);
    nav(urlFromPath(dir), { replace: true });
  };
  if (files && !files.length) return (
    <>
      <PageHead title={t("存进来")} />
      <div className="lb-content"><section className="glass">
        <Empty icon={<Share2 />} title={t("没有收到文件")}>{t("回到相册或文件管理，重新分享一次。")}
          <span className="row" style={{ justifyContent: "center", marginTop: 6 }}><button className="btn" onClick={() => nav("/", { replace: true })}><FolderOpen />{t("去看文件")}</button></span></Empty>
      </section></div>
    </>
  );
  return (
    <>
      <PageHead title={t("存进来")} sub={files ? t("{n} 个文件，共 {size}", { n: files.length, size: fmtSize(total) }) : t("正在接收文件…")} />
      <div className="lb-content">
        <div className="stack wide">
          <section className="glass">{files ? <ul className="si-files" role="list" aria-label={t("要存的文件")}>{files.slice(0, 60).map((f, i) => <SharedFile key={i} file={f} />)}{files.length > 60 && <li className="si-more">+{files.length - 60}</li>}</ul> : <Empty />}</section>
          <section className="glass si-dir" aria-label={t("存到哪里")}>
            <div className="card-head"><h2>{t("存到哪里")}</h2></div>
            <DirPicker value={dir} initial={start} onChange={setDir} />
          </section>
        </div>
      </div>
      <div className="si-go">
        {no && <span className="si-no" role="status"><CircleAlert aria-hidden="true" />{no}</span>}
        <button className="btn primary" disabled={!files || no !== null} onClick={go}><Upload /><span className="ellipsis">{t("存到 {dir}", { dir: baseName(dir) || t("全部文件") })}</span></button>
      </div>
    </>
  );
}

function SharedFile({ file }: { file: File }) {
  // 照片显示缩略图；太大的图、视频和别的文件显示图标。
  const url = useMemo(() => (/^image\/(jpeg|png|gif|webp|avif)$/.test(file.type) && file.size < 30 << 20 ? URL.createObjectURL(file) : ""), [file]);
  useEffect(() => () => { if (url) window.setTimeout(() => URL.revokeObjectURL(url), 1000); }, [url]);
  const [bad, setBad] = useState(false);
  return (
    <li title={file.name}>
      <span className="si-pic">{url && !bad ? <img src={url} alt="" loading="lazy" decoding="async" onError={() => setBad(true)} /> : <FileIcon item={{ name: file.name, is_dir: false, size: file.size, mtime: "" }} size={48} />}</span>
      <span className="ellipsis">{file.name}</span>
    </li>
  );
}
