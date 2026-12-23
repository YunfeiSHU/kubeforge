import { useMemo } from 'react';
import { Activity, Coins, Cpu, Database, Timer, Wrench } from 'lucide-react';
import type { RunTrace, TraceNode, TraceSpan } from '../types';

interface Props {
  trace: RunTrace | null;
  loading?: boolean;
  error?: string;
}

interface FlatSpan {
  span: TraceSpan;
  depth: number;
}

function spansFromTree(nodes?: TraceNode[]): TraceSpan[] {
  if (!nodes || nodes.length === 0) return [];
  const out: TraceSpan[] = [];
  const visit = (node: TraceNode) => {
    if (!node?.span) return;
    out.push(node.span);
    for (const child of node.children ?? []) visit(child);
  };
  for (const node of nodes) visit(node);
  return out;
}

function flattenByParent(spans: TraceSpan[]): FlatSpan[] {
  if (spans.length === 0) return [];
  const byId = new Map<string, TraceSpan>();
  for (const span of spans) {
    if (span.span_id) byId.set(span.span_id, span);
  }

  const children = new Map<string, TraceSpan[]>();
  const roots: TraceSpan[] = [];
  const sorted = [...spans].sort((a, b) => {
    const ta = new Date(a.started_at).getTime();
    const tb = new Date(b.started_at).getTime();
    if (Number.isFinite(ta) && Number.isFinite(tb) && ta !== tb) return ta - tb;
    return (b.latency_ms ?? 0) - (a.latency_ms ?? 0);
  });

  for (const span of sorted) {
    const parentId = span.parent_span_id?.trim();
    if (parentId && parentId !== span.span_id && byId.has(parentId)) {
      const siblings = children.get(parentId) ?? [];
      siblings.push(span);
      children.set(parentId, siblings);
    } else {
      roots.push(span);
    }
  }

  const rows: FlatSpan[] = [];
  const visited = new Set<string>();
  const visit = (span: TraceSpan, depth: number) => {
    const key = span.span_id || `${span.name}-${span.started_at}-${depth}`;
    if (visited.has(key)) return;
    visited.add(key);
    rows.push({ span, depth });
    for (const child of children.get(span.span_id) ?? []) {
      visit(child, depth + 1);
    }
  };
  for (const root of roots) visit(root, 0);
  // Keep orphaned / cyclic spans visible rather than silently dropping telemetry.
  for (const span of sorted) {
    const key = span.span_id || `${span.name}-${span.started_at}-0`;
    if (!visited.has(key)) visit(span, 0);
  }
  return rows;
}

function kindTone(kind: string, status: string) {
  if (status === 'error') {
    return { dot: 'bg-rose-400', bar: 'bg-rose-500/80', badge: 'border-rose-500/40 bg-rose-500/15 text-rose-200' };
  }
  if (status === 'interrupted') {
    return { dot: 'bg-amber-400', bar: 'bg-amber-500/80', badge: 'border-amber-500/40 bg-amber-500/15 text-amber-200' };
  }
  switch (kind) {
    case 'run':
      return { dot: 'bg-sky-400', bar: 'bg-sky-500/80', badge: 'border-sky-500/40 bg-sky-500/15 text-sky-200' };
    case 'node':
      return { dot: 'bg-violet-400', bar: 'bg-violet-500/75', badge: 'border-violet-500/40 bg-violet-500/15 text-violet-200' };
    case 'llm':
      return { dot: 'bg-emerald-400', bar: 'bg-emerald-500/75', badge: 'border-emerald-500/40 bg-emerald-500/15 text-emerald-200' };
    case 'tool':
      return { dot: 'bg-amber-400', bar: 'bg-amber-500/75', badge: 'border-amber-500/40 bg-amber-500/15 text-amber-200' };
    default:
      return { dot: 'bg-slate-400', bar: 'bg-slate-500/75', badge: 'border-slate-600 bg-slate-800 text-slate-300' };
  }
}

