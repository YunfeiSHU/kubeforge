import { useState } from 'react';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { Check, Copy, FileCode2 } from 'lucide-react';

interface Props {
  content: string;
  onLoadYAML?: (yaml: string) => void;
}

export function MarkdownView({ content, onLoadYAML }: Props) {
  return (
    <div className="space-y-2 text-xs leading-relaxed text-slate-200 [&_h1]:text-sm [&_h1]:font-bold [&_h2]:text-xs [&_h2]:font-bold [&_h3]:text-xs [&_h3]:font-semibold [&_h3]:text-sky-300 [&_ol]:list-decimal [&_ol]:pl-5 [&_p]:leading-relaxed [&_strong]:font-semibold [&_strong]:text-slate-100 [&_table]:w-full [&_table]:border-collapse [&_td]:border [&_td]:border-slate-800 [&_td]:px-2 [&_td]:py-1 [&_th]:border [&_th]:border-slate-800 [&_th]:bg-slate-900 [&_th]:px-2 [&_th]:py-1 [&_th]:text-left [&_ul]:list-disc [&_ul]:pl-5">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        components={{
          code({ className, children, ...props }) {
            const match = /language-(\w+)/.exec(className || '');
            const text = String(children).replace(/\n$/, '');
            const isBlock = Boolean(match) || text.includes('\n');
            if (!isBlock) {
              return (
                <code
                  className="rounded bg-slate-800/90 px-1 py-0.5 font-mono text-[11px] text-sky-300"
                  {...props}
                >
                  {children}
                </code>
              );
            }
            const lang = match?.[1] ?? 'text';
            return <CodeBlock lang={lang} code={text} onLoadYAML={onLoadYAML} />;
          },
        }}
      >
        {content}
      </ReactMarkdown>
    </div>
  );
}

function CodeBlock({
  lang,
  code,
  onLoadYAML,
}: {
  lang: string;
  code: string;
  onLoadYAML?: (yaml: string) => void;
}) {
  const [copied, setCopied] = useState(false);
  const isYAML = lang === 'yaml' || lang === 'yml';

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // ignore clipboard errors
    }
  };

  return (
    <div className="my-2 overflow-hidden rounded-lg border border-slate-800 bg-slate-950">
      <div className="flex items-center justify-between border-b border-slate-800/90 bg-slate-900/70 px-2.5 py-1 font-mono text-[10px] text-slate-400">
        <span>{lang}</span>
        <div className="flex items-center gap-2">
          {isYAML && onLoadYAML && (
            <button
              type="button"
              onClick={() => onLoadYAML(code)}
              className="flex items-center gap-1 text-sky-400 hover:text-sky-300"
            >
              <FileCode2 className="h-3 w-3" />
              <span>载入校验器</span>
            </button>
          )}
          <button
            type="button"
            onClick={() => void handleCopy()}
            className="flex items-center gap-1 text-slate-400 hover:text-slate-200"
          >
            {copied ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
            <span>{copied ? '已复制' : '复制'}</span>
          </button>
        </div>
      </div>
      <pre className="max-h-72 overflow-auto p-2.5 font-mono text-[11px] leading-snug text-slate-300">
        <code>{code}</code>
      </pre>
    </div>
  );
}
