// 视频画面上的点击手势：单击照旧交回播放器（显示或隐藏控件；桌面上是暂停或继续），
// 双击左边三分之一后退、右边三分之一快进、中间暂停或继续。
// 快进或后退之后很快再点同一侧，每点一下再加一步（+20、+30 秒……），不用每次都双击。
// 单击要等一下确认不是双击才执行，所以双击时不会先触发一次单击。

export type Zone = "back" | "fwd" | "mid";

export type TapAction =
  | { kind: "single" }
  | { kind: "toggle" }
  | { kind: "seek"; delta: number; total: number; zone: "back" | "fwd" };

/** 两次点击间隔不超过它算双击（毫秒）。 */
export const dblWindow = 300;
/** 快进或后退之后这么久之内再点同一侧，继续累加（毫秒）。 */
export const runWindow = 700;
/** 每一步快进或后退的秒数。 */
export const seekStep = 10;

/** 按点击位置在画面宽度里的位置分区。 */
export function zoneOf(x: number, width: number): Zone {
  if (!(width > 0)) return "mid";
  const f = x / width;
  return f < 1 / 3 ? "back" : f > 2 / 3 ? "fwd" : "mid";
}

export class Taps<E> {
  private pending: { timer: ReturnType<typeof setTimeout>; ev: E } | null = null;
  private run: { zone: "back" | "fwd"; total: number; at: number } | null = null;

  constructor(private act: (a: TapAction, ev: E) => void, private now: () => number = () => performance.now()) {}

  tap(zone: Zone, ev: E) {
    const t = this.now();
    // 正在连续快进或后退：同一侧的每一下都算一步。
    if (this.run && zone !== "mid" && zone === this.run.zone && t - this.run.at <= runWindow) {
      this.cancel();
      this.seek(zone, t, ev);
      return;
    }
    this.run = null;
    if (this.pending) {
      this.cancel();
      if (zone === "mid") this.act({ kind: "toggle" }, ev);
      else this.seek(zone, t, ev);
      return;
    }
    this.pending = { ev, timer: setTimeout(() => { this.pending = null; this.act({ kind: "single" }, ev); }, dblWindow) };
  }

  private seek(zone: "back" | "fwd", t: number, ev: E) {
    const total = (this.run?.total ?? 0) + seekStep;
    this.run = { zone, total, at: t };
    this.act({ kind: "seek", delta: zone === "back" ? -seekStep : seekStep, total, zone }, ev);
  }

  private cancel() {
    if (this.pending) clearTimeout(this.pending.timer);
    this.pending = null;
  }

  dispose() {
    this.cancel();
    this.run = null;
  }
}
