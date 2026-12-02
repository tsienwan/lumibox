// 选存储图标：默认（按存储类型）、自己的图标库（可选颜色）、各存储类型的图标。
import type { ReactNode } from "react";
import { RotateCcw } from "lucide-react";
import { useT } from "../i18n";
import { StorageIcon, TYPE_ICON_SLUGS } from "./StorageIcon";
import { DEFAULT_COLOR, ICON_COLORS, ICON_GROUPS, ICONS, joinIcon, parseIcon } from "./storageIcons";

export function IconPicker({ value, slug, typeNames, onChange }: {
  value: string;
  /** 存储自己的类型，用来显示“默认”图标 */
  slug: string;
  /** 存储类型短名 → 显示名（悬停提示用） */
  typeNames: Record<string, string>;
  onChange: (icon: string) => void;
}) {
  const t = useT();
  const cur = parseIcon(value);
  const isGlyph = !!ICONS[cur.name];
  const color = isGlyph ? (cur.color || DEFAULT_COLOR) : DEFAULT_COLOR;
  const pickGlyph = (name: string) => onChange(joinIcon(name, color));
  const pickColor = (c: string) => onChange(joinIcon(isGlyph ? cur.name : "folder", c));
  const tile = (key: string, label: string, selected: boolean, onClick: () => void, icon: ReactNode) => (
    <button key={key} type="button" className={"ip-tile" + (selected ? " on" : "")} onClick={onClick} title={label} aria-label={label} aria-pressed={selected}>{icon}</button>
  );
  return (
    <div className="icon-picker">
      <div className="ip-head">
        <StorageIcon slug={slug} icon={value} size={44} />
        <span className="ip-now">
          <b>{!value ? t("默认图标") : isGlyph ? t(ICONS[cur.name].label) : typeNames[cur.name] ?? cur.name}</b>
          <span className="muted">{!value ? t("跟随存储类型") : t("自定义图标")}</span>
        </span>
        {value && <button type="button" className="btn ghost sm" onClick={() => onChange("")}><RotateCcw />{t("恢复默认")}</button>}
      </div>

      <div className="ip-sec">
        <span className="ip-label">{t("颜色")}</span>
        <div className="ip-colors" role="radiogroup" aria-label={t("颜色")}>
          {ICON_COLORS.map((c) => (
            <button key={c.key} type="button" role="radio" aria-checked={isGlyph && color === c.key} className={"ip-color" + (isGlyph && color === c.key ? " on" : "")}
              style={{ ["--sw" as string]: c.color }} onClick={() => pickColor(c.key)} title={t(c.label)} aria-label={t(c.label)} />
          ))}
        </div>
      </div>

      {ICON_GROUPS.map((g) => (
        <div className="ip-sec" key={g.label}>
          <span className="ip-label">{t(g.label)}</span>
          <div className="ip-grid">
            {g.icons.map((i) => tile(i.key, t(i.label), cur.name === i.key, () => pickGlyph(i.key), <StorageIcon icon={joinIcon(i.key, color)} size={34} />))}
          </div>
        </div>
      ))}

      <div className="ip-sec">
        <span className="ip-label">{t("存储类型图标")}</span>
        <div className="ip-grid">
          {tile("", t("默认图标"), !value, () => onChange(""), <StorageIcon slug={slug} size={34} />)}
          {TYPE_ICON_SLUGS.filter((s) => s !== slug).map((s) => tile(s, typeNames[s] ?? s, cur.name === s, () => onChange(s), <StorageIcon slug={s} size={34} />))}
        </div>
      </div>
    </div>
  );
}
