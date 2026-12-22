// “保留时间”弹窗：回收站和操作记录共用，存进同名的设置分区。
import { useState } from "react";
import { api } from "../api";
import { useT } from "../i18n";
import { Modal, toastErr } from "./ui";

export function DaysDialog({ section, label, zero, days, onClose, onSaved }: {
  section: "trash" | "activity"; label: string; zero: string; days: number; onClose: () => void; onSaved: (days: number) => void;
}) {
  const t = useT();
  const [v, setV] = useState(String(days));
  const [busy, setBusy] = useState(false);
  const n = Number(v);
  const bad = v.trim() === "" || !Number.isInteger(n) || n < 0 || n > 3650;
  const save = async () => {
    setBusy(true);
    try { onSaved((await api.putSettings(section, { days: n })).days); } catch (e) { toastErr(e); setBusy(false); }
  };
  return (
    <Modal title={t("保留时间")} onClose={onClose} foot={<button className="btn primary" disabled={bad || busy} onClick={save}>{t("保存")}</button>}>
      <form className="field" onSubmit={(e) => { e.preventDefault(); if (!bad) save(); }}>
        <label htmlFor="keep-days">{label}</label>
        <div className="inline-num">
          <input id="keep-days" className="input" type="number" min={0} max={3650} value={v} onChange={(e) => setV(e.target.value)} />
          <span>{t("天")}</span>
          <span className="hint">{zero}</span>
        </div>
      </form>
    </Modal>
  );
}
