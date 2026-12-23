// 索引建哪些目录、跳过哪些目录：设置页的“建立索引”和定时重建索引共用。路径都从整个网盘算起。
import { useT } from "../i18n";
import type { ScopeState } from "../scopes";
import { DirList } from "./DirField";
import { ScopeField } from "./ScopeField";

export function IndexScope({ id, value, onChange }: { id: string; value: ScopeState; onChange: (v: ScopeState) => void }) {
  const t = useT();
  return <ScopeField id={id} label={t("要索引的目录")} value={value} onChange={onChange} global free
    allHint={t("所有存储都建索引。")} someHint={t("还没有选目录，至少选一个。")} rootWhy={t("要索引全部目录，请选上面的“全部目录”。")} />;
}

export function IndexSkip({ id, list, onChange }: { id: string; list: string[]; onChange: (l: string[]) => void }) {
  const t = useT();
  return (
    <div className="field full">
      <span className="label">{t("跳过的目录")}</span>
      <DirList id={id} label={t("跳过的目录")} list={list} onChange={onChange} global free rootWhy={t("不能跳过全部目录。")} empty={t("没有要跳过的。不想被搜到的目录加在这里。")} />
    </div>
  );
}
