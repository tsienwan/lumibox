// 文本编辑器：CodeMirror 6，语言包按扩展名动态加载。Ctrl+S（⌘S）保存。
import { useEffect, useRef, useState } from "react";
import { Save } from "lucide-react";
import { Compartment, EditorState, type Extension } from "@codemirror/state";
import {
  EditorView, crosshairCursor, drawSelection, dropCursor, highlightActiveLine, highlightActiveLineGutter,
  highlightSpecialChars, keymap, lineNumbers, rectangularSelection,
} from "@codemirror/view";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { bracketMatching, foldGutter, foldKeymap, HighlightStyle, indentOnInput, syntaxHighlighting } from "@codemirror/language";
import { highlightSelectionMatches, searchKeymap } from "@codemirror/search";
import { tags } from "@lezer/highlight";
import { useT } from "../i18n";
import { extOf } from "./util";

const langs: Record<string, () => Promise<Extension>> = {
  js: () => import("@codemirror/lang-javascript").then((m) => m.javascript()),
  mjs: () => import("@codemirror/lang-javascript").then((m) => m.javascript()),
  cjs: () => import("@codemirror/lang-javascript").then((m) => m.javascript()),
  jsx: () => import("@codemirror/lang-javascript").then((m) => m.javascript({ jsx: true })),
  ts: () => import("@codemirror/lang-javascript").then((m) => m.javascript({ typescript: true })),
  mts: () => import("@codemirror/lang-javascript").then((m) => m.javascript({ typescript: true })),
  tsx: () => import("@codemirror/lang-javascript").then((m) => m.javascript({ jsx: true, typescript: true })),
  json: () => import("@codemirror/lang-json").then((m) => m.json()),
  py: () => import("@codemirror/lang-python").then((m) => m.python()),
  md: () => import("@codemirror/lang-markdown").then((m) => m.markdown()),
  markdown: () => import("@codemirror/lang-markdown").then((m) => m.markdown()),
  html: () => import("@codemirror/lang-html").then((m) => m.html()),
  htm: () => import("@codemirror/lang-html").then((m) => m.html()),
  vue: () => import("@codemirror/lang-html").then((m) => m.html()),
  css: () => import("@codemirror/lang-css").then((m) => m.css()),
  scss: () => import("@codemirror/lang-css").then((m) => m.css()),
  less: () => import("@codemirror/lang-css").then((m) => m.css()),
  go: () => import("@codemirror/lang-go").then((m) => m.go()),
  rs: () => import("@codemirror/lang-rust").then((m) => m.rust()),
  c: () => import("@codemirror/lang-cpp").then((m) => m.cpp()),
  h: () => import("@codemirror/lang-cpp").then((m) => m.cpp()),
  cc: () => import("@codemirror/lang-cpp").then((m) => m.cpp()),
  cpp: () => import("@codemirror/lang-cpp").then((m) => m.cpp()),
  cxx: () => import("@codemirror/lang-cpp").then((m) => m.cpp()),
  hpp: () => import("@codemirror/lang-cpp").then((m) => m.cpp()),
  java: () => import("@codemirror/lang-java").then((m) => m.java()),
  sql: () => import("@codemirror/lang-sql").then((m) => m.sql()),
  xml: () => import("@codemirror/lang-xml").then((m) => m.xml()),
  svg: () => import("@codemirror/lang-xml").then((m) => m.xml()),
  yaml: () => import("@codemirror/lang-yaml").then((m) => m.yaml()),
  yml: () => import("@codemirror/lang-yaml").then((m) => m.yaml()),
  php: () => import("@codemirror/lang-php").then((m) => m.php()),
};

// 颜色全部取自设计变量，深浅主题自动跟随。
const theme = EditorView.theme({
  "&": { height: "100%", color: "var(--text)", backgroundColor: "transparent", fontSize: "13px" },
  ".cm-scroller": { fontFamily: "var(--mono)", lineHeight: "1.6" },
  ".cm-content": { caretColor: "var(--accent)" },
  ".cm-cursor, .cm-dropCursor": { borderLeftColor: "var(--accent)" },
  "&.cm-focused": { outline: "none" },
  "&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection": {
    backgroundColor: "color-mix(in srgb, var(--primary) 30%, transparent)",
  },
  ".cm-gutters": { backgroundColor: "transparent", color: "var(--text-3)", border: "none", borderRight: "1px solid var(--border)" },
  ".cm-activeLine": { backgroundColor: "var(--hover)" },
  ".cm-activeLineGutter": { backgroundColor: "var(--hover)", color: "var(--text-2)" },
  ".cm-matchingBracket, .cm-nonmatchingBracket": { backgroundColor: "var(--accent-soft)", outline: "1px solid color-mix(in srgb, var(--accent) 40%, transparent)" },
  ".cm-searchMatch": { backgroundColor: "var(--warn-soft)" },
  ".cm-selectionMatch": { backgroundColor: "var(--accent-soft)" },
  ".cm-panels": { backgroundColor: "var(--glass-strong)", color: "var(--text)" },
  ".cm-panels.cm-panels-bottom": { borderTop: "1px solid var(--border)" },
  ".cm-textfield": { backgroundColor: "var(--field)", border: "1px solid var(--border-strong)", borderRadius: "6px", color: "var(--text)" },
  ".cm-button": { backgroundImage: "none", backgroundColor: "var(--field)", border: "1px solid var(--border-strong)", borderRadius: "6px", color: "var(--text)" },
  ".cm-tooltip": { backgroundColor: "var(--popover)", border: "1px solid var(--glass-edge)", color: "var(--text)" },
  ".cm-foldPlaceholder": { backgroundColor: "var(--hover)", border: "none", color: "var(--text-2)" },
});

