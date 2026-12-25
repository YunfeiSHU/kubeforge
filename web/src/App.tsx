import { PaneDivider } from './components/PaneDivider';
function historyTime(raw: string) {
  const d = new Date(raw);
  const today = d.toDateString() === new Date().toDateString();
  return d.toLocaleString('zh-CN', {
    month: today ? undefined : '2-digit',
    day: today ? undefined : '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
  });
}
function ChangePreview({ diff }: { diff: string }) {
  const lines = diff.split('\n');
  const from = lines.filter((l) => l.startsWith('-') && !l.startsWith('---'));
  const to = lines.filter((l) => l.startsWith('+') && !l.startsWith('+++'));
  if (from.length !== 1 || to.length !== 1) return null;
  const before = from[0].slice(1).trim(),
    after = to[0].slice(1).trim();
  if (!before || !after || before.length + after.length > 110) return null;
  return (
    <div className="delta">
      <code>{before}</code>→<code>{after}</code>
    </div>
  );
}
import { useEffect, useMemo, useRef, useState } from 'react';
import {
  Box,
  Layers,
  BookOpen,
  ShieldCheck,
  PanelLeft,
  PanelRight,
  Search,
  X,
  Activity,
  AlertTriangle,
  Bot,
  Boxes,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  MessageSquarePlus,
  Plus,
  RefreshCw,
  Send,
  Server,
  ShieldAlert,
  Sparkles,
  Square,
  Trash2,
  Wrench,
} from 'lucide-react';
import { api } from './api';
import { ClusterModal } from './components/ClusterModal';
import { MarkdownView } from './components/MarkdownView';
import { TraceWaterfall } from './components/TraceWaterfall';
import { WorkbenchPane } from './components/WorkbenchPane';
import type {
  AgentRun,
  ApprovalRequest,
  AuditLog,
  ChatMessage,
  Cluster,
  HealthInfo,
  RiskLevel,
  RunEvent,
  RunTrace,
  Session,
  SessionMode,
} from './types';

interface LiveToolTrace {
  agentRole?: string;
  toolName: string;
  risk: RiskLevel;
  args?: string;
  result?: string;
  done: boolean;
}

const INCIDENT_PROMPTS = [
  'checkout Deployment 的 Pod 持续 CrashLoopBackOff，请排查 previous 容器日志并给出最小修复方案',
  'payment Service 的 Endpoints 为空，调用方 connection refused，请定位 Selector 或探针问题',
  'redis StatefulSet 容器被 OOMKilled (ExitCode 137)，检查 memory limits 并评估安全修复',
];

function parsePayload(raw: string): Record<string, unknown> {
  try {
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === 'object') return parsed as Record<string, unknown>;
  } catch {
    // ignore malformed payload
  }
  return {};
}

function sval(obj: Record<string, unknown>, key: string): string {
  const value = obj[key];
  return typeof value === 'string' ? value : '';
}

