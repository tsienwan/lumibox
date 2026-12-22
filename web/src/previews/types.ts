// 在线预览插件的契约：文件页把这些属性交给预览器，预览器只通过它们访问文件。
import type { ComponentType } from "react";
import type { Item, PhotoInfo, VideoQuality } from "../api";

export interface PreviewProps {
  /** 用户看到的完整路径，如 /本地/视频/a.mp4 */
  path: string;
  /** 文件本身 */
  item: Item;
  /** 在线打开地址（同源，GET 支持 Range；文本类可以 fetch） */
  url: string;
  /** 强制下载的地址 */
  downloadURL: string;
  /** 同目录的全部条目（用于字幕、歌词、封面、上一个/下一个） */
  siblings: Item[];
  /** 所在目录 */
  dir: string;
  /** 同目录另一个文件的在线地址 */
  urlOf: (name: string) => string;
  /** 同目录另一个文件的缩略图地址（只有文件页提供；没有时用原图） */
  thumbOf?: (name: string) => string | undefined;
  /** 能否保存（文本编辑） */
  canWrite: boolean;
  /** 覆盖保存当前文件 */
  save?: (content: Blob) => Promise<void>;
  /** 看到哪里了（服务端保存）：视频、音频是秒，分页的文档是页码；total 是总长。看完了记 0。 */
  progress: { get(path: string): Promise<number | null>; set(path: string, pos: number, total?: number): void };
  /** 网盘转码好的其他清晰度（只有文件页提供；分享页、压缩包里的文件没有） */
  qualities?: () => Promise<VideoQuality[]>;
  /** 文件页里的文件：不是压缩包里、分享里的，能用要登录才有的接口 */
  inFiles?: boolean;
  /** siblings 已经按要看的顺序排好了（照片视图），不要再按名字排 */
  ordered?: boolean;
  /** 读拍摄信息（压缩包里的文件没有） */
  photo?: () => Promise<PhotoInfo>;
  /** 切到同目录另一个文件（上一集/下一集、图集切换） */
  open: (name: string) => void;
}

export interface Previewer {
  key: string;
  label: string;
  match: (item: Item) => boolean;
  /** 越大越靠前 */
  priority: number;
  /** 只靠在线地址就能工作，压缩包里的文件也能用 */
  inArchive?: boolean;
  load: () => Promise<{ default: ComponentType<PreviewProps> }>;
}