const style = HighlightStyle.define([
  { tag: [tags.keyword, tags.modifier, tags.operatorKeyword, tags.controlKeyword], color: "var(--orb-1)" },
  { tag: [tags.string, tags.special(tags.string), tags.regexp, tags.character], color: "var(--ok)" },
  { tag: [tags.number, tags.bool, tags.null, tags.atom], color: "var(--warn)" },
  { tag: [tags.comment, tags.lineComment, tags.blockComment, tags.docComment], color: "var(--text-3)", fontStyle: "italic" },
  { tag: [tags.function(tags.variableName), tags.function(tags.propertyName), tags.definition(tags.function(tags.variableName))], color: "var(--accent)" },
  { tag: [tags.typeName, tags.className, tags.namespace, tags.tagName], color: "var(--orb-2)" },
  { tag: [tags.propertyName, tags.attributeName], color: "var(--text-2)" },
  { tag: [tags.heading], color: "var(--accent)", fontWeight: "700" },
  { tag: [tags.link, tags.url], color: "var(--accent)", textDecoration: "underline" },
  { tag: [tags.emphasis], fontStyle: "italic" },
  { tag: [tags.strong], fontWeight: "700" },
  { tag: [tags.invalid], color: "var(--crit)" },
  { tag: [tags.meta, tags.processingInstruction], color: "var(--text-3)" },
]);

export default function Editor({ text, name, onSave, onDirty }: {
  text: string; name: string; onSave: (text: string) => Promise<void>; onDirty: (dirty: boolean) => void;
}) {
  const t = useT();
  const box = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const saved = useRef(text);
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const cb = useRef({ onSave, onDirty });
  cb.current = { onSave, onDirty };

  const doSave = async () => {
    const v = view.current;
    if (!v || busyRef.current) return;
    const content = v.state.doc.toString();
    busyRef.current = true; setBusy(true);
    try {
      await cb.current.onSave(content);
      saved.current = content;
      cb.current.onDirty(v.state.doc.toString() !== content);
    } catch { /* 错误已经提示过 */ } finally {
      busyRef.current = false; setBusy(false);
    }
  };
  const saveRef = useRef(doSave);
  saveRef.current = doSave;

  useEffect(() => {
    let live = true;
    const language = new Compartment();
    const exts: Extension[] = [
      lineNumbers(), highlightActiveLineGutter(), foldGutter(), highlightSpecialChars(), history(), drawSelection(), dropCursor(),
      EditorState.allowMultipleSelections.of(true), indentOnInput(), syntaxHighlighting(style), bracketMatching(),
      rectangularSelection(), crosshairCursor(), highlightActiveLine(), highlightSelectionMatches(), theme, language.of([]),
      keymap.of([
        { key: "Mod-s", preventDefault: true, run: () => { void saveRef.current(); return true; } },
        ...defaultKeymap, ...historyKeymap, ...foldKeymap, ...searchKeymap, indentWithTab,
      ]),
      EditorView.updateListener.of((u) => { if (u.docChanged) cb.current.onDirty(u.state.doc.toString() !== saved.current); }),
    ];
    const v = new EditorView({ state: EditorState.create({ doc: text, extensions: exts }), parent: box.current! });
    view.current = v;
    v.focus();
    const load = langs[extOf(name)];
    if (load) load().then((ext) => { if (live) v.dispatch({ effects: language.reconfigure(ext) }); }).catch(() => { /* 没有语言包也能编辑 */ });
    return () => { live = false; v.destroy(); view.current = null; };
    // 只在挂载时建一次编辑器；换文件时上层会重新挂载。
  }, []);

  return (
    <div className="pv-editor">
      <div className="pv-editor-box" ref={box} />
      <div className="pv-editor-foot">
        <span className="muted">{t("Ctrl+S 保存")}</span>
        <button className="btn sm primary" onClick={() => void doSave()} disabled={busy}><Save />{busy ? t("正在保存…") : t("保存")}</button>
      </div>
    </div>
  );
}
