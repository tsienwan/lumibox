import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";
import "@fontsource-variable/inter";
import "@fontsource-variable/geist-mono";
import "@fontsource-variable/noto-sans-sc";
import "./styles.css";
import "./personal.css";
import "./focus";
import { App } from "./App";
import { initTheme } from "./theme";
import { initTips } from "./tips";
import { initI18n } from "./i18n";

initTheme();
initTips();

// 先把当前语言的词典下载好再渲染（中文不用下载）。
initI18n().then(() => {
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <BrowserRouter>
        <App />
      </BrowserRouter>
    </StrictMode>,
  );
});