function KindIcon({ kind }: { kind: string }) {
  if (kind === 'run') return <Activity className="h-3.5 w-3.5" />;
  if (kind === 'node') return <Cpu className="h-3.5 w-3.5" />;
  if (kind === 'tool') return <Wrench className="h-3.5 w-3.5" />;
  return <Activity className="h-3.5 w-3.5" />;
}

function spanDisplayName(span: TraceSpan): string {
  const raw = span.name || 'span';
  if (span.kind === 'run') {
    return raw === 'k8s_agent.run' ? raw : `k8s_agent.run · ${raw}`;
  }
  if (span.kind === 'node') {
    return raw.startsWith('k8s_agent.node.') ? raw : `k8s_agent.node.${raw}`;
  }
  if (span.kind === 'llm') {
    return raw.startsWith('gen_ai.chat') ? raw : `gen_ai.chat · ${raw}`;
  }
  if (span.kind === 'tool') {
    return raw.startsWith('gen_ai.execute_tool') ? raw : `gen_ai.execute_tool · ${raw}`;
  }
  return raw;
}

export function TraceWaterfall({ trace, loading, error }: Props) {
  const spans = useMemo(() => {
    if (!trace) return [];
    return trace.spans && trace.spans.length > 0 ? trace.spans : spansFromTree(trace.tree);
  }, [trace]);

  const rows = useMemo(() => flattenByParent(spans), [spans]);
  const maxLatency = useMemo(
    () => Math.max(1, ...rows.map(({ span }) => span.latency_ms ?? 0)),
    [rows]
  );

  const totalTokens = trace ? (trace.input_tokens ?? 0) + (trace.output_tokens ?? 0) : 0;
  const cachedTokens = trace?.cached_tokens ?? 0;
  const hitRatio =
    trace?.kv_cache_hit_ratio ??
    (trace && trace.input_tokens > 0 ? trace.cached_tokens / trace.input_tokens : 0);
  const hitPercent = `${(Math.max(0, hitRatio) * 100).toFixed(1)}%`;
  const estimatedCost = trace?.estimated_cost_usd ?? 0;

  return (
    <div className="space-y-3" data-testid="trace-waterfall">
      <div className="grid grid-cols-2 gap-2 xl:grid-cols-4" data-testid="trace-summary">
        <div className="rounded-lg border border-slate-800 bg-slate-900/65 px-3 py-2">
          <div className="flex items-center gap-1.5 text-[10px] text-slate-400">
            <Database className="h-3 w-3 text-sky-400" />
            <span>总 Token</span>
          </div>
          <div className="mt-1 font-mono text-base font-semibold text-slate-100">
            {totalTokens.toLocaleString()}
          </div>
          <div className="font-mono text-[10px] text-slate-500">
            in {trace?.input_tokens ?? 0} / out {trace?.output_tokens ?? 0}
          </div>
        </div>
        <div className="rounded-lg border border-slate-800 bg-slate-900/65 px-3 py-2">
          <div className="flex items-center gap-1.5 text-[10px] text-slate-400">
            <Cpu className="h-3 w-3 text-emerald-400" />
            <span>Cached Tokens</span>
          </div>
          <div className="mt-1 font-mono text-base font-semibold text-emerald-300">
            {cachedTokens.toLocaleString()}
          </div>
          <div className="font-mono text-[10px] text-slate-500">prompt cache reuse</div>
        </div>
        <div className="rounded-lg border border-slate-800 bg-slate-900/65 px-3 py-2">
          <div className="flex items-center gap-1.5 text-[10px] text-slate-400">
            <Timer className="h-3 w-3 text-violet-400" />
            <span>KV Cache 命中率</span>
          </div>
          <div className="mt-1 font-mono text-base font-semibold text-violet-300">{hitPercent}</div>
          <div className="font-mono text-[10px] text-slate-500">
            {trace?.total_latency_ms ?? 0} ms max span
          </div>
        </div>
        <div className="rounded-lg border border-slate-800 bg-slate-900/65 px-3 py-2">
          <div className="flex items-center gap-1.5 text-[10px] text-slate-400">
            <Coins className="h-3 w-3 text-amber-400" />
            <span>估算成本 (USD)</span>
          </div>
          <div className="mt-1 font-mono text-base font-semibold text-amber-300">
            ${estimatedCost.toFixed(4)}
          </div>
          <div className="font-mono text-[10px] text-slate-500">cost attribution</div>
        </div>
      </div>

      {error && (
        <div className="rounded-lg border border-rose-800/70 bg-rose-950/35 px-3 py-2 text-[11px] text-rose-200">
          Trace 加载失败：{error}
        </div>
      )}

      {loading && rows.length === 0 ? (
        <div className="rounded-lg border border-dashed border-slate-800 px-4 py-6 text-center text-[11px] text-slate-500">
          正在加载 OTel GenAI Span 树...
        </div>
      ) : rows.length === 0 ? (
        <div className="rounded-lg border border-dashed border-slate-800 px-4 py-6 text-center text-[11px] text-slate-500">
          暂无 Trace Span。选择一条排障 Run 后，这里会展示
          <code className="mx-1 text-sky-400">k8s_agent.run → k8s_agent.node.* → gen_ai.chat / gen_ai.execute_tool</code>
          的耗时瀑布。
        </div>
      ) : (
        <div className="overflow-hidden rounded-lg border border-slate-800 bg-slate-950/70">
          <div className="flex items-center justify-between border-b border-slate-800 bg-slate-900/50 px-3 py-1.5 text-[10px] text-slate-400">
            <span>Span 耗时树（按 ParentSpanID 缩进）</span>
            <span className="font-mono">{rows.length} spans</span>
          </div>
          <div className="max-h-[34vh] overflow-y-auto py-1">
            {rows.map(({ span, depth }, idx) => {
              const tone = kindTone(span.kind, span.status);
              const widthPct = Math.max(2, Math.min(100, ((span.latency_ms ?? 0) / maxLatency) * 100));
              const attrs = span.attrs_json?.trim();
              return (
                <div
                  key={`${span.span_id}-${idx}`}
                  data-testid="trace-span-row"
                  className="group flex items-center gap-2 px-2 py-1 text-[11px] hover:bg-slate-900/60"
                  style={{ paddingLeft: `${depth * 18 + 8}px` }}
                  title={attrs || span.name}
                >
                  <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${tone.dot}`} />
                  <span className={`flex h-5 w-5 shrink-0 items-center justify-center rounded border ${tone.badge}`}>
                    <KindIcon kind={span.kind} />
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span
                        data-testid="trace-span-name"
                        className="truncate font-mono text-[11px] text-slate-200"
                        title={span.name}
                      >
                        {spanDisplayName(span)}
                      </span>
                      <span className={`shrink-0 rounded border px-1 py-0.5 font-mono text-[9px] ${tone.badge}`}>
                        {span.kind}
                      </span>
                      {span.status !== 'ok' && (
                        <span className="shrink-0 rounded bg-slate-800 px-1 py-0.5 font-mono text-[9px] text-slate-300">
                          {span.status}
                        </span>
                      )}
                    </div>
                    <div className="relative mt-1 h-1.5 overflow-hidden rounded-full bg-slate-800/80">
                      <div
                        className={`h-full rounded-full ${tone.bar}`}
                        style={{ width: `${widthPct}%` }}
                      />
                    </div>
                  </div>
                  <div className="w-24 shrink-0 text-right">
                    <div className="font-mono text-[11px] text-slate-200">{span.latency_ms ?? 0} ms</div>
                    {(span.kind === 'llm' || span.input_tokens > 0 || span.output_tokens > 0) && (
                      <div className="font-mono text-[9px] text-slate-500">
                        {span.input_tokens}↑ {span.output_tokens}↓
                        {span.cached_tokens > 0 ? ` ${span.cached_tokens}c` : ''}
                      </div>
                    )}
                  </div>
                  {span.cost_usd > 0 && (
                    <div className="w-14 shrink-0 text-right font-mono text-[10px] text-amber-300">
                      ${span.cost_usd.toFixed(4)}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}
