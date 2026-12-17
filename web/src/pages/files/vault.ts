import { useEffect } from "react";
import { api, type ApiError } from "../../api";

/** 列目录时服务器给的加密库锁定信息。 */
export interface VaultInfo { path: string; lock_after: number }

/**
 * 在设了空闲自动锁定的加密库里时，盯着页面上的操作：
 * 有点击、按键、滚动、移动鼠标，或者正在播放音视频，就算人还在，并定期告诉服务器；
 * 超过设定时间没有任何操作就锁上（通知服务器并调用 onLocked，页面收起内容、显示解锁框）。
 * 电脑睡眠后回来，第一下操作就会发现已经超时，直接锁上。
 */
export function useVaultIdle(vault: VaultInfo | null | undefined, onLocked: () => void) {
  const vp = vault?.path;
  const after = (vault?.lock_after ?? 0) * 1000;
  useEffect(() => {
    if (!vp || after <= 0) return;
    let last = Date.now();
    let pinged = Date.now();
    let done = false;
    const pingEvery = Math.min(60_000, after / 3);
    const lock = () => {
      if (done) return;
      done = true;
      api.vaultLock(vp).catch(() => {});
      onLocked();
    };
    const playing = () => Array.from(document.querySelectorAll<HTMLMediaElement>("video, audio")).some((m) => !m.paused && !m.ended);
    const act = () => {
      if (done) return;
      const now = Date.now();
      if (now - last > after) { lock(); return; }
      last = now;
      if (now - pinged > pingEvery) {
        pinged = now;
        api.vaultTouch(vp).catch((e) => { if ((e as ApiError).code === "vault_locked") { done = true; onLocked(); } });
      }
    };
    const tick = () => {
      if (done) return;
      if (playing()) act();
      else if (Date.now() - last >= after) lock();
    };
    const id = window.setInterval(tick, 5000);
    const evs = ["pointerdown", "pointermove", "keydown", "wheel", "touchstart", "scroll"] as const;
    evs.forEach((e) => window.addEventListener(e, act, { passive: true, capture: true }));
    document.addEventListener("visibilitychange", tick);
    return () => {
      window.clearInterval(id);
      evs.forEach((e) => window.removeEventListener(e, act, { capture: true }));
      document.removeEventListener("visibilitychange", tick);
    };
  }, [vp, after, onLocked]);
}