function nval(obj: Record<string, unknown>, key: string): number | undefined {
  const value = obj[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}

function bval(obj: Record<string, unknown>, key: string): boolean {
  return obj[key] === true;
}

function mergeRuns(prev: AgentRun[], incoming: AgentRun): AgentRun[] {
  const next = [incoming, ...prev.filter((run) => run.id !== incoming.id)];
  next.sort((a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime());
  return next;
}

function mergeApprovals(base: ApprovalRequest[], incoming: ApprovalRequest[]): ApprovalRequest[] {
  const map = new Map<string, ApprovalRequest>();
  for (const item of base) map.set(item.id, item);
  for (const item of incoming) map.set(item.id, item);
  return Array.from(map.values()).sort(
    (a, b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime(),
  );
}

function runStatusTone(status: string): string {
  switch (status) {
    case 'queued':
      return 'border-slate-600 bg-slate-800/80 text-slate-300';
    case 'running':
      return 'border-sky-500/40 bg-sky-500/15 text-sky-200';
    case 'awaiting_sync':
    case 'awaiting_merge':
    case 'waiting_approval':
      return 'border-amber-500/50 bg-amber-500/15 text-amber-200';
    case 'resuming':
    case 'verifying':
      return 'border-violet-500/40 bg-violet-500/15 text-violet-200';
    case 'succeeded':
      return 'border-emerald-500/40 bg-emerald-500/15 text-emerald-200';
    case 'failed':
      return 'border-rose-500/40 bg-rose-500/15 text-rose-200';
    case 'expired':
    case 'aborted':
      return 'border-slate-600 bg-slate-800/80 text-slate-400';
    default:
      return 'border-slate-600 bg-slate-800/80 text-slate-300';
  }
}

function RunStatusBadge({ status }: { status: string }) {
  const live = status === 'running' || status === 'resuming' || status === 'verifying';
  return (
    <span
      data-testid="run-status-badge"
      className={`inline-flex shrink-0 items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] ${runStatusTone(status)}`}
    >
      {live && <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-current" />}
      {(
        {
          queued: '排队中',
          running: '排障中',
          waiting_approval: '等待审批',
          resuming: '恢复中',
          verifying: '复核中',
          awaiting_merge: '等待合并',
          awaiting_sync: '等待同步',
          succeeded: '已完成',
          failed: '失败',
          expired: '已过期',
          aborted: '已中止',
        } as Record<string, string>
      )[status] || status}
    </span>
  );
}

function RunEventCard({ event }: { event: RunEvent }) {
  const payload = parsePayload(event.payload_json);
  const type = event.event_type;
  const accent = new Date(event.created_at).toLocaleTimeString();
  const seq = event.seq > 0 ? `#${event.seq}` : '';
  const meta = (
    <span className="ml-auto shrink-0 font-mono text-[10px] text-slate-500">
      {seq} {accent}
    </span>
  );

  if (type === 'status') {
    const status = sval(payload, 'status') || 'running';
    const approvalId = sval(payload, 'approval_id');
    const circuitBreaker = sval(payload, 'circuit_breaker');
    const stepCount = nval(payload, 'step_count');
    return (
      <div
        data-testid="run-event"
        data-event-type="status"
        className="flex items-center gap-2 rounded-lg border border-slate-800/70 bg-slate-900/35 px-3 py-1.5 text-[11px]"
      >
        <RunStatusBadge status={status} />
        <span className="text-slate-400">
          Run 状态更新
          {approvalId ? ` · 审批单 ${approvalId.slice(0, 8)}` : ''}
          {stepCount !== undefined ? ` · step ${stepCount}` : ''}
        </span>
        {circuitBreaker && (
          <span className="rounded border border-amber-700/50 bg-amber-950/30 px-1.5 py-0.5 font-mono text-[10px] text-amber-200">
            {circuitBreaker}
          </span>
        )}
        {meta}
      </div>
    );
  }

  if (type === 'preflight') {
    const summary = sval(payload, 'summary');
    const gitops = sval(payload, 'gitops_managed');
    const delivery = sval(payload, 'delivery_mode');
    const runbookCount = nval(payload, 'runbook_count') ?? 0;
    const frozenToolCount = nval(payload, 'frozen_tool_count') ?? 0;
    return (
      <div
        data-testid="run-event"
        data-event-type="preflight"
        className="rounded-lg border border-sky-900/50 bg-sky-950/15 p-3 text-xs"
      >
        <div className="flex flex-wrap items-center gap-2">
          <Activity className="h-3.5 w-3.5 text-sky-400" />
          <span className="font-semibold text-sky-200">Preflight 确定性预检</span>
          <span className="rounded border border-sky-800/60 bg-sky-950/50 px-1.5 py-0.5 font-mono text-[10px] text-sky-300">
            {runbookCount} runbooks
          </span>
          <span className="rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-[10px] text-slate-300">
            {frozenToolCount} frozen tools
          </span>
          {delivery && (
            <span className="rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-[10px] text-slate-300">
              {delivery}
            </span>
          )}
          {gitops && (
            <span className="rounded border border-violet-700/60 bg-violet-950/40 px-1.5 py-0.5 font-mono text-[10px] text-violet-200">
              {gitops}
            </span>
          )}
          {meta}
        </div>
        {summary && (
          <details className="mt-2">
            <summary className="cursor-pointer text-[11px] text-slate-400 hover:text-slate-200">
              查看预检证据与 GitOps 状态
            </summary>
            <pre className="mt-1.5 max-h-48 overflow-auto whitespace-pre-wrap rounded bg-slate-950 p-2 font-mono text-[10px] leading-relaxed text-slate-400">
              {summary}
            </pre>
          </details>
        )}
      </div>
    );
  }

  if (type === 'tool_start') {
    const toolName = sval(payload, 'tool_name') || 'tool';
    const args = sval(payload, 'arguments');
    return (
      <div
        data-testid="run-event"
        data-event-type="tool_start"
        className="rounded-lg border border-slate-800 bg-slate-900/45 p-2.5 text-xs"
      >
        <div className="flex items-center gap-2">
          <Wrench className="h-3.5 w-3.5 text-sky-400" />
          <span className="font-mono font-semibold text-slate-200">{toolName}</span>
          <span className="text-[10px] text-slate-500">executing...</span>
          {meta}
        </div>
        {args && (
          <pre className="mt-1.5 max-h-28 overflow-auto rounded bg-slate-950 p-2 font-mono text-[10px] text-slate-400">
            {args}
          </pre>
        )}
      </div>
    );
  }

  if (type === 'tool_result') {
    const toolName = sval(payload, 'tool_name') || 'tool';
    const result = sval(payload, 'result');
    const flags = [
      bval(payload, 'dedup_blocked') ? 'dedup_blocked' : '',
      bval(payload, 'policy_rejected') ? 'policy_rejected' : '',
      bval(payload, 'approval_rejected') ? 'approval_rejected' : '',
      bval(payload, 'timed_out') ? 'timed_out' : '',
    ].filter(Boolean);
    return (
      <div
        data-testid="run-event"
        data-event-type="tool_result"
        className="rounded-lg border border-slate-800 bg-slate-900/40 p-2.5 text-xs"
      >
        <div className="flex flex-wrap items-center gap-2">
          <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400" />
          <span className="font-mono font-semibold text-slate-200">{toolName}</span>
          <span className="text-[10px] text-slate-500">result</span>
          {flags.map((flag) => (
            <span
              key={flag}
              className="rounded border border-amber-700/50 bg-amber-950/30 px-1.5 py-0.5 font-mono text-[10px] text-amber-200"
            >
              {flag}
            </span>
          ))}
          {meta}
        </div>
        {(result || Object.keys(payload).length > 0) && (
          <pre className="mt-1.5 max-h-56 overflow-auto whitespace-pre-wrap rounded bg-slate-950 p-2 font-mono text-[10px] leading-relaxed text-slate-400">
            {result || JSON.stringify(payload, null, 2)}
          </pre>
        )}
      </div>
    );
  }

  if (type === 'approval_pending') {
    const approvalId = sval(payload, 'approval_id');
    const summary = sval(payload, 'summary');
    const channel = sval(payload, 'delivery_channel');
    const targetRV = sval(payload, 'target_rv');
    return (
      <div
        data-testid="run-event"
        data-event-type="approval_pending"
        className="rounded-lg border border-amber-700/60 bg-amber-950/25 p-3 text-xs"
      >
        <div className="flex flex-wrap items-center gap-2">
          <ShieldAlert className="h-3.5 w-3.5 text-amber-300" />
          <span className="font-semibold text-amber-200">等待人工审批（L2 变更门禁）</span>
          <span className="rounded border border-amber-700/50 bg-amber-950/40 px-1.5 py-0.5 font-mono text-[10px] text-amber-200">
            {channel === 'gitops_pr'
              ? 'GitOps PR'
              : channel === 'direct_apply'
                ? 'Direct Apply'
                : channel || '—'}
          </span>
          {meta}
        </div>
        {summary && <p className="mt-1.5 text-amber-50/90">{summary}</p>}
        <div className="mt-2 flex flex-wrap gap-2 font-mono text-[10px] text-slate-400">
          {approvalId && <span>approval_id: {approvalId}</span>}
          {targetRV && <span>target_rv: {targetRV}</span>}
        </div>
      </div>
    );
  }

  if (type === 'resumed') {
    const approvalId = sval(payload, 'approval_id');
    const drift = bval(payload, 'drift');
    const executed = bval(payload, 'executed');
    return (
      <div
        data-testid="run-event"
        data-event-type="resumed"
        className={`rounded-lg border p-2.5 text-xs ${
          drift ? 'border-amber-700/60 bg-amber-950/25' : 'border-sky-900/50 bg-sky-950/15'
        }`}
      >
        <div className="flex flex-wrap items-center gap-2">
          <Activity className="h-3.5 w-3.5 text-sky-300" />
          <span className="font-semibold text-slate-200">审批恢复（Eino Resume）</span>
          {drift && (
            <span className="rounded border border-amber-700/60 bg-amber-950/40 px-1.5 py-0.5 font-mono text-[10px] text-amber-200">
              resourceVersion 漂移
            </span>
          )}
          {executed && (
            <span className="rounded border border-emerald-700/60 bg-emerald-950/30 px-1.5 py-0.5 font-mono text-[10px] text-emerald-200">
              executed
            </span>
          )}
          {meta}
        </div>
        <div className="mt-1 flex flex-wrap gap-2 font-mono text-[10px] text-slate-400">
          {approvalId && <span>approval_id: {approvalId}</span>}
          {drift && sval(payload, 'expected_rv') && (
            <span>
              expected_rv: {sval(payload, 'expected_rv')} · current_rv: {sval(payload, 'current_rv')}
            </span>
          )}
        </div>
      </div>
    );
  }

  if (type === 'verify_progress') {
    const passed = bval(payload, 'passed');
    const summary = sval(payload, 'summary');
    return (
      <div
        data-testid="run-event"
        data-event-type="verify_progress"
        className={`rounded-lg border p-2.5 text-xs ${
          passed ? 'border-emerald-800/60 bg-emerald-950/20' : 'border-amber-800/60 bg-amber-950/20'
        }`}
      >
        <div className="flex items-center gap-2">
          {passed ? (
            <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400" />
          ) : (
            <AlertTriangle className="h-3.5 w-3.5 text-amber-400" />
          )}
          <span className="font-semibold text-slate-100">
            PostFixVerifier 稳态复核 · {passed ? 'passed' : 'needs attention'}
          </span>
          {meta}
        </div>
        {summary && <p className="mt-1 whitespace-pre-wrap text-[11px] text-slate-300">{summary}</p>}
      </div>
    );
  }

  if (type === 'done') {
    const finalReport = sval(payload, 'final_report');
    const executionResult = sval(payload, 'execution_result');
    const status = sval(payload, 'status') || 'succeeded';
    const prUrl = sval(payload, 'pr_url');
    const inputTokens = nval(payload, 'input_tokens') ?? 0;
    const outputTokens = nval(payload, 'output_tokens') ?? 0;
    return (
      <div
        data-testid="run-event"
        data-event-type="done"
        className="rounded-xl border border-emerald-800/60 bg-emerald-950/15 p-3 text-xs"
      >
        <div className="flex flex-wrap items-center gap-2">
          <CheckCircle2 className="h-4 w-4 text-emerald-400" />
          <span className="font-semibold text-emerald-200">
            {status === 'succeeded' ? '任务完成' : status === 'failed' ? '任务失败' : '任务状态更新'}
          </span>
          <RunStatusBadge status={status} />
          <span className="rounded border border-slate-700 bg-slate-900 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">
            tokens {inputTokens}↑ {outputTokens}↓
          </span>
          {meta}
        </div>
        {prUrl && (
          <a
            href={prUrl}
            target="_blank"
            rel="noreferrer"
            className="mt-2 block truncate rounded border border-violet-700/50 bg-violet-950/30 px-2 py-1 font-mono text-[11px] text-violet-200 hover:underline"
          >
            PR: {prUrl}
          </a>
        )}
        {finalReport ? (
          <div className="mt-2.5" data-testid="run-final-report">
            <MarkdownView content={finalReport} />
          </div>
        ) : executionResult ? (
          <pre className="mt-2 whitespace-pre-wrap rounded bg-slate-950 p-2 font-mono text-[10px] text-slate-300">
            {executionResult}
          </pre>
        ) : null}
      </div>
    );
  }

  if (type === 'token') {
    const content = sval(payload, 'content') || sval(payload, 'delta');
    return (
      <div
        data-testid="run-event"
        data-event-type="token"
        className="rounded-lg border border-slate-800 bg-slate-900/40 p-2.5 text-xs"
      >
        <div className="flex items-center gap-2">
          <Bot className="h-3.5 w-3.5 text-sky-400" />
          <span className="text-slate-400">推理增量</span>
          {meta}
        </div>
        {content && <p className="mt-1 whitespace-pre-wrap text-slate-200">{content}</p>}
      </div>
    );
  }

  if (type === 'error') {
    const errorText = sval(payload, 'error') || sval(payload, 'reason') || 'incident run error';
    const status = sval(payload, 'status');
    return (
      <div
        data-testid="run-event"
        data-event-type="error"
        className="rounded-lg border border-rose-800/70 bg-rose-950/30 p-3 text-xs"
      >
        <div className="flex flex-wrap items-center gap-2">
          <AlertTriangle className="h-4 w-4 text-rose-400" />
          <span className="font-semibold text-rose-200">Run 异常</span>
          {status && <RunStatusBadge status={status} />}
          {meta}
        </div>
        <p className="mt-1.5 whitespace-pre-wrap font-mono text-[11px] text-rose-100/90">{errorText}</p>
      </div>
    );
  }

  return (
    <div
      data-testid="run-event"
      data-event-type={type}
      className="rounded-lg border border-slate-800 bg-slate-900/40 p-2.5 text-xs"
    >
      <div className="flex items-center gap-2">
        <span className="font-mono font-semibold text-slate-200">{type}</span>
        {meta}
      </div>
      <pre className="mt-1.5 max-h-40 overflow-auto rounded bg-slate-950 p-2 font-mono text-[10px] text-slate-400">
        {JSON.stringify(payload, null, 2)}
      </pre>
    </div>
  );
}

export default function App() {
  const [health, setHealth] = useState<HealthInfo | null>(null);
  const [clusters, setClusters] = useState<Cluster[]>([]);
  const [clusterStatus, setClusterStatus] = useState<Record<string, string>>({});
  const [sessions, setSessions] = useState<Session[]>([]);
  const [runs, setRuns] = useState<AgentRun[]>([]);
  const [approvals, setApprovals] = useState<ApprovalRequest[]>([]);
  const [auditLogs, setAuditLogs] = useState<AuditLog[]>([]);

  const [activeKind, setActiveKind] = useState<'run' | 'session' | ''>('');
  const [activeRunId, setActiveRunId] = useState('');
  const [activeSessionId, setActiveSessionId] = useState('');
  const [selectedClusterId, setSelectedClusterId] = useState('');
  const [selectedMode, setSelectedMode] = useState<SessionMode>('auto');

  // Incident Run state
  const [runPrompt, setRunPrompt] = useState('');
  const [runNamespace, setRunNamespace] = useState('');
  const [runTargetKind, setRunTargetKind] = useState('');
  const [runTargetName, setRunTargetName] = useState('');
  const [runEvents, setRunEvents] = useState<RunEvent[]>([]);
  const [runTrace, setRunTrace] = useState<RunTrace | null>(null);
  const [runTraceLoading, setRunTraceLoading] = useState(false);
  const [runTraceError, setRunTraceError] = useState('');
  const [runStreaming, setRunStreaming] = useState(false);
  const [startingRun, setStartingRun] = useState(false);
  const [runNotice, setRunNotice] = useState('');
  const [runError, setRunError] = useState('');

  const [traceExpanded, setTraceExpanded] = useState(false);
  const [creating, setCreating] = useState(false);
  const [query, setQuery] = useState('');
  const [left, setLeft] = useState(window.innerWidth >= 960);
  const [right, setRight] = useState(window.innerWidth >= 1200);
  const [wide, setWide] = useState(false);
  const [panel, setPanel] = useState<'approvals' | 'governance'>('approvals');
  const search = useRef<HTMLInputElement>(null);
  const showPanel = (p: typeof panel) => {
    setPanel(p);
    setRight(true);
    if (window.innerWidth < 960) setLeft(false);
  };
  const [draftCluster, setDraftCluster] = useState('');
  const composeRun = () => {
    setDraftCluster(selectedClusterId);
    setRunError('');
    setCreating(true);
    if (window.innerWidth < 960) setLeft(false);
  };
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setLeft(true);
        if (window.innerWidth < 960) setRight(false);
        requestAnimationFrame(() => search.current?.focus());
      }
      if (e.key === 'Escape') {
        setCreating(false);
        setWide(false);
        if (window.innerWidth < 960) {
          setLeft(false);
          setRight(false);
        }
      }
    };
    window.addEventListener('keydown', key);
    return () => window.removeEventListener('keydown', key);
  }, []);
  const match = (s: string) => s.toLowerCase().includes(query.trim().toLowerCase());
  const visibleRuns = runs.filter((r) => match([r.user_prompt, r.target_name, r.namespace, r.id].join(' ')));
  const visibleSessions = sessions.filter((s) => match(s.title || ''));
  const proposal = approvals.find((a) => a.run_id === activeRunId && a.status === 'pending');

  // Legacy Session chat state
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [input, setInput] = useState('');
  const [streaming, setStreaming] = useState(false);
  const [statusText, setStatusText] = useState('');
  const [streamContent, setStreamContent] = useState('');
  const [liveTools, setLiveTools] = useState<LiveToolTrace[]>([]);

  const [clusterModalOpen, setClusterModalOpen] = useState(false);

  const chatAbortRef = useRef<AbortController | null>(null);
  const runAbortRef = useRef<AbortController | null>(null);
  const activeRunIdRef = useRef('');
  const activeSessionIdRef = useRef('');
  const activeKindRef = useRef<'run' | 'session' | ''>('');
  const runLastSeqRef = useRef(0);
  const chatEndRef = useRef<HTMLDivElement | null>(null);

  const activeRun = useMemo(() => runs.find((run) => run.id === activeRunId) ?? null, [runs, activeRunId]);
  const activeSession = useMemo(
    () => sessions.find((session) => session.id === activeSessionId) ?? null,
    [sessions, activeSessionId],
  );
  const selectedCluster = useMemo(
    () => clusters.find((cluster) => cluster.id === selectedClusterId) ?? null,
    [clusters, selectedClusterId],
  );

  const appendRunEvent = (event: RunEvent) => {
    if (event.seq > 0) {
      runLastSeqRef.current = Math.max(runLastSeqRef.current, event.seq);
    }
    setRunEvents((prev) => {
      if (event.seq > 0) {
        const existing = prev.findIndex((item) => item.seq === event.seq);
        if (existing >= 0) {
          const next = [...prev];
          next[existing] = event;
          return next;
        }
        return [...prev, event].sort((a, b) => a.seq - b.seq);
      }
      return [...prev, event];
    });
  };

  const loadRunTrace = async (runId: string) => {
    setRunTraceLoading(true);
    setRunTraceError('');
    try {
      const trace = await api.getRunTrace(runId);
      if (activeRunIdRef.current === runId) {
        setRunTrace(trace);
      }
    } catch (err) {
      if (activeRunIdRef.current === runId) {
        setRunTraceError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (activeRunIdRef.current === runId) {
        setRunTraceLoading(false);
      }
    }
  };

  const loadApprovalsForSession = async (sessionId: string) => {
    try {
      const detail = await api.getSession(sessionId);
      if (activeSessionIdRef.current === sessionId && activeKindRef.current === 'session') {
        setApprovals(detail.approvals ?? []);
      }
    } catch {
      // keep current approvals on transient load error
    }
  };

  const loadApprovalsForRun = async (run: AgentRun) => {
    let incoming: ApprovalRequest[] = [];
    try {
      const pending = await api.listPendingApprovals();
      incoming = pending.filter(
        (approval) =>
          (approval.run_id && approval.run_id === run.id) ||
          (run.session_id && approval.session_id === run.session_id),
      );
    } catch {
      // pending endpoint unavailable; fall back to session detail
    }
    if (run.session_id) {
      try {
        const detail = await api.getSession(run.session_id);
        const sessionApprovals = (detail.approvals ?? []).filter(
          (approval) =>
            !approval.run_id || approval.run_id === run.id || approval.session_id === run.session_id,
        );
        incoming = mergeApprovals(incoming, sessionApprovals);
      } catch {
        // ignore missing session
      }
    }
    if (activeRunIdRef.current === run.id && activeKindRef.current === 'run') {
      setApprovals((prev) => {
        const relevant = prev.filter(
          (approval) =>
            (approval.run_id && approval.run_id === run.id) ||
            (run.session_id && approval.session_id === run.session_id),
        );
        const all = mergeApprovals(relevant, incoming);
        const own = new Set(all.filter((a) => a.run_id === run.id).map((a) => a.id));
        return all.filter(
          (a) => own.has(a.id) || (!a.run_id && a.id.startsWith('reverse-') && own.has(a.id.slice(8))),
        );
      });
    }
  };

  const refreshRunState = async (runId: string) => {
    try {
      const run = await api.getRun(runId);
      if (activeRunIdRef.current !== runId) return;
      setRuns((prev) => mergeRuns(prev, run));
      await loadApprovalsForRun(run);
      await loadRunTrace(runId);
    } catch (err) {
      if (activeRunIdRef.current === runId) {
        setRunError(err instanceof Error ? err.message : String(err));
      }
    }
  };

  useEffect(() => {
    if (!activeRun || !['awaiting_merge', 'awaiting_sync'].includes(activeRun.status)) return;
    const timer = window.setInterval(() => {
      if (activeRunIdRef.current === activeRun.id) void refreshRunState(activeRun.id);
    }, 5000);
    return () => window.clearInterval(timer);
  }, [activeRun?.id, activeRun?.status]);

  const subscribeToRun = async (runId: string, afterSeq: number) => {
    runAbortRef.current?.abort();
    const controller = new AbortController();
    runAbortRef.current = controller;
    setRunStreaming(true);
    setRunError('');
    try {
      await api.streamRunEvents(
        runId,
        (event) => {
          if (activeRunIdRef.current !== runId) return;
          appendRunEvent(event);
          const payload = parsePayload(event.payload_json);
          if (
            event.event_type === 'approval_pending' ||
            event.event_type === 'done' ||
            event.event_type === 'error' ||
            (event.event_type === 'status' && sval(payload, 'status') === 'waiting_approval')
          ) {
            void refreshRunState(runId);
          }
        },
        { afterSeq, signal: controller.signal },
      );
    } catch (err) {
      if ((err as Error).name !== 'AbortError' && activeRunIdRef.current === runId) {
        setRunError(`事件流连接失败：${err instanceof Error ? err.message : String(err)}`);
      }
    } finally {
      if (activeRunIdRef.current === runId && runAbortRef.current === controller) {
        setRunStreaming(false);
        void refreshRunState(runId);
      }
    }
  };

  const selectRun = async (id: string) => {
    setTraceExpanded(false);
    if (innerWidth < 960) setLeft(false);
    chatAbortRef.current?.abort();
    runAbortRef.current?.abort();
    activeRunIdRef.current = id;
    activeSessionIdRef.current = '';
    activeKindRef.current = 'run';
    runLastSeqRef.current = 0;
    setApprovals([]);
    setActiveKind('run');
    setActiveRunId(id);
    setActiveSessionId('');
    setRunEvents([]);
    setRunTrace(null);
    setRunTraceLoading(true);
    setRunTraceError('');
    setRunError('');
    setRunStreaming(false);
    setMessages([]);
    setStreamContent('');
    setLiveTools([]);
    setStatusText('');
    setStreaming(false);
    try {
      const run = await api.getRun(id);
      if (activeRunIdRef.current !== id) return;
      setRuns((prev) => mergeRuns(prev, run));
      setSelectedClusterId(run.cluster_id || '');
      await loadApprovalsForRun(run);
      void loadRunTrace(id);
      void subscribeToRun(id, 0);
    } catch (err) {
      if (activeRunIdRef.current === id) {
        setRunError(err instanceof Error ? err.message : String(err));
        setRunTraceLoading(false);
      }
    }
  };

  const selectSession = async (id: string) => {
    if (innerWidth < 960) setLeft(false);
    runAbortRef.current?.abort();
    chatAbortRef.current?.abort();
    activeRunIdRef.current = '';
    activeSessionIdRef.current = id;
    activeKindRef.current = 'session';
    setApprovals([]);
    setActiveKind('session');
    setActiveSessionId(id);
    setActiveRunId('');
    setRunStreaming(false);
    setRunEvents([]);
    setRunTrace(null);
    setRunTraceError('');
    setRunError('');
    setStreamContent('');
    setLiveTools([]);
    setStatusText('');
    try {
      const detail = await api.getSession(id);
      if (activeSessionIdRef.current !== id) return;
      setMessages(detail.messages ?? []);
      setApprovals(detail.approvals ?? []);
      setSelectedClusterId(detail.session.cluster_id ?? '');
      setSelectedMode(detail.session.mode ?? 'auto');
    } catch (err) {
      if (activeSessionIdRef.current === id) {
        setRunError(err instanceof Error ? err.message : String(err));
      }
    }
  };

  const refreshAll = async () => {
    try {
      const [listSessions, listRuns, logs] = await Promise.all([
        api.listSessions(),
        api.listRuns(),
        api.listAuditLogs(40),
      ]);
      setSessions(listSessions);
      setRuns(listRuns);
      setAuditLogs(logs);
      if (activeKindRef.current === 'run' && activeRunIdRef.current) {
        await refreshRunState(activeRunIdRef.current);
      } else if (activeKindRef.current === 'session' && activeSessionIdRef.current) {
        await loadApprovalsForSession(activeSessionIdRef.current);
      }
    } catch {
      // keep previous state if refresh fails
    }
  };

  useEffect(() => {
    const loadInitial = async () => {
      try {
        const [h, clusterList, sessionList, runList, logs, pending] = await Promise.all([
          api.health(),
          api.listClusters(),
          api.listSessions(),
          api.listRuns(),
          api.listAuditLogs(40),
          api.listPendingApprovals(),
        ]);
        setHealth(h);
        setClusters(clusterList);
        setSessions(sessionList);
        setRuns(runList);
        setAuditLogs(logs);
        if (runList.length > 0) {
          await selectRun(runList[0].id);
        } else if (sessionList.length > 0) {
          await selectSession(sessionList[0].id);
        } else {
          setApprovals(pending);
        }
      } catch {
        setRunError('无法读取工作台数据，请检查后端连接或认证后重新加载。');
      }
    };
    void loadInitial();
    return () => {
      chatAbortRef.current?.abort();
      runAbortRef.current?.abort();
    };
  }, []);

  useEffect(() => {
    chatEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, [messages, streamContent, liveTools]);

  const reportIntro = useMemo(() => {
    const done = [...runEvents]
      .reverse()
      .find((e) => e.event_type === 'done' && sval(parsePayload(e.payload_json), 'final_report'));
    if (!done) return '';
    return sval(parsePayload(done.payload_json), 'final_report')
      .split('\n')
      .filter((l) => l.trim() && !l.startsWith('#') && !l.startsWith('|'))
      .slice(0, 2)
      .join(' ')
      .replace(/[*#]/g, '')
      .slice(0, 210);
  }, [runEvents]);

  const handleStartRun = async (promptOverride?: string) => {
    const prompt = (promptOverride ?? runPrompt).trim();
    if (!prompt || startingRun) return;
    setStartingRun(true);
    setRunError('');
    setRunNotice('');
    try {
      let sessionId =
        activeKindRef.current === 'session' && draftCluster === selectedClusterId
          ? activeSessionIdRef.current
          : '';
      if (!sessionId) {
        const created = await api.createSession({
          title: prompt.slice(0, 48),
          cluster_id: draftCluster,
          mode: 'debug',
        });
        setSessions((prev) => [created, ...prev]);
        sessionId = created.id;
      }
      const response = await api.startIncidentRun({
        session_id: sessionId,
        cluster_id: draftCluster,
        namespace: runNamespace.trim(),
        target_kind: runTargetKind.trim(),
        target_name: runTargetName.trim(),
        user_prompt: prompt,
      });
      setRuns((prev) => mergeRuns(prev, response.run));
      setRunPrompt('');
      setRunNotice(
        response.deduplicated
          ? `命中去重：已复用活跃 Run ${response.run_id}`
          : `已创建排障 Run ${response.run_id}`,
      );
      void api
        .listSessions()
        .then(setSessions)
        .catch(() => {});
      setCreating(false);
      setQuery('');
      showPanel('approvals');
      await selectRun(response.run_id);
    } catch (err) {
      setRunError(err instanceof Error ? err.message : String(err));
    } finally {
      setStartingRun(false);
    }
  };

  const handleCreateSession = async () => {
    try {
      const sess = await api.createSession({
        title: '新排障会话',
        cluster_id: selectedClusterId,
        mode: 'auto',
      });
      setSessions((prev) => [sess, ...prev]);
      await selectSession(sess.id);
    } catch (err) {
      setRunError(err instanceof Error ? err.message : String(err));
    }
  };

  const handleDeleteSession = async (id: string) => {
    try {
      await api.deleteSession(id);
      setSessions((prev) => prev.filter((session) => session.id !== id));
      if (activeSessionIdRef.current === id) {
        activeSessionIdRef.current = '';
        activeKindRef.current = '';
        setActiveKind('');
        setActiveSessionId('');
        setMessages([]);
        setApprovals([]);
      }
    } catch (err) {
      setRunError(err instanceof Error ? err.message : String(err));
    }
  };

  const handleClusterChange = async (clusterId: string) => {
    setSelectedClusterId(clusterId);
    if (activeKindRef.current !== 'session' || !activeSessionIdRef.current) return;
    try {
      const updated = await api.updateSession(activeSessionIdRef.current, { cluster_id: clusterId });
      setSessions((prev) => prev.map((session) => (session.id === updated.id ? updated : session)));
    } catch {
      // ignore cluster binding update failures
    }
  };

  const handleTestCluster = async (id: string) => {
    setClusterStatus((prev) => ({ ...prev, [id]: 'testing...' }));
    try {
      const res = await api.testCluster(id);
      setClusterStatus((prev) => ({
        ...prev,
        [id]: res.connected ? `OK ${res.server_version} (${res.node_count} nodes)` : `ERR: ${res.error}`,
      }));
    } catch (err) {
      setClusterStatus((prev) => ({
        ...prev,
        [id]: `ERR: ${err instanceof Error ? err.message : String(err)}`,
      }));
    }
  };

  const handleSend = async (promptOverride?: string) => {
    const text = (promptOverride ?? input).trim();
    if (!text || streaming || activeKindRef.current !== 'session' || !activeSessionIdRef.current) return;
    const targetSessionId = activeSessionIdRef.current;

    setInput('');
    setStreaming(true);
    setStatusText('Initializing diagnosis turn...');
    setStreamContent('');
    setLiveTools([]);

    setMessages((prev) => [
      ...prev,
      {
        id: `local-${Date.now()}`,
        session_id: targetSessionId,
        role: 'user',
        content: text,
        created_at: new Date().toISOString(),
      },
    ]);

    const controller = new AbortController();
    chatAbortRef.current = controller;

    try {
      await api.streamChat(
        targetSessionId,
        text,
        (ev) => {
          switch (ev.type) {
            case 'status':
              setStatusText(ev.content ?? '');
              break;
            case 'token':
              setStreamContent((prev) => prev + (ev.content ?? ''));
              break;
            case 'tool_start':
              setLiveTools((prev) => [
                ...prev,
                {
                  agentRole: ev.agent_role,
                  toolName: ev.tool_name ?? 'tool',
                  risk: ev.tool_risk ?? 'L0',
                  args: ev.tool_args,
                  done: false,
                },
              ]);
              break;
            case 'tool_result':
              setLiveTools((prev) => {
                const next = [...prev];
                for (let i = next.length - 1; i >= 0; i--) {
                  if (next[i].toolName === ev.tool_name && !next[i].done) {
                    next[i] = { ...next[i], result: ev.tool_result, done: true };
                    break;
                  }
                }
                return next;
              });
              break;
            case 'approval':
              if (ev.approval) {
                setApprovals((prev) => mergeApprovals(prev, [ev.approval as ApprovalRequest]));
              }
              break;
            case 'error':
              setStatusText(`Error: ${ev.content}`);
              break;
          }
        },
        controller.signal,
      );
      if (activeSessionIdRef.current === targetSessionId) {
        const detail = await api.getSession(targetSessionId);
        setMessages(detail.messages ?? []);
        setApprovals(detail.approvals ?? []);
      }
      const [listSessions, logs] = await Promise.all([api.listSessions(), api.listAuditLogs(40)]);
      setSessions(listSessions);
      setAuditLogs(logs);
    } catch (err) {
      if ((err as Error).name !== 'AbortError') {
        setStatusText(`Stream failed: ${err instanceof Error ? err.message : String(err)}`);
      }
    } finally {
      setStreaming(false);
      setStreamContent('');
      setLiveTools([]);
      setStatusText('');
      if (chatAbortRef.current === controller) {
        chatAbortRef.current = null;
      }
    }
  };

  const handleApprovalUpdated = (updated: ApprovalRequest) => {
    setApprovals((prev) => mergeApprovals(prev, [updated]));
    void api
      .listAuditLogs(40)
      .then(setAuditLogs)
      .catch(() => {});
    void api
      .listRuns()
      .then(setRuns)
      .catch(() => {});

    if (activeKindRef.current === 'run' && activeRunIdRef.current) {
      const runId = activeRunIdRef.current;
      void refreshRunState(runId);
      void subscribeToRun(runId, runLastSeqRef.current);
    } else if (activeKindRef.current === 'session' && activeSessionIdRef.current) {
      void loadApprovalsForSession(activeSessionIdRef.current);
    }
  };

  const clusterName = (id: string) =>
    clusters.find((cluster) => cluster.id === id)?.name ?? (id || '未绑定集群');

  return (
    <div data-testid="app-shell" className="forge flex overflow-hidden text-slate-100">
      <nav className="rail" aria-label="工作台导航">
        <Box size={30} className="brand" />
        <button
          title="排障工作台"
          aria-pressed={left}
          onClick={() => {
            setLeft(!left);
            if (innerWidth < 960) setRight(false);
          }}
        >
          <Activity />
        </button>
        <button title="接入集群" onClick={() => setClusterModalOpen(true)}>
          <Layers />
        </button>
        <button
          title="知识库、策略与审计"
          aria-pressed={right && panel === 'governance'}
          onClick={() => showPanel('governance')}
        >
          <BookOpen />
        </button>
        <button
          title="变更审批"
          aria-pressed={right && panel === 'approvals'}
          onClick={() => showPanel('approvals')}
        >
          <ShieldCheck />
        </button>
        <button title="刷新工作台" className="mt-auto" onClick={() => void refreshAll()}>
          <RefreshCw />
        </button>
      </nav>
      <aside hidden={!left} data-testid="left-pane" className="history">
        <h1>KubeForge</h1>
        {/* Cluster selector */}
        <div className="space-y-2 border-b border-slate-800 p-3">
          <div className="flex items-center justify-between">
            <span className="text-[11px] font-semibold text-slate-400">目标集群 ({clusters.length})</span>
            <button
              type="button"
              onClick={() => setClusterModalOpen(true)}
              className="flex items-center gap-1 rounded bg-slate-800 px-2 py-0.5 text-[11px] text-sky-300 hover:bg-slate-700"
            >
              <Plus className="h-3 w-3" />
              接入集群
            </button>
          </div>
          <select
            data-testid="cluster-selector"
            value={selectedClusterId}
            onChange={(e) => void handleClusterChange(e.target.value)}
            className="w-full rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
          >
            <option value="">未绑定集群（离线预检）</option>
            {clusters.map((cluster) => (
              <option key={cluster.id} value={cluster.id}>
                {cluster.name} · {cluster.environment}
              </option>
            ))}
          </select>
          {selectedCluster && (
            <div className="rounded-lg border border-slate-800 bg-slate-950/60 p-2 text-[10px] text-slate-400">
              <div className="flex items-center justify-between gap-2">
                <span className="flex min-w-0 items-center gap-1 font-mono text-slate-300">
                  <Server className="h-3 w-3 shrink-0 text-sky-400" />
                  <span className="truncate">{selectedCluster.context_name || selectedCluster.name}</span>
                </span>
                <span className="shrink-0 rounded bg-slate-800 px-1.5 py-0.5 font-mono text-slate-300">
                  {selectedCluster.delivery_mode === 'gitops_pr' ? 'GitOps PR' : 'Direct Apply'}
                </span>
              </div>
              <div className="mt-1 flex items-center justify-between gap-2 font-mono">
                <span>ns: {selectedCluster.namespace}</span>
                <div className="flex items-center gap-2">
                  {selectedCluster.read_only && <span className="text-amber-300">read-only</span>}
                  <button
                    type="button"
                    onClick={() => void handleTestCluster(selectedCluster.id)}
                    className="text-sky-400 hover:underline"
                  >
                    测试连接
                  </button>
                </div>
              </div>
              {clusterStatus[selectedCluster.id] && (
                <div
                  role="status"
                  data-testid="cluster-connection-result"
                  className={`mt-2 max-h-44 select-text overflow-y-auto whitespace-pre-wrap break-words font-mono text-xs [overflow-wrap:anywhere] ${
                    clusterStatus[selectedCluster.id].startsWith('ERR:') ? 'text-rose-300' : 'text-slate-300'
                  }`}
                >
                  {clusterStatus[selectedCluster.id]}
                </div>
              )}
            </div>
          )}
        </div>

        <div className="history-tools">
          <button className="new-run" onClick={composeRun}>
            <Plus size={17} />
            新建排障
          </button>
          <label>
            <Search size={16} />
            <input
              ref={search}
              placeholder="搜索任务或会话"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            {query ? (
              <button title="清空搜索" onClick={() => setQuery('')}>
                <X size={14} />
              </button>
            ) : (
              <kbd>Ctrl K</kbd>
            )}
          </label>
        </div>
        <div>
          {runNotice && (
            <div
              data-testid="run-notice"
              role="status"
              className={`rounded-md border px-2 py-1.5 text-[11px] ${
                runNotice.includes('复用')
                  ? 'border-amber-700/60 bg-amber-950/30 text-amber-200'
                  : 'border-sky-800/60 bg-sky-950/30 text-sky-200'
              }`}
            >
              {runNotice}
            </div>
          )}
          {runError && (
            <div className="rounded-md border border-rose-800/70 bg-rose-950/40 px-2 py-1.5 text-[11px] text-rose-200">
              {runError}
            </div>
          )}
        </div>

        <div className="flex-1 space-y-4 overflow-y-auto p-2">
          <section>
            <div className="mb-1.5 flex items-center justify-between px-1">
              <span className="text-[11px] font-semibold text-slate-400">
                排障任务 · {visibleRuns.length}
              </span>
            </div>
            {visibleRuns.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-800 px-2.5 py-3 text-[11px] text-slate-500">
                {query ? '没有匹配的任务' : '暂无排障任务'}
              </div>
            ) : (
              <div className="space-y-1.5">
                {visibleRuns.map((run) => (
                  <button
                    key={run.id}
                    type="button"
                    data-testid="run-item"
                    onClick={() => void selectRun(run.id)}
                    className={`w-full rounded-lg border px-2.5 py-2 text-left text-xs transition ${
                      activeKind === 'run' && activeRunId === run.id
                        ? 'border-sky-500/60 bg-sky-950/30 text-slate-100'
                        : 'border-slate-800 bg-slate-950/50 text-slate-300 hover:border-slate-700 hover:bg-slate-900/70'
                    }`}
                  >
                    <div className="flex items-start justify-between gap-2">
                      <span className="line-clamp-2 min-w-0 flex-1 font-medium text-slate-200">
                        {run.user_prompt}
                      </span>
                      <RunStatusBadge status={run.status} />
                    </div>
                    <div className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-[10px] text-slate-500">
                      {(run.target_kind || run.target_name) && (
                        <span>
                          {run.target_kind || 'target'}
                          {run.target_name ? `/${run.target_name}` : ''}
                        </span>
                      )}
                      <span>ns:{run.namespace}</span>
                      <span>{historyTime(run.created_at)}</span>
                      <span className="ml-auto">{run.step_count} steps</span>
                    </div>
                  </button>
                ))}
              </div>
            )}
          </section>

          <section>
            <div className="mb-1.5 flex items-center justify-between px-1">
              <span className="text-[11px] font-semibold text-slate-400">
                诊断会话 · {visibleSessions.length}
              </span>
              <button
                type="button"
                onClick={() => void handleCreateSession()}
                className="flex items-center gap-1 rounded bg-slate-800 px-2 py-0.5 text-[11px] text-sky-300 hover:bg-slate-700"
              >
                <MessageSquarePlus className="h-3 w-3" />
                新建
              </button>
            </div>
            {visibleSessions.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-800 px-2.5 py-3 text-[11px] text-slate-500">
                {query ? '没有匹配的会话' : '暂无诊断会话'}
              </div>
            ) : (
              <div className="space-y-1">
                {visibleSessions.map((session) => (
                  <div
                    key={session.id}
                    className={`group flex items-center gap-1 rounded-lg border px-2 py-1.5 text-xs transition ${
                      activeKind === 'session' && activeSessionId === session.id
                        ? 'border-sky-500/60 bg-sky-950/30 text-slate-100'
                        : 'border-transparent bg-slate-950/40 text-slate-400 hover:bg-slate-900/70 hover:text-slate-200'
                    }`}
                  >
                    <button
                      type="button"
                      data-testid="session-item"
                      onClick={() => void selectSession(session.id)}
                      className="min-w-0 flex-1 text-left"
                    >
                      <div className="truncate font-medium">{session.title}</div>
                      <div className="font-mono text-[10px] text-slate-500">
                        {session.mode} · {historyTime(session.created_at)}
                      </div>
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleDeleteSession(session.id)}
                      title="删除会话"
                      className="shrink-0 p-1 text-slate-600 opacity-0 hover:text-rose-400 group-hover:opacity-100"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </section>
        </div>
        {health && (
          <div className="provider">
            <span />
            <div>{health.llm_provider}</div>
            <small>{health.db_driver}</small>
          </div>
        )}
      </aside>
      {left && <PaneDivider side="left" />}

      {/* Center: Streaming timeline + collapsible OTel Trace waterfall */}
      <main data-testid="center-pane" className="flex min-w-0 flex-1 flex-col">
        <header className="crumb">
          <button title="切换任务列表" onClick={() => setLeft(!left)}>
            <PanelLeft size={18} />
          </button>
          <span>排障工作台</span>
          <ChevronRight size={14} />
          <code>
            {activeKind === 'run' ? activeRunId.slice(0, 8) : activeKind === 'session' ? '诊断会话' : '概览'}
          </code>
          <button className="ml-auto" title="新建排障" onClick={composeRun}>
            <Plus size={18} />
          </button>
          <button
            title="切换右侧面板"
            onClick={() => {
              setWide(false);
              setRight(!right);
            }}
          >
            <PanelRight size={18} />
          </button>
        </header>
        {activeKind && (
          <div className="subject">
            <div className="flex items-center gap-3">
              <h2 tabIndex={0} title={activeRun?.user_prompt}>
                {activeKind === 'run' ? activeRun?.user_prompt : activeSession?.title || '诊断会话'}
              </h2>
              {activeRun && activeKind === 'run' && <RunStatusBadge status={activeRun.status} />}
            </div>
            <div className="meta">
              <Boxes size={15} />
              {activeRun && activeKind === 'run'
                ? [
                    clusterName(activeRun.cluster_id),
                    activeRun.namespace,
                    activeRun.target_kind,
                    activeRun.target_name,
                  ]
                    .filter(Boolean)
                    .join('  /  ')
                : [selectedCluster?.name || '未绑定集群', selectedMode].join('  /  ')}
            </div>
            {activeKind === 'run' && (
              <div className="switches">
                <button aria-pressed={!traceExpanded} onClick={() => setTraceExpanded(false)}>
                  诊断过程
                </button>
                <button
                  data-testid="trace-toggle"
                  aria-expanded={traceExpanded}
                  aria-pressed={traceExpanded}
                  onClick={() => setTraceExpanded(!traceExpanded)}
                >
                  调用链 Trace
                </button>
              </div>
            )}
          </div>
        )}
        {activeKind === 'run' && traceExpanded && (
          <div className="flex-1 overflow-auto p-4">
            <TraceWaterfall trace={runTrace} loading={runTraceLoading} error={runTraceError} />
          </div>
        )}

        {statusText && (
          <div className="border-b border-slate-800/80 bg-slate-900/30 px-4 py-1 font-mono text-[11px] text-sky-400">
            <span className="animate-pulse">{statusText}</span>
          </div>
        )}

        <div
          key={activeRunId || activeSessionId}
          className="flex-1 overflow-y-auto p-4"
          hidden={activeKind === 'run' && traceExpanded}
          data-testid="timeline"
        >
          {activeKind === '' && (
            <div className="welcome">
              <Activity size={34} />
              <h2>开始一次排障</h2>
              <p>选择目标集群，描述你观察到的异常。变更执行前需要审批。</p>
              <button className="new-run" onClick={composeRun}>
                <Plus size={18} />
                新建排障
              </button>
            </div>
          )}

          {activeKind === 'run' && (
            <div className="space-y-3">
              {activeRun || runEvents.length > 0 ? (
                <>
                  {!proposal && reportIntro && (
                    <section className="insight">
                      <h3>
                        <Sparkles size={18} />
                        诊断摘要
                      </h3>
                      <p>{reportIntro}</p>
                      <button
                        className="text-sky-300 text-xs"
                        onClick={() =>
                          document
                            .querySelector('[data-testid=run-final-report]')
                            ?.scrollIntoView({ block: 'start' })
                        }
                      >
                        查看完整报告 →
                      </button>
                    </section>
                  )}
                  {proposal && (
                    <section className="insight">
                      <h3>
                        <Sparkles size={18} />
                        修复建议
                      </h3>
                      <p>{proposal.summary}</p>
                      <ChangePreview diff={proposal.unified_diff || ''} />
                      <div className="path">
                        <code>
                          {proposal.target_kind} / {proposal.target_name}
                        </code>
                        <ChevronRight size={16} />
                        <span>{proposal.delivery_channel}</span>
                        <ChevronRight size={16} />
                        <button onClick={() => showPanel('approvals')}>等待审批</button>
                      </div>
                    </section>
                  )}
                  {activeRun?.error_message && <p className="text-rose-300">{activeRun.error_message}</p>}
                  <h3 className="timeline-title">
                    诊断时间线{' '}
                    <small>
                      {activeRun?.step_count} 步 · {activeRun?.input_tokens} 输入 / {activeRun?.output_tokens}{' '}
                      输出
                    </small>
                  </h3>
                  {runEvents.length === 0 && runStreaming && (
                    <div className="rounded-lg border border-dashed border-slate-800 px-4 py-6 text-center text-[11px] text-slate-400">
                      正在订阅 Run 事件流...
                    </div>
                  )}

                  {runEvents.map((event, index) => (
                    <RunEventCard key={`${event.seq}-${index}-${event.event_type}`} event={event} />
                  ))}

                  {runStreaming && runEvents.length > 0 && (
                    <div className="flex items-center gap-2 px-1 text-[11px] text-sky-300">
                      <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-sky-400" />
                      <span>事件流监听中（Last-Event-ID / after_seq 断线续传就绪）...</span>
                    </div>
                  )}
                </>
              ) : (
                <div className="rounded-lg border border-dashed border-slate-800 px-4 py-8 text-center text-xs text-slate-500">
                  正在加载排障任务...
                </div>
              )}
            </div>
          )}

          {activeKind === 'session' && (
            <div className="space-y-4">
              {messages.length === 0 && !streaming && (
                <div className="welcome">
                  <MessageSquarePlus size={30} />
                  <h2>有什么需要排查？</h2>
                  <p>在下方发送问题，或新建排障任务跟踪修复过程。</p>
                  <button className="new-run" onClick={composeRun}>
                    新建排障
                  </button>
                </div>
              )}

              {messages.map((message) => {
                if (message.role === 'tool') {
                  return (
                    <details
                      key={message.id}
                      className="rounded-lg border border-slate-800 bg-slate-900/40 px-3 py-2 text-xs text-slate-400"
                    >
                      <summary className="flex cursor-pointer items-center gap-2 font-mono text-[11px] text-slate-300">
                        <Wrench className="h-3.5 w-3.5 text-sky-400" />
                        <span>Tool: {message.tool_name}</span>
                        <CheckCircle2 className="ml-auto h-3.5 w-3.5 text-emerald-400" />
                      </summary>
                      <pre className="mt-2 max-h-48 overflow-auto rounded bg-slate-950 p-2 font-mono text-[11px] text-slate-400">
                        {message.content}
                      </pre>
                    </details>
                  );
                }
                const isUser = message.role === 'user';
                return (
                  <div key={message.id} className={`flex ${isUser ? 'justify-end' : 'justify-start'}`}>
                    <div
                      className={`max-w-[88%] rounded-2xl px-4 py-3 text-xs leading-relaxed ${
                        isUser
                          ? 'whitespace-pre-wrap bg-sky-600 text-white'
                          : 'border border-slate-800 bg-slate-900/80 text-slate-200'
                      }`}
                    >
                      {isUser ? message.content : <MarkdownView content={message.content} />}
                    </div>
                  </div>
                );
              })}

              {liveTools.map((tool, index) => (
                <div
                  key={index}
                  className="rounded-lg border border-sky-900/60 bg-slate-900/70 p-2.5 text-xs"
                >
                  <div className="flex items-center gap-2 font-mono text-[11px]">
                    <Wrench className="h-3.5 w-3.5 text-sky-400" />
                    {tool.agentRole && (
                      <span className="rounded bg-violet-500/20 px-1.5 py-0.5 text-[10px] text-violet-300">
                        {tool.agentRole}
                      </span>
                    )}
                    <span className="font-semibold text-slate-200">{tool.toolName}</span>
                    <span
                      className={`rounded px-1.5 py-0.5 text-[10px] ${
                        tool.risk === 'L2'
                          ? 'bg-amber-500/20 text-amber-300'
                          : tool.risk === 'L1'
                            ? 'bg-sky-500/20 text-sky-300'
                            : 'bg-emerald-500/20 text-emerald-300'
                      }`}
                    >
                      {tool.risk}
                    </span>
                    <span className="ml-auto text-[10px] text-slate-400">
                      {tool.done ? 'done' : 'running...'}
                    </span>
                  </div>
                  {tool.result && (
                    <pre className="mt-1.5 max-h-32 overflow-auto rounded bg-slate-950 p-2 font-mono text-[10px] text-slate-400">
                      {tool.result}
                    </pre>
                  )}
                </div>
              ))}

              {streamContent && (
                <div className="flex justify-start">
                  <div className="max-w-[88%] rounded-2xl border border-slate-800 bg-slate-900/80 px-4 py-3 text-xs leading-relaxed text-slate-200">
                    <MarkdownView content={streamContent} />
                  </div>
                </div>
              )}
              <div ref={chatEndRef} />
            </div>
          )}
        </div>

        {activeKind === 'session' && (
          <div className="border-t border-slate-800 bg-slate-900/50 p-3">
            <form
              onSubmit={(e) => {
                e.preventDefault();
                void handleSend();
              }}
              className="flex items-end gap-2"
            >
              <textarea
                data-testid="session-chat-input"
                rows={2}
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && !e.shiftKey) {
                    e.preventDefault();
                    void handleSend();
                  }
                }}
                placeholder="输入故障追问（Enter 发送，Shift+Enter 换行）..."
                className="flex-1 resize-none rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-xs text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none"
              />
              {streaming ? (
                <button
                  type="button"
                  onClick={() => chatAbortRef.current?.abort()}
                  className="flex h-10 items-center gap-1 rounded-xl bg-rose-600 px-4 text-xs font-medium text-white hover:bg-rose-500"
                >
                  <Square className="h-3.5 w-3.5" />
                  停止
                </button>
              ) : (
                <button
                  type="submit"
                  disabled={!input.trim()}
                  className="flex h-10 items-center gap-1 rounded-xl bg-sky-600 px-4 text-xs font-medium text-white hover:bg-sky-500 disabled:opacity-40"
                >
                  <Send className="h-3.5 w-3.5" />
                  发送
                </button>
              )}
            </form>
          </div>
        )}

        {activeKind === 'run' && (
          <div className="follow">
            <span>{runStreaming ? '正在接收事件…' : '诊断记录'}</span>
            {activeRun?.session_id && (
              <button onClick={() => void selectSession(activeRun.session_id)}>
                进入关联会话追问 <Send size={15} />
              </button>
            )}
          </div>
        )}
      </main>

      {/* Right: Approvals/Diff/Rollback + Governance/Runbook */}
      {right && !wide && <PaneDivider side="right" />}
      <section hidden={!right} className={'review ' + (wide ? 'expanded' : '')}>
        <WorkbenchPane
          tab={panel}
          setTab={setPanel}
          wide={wide}
          expand={() => setWide(!wide)}
          close={() => {
            setRight(false);
            setWide(false);
          }}
          approvals={approvals}
          auditLogs={auditLogs}
          onApprovalUpdated={handleApprovalUpdated}
          onRefreshAudit={() => {
            void api
              .listAuditLogs(40)
              .then(setAuditLogs)
              .catch(() => {});
          }}
        />
      </section>

      {creating && (
        <div
          className="shade"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) setCreating(false);
          }}
        >
          <section role="dialog" aria-modal="true" aria-label="新建排障" className="launch space-y-3">
            <div className="flex items-center justify-between">
              <h2>新建排障</h2>
              <button title="关闭" onClick={() => setCreating(false)}>
                <X />
              </button>
            </div>
            <select
              aria-label="排障集群"
              value={draftCluster}
              onChange={(e) => setDraftCluster(e.target.value)}
            >
              <option value="">未绑定集群（离线预检）</option>
              {clusters.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name} · {c.environment}
                </option>
              ))}
            </select>
            <textarea
              autoFocus
              data-testid="run-prompt"
              rows={3}
              value={runPrompt}
              onChange={(e) => setRunPrompt(e.target.value)}
              placeholder="描述故障现象（如：checkout Pod CrashLoopBackOff，或 Alertmanager 告警 Payload）..."
              className="w-full resize-none rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-2 text-xs text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none"
            />
            <div className="grid grid-cols-2 gap-1.5">
              <input
                data-testid="run-namespace"
                value={runNamespace}
                onChange={(e) => setRunNamespace(e.target.value)}
                placeholder="namespace（可选）"
                className="rounded-md border border-slate-800 bg-slate-950 px-2 py-1 text-[11px] text-slate-100 placeholder:text-slate-600 focus:border-sky-500 focus:outline-none"
              />
              <input
                data-testid="run-target-kind"
                value={runTargetKind}
                onChange={(e) => setRunTargetKind(e.target.value)}
                placeholder="target_kind（可选）"
                className="rounded-md border border-slate-800 bg-slate-950 px-2 py-1 text-[11px] text-slate-100 placeholder:text-slate-600 focus:border-sky-500 focus:outline-none"
              />
            </div>
            <input
              data-testid="run-target-name"
              value={runTargetName}
              onChange={(e) => setRunTargetName(e.target.value)}
              placeholder="target_name（可选，用于同工作负载 In-flight 去重）"
              className="w-full rounded-md border border-slate-800 bg-slate-950 px-2 py-1 text-[11px] text-slate-100 placeholder:text-slate-600 focus:border-sky-500 focus:outline-none"
            />
            <button
              type="button"
              data-testid="start-run-button"
              disabled={startingRun || !runPrompt.trim()}
              onClick={() => void handleStartRun()}
              className="flex w-full items-center justify-center gap-1.5 rounded-lg bg-sky-600 px-3 py-2 text-xs font-medium text-white hover:bg-sky-500 disabled:opacity-40"
            >
              <Activity className="h-3.5 w-3.5" />
              <span>{startingRun ? '正在发起排障...' : '发起排障 Run'}</span>
            </button>
            <div className="space-y-1">
              {INCIDENT_PROMPTS.slice(0, 2).map((prompt) => (
                <button
                  key={prompt}
                  type="button"
                  onClick={() => setRunPrompt(prompt)}
                  className="block w-full truncate rounded border border-slate-800/80 bg-slate-950/50 px-2 py-1 text-left text-[10px] text-slate-400 hover:border-sky-700 hover:text-slate-200"
                  title={prompt}
                >
                  {prompt}
                </button>
              ))}
            </div>
            {runError && <p className="text-rose-300">{runError}</p>}
          </section>
        </div>
      )}
      <ClusterModal
        open={clusterModalOpen}
        onClose={() => setClusterModalOpen(false)}
        onCreated={(cluster) => {
          setClusters((prev) => [cluster, ...prev]);
          void handleClusterChange(cluster.id);
        }}
      />
    </div>
  );
}
