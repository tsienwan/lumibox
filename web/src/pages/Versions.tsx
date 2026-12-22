// 设置里的“历史版本”：每个文件留几份、留多久，以及现在一共占了多少空间。
import { useEffect, useState } from "react";
import { api, type VersionUsage } from "../api";
import { useT } from "../i18n";
import { Empty, fmtSize, toast, toastErr } from "../components/ui";
import { Card, SaveBtn } from "../components/SettingsCard";

export function VersionsSection() {
  const t = useT();
  const [use, setUse] = useState<VersionUsage | null>(null);
  const [count, setCount] = useState("");
  const [days, setDays] = useState("");
  const [busy, setBusy] = useState(false);
  const show = (u: VersionUsage) => { setUse(u); setCount(String(u.count)); setDays(String(u.days)); };
  useEffect(() => { api.versionUsage().then(show, toastErr); }, []);
  if (!use) return <section className="glass"><Empty /></section>;
  const bad = (v: string, max: number) => v.trim() === "" || !Number.isInteger(Number(v)) || Number(v) < 0 || Number(v) > max;
  const save = async () => {
    setBusy(true);
    try {
      await api.putSettings("versions", { count: Number(count), days: Number(days) });
      show(await api.versionUsage());
      toast(t("已保存"));
    } catch (e) { toastErr(e); } finally { setBusy(false); }
  };
  const total = use.storages.reduce((a, s) => ({ n: a.n + s.count, b: a.b + s.bytes }), { n: 0, b: 0 });
  return (
    <Card title={t("历史版本")} foot={<SaveBtn busy={busy} onClick={save} disabled={bad(count, 100) || bad(days, 3650)} />}>
      <p className="dim">{t("文件被覆盖（在线编辑、同名上传、WebDAV、同步）时，旧的内容留在这个存储自己的 .lumibox-trash 目录里，在文件的“详情”里可以下载、预览和换回。自带回收站的网盘和关掉了回收站的存储不留。")}</p>
      <div className="field">
        <label htmlFor="ver-n">{t("每个文件最多留几份")}</label>
        <div className="inline-num">
          <input id="ver-n" className="input" type="number" min={0} max={100} value={count} onChange={(e) => setCount(e.target.value)} />
          <span className="hint">{t("0 表示不留，以前留下的也会清掉")}</span>
        </div>
      </div>
      {count.trim() !== "0" && (
        <div className="field">
          <label htmlFor="ver-d">{t("被覆盖多少天后自动清理")}</label>
          <div className="inline-num">
            <input id="ver-d" className="input" type="number" min={0} max={3650} value={days} onChange={(e) => setDays(e.target.value)} />
            <span className="hint">{t("0 表示不按时间清理")}</span>
          </div>
        </div>
      )}
      <div className="field">
        <span className="label">{t("占用空间")}</span>
        {!total.n ? <span className="muted">{t("现在没有历史版本")}</span> : (
          <ul className="space-list" role="list">
            {use.storages.map((s) => (
              <li key={s.mount}><span className="mono ellipsis" title={s.mount}>{s.mount}</span><span className="muted num">{t("{n} 份", { n: s.count })}</span><b className="num">{fmtSize(s.bytes)}</b></li>
            ))}
            {use.storages.length > 1 && <li className="sum"><span>{t("合计")}</span><span className="muted num">{t("{n} 份", { n: total.n })}</span><b className="num">{fmtSize(total.b)}</b></li>}
          </ul>
        )}
      </div>
    </Card>
  );
}
