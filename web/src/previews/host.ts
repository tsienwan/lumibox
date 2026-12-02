// 预览浮层和预览器之间的小约定：预览器可以声明“有没保存的改动”和“方向键归我用”。
import { createContext, useContext, useEffect } from "react";

export interface PreviewHost {
  /** 有没保存的改动时登记一个检查函数；离开（关闭、切换文件或预览器）前会先问它。传 null 取消。 */
  setDirty(check: (() => boolean) | null): void;
  /** 为 true 时浮层不再用左右方向键切换文件（例如播放器用方向键快进）。 */
  setOwnArrows(own: boolean): void;
}

export const HostContext = createContext<PreviewHost>({ setDirty() {}, setOwnArrows() {} });

export function useHost(): PreviewHost {
  return useContext(HostContext);
}

/** 预览器挂载期间让方向键归自己。 */
export function useOwnArrows(own = true) {
  const host = useHost();
  useEffect(() => {
    host.setOwnArrows(own);
    return () => host.setOwnArrows(false);
  }, [host, own]);
}
