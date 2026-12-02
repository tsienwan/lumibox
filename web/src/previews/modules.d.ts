// 没有自带类型声明的依赖。

declare module "highlight.js/lib/languages/*" {
  import type { LanguageFn } from "highlight.js";
  const lang: LanguageFn;
  export default lang;
}

// libheif-js 的 wasm 版本（emscripten 生成的工厂函数）。只声明这里用到的部分。
declare module "libheif-js/libheif-wasm/libheif.js" {
  export interface HeifImage {
    get_width(): number;
    get_height(): number;
    display(target: ImageData, done: (result: ImageData | null) => void): void;
    free(): void;
  }
  export interface HeifDecoder {
    decode(data: Uint8Array): HeifImage[];
  }
  export interface LibHeif {
    HeifDecoder: new () => HeifDecoder;
  }
  const factory: (opts: { wasmBinary?: ArrayBuffer | Uint8Array; onRuntimeInitialized?: () => void; locateFile?: (p: string) => string }) => LibHeif;
  export default factory;
}
