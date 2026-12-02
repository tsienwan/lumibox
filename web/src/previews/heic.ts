// HEIC/HEIF：用 libheif-js 的 wasm 版本在浏览器里解码。wasm 文件随包自托管（Vite 的 ?url），不走 CDN。
import wasmURL from "libheif-js/libheif-wasm/libheif.wasm?url";
import type { LibHeif } from "libheif-js/libheif-wasm/libheif.js";
import { t } from "../i18n";

let lib: Promise<LibHeif> | null = null;

function load(): Promise<LibHeif> {
  lib ??= (async () => {
    const [{ default: factory }, wasm] = await Promise.all([
      import("libheif-js/libheif-wasm/libheif.js"),
      fetch(wasmURL).then((r) => {
        if (!r.ok) throw new Error(`HTTP ${r.status}`);
        return r.arrayBuffer();
      }),
    ]);
    return new Promise<LibHeif>((resolve) => {
      const m = factory({ wasmBinary: wasm, onRuntimeInitialized: () => resolve(m) });
    });
  })();
  lib.catch(() => { lib = null; });
  return lib;
}

/** 把 HEIC 文件解码成 PNG 的 Blob（取第一张图）。 */
export async function decodeHeic(data: ArrayBuffer): Promise<Blob> {
  const heif = await load();
  const images = new heif.HeifDecoder().decode(new Uint8Array(data));
  if (!images.length) throw new Error(t("无法解码这张 HEIC 图片"));
  const img = images[0];
  const w = img.get_width(), h = img.get_height();
  const canvas = document.createElement("canvas");
  canvas.width = w;
  canvas.height = h;
  const ctx = canvas.getContext("2d");
  if (!ctx) throw new Error(t("浏览器不支持画布"));
  const target = ctx.createImageData(w, h);
  const out = await new Promise<ImageData | null>((resolve) => img.display(target, resolve));
  for (const x of images) x.free();
  if (!out) throw new Error(t("无法解码这张 HEIC 图片"));
  ctx.putImageData(out, 0, 0);
  return new Promise<Blob>((resolve, reject) => canvas.toBlob((b) => (b ? resolve(b) : reject(new Error(t("浏览器不支持画布")))), "image/png"));
}
