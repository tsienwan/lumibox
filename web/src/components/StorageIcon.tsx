// 存储类型的图标。品牌图标只用来标明是哪家服务，商标归各自所有者。
// 品牌图标都按同一个规格重新制作成 assets/brands/<slug>.svg（随程序打包，运行时不请求外部站点）：
// 48×48 画布、透明底、只有图形不带文字，图形的长边正好 48 并居中，用品牌自己的颜色。来源：
//   - Simple Icons（CC0）的图形加品牌色：Cloudflare、Backblaze、MinIO、Wasabi、阿里云、DigitalOcean、Dropbox、百度、AList（OpenList 沿用）、华为；
//   - 官方发布的矢量图：Google 云端硬盘和腾讯云（Wikimedia Commons 上的官方标志）、OneDrive（微软的官方图标）、
//     Amazon S3（AWS Architecture Icons，去掉底色方块，桶用存储类的绿色）；
//   - 没有公开矢量图的，照官方图标重画：阿里云盘、夸克网盘、115、123 云盘、天翼云盘、七牛云；
//   - 通用协议、本地目录、加密层、别名用自己设计的图形。
// 所有图标的方块大小和圆角一致，图形的长边都占方块边长的 58%。
import type { ReactNode } from "react";
import { ICONS, ICON_COLORS, DEFAULT_COLOR, parseIcon } from "./storageIcons";
import imgOneDrive from "../assets/brands/onedrive.svg";
import imgAwsS3 from "../assets/brands/aws-s3.svg";
import imgTencentCos from "../assets/brands/tencent-cos.svg";
import imgQiniu from "../assets/brands/qiniu-kodo.svg";
import imgHuawei from "../assets/brands/huawei-obs.svg";
import imgAliyunDrive from "../assets/brands/aliyun-open.svg";
import imgQuark from "../assets/brands/quark.svg";
import img115 from "../assets/brands/115-open.svg";
import img123 from "../assets/brands/123-open.svg";
import img189 from "../assets/brands/cloud189.svg";
import imgCloudflare from "../assets/brands/cloudflare-r2.svg";
import imgBackblaze from "../assets/brands/backblaze-b2.svg";
import imgMinio from "../assets/brands/minio.svg";
import imgWasabi from "../assets/brands/wasabi.svg";
import imgAliyunOss from "../assets/brands/aliyun-oss.svg";
import imgDoSpaces from "../assets/brands/do-spaces.svg";
import imgGoogleDrive from "../assets/brands/googledrive.svg";
import imgDropbox from "../assets/brands/dropbox.svg";
import imgBaidu from "../assets/brands/baidu.svg";
import imgOpenList from "../assets/brands/openlist.svg";

/** 图形的长边占方块边长的比例；品牌图标和自己设计的图形共用。 */
const SAFE = 0.58;

// 品牌图标：48×48、图形已经裁到长边正好 48 的 SVG，放在白色方块上。
const brands: Record<string, string> = {
  "cloudflare-r2": imgCloudflare,
  "backblaze-b2": imgBackblaze,
  minio: imgMinio,
  wasabi: imgWasabi,
  "aliyun-oss": imgAliyunOss,
  "do-spaces": imgDoSpaces,
  googledrive: imgGoogleDrive,
  dropbox: imgDropbox,
  baidu: imgBaidu,
  openlist: imgOpenList,
  onedrive: imgOneDrive,
  "aws-s3": imgAwsS3,
  "tencent-cos": imgTencentCos,
  "qiniu-kodo": imgQiniu,
  "huawei-obs": imgHuawei,
  "aliyun-open": imgAliyunDrive,
  quark: imgQuark,
  "quark-open": imgQuark,
  "115-open": img115,
  "123-open": img123,
  cloud189: img189,
};

// 自己设计的图形（在 24×24 里画）；viewBox 是图形实际占的范围，这样长边就能正好铺满安全区。
type Glyph = { node?: ReactNode; viewBox?: string; label?: string; color: string };

