// “复制下载命令”：一个文件给 curl、wget、aria2c 的写法；多个文件或文件夹给一份 aria2 的输入文件。
import { useEffect, useMemo, useState } from "react";
import { Copy, FileDown } from "lucide-react";
import { api, type FileLinks } from "../../api";
import { useT } from "../../i18n";
import { Empty, Modal, Pills, copyText, fmtSize, fmtUnix, toastErr } from "../../components/ui";
import { aria2Input, command, localPath, sh, verify, type Tool } from "./commands";

const SHOWN = 20; // 输入文件很长时只显示开头的几个文件

export function LinksDialog({ paths, onClose }: { paths: string[]; onClose: () => void }) {
  const t = useT();
  const [got, setGot] = useState<FileLinks | null>(null);
  const [tool, setTool] = useState<Tool>("curl");
  useEffect(() => {
    let live = true;
    api.links(paths).then((x) => { if (live) setGot(x); }, (e) => { if (live) { toastErr(e); onClose(); } });
    return () => { live = false; };
  }, []);
  const files = got?.files ?? [];
  const one = files.length === 1 ? files[0] : null;
  const text = useMemo(() => (files.length > 1 ? aria2Input(files, location.origin) : ""), [got]);
  const file = got ? localPath(got.name) + ".aria2.txt" : "";
  const check = one && tool !== "aria2c" && verify(one);
  const save = () => {
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([text], { type: "text/plain" }));
    a.download = file;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10_000);
  };
  return (
    <Modal title={t("复制下载命令")} onClose={onClose} foot={files.length > 1 ? <>
      <button className="btn" onClick={() => copyText(text)}><Copy />{t("复制内容")}</button>
      <button className="btn primary" onClick={save}><FileDown />{t("保存为文件")}</button>
    </> : one ? <button className="btn primary" onClick={() => copyText(command(tool, one, location.origin))}><Copy />{t("复制命令")}</button> : undefined}>
      <div className="cmds">
        {!got ? <Empty /> : files.length === 0 ? <p className="muted">{t("里面没有可以下载的文件")}</p> : one ? <>
          <Pills value={tool} onChange={setTool} label={t("下载工具")} options={(["curl", "wget", "aria2c"] as const).map((v) => ({ v, label: v }))} />
          <pre className="cmd mono" tabIndex={0} aria-label={t("下载命令")}>{command(tool, one, location.origin)}</pre>
          {check && <><p className="cmd-label muted">{t("下载完核对一遍")}</p><Line label={t("下载完核对一遍")} text={check} /></>}
          {tool === "aria2c" && verify(one) && <p className="muted">{t("下载完 aria2c 会自己核对校验值。")}</p>}
        </> : <>
          <p>{t("{n} 个文件，一共 {size}。先把下面的内容保存成文件，再运行：", { n: files.length, size: fmtSize(files.reduce((n, f) => n + f.size, 0)) })}</p>
          <Line label={t("下载命令")} text={`aria2c -c -i ${sh(file.startsWith("-") ? "./" + file : file)}`} />
          <pre className="cmd mono long" tabIndex={0} aria-label={t("aria2 输入文件")}>{files.length > SHOWN ? aria2Input(files.slice(0, SHOWN), location.origin) + "…" : text}</pre>
        </>}
        {files.length > 0 && <p className="muted">{t("链接到 {time} 失效，在那之前拿到它的人都能下载。命令按 Linux、macOS 的终端写。", { time: fmtUnix(got!.expires_at) })}</p>}
        {!!got?.skipped && <p className="muted">{t("有 {n} 项没有下载权限或需要密码，没有放进来", { n: got.skipped })}</p>}
      </div>
    </Modal>
  );
}

function Line({ label, text }: { label: string; text: string }) {
  const t = useT();
  return <div className="cmd-line">
    <pre className="cmd mono" tabIndex={0} aria-label={label}>{text}</pre>
    <button type="button" className="icon-btn sm" onClick={() => copyText(text)} aria-label={t("复制：{name}", { name: label })} title={label}><Copy /></button>
  </div>;
}
