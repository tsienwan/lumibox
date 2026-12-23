// 要写规则的文本框上面的一排常用项：点一下加进去，再点一下去掉，不会写规则也能用。文本框照样能手改。
import { useT } from "../i18n";

export interface Preset { label: string; items: string[] }

/** list 是文本框里现有的规则；一项的规则全都在里面就算选中。 */
export function Presets({ options, list, onChange }: { options: Preset[]; list: string[]; onChange: (l: string[]) => void }) {
  const t = useT();
  return (
    <div className="chips" role="group" aria-label={t("常用的")}>
      {options.map((o) => {
        const on = o.items.every((x) => list.includes(x));
        return (
          <label key={o.label} className={"chip-check" + (on ? " on" : "")}>
            <input type="checkbox" checked={on} onChange={() => onChange(on ? list.filter((x) => !o.items.includes(x)) : [...list, ...o.items.filter((x) => !list.includes(x))])} />{o.label}
          </label>
        );
      })}
    </div>
  );
}

/** 文本框里的内容拆成一行一条，去掉空行。 */
export const splitLines = (s: string): string[] => s.split("\n").map((x) => x.trim()).filter(Boolean);
