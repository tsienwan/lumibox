// 设置 → 通知里的“手机和电脑”：哪些设备收推送，在当前这台上打开。
import { useEffect, useState } from "react";
import { CircleAlert, MonitorSmartphone, Send, Smartphone, Trash2 } from "lucide-react";
import { api, type NotifyConfig } from "../api";
import { useT } from "../i18n";
import { forget, pushProblem, subscribe, thisDevice } from "../push";
import { Confirm, fmtUnix, toast, toastErr } from "../components/ui";

/** first 是打开分区时就查好的这台设备：不会先多画一行“这台设备 / 开启”，再消失、重新排队。 */
export function DevicesCard({ cfg, first, onChange }: { cfg: NotifyConfig; first: string; onChange: (c: NotifyConfig) => void }) {
  const t = useT();
  const [here, setHere] = useState(first);
  const [busy, setBusy] = useState("");
  const [removing, setRemoving] = useState("");
  useEffect(() => { thisDevice().then(setHere, () => {}); }, [cfg]);
  const list = Object.entries(cfg.channels).filter(([k]) => k.startsWith("push-")).sort(([a, x], [b, y]) => Number(b === here) - Number(a === here) || (x.config.device ?? "").localeCompare(y.config.device ?? "") || a.localeCompare(b));
  const mine = here ? cfg.channels[here] : undefined;
  const lost = !!mine?.config.gone;
  const problem = pushProblem();
  const act = async (what: string, f: () => Promise<void>) => {
    setBusy(what);
    try { await f(); } catch (e) { toastErr(e); } finally { setBusy(""); }
  };
  const open = () => act("open", async () => {
    const r = await subscribe(api.notifyPushKey, lost);
    let c = await api.saveNotifyChannel(r.name, { enabled: true, config: r.config });
    if (lost && here !== r.name) c = await api.removeNotifyChannel(here);
    setHere(r.name);
    onChange(c);
    toast(t("已开启，点“发送测试”看看能不能收到"));
  });
  return (<>
    <section className="glass" aria-label={t("手机和电脑")}>
      <div className="card-head"><h2>{t("手机和电脑")}</h2></div>
      <ul className="rows" role="list">
        {list.map(([k, c]) => {
          const name = c.config.device || c.host, gone = !!c.config.gone;
          const err = c.enabled && c.last?.error;
          return (
            <li key={k} className="rows-item channel">
              <span className={"rows-ic line" + (gone || err ? " crit" : "")} aria-hidden="true">{/iPhone|iPad|Android/.test(name) ? <Smartphone /> : <MonitorSmartphone />}</span>
              <div className="rows-main">
                <b>{name}</b>
                <span className={gone ? "crit-text" : "muted"}>{k === here && t("这台设备") + " · "}{gone ? t("已经失效，收不到了：在那台设备上重新开启一次")
                  : err ? t("{time} 没有发出去：{err}", { time: fmtUnix(c.last!.at), err: t(c.last!.error) })
                    : !c.enabled ? t("已关闭") : c.last ? t("上次发送 {time}", { time: fmtUnix(c.last.at) }) : t("已开启")}</span>
              </div>
              <div className="rows-acts">
                {!gone && c.enabled && <button className="icon-btn sm" disabled={!!busy} title={t("发送测试")} aria-label={t("给 {name} 发送测试", { name })}
                  onClick={() => act(k, async () => { try { await api.testNotifyChannel(k, { enabled: true, config: { device: name } }); toast(t("已发送，去看看收到没有")); } finally { onChange(await api.notifyConfig()); } })}><Send /></button>}
                <button className="icon-btn sm" disabled={!!busy} title={t("移除")} aria-label={t("移除 {name}", { name })} onClick={() => setRemoving(k)}><Trash2 /></button>
                {!gone && <input type="checkbox" className="switch" checked={c.enabled} disabled={!!busy} aria-label={t("启用 {name}", { name })}
                  onChange={(e) => { const enabled = e.target.checked; act(k, async () => onChange(await api.saveNotifyChannel(k, { enabled, config: { device: name } }))); }} />}
              </div>
            </li>
          );
        })}
        {(!mine || lost) && (
          <li className="rows-item channel here">
            <span className="rows-ic line" aria-hidden="true">{problem ? <CircleAlert /> : <MonitorSmartphone />}</span>
            <div className="rows-main"><b>{t("这台设备")}</b><span className="muted">{problem || t("不用装别的应用，浏览器关着也能收到；点通知打开对应的页面。")}</span></div>
            {!problem && <div className="rows-acts"><button className="btn sm primary" disabled={!!busy} onClick={open}>{busy === "open" ? t("正在开启…") : lost ? t("重新开启") : t("开启")}</button></div>}
          </li>
        )}
      </ul>
    </section>
    {removing && <Confirm title={t("移除 {name}", { name: cfg.channels[removing]?.config.device ?? "" })} action={t("移除")} danger onClose={() => setRemoving("")}
        onConfirm={async () => { const c = await api.removeNotifyChannel(removing); await forget(removing); onChange(c); toast(t("已移除")); }}><p>{t("这台设备不再收到通知，以后可以在它上面重新开启。")}</p></Confirm>}
  </>);
}
