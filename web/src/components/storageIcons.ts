// 存储可选的自定义图标和颜色。存储的 icon 字段写成“图标名”或“图标名/颜色名”，比如 photo、folder/green；
// 图标名也可以是存储类型的短名（比如 minio），这时显示那个类型的图标、不上色。空表示按存储自己的类型显示。
// 名字发布后不要改：已经保存的存储靠它找图标，不认识的名字会退回按类型显示。
import {
  Archive, Baby, BookOpen, Briefcase, Building2, Camera, Clapperboard, Cloud, CodeXml, Coffee, Database, Download, FileText, Film, Folder,
  FolderHeart, FolderKanban, FolderLock, Gamepad2, Gift, Globe, GraduationCap, HardDrive, Headphones, Heart, House, Image, KeyRound,
  Leaf, Library, Lock, Music, Package, Palette, PawPrint, Plane, Rocket, Server, ShieldCheck, Sparkles, Star, Tv, User, Users,
  type LucideIcon,
} from "lucide-react";

export interface IconDef { key: string; label: string; Icon: LucideIcon }

/** 按用途分组；label 是悬停提示和读屏用的中文名（显示时用 t() 翻译）。 */
export const ICON_GROUPS: { label: string; icons: IconDef[] }[] = [
  {
    label: "存储",
    icons: [
      { key: "folder", label: "文件夹", Icon: Folder },
      { key: "folder-heart", label: "收藏夹", Icon: FolderHeart },
      { key: "folder-lock", label: "加锁的文件夹", Icon: FolderLock },
      { key: "folder-kanban", label: "项目文件夹", Icon: FolderKanban },
      { key: "hard-drive", label: "硬盘", Icon: HardDrive },
      { key: "server", label: "服务器", Icon: Server },
      { key: "database", label: "数据库", Icon: Database },
      { key: "cloud", label: "云", Icon: Cloud },
      { key: "archive", label: "归档", Icon: Archive },
      { key: "package", label: "包裹", Icon: Package },
      { key: "download", label: "下载", Icon: Download },
      { key: "lock", label: "锁", Icon: Lock },
      { key: "key", label: "钥匙", Icon: KeyRound },
      { key: "shield", label: "盾牌", Icon: ShieldCheck },
    ],
  },
  {
    label: "内容",
    icons: [
      { key: "photo", label: "照片", Icon: Image },
      { key: "camera", label: "相机", Icon: Camera },
      { key: "film", label: "电影", Icon: Film },
      { key: "clapper", label: "影视", Icon: Clapperboard },
      { key: "tv", label: "电视", Icon: Tv },
      { key: "music", label: "音乐", Icon: Music },
      { key: "headphones", label: "耳机", Icon: Headphones },
      { key: "book", label: "书", Icon: BookOpen },
      { key: "library", label: "书库", Icon: Library },
      { key: "doc", label: "文档", Icon: FileText },
      { key: "code", label: "代码", Icon: CodeXml },
      { key: "game", label: "游戏", Icon: Gamepad2 },
      { key: "palette", label: "设计", Icon: Palette },
    ],
  },
  {
    label: "生活",
    icons: [
      { key: "home", label: "家", Icon: House },
      { key: "user", label: "个人", Icon: User },
      { key: "users", label: "家人和团队", Icon: Users },
      { key: "baby", label: "孩子", Icon: Baby },
      { key: "pet", label: "宠物", Icon: PawPrint },
      { key: "work", label: "工作", Icon: Briefcase },
      { key: "office", label: "公司", Icon: Building2 },
      { key: "school", label: "学习", Icon: GraduationCap },
      { key: "travel", label: "旅行", Icon: Plane },
      { key: "globe", label: "网络", Icon: Globe },
      { key: "heart", label: "心", Icon: Heart },
      { key: "star", label: "星标", Icon: Star },
      { key: "gift", label: "礼物", Icon: Gift },
      { key: "sparkles", label: "闪光", Icon: Sparkles },
      { key: "rocket", label: "火箭", Icon: Rocket },
      { key: "leaf", label: "叶子", Icon: Leaf },
      { key: "coffee", label: "咖啡", Icon: Coffee },
    ],
  },
];

export const ICONS: Record<string, IconDef> = Object.fromEntries(ICON_GROUPS.flatMap((g) => g.icons).map((i) => [i.key, i]));

/** 可选颜色：深浅两种主题下都看得清。 */
export const ICON_COLORS: { key: string; label: string; color: string }[] = [
  { key: "blue", label: "蓝", color: "#3B82F6" },
  { key: "indigo", label: "靛蓝", color: "#6366F1" },
  { key: "purple", label: "紫", color: "#8E7CF8" },
  { key: "pink", label: "粉", color: "#EC4899" },
  { key: "red", label: "红", color: "#EF4444" },
  { key: "orange", label: "橙", color: "#F97316" },
  { key: "amber", label: "琥珀", color: "#D99A0B" },
  { key: "green", label: "绿", color: "#16A34A" },
  { key: "teal", label: "青绿", color: "#0D9488" },
  { key: "cyan", label: "青", color: "#0891B2" },
  { key: "slate", label: "灰", color: "#64748B" },
];
export const DEFAULT_COLOR = "blue";

/** 拆开 icon 字段：图标名和颜色名。 */
export function parseIcon(icon?: string): { name: string; color: string } {
  const [name = "", color = ""] = (icon ?? "").split("/");
  return { name, color };
}

/** 合成 icon 字段。 */
export function joinIcon(name: string, color: string): string {
  if (!name) return "";
  return ICONS[name] && color && color !== DEFAULT_COLOR ? name + "/" + color : name;
}
