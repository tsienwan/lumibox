// 全部目录，或者指定一个或多个目录：应用密码、API 令牌能访问哪里，索引建哪些目录。
import { useT } from "../i18n";
import type { ScopeState } from "../scopes";
import { DirList } from "./DirField";
import { Pills } from "./ui";

export function ScopeField({ id, label, value, onChange, max, allHint, someHint, rootWhy, global, free }: {
  id: string; label: string; value: ScopeState; onChange: (v: ScopeState) => void; max?: number;
  allHint: string; someHint: string; rootWhy: string; global?: boolean; free?: boolean;
}) {
  const t = useT();
  return (
    <div className="field full">
      <span className="label">{label}</span>
      <Pills label={label} value={value.all ? "all" : "some"} onChange={(v) => onChange({ ...value, all: v === "all" })}
        options={[{ v: "all", label: t("全部目录") }, { v: "some", label: t("指定目录") }]} />
      {value.all ? <span className="hint">{allHint}</span>
        : <DirList id={id} label={label} list={value.list} onChange={(list) => onChange({ ...value, list })} max={max} rootWhy={rootWhy} empty={someHint} global={global} free={free} create={false} />}
    </div>
  );
}
