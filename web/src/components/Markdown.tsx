// 目录的 readme / header、分享页的说明：react-markdown + GFM，不渲染原始 HTML，链接只允许安全的协议。
import ReactMarkdown, { defaultUrlTransform, type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

const components: Components = {
  a: ({ href, children, title }) => {
    const h = typeof href === "string" ? href : "";
    if (h.startsWith("#")) return <a href={h} title={title}>{children}</a>;
    return <a href={h} title={title} target="_blank" rel="noopener noreferrer">{children}</a>;
  },
  img: ({ src, alt, title }) => <img src={typeof src === "string" ? src : undefined} alt={alt ?? ""} title={title} loading="lazy" referrerPolicy="no-referrer" />,
};

export default function Markdown({ text }: { text: string }) {
  return (
    <div className="md">
      <ReactMarkdown remarkPlugins={[remarkGfm]} skipHtml urlTransform={defaultUrlTransform} components={components}>{text}</ReactMarkdown>
    </div>
  );
}
