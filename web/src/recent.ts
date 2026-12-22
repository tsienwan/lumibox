// 最近：本人关掉时不发请求；打开一个文件停留一会儿才记，翻图片时一张张划过去的不记。
import { api } from "./api";

/** 停留多久才算打开过。 */
export const openedAfter = 2000;

let on = false;
export function setRecentOn(v: boolean) { on = v; }

export function noteOpened(path: string) {
  if (on) api.noteOpened(path).catch(() => { /* 没记上不打扰人 */ });
}
