// Markdown：react-markdown + remark-gfm。不渲染原始 HTML（没有 rehype-raw），代码块高亮，相对路径的图片和链接改写成本站地址。
import { useEffect, useState, type ReactNode } from "react";
import ReactMarkdown, { defaultUrlTransform, type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { downloadURL as pathURL } from "../api";
import { Failed, Loading } from "./common";
import { highlight, langOfFence } from "./highlight";
import type { PreviewProps } from "./types";
import { decodeText, fetchBytes, joinPath } from "./util";

const external = /^[a-z][a-z0-9+.-]*:/i;

export default function Markdown({ item, url, downloadURL, dir, urlOf }: PreviewProps) {
  const [text, setText] = useState<string | null>(null);
  const [err, setErr] = useState<unknown>(null);

  useEffect(() => {
    const ac = new AbortController();
    setText(null); setErr(null);
    fetchBytes(url, ac.signal).then((b) => setText(decodeText(b).text), (e) => { if (!ac.signal.aborted) setErr(e); });
    return () => ac.abort();
  }, [url]);

  if (err) return <Failed error={err} downloadURL={downloadURL} name={item.name} />;
  if (text === null) return <Loading />;

  // 相对地址：在同目录里的用 urlOf，越出目录的按完整路径生成下载地址。
  const resolve = (src: string): string => {
    if (!src || src.startsWith("#") || src.startsWith("//") || external.test(src)) return src;
    const clean = decodeSafe(src.split(/[?#]/)[0]);
    const full = src.startsWith("/") ? clean : joinPath(dir, clean);
    if (!full) return "";
    const base = dir.replace(/\/+$/, "") + "/";
    return full.startsWith(base) ? urlOf(full.slice(base.length)) : pathURL(full);
  };

  const components: Components = {
    img: ({ src, alt, title }) => <img src={typeof src === "string" ? resolve(src) : undefined} alt={alt ?? ""} title={title} loading="lazy" />,
    a: ({ href, children, title }) => {
      const h = typeof href === "string" ? href : "";
      if (h.startsWith("#")) return <a href={h} title={title}>{children}</a>;
      const to = resolve(h);
      if (!to) return <a title={title}>{children}</a>;
      return <a href={to} title={title} target="_blank" rel="noopener noreferrer">{children}</a>;
    },
    code: ({ className, children }) => {
      const lang = /language-([\w+#-]+)/.exec(className ?? "")?.[1];
      const code = String(children ?? "");
      if (!lang && !code.includes("\n")) return <code>{children}</code>;
      return <Fenced code={code.replace(/\n$/, "")} lang={lang ? langOfFence(lang) : null} />;
    },
    pre: ({ children }) => <>{children}</>,
  };

  return (
    <div className="pv-scroll">
      <article className="pv-md">
        <ReactMarkdown remarkPlugins={[remarkGfm]} skipHtml urlTransform={defaultUrlTransform} components={components}>{text}</ReactMarkdown>
      </article>
    </div>
  );
}

function decodeSafe(s: string): string {
  try { return decodeURIComponent(s); } catch { return s; }
}

function Fenced({ code, lang }: { code: string; lang: string | null }) {
  const [out, setOut] = useState<ReactNode | null>(null);
  useEffect(() => {
    let live = true;
    highlight(code, lang).then((r) => { if (live) setOut(r); });
    return () => { live = false; };
  }, [code, lang]);
  return <pre className="hljs"><code>{out ?? code}</code></pre>;
}
