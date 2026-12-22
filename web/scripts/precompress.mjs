// 构建时把文本类的文件预先压缩好：每个文件旁边放一份 .br（Brotli 最高档）和一份 .gz。
// 程序运行时按浏览器支持的方式直接发压缩好的那一份（internal/gateway/static_pre.go），不用现压，Brotli 也比 gzip 小两成左右。
// 做成 Vite 插件而不是单独的一步：只要重新构建就一定会重新压缩，不会留下和原文件对不上的旧压缩文件。
import { existsSync } from "node:fs";
import { readdir, readFile, rm, writeFile } from "node:fs/promises";
import { extname, join } from "node:path";
import { promisify } from "node:util";
import zlib from "node:zlib";

const brotli = promisify(zlib.brotliCompress);
const gzip = promisify(zlib.gzip);

// woff2 字体和图片本身已经压缩过，不处理；wasm（HEIC 解码）和 ttf（PDF 的替代字体）压得动。这份清单要和 Go 那边认识的类型一致。
const TYPES = new Set([".js", ".mjs", ".css", ".html", ".svg", ".json", ".txt", ".wasm", ".ttf"]);

export function precompress() {
  let publicDir = "";
  return {
    name: "precompress",
    apply: "build",
    configResolved(config) {
      publicDir = config.publicDir;
    },
    // 这时构建产物和 public 里的文件都已经写进输出目录。只处理这次构建写出的文件，不管目录里以前留下的。
    async writeBundle({ dir }, bundle) {
      const names = Object.keys(bundle);
      if (publicDir && existsSync(publicDir)) {
        for (const e of await readdir(publicDir, { recursive: true, withFileTypes: true })) {
          if (e.isFile()) names.push(join(e.parentPath, e.name).slice(publicDir.length + 1));
        }
      }
      let count = 0, before = 0, br = 0, gz = 0;
      await Promise.all(names.filter((n) => TYPES.has(extname(n).toLowerCase())).map(async (n) => {
        const file = join(dir, n);
        const raw = await readFile(file);
        const [b, g] = await Promise.all([
          brotli(raw, { params: { [zlib.constants.BROTLI_PARAM_QUALITY]: 11, [zlib.constants.BROTLI_PARAM_SIZE_HINT]: raw.length } }),
          gzip(raw, { level: 9 }),
        ]);
        // 压完没变小的（很小的文件）不留，原样发送。
        await Promise.all([[".br", b], [".gz", g]].map(([ext, z]) =>
          z.length < raw.length ? writeFile(file + ext, z) : rm(file + ext, { force: true })));
        count++;
        before += raw.length;
        br += Math.min(b.length, raw.length);
        gz += Math.min(g.length, raw.length);
      }));
      const kb = (x) => Math.round(x / 1024) + " KB";
      console.log(`预压缩 ${count} 个文件：${kb(before)} → Brotli ${kb(br)}，gzip ${kb(gz)}`);
    },
  };
}
