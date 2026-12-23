// 记着最近一次是用鼠标、手指还是用键盘操作的，勾选框和按钮据此决定显不显示焦点框（styles.css 里的 data-pointer）。
// 光靠 :focus-visible 不够：鼠标点过勾选框以后按一下 Shift 或截图键，浏览器就当成在用键盘，焦点框会冒出来。
// 默认不写标记，焦点框照常显示：读屏之类不经过鼠标和键盘的操作不受影响。
const nav = new Set(["Tab", "Enter", " ", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight", "Home", "End", "PageUp", "PageDown"]);
const root = document.documentElement;
addEventListener("pointerdown", () => root.setAttribute("data-pointer", ""), { capture: true, passive: true });
addEventListener("keydown", (e) => { if (nav.has(e.key)) root.removeAttribute("data-pointer"); }, { capture: true, passive: true });
