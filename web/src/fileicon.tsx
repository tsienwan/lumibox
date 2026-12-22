import { BookOpen, File, FileArchive, FileAudio, FileCode, FileImage, FileText, FileVideo, Folder, HardDrive } from "lucide-react";
import type { Item } from "./api";
import { t } from "./i18n";
import { StorageIcon } from "./components/StorageIcon";

const groups: Record<string, string[]> = {
  image: ["jpg", "jpeg", "png", "gif", "webp", "bmp", "svg", "heic", "heif", "avif", "tif", "tiff", "ico"],
  video: ["mp4", "mkv", "mov", "avi", "webm", "flv", "m4v", "ts", "m2ts", "wmv", "m3u8", "rmvb"],
  audio: ["mp3", "flac", "wav", "aac", "m4a", "ogg", "opus", "ape", "wma"],
  doc: ["pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx", "txt", "md", "rtf", "odt", "csv"],
  book: ["epub", "cbz", "cbr", "cb7", "cbt", "mobi", "azw3"],
  code: ["js", "ts", "tsx", "jsx", "go", "py", "rs", "java", "c", "cpp", "h", "cs", "rb", "php", "sh", "json", "yaml", "yml", "toml", "xml", "html", "css", "sql", "lua", "kt", "swift"],
  archive: ["zip", "rar", "7z", "tar", "gz", "bz2", "xz", "zst", "iso", "tgz"],
};

export function kindOf(it: Item): string {
  if (it.mount) return "mount";
  if (it.is_dir) return "dir";
  const ext = it.name.includes(".") ? it.name.split(".").pop()!.toLowerCase() : "";
  for (const [k, list] of Object.entries(groups)) if (list.includes(ext)) return k;
  return "file";
}

/** 列表“类型”列的文字：大类，文件再带上扩展名，如“视频 · MP4”。 */
export function kindLabel(it: Item): string {
  const k = kindOf(it);
  const names: Record<string, string> = {
    mount: t("存储"), dir: t("文件夹"), image: t("图片"), video: t("视频"), audio: t("音频"), doc: t("文档"), code: t("代码"), archive: t("压缩包"), book: t("书"), file: t("文件"),
  };
  const label = names[k] ?? names.file;
  if (it.is_dir) return label;
  const ext = it.name.includes(".") ? it.name.split(".").pop()!.toUpperCase() : "";
  return ext && ext.length <= 8 ? label + " · " + ext : label;
}

const icons: Record<string, typeof File> = {
  mount: HardDrive, dir: Folder, image: FileImage, video: FileVideo, audio: FileAudio, doc: FileText, code: FileCode, archive: FileArchive, book: BookOpen, file: File,
};

export function FileIcon({ item, size }: { item: Item; size?: number }) {
  const k = kindOf(item);
  // 挂载点显示存储类型的图标（官方品牌图形或自己设计的）。
  if (item.mount && item.driver) return <StorageIcon slug={item.driver} icon={item.icon} size={size} />;
  const Icon = icons[k] ?? File;
  return <span className={"ficon " + k} aria-hidden="true"><Icon /></span>;
}
