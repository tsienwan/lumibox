import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import { precompress } from "./scripts/precompress.mjs";

// 构建产物嵌入 Go 二进制。开发时把接口、下载和主题样式代理到本地后端（用 lumibox -dev 启动）。
// 端口可以用环境变量错开（同时开几个工作副本时用）。
const api = `http://127.0.0.1:${process.env.LUMIBOX_DEV_API_PORT || 8650}`;

export default defineConfig({
  plugins: [react(), precompress()],
  // 每次构建先清空 dist（旧的带哈希文件不清掉会一起嵌进程序）；dist/.gitkeep 从 public 复制回来，没构建时 go:embed 也有文件可嵌。
  build: { outDir: "dist", emptyOutDir: true, sourcemap: false, assetsInlineLimit: 0 },
  server: {
    port: Number(process.env.LUMIBOX_DEV_WEB_PORT || 5173),
    strictPort: true,
    proxy: {
      "/api": { target: api, changeOrigin: false },
      "/d/": { target: api, changeOrigin: false },
      "/theme.css": { target: api, changeOrigin: false },
      "/manifest.webmanifest": { target: api, changeOrigin: false },
      "/p/": { target: api, changeOrigin: false },
      "/t/": { target: api, changeOrigin: false },
      "/ad/": { target: api, changeOrigin: false },
      "/vd/": { target: api, changeOrigin: false },
      "/sd/": { target: api, changeOrigin: false },
      "/dav": { target: api, changeOrigin: false },
    },
  },
});
