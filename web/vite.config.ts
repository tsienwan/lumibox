import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import { precompress } from "./scripts/precompress.mjs";

// 构建产物嵌入 Go 二进制。开发时把接口、下载和主题样式代理到本地后端（用 lumibox -dev 启动）。
export default defineConfig({
  plugins: [react(), precompress()],
  // 每次构建先清空 dist（旧的带哈希文件不清掉会一起嵌进程序）；dist/.gitkeep 从 public 复制回来，没构建时 go:embed 也有文件可嵌。
  build: { outDir: "dist", emptyOutDir: true, sourcemap: false, assetsInlineLimit: 0 },
  server: {
    port: 5173,
    proxy: {
      "/api": { target: "http://127.0.0.1:8650", changeOrigin: false },
      "/d/": { target: "http://127.0.0.1:8650", changeOrigin: false },
      "/theme.css": { target: "http://127.0.0.1:8650", changeOrigin: false },
      "/p/": { target: "http://127.0.0.1:8650", changeOrigin: false },
      "/ad/": { target: "http://127.0.0.1:8650", changeOrigin: false },
      "/sd/": { target: "http://127.0.0.1:8650", changeOrigin: false },
      "/dav": { target: "http://127.0.0.1:8650", changeOrigin: false },
    },
  },
});