const glyphs: Record<string, Glyph> = {
  s3: {
    viewBox: "4 3.4 16 17.8",
    node: (
      <>
        <ellipse cx="12" cy="6" rx="8" ry="2.6" fill="currentColor" opacity=".55" />
        <path d="M4 6.2 5.7 18.4C6 20.2 8.7 21.2 12 21.2s6-1 6.3-2.8L20 6.2c-.9 1.5-4.2 2.6-8 2.6s-7.1-1.1-8-2.6z" fill="currentColor" />
      </>
    ),
    color: "var(--accent)",
  },
  webdav: { label: "DAV", color: "var(--accent)" },
  sftp: { label: "SFTP", color: "var(--accent)" },
  ftp: { label: "FTP", color: "var(--accent)" },
  smb: { label: "SMB", color: "var(--accent)" },
  local: {
    viewBox: "2 4 20 16",
    node: (
      <>
        <rect x="3" y="5" width="18" height="14" rx="3" fill="none" stroke="currentColor" strokeWidth="2" />
        <path d="M3 13h18" stroke="currentColor" strokeWidth="2" />
        <circle cx="16.5" cy="16" r="1.3" fill="currentColor" />
      </>
    ),
    color: "var(--accent)",
  },
  crypt: {
    viewBox: "4.5 2.9 15 18.1",
    node: (
      <>
        <rect x="4.5" y="10.5" width="15" height="10.5" rx="2.6" fill="currentColor" />
        <path d="M8 10.5V8a4 4 0 0 1 8 0v2.5" fill="none" stroke="currentColor" strokeWidth="2.2" />
        <circle cx="12" cy="15.6" r="1.6" fill="var(--sicon-ink, #fff)" />
      </>
    ),
    color: "#8E7CF8",
  },
  alias: {
    viewBox: "2.55 3 18.9 19.15",
    node: (
      <>
        <path d="m12 3 9 4.8-9 4.8-9-4.8z" fill="currentColor" />
        <path d="m3 12.2 9 4.8 9-4.8M3 16.4l9 4.8 9-4.8" fill="none" stroke="currentColor" strokeWidth="1.9" strokeLinejoin="round" />
      </>
    ),
    color: "var(--accent)",
  },
};

const fallback: Glyph = {
  viewBox: "2 4.15 21.25 14.85",
  node: <path d="M6.5 19a4.5 4.5 0 0 1-.9-8.91 6.5 6.5 0 0 1 12.6-1.6A5.25 5.25 0 0 1 17.75 19z" fill="currentColor" />,
  color: "var(--text-2)",
};

/** 存储的图标：icon 是存储的自定义图标（见 storageIcons.ts），没设或不认识时按存储类型 slug 显示；slug 也不认识时显示通用的云。 */
export function StorageIcon({ slug, icon, size = 34, title }: { slug?: string; icon?: string; size?: number; title?: string }) {
  const inner = Math.round(size * SAFE);
  const a11y = { role: title ? "img" : undefined, "aria-label": title, "aria-hidden": title ? undefined : true };
  const custom = parseIcon(icon);
  const def = ICONS[custom.name];
  if (def) {
    const color = (ICON_COLORS.find((c) => c.key === custom.color) ?? ICON_COLORS.find((c) => c.key === DEFAULT_COLOR)!).color;
    const px = Math.round(size * 0.52);
    return (
      <span className="sicon custom" style={{ width: size, height: size, ["--bc" as string]: color }} {...a11y}>
        <def.Icon width={px} height={px} strokeWidth={2} aria-hidden="true" />
      </span>
    );
  }
  // 图标名是某个存储类型的短名时，显示那个类型的图标。
  if (custom.name && (brands[custom.name] || glyphs[custom.name])) slug = custom.name;
  const img = slug ? brands[slug] : undefined;
  if (img) {
    return (
      <span className="sicon brand" style={{ width: size, height: size }} {...a11y}>
        <img src={img} alt="" draggable={false} width={inner} height={inner} />
      </span>
    );
  }
  const g = (slug && glyphs[slug]) || fallback;
  return (
    <span className="sicon" style={{ width: size, height: size, ["--bc" as string]: g.color }} {...a11y}>
      {g.label ? (
        <span className="sicon-label" style={{ fontSize: size * (g.label.length > 3 ? 0.22 : 0.28) }}>{g.label}</span>
      ) : (
        <svg viewBox={g.viewBox} width={inner} height={inner} aria-hidden="true">{g.node}</svg>
      )}
    </span>
  );
}

/** 有专门图标的存储类型短名；自定义图标时也能选它们（比如给 S3 兼容存储换成 MinIO 的图标）。 */
export const TYPE_ICON_SLUGS: string[] = [...Object.keys(brands), ...Object.keys(glyphs)].filter((s, i, a) => a.indexOf(s) === i);
