import { useEffect, useRef, useState } from 'react';
import {
  Bot,
  Boxes,
  MessageSquarePlus,
  Plus,
  Send,
  Server,
  Square,
  Trash2,
  Wrench,
  CheckCircle2,
  Sparkles,
  Wifi,
} from 'lucide-react';
import { api } from './api';
import { ClusterModal } from './components/ClusterModal';
import { MarkdownView } from './components/MarkdownView';
import { WorkbenchPane } from './components/WorkbenchPane';
import type {
  ApprovalRequest,
  AuditLog,
  ChatMessage,
  Cluster,
  HealthInfo,
  RiskLevel,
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

const STARTER_PROMPTS = [
  '帮我开发一个 RedisCluster Operator（CRD + 带 Finalizer 的 Reconciler + Validating Webhook + 单元测试），并在沙箱跑通 go vet 和 go test',
  '帮我生成一个生产级 Redis Deployment、Service 和 PDB（含探针与非 Root 安全上下文），并提交 L2 审批',
  '检查当前接入集群的命名空间、StorageClass 以及最近告警事件',
];

export default function App() {
  const [health, setHealth] = useState<HealthInfo | null>(null);
  const [clusters, setClusters] = useState<Cluster[]>([]);
  const [clusterStatus, setClusterStatus] = useState<Record<string, string>>({});
  const [sessions, setSessions] = useState<Session[]>([]);
  const [activeSessionId, setActiveSessionId] = useState<string>('');
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [approvals, setApprovals] = useState<ApprovalRequest[]>([]);
  const [auditLogs, setAuditLogs] = useState<AuditLog[]>([]);
  const [activeYAML, setActiveYAML] = useState<string>(
    '# 生成或选中 K8s Manifest 后，将在此实时展示并支持静态安全校验\n'
  );

  // Composer & Streaming State
  const [input, setInput] = useState('');
  const [streaming, setStreaming] = useState(false);
  const [statusText, setStatusText] = useState('');
  const [streamContent, setStreamContent] = useState('');
  const [liveTools, setLiveTools] = useState<LiveToolTrace[]>([]);
  const [activeAgentRole, setActiveAgentRole] = useState('');
  const [workspaceRefresh, setWorkspaceRefresh] = useState(0);
  const [clusterModalOpen, setClusterModalOpen] = useState(false);
  const [selectedClusterId, setSelectedClusterId] = useState('');
  const [selectedMode, setSelectedMode] = useState<SessionMode>('auto');

  const abortRef = useRef<AbortController | null>(null);
  const chatEndRef = useRef<HTMLDivElement | null>(null);

  const loadInitial = async () => {
    try {
      const [h, cs, ss, logs] = await Promise.all([
        api.health(),
        api.listClusters(),
        api.listSessions(),
        api.listAuditLogs(40),
      ]);
      setHealth(h);
      setClusters(cs);
      setSessions(ss);
      setAuditLogs(logs);
      if (ss.length > 0 && !activeSessionId) {
        await selectSession(ss[0].id);
      }
    } catch {
      // backend might still be starting
    }
  };

  useEffect(() => {
    void loadInitial();
  }, []);

  useEffect(() => {
    chatEndRef.current?.scrollIntoView({ behavior: 'smooth' });
  }, [messages, streamContent, liveTools]);

  const selectSession = async (id: string) => {
    setActiveSessionId(id);
    const detail = await api.getSession(id);
    setSelectedMode(detail.session.mode ?? 'auto');
    setSelectedClusterId(detail.session.cluster_id ?? '');
    setMessages(detail.messages ?? []);
    setApprovals(detail.approvals ?? []);
    const lastArtifact = [...(detail.messages ?? [])].reverse().find((m) => m.artifact_yaml)?.artifact_yaml;
    if (lastArtifact) {
      setActiveYAML(lastArtifact);
    } else if (detail.approvals && detail.approvals.length > 0) {
      setActiveYAML(detail.approvals[0].manifest_yaml);
    }
  };

  const handleCreateSession = async () => {
    const sess = await api.createSession({
      title: 'New K8s Dev Session',
      cluster_id: selectedClusterId,
      mode: selectedMode,
    });
    setSessions((prev) => [sess, ...prev]);
    await selectSession(sess.id);
    return sess;
  };

  const handleModeChange = async (mode: SessionMode) => {
    setSelectedMode(mode);
    if (!activeSessionId) return;
    const updated = await api.updateSession(activeSessionId, { mode });
    setSessions((prev) => prev.map((s) => (s.id === updated.id ? updated : s)));
  };

  const handleClusterChange = async (clusterId: string) => {
    setSelectedClusterId(clusterId);
    if (!activeSessionId) return;
    const updated = await api.updateSession(activeSessionId, { cluster_id: clusterId });
    setSessions((prev) => prev.map((s) => (s.id === updated.id ? updated : s)));
  };

  const handleDeleteSession = async (id: string) => {
    await api.deleteSession(id);
    setSessions((prev) => prev.filter((s) => s.id !== id));
    if (activeSessionId === id) {
      setActiveSessionId('');
      setMessages([]);
      setApprovals([]);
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
    if (!text || streaming) return;

    let targetSessionId = activeSessionId;
    if (!targetSessionId) {
      const created = await handleCreateSession();
      targetSessionId = created.id;
    }

    setInput('');
    setStreaming(true);
    setStatusText('Initializing ReAct loop...');
    setStreamContent('');
    setLiveTools([]);

    // Optimistic user bubble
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
    abortRef.current = controller;

    try {
      await api.streamChat(
        targetSessionId,
        text,
        (ev) => {
          if (ev.agent_role) {
            setActiveAgentRole(ev.agent_role);
          }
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
            case 'artifact':
              if (ev.content) setActiveYAML(ev.content);
              break;
            case 'approval':
              if (ev.approval) {
                setApprovals((prev) => [ev.approval!, ...prev]);
              }
              break;
            case 'workspace_changed':
              setWorkspaceRefresh((n) => n + 1);
              break;
            case 'error':
              setStatusText(`Error: ${ev.content}`);
              break;
          }
        },
        controller.signal
      );
      await selectSession(targetSessionId);
      const [ss, logs] = await Promise.all([api.listSessions(), api.listAuditLogs(40)]);
      setSessions(ss);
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
      abortRef.current = null;
    }
  };

  const activeSession = sessions.find((s) => s.id === activeSessionId);

  return (
    <div className="flex h-screen w-screen overflow-hidden bg-slate-950 text-slate-100">
      {/* Left Sidebar: Clusters + Sessions */}
      <aside className="flex w-72 shrink-0 flex-col border-r border-slate-800 bg-slate-900/50">
        {/* Brand */}
        <div className="border-b border-slate-800 px-4 py-3.5">
          <div className="flex items-center gap-2">
            <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500/20 text-sky-400">
              <Boxes className="h-5 w-5" />
            </div>
            <div>
              <h1 className="text-sm font-bold tracking-tight text-slate-100">KubeForge Agent</h1>
              <p className="text-[11px] text-slate-400">K8s Cloud-Native Dev Platform</p>
            </div>
          </div>
          {health && (
            <div className="mt-2.5 flex items-center gap-1.5 rounded-md border border-slate-800 bg-slate-950/70 px-2 py-1 text-[10px] text-slate-400">
              <span className="h-1.5 w-1.5 rounded-full bg-emerald-400" />
              <span className="truncate">{health.llm_provider}</span>
              <span className="ml-auto font-mono text-slate-500">{health.db_driver}</span>
            </div>
          )}
        </div>

        {/* Clusters Section */}
        <div className="border-b border-slate-800 p-3">
          <div className="mb-2 flex items-center justify-between">
            <span className="text-[11px] font-semibold uppercase tracking-wider text-slate-400">
              K8s 集群 ({clusters.length})
            </span>
            <button
              onClick={() => setClusterModalOpen(true)}
              className="flex items-center gap-1 rounded bg-slate-800 px-2 py-0.5 text-[11px] text-sky-300 hover:bg-slate-700"
            >
              <Plus className="h-3 w-3" />
              接入
            </button>
          </div>
          {clusters.length === 0 ? (
            <p className="rounded-lg border border-dashed border-slate-800 p-2.5 text-[11px] text-slate-500">
              未接入集群（支持离线编写与静态校验，接入 Kind/Dev 集群后解锁实时 Dry-Run & Apply）
            </p>
          ) : (
            <div className="max-h-36 space-y-1.5 overflow-y-auto">
              {clusters.map((c) => (
                <div key={c.id} className="rounded-lg border border-slate-800 bg-slate-950/60 p-2 text-xs">
                  <div className="flex items-center justify-between">
                    <div className="flex items-center gap-1.5 truncate font-medium text-slate-200">
                      <Server className="h-3 w-3 shrink-0 text-sky-400" />
                      <span className="truncate">{c.name}</span>
                    </div>
                    <span className="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-300">
                      {c.environment}
                    </span>
                  </div>
                  <div className="mt-1 space-y-0.5 text-[10px] text-slate-500">
                    <div className="truncate font-mono text-slate-400" title={c.server_url || c.context_name}>
                      ctx: <span className="text-sky-300">{c.context_name || '(unpinned)'}</span>
                      {c.server_url ? ` · ${c.server_url.replace(/^https?:\/\//, '')}` : ''}
                    </div>
                    <div className="flex items-center justify-between">
                      <span>ns: {c.namespace}</span>
                      <div className="flex items-center gap-2">
                        <button
                          onClick={() => handleTestCluster(c.id)}
                          className="flex items-center gap-0.5 text-sky-400 hover:underline"
                        >
                          <Wifi className="h-2.5 w-2.5" />
                          测试
                        </button>
                        <button
                          onClick={async () => {
                            await api.deleteCluster(c.id);
                            setClusters((prev) => prev.filter((x) => x.id !== c.id));
                          }}
                          className="text-slate-500 hover:text-rose-400"
                        >
                          <Trash2 className="h-3 w-3" />
                        </button>
                      </div>
                    </div>
                  </div>
                  {clusterStatus[c.id] && (
                    <div className="mt-1 truncate font-mono text-[10px] text-slate-400">
                      {clusterStatus[c.id]}
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>

        {/* New Session Button */}
        <div className="border-b border-slate-800 p-3">
          <button
            onClick={() => void handleCreateSession()}
            className="flex w-full items-center justify-center gap-1.5 rounded-lg bg-sky-600 px-3 py-2 text-xs font-medium text-white hover:bg-sky-500"
          >
            <MessageSquarePlus className="h-3.5 w-3.5" />
            <span>新建研发会话</span>
          </button>
        </div>

        {/* Session List */}
        <div className="flex-1 space-y-1 overflow-y-auto p-2">
          {sessions.map((s) => (
            <div
              key={s.id}
              onClick={() => void selectSession(s.id)}
              className={`group flex cursor-pointer items-center justify-between rounded-lg px-2.5 py-2 text-xs transition ${
                activeSessionId === s.id
                  ? 'bg-slate-800 text-slate-100'
                  : 'text-slate-400 hover:bg-slate-800/50 hover:text-slate-200'
              }`}
            >
              <div className="min-w-0">
                <div className="truncate font-medium">{s.title}</div>
                <div className="text-[10px] text-slate-500">{s.mode}</div>
              </div>
              <button
                onClick={(e) => {
                  e.stopPropagation();
                  void handleDeleteSession(s.id);
                }}
                className="opacity-0 text-slate-500 hover:text-rose-400 group-hover:opacity-100"
              >
                <Trash2 className="h-3.5 w-3.5" />
              </button>
            </div>
          ))}
        </div>
      </aside>

      {/* Center: Agent Chat & ReAct Timeline */}
      <main className="flex min-w-0 flex-1 flex-col">
        <header className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 bg-slate-900/40 px-4 py-2 text-xs">
          <div className="flex min-w-0 items-center gap-2">
            <Bot className="h-4 w-4 shrink-0 text-sky-400" />
            <span className="truncate font-semibold text-slate-100">
              {activeSession ? activeSession.title : 'KubeForge Agent 工作区'}
            </span>
            {activeAgentRole && (
              <span className="shrink-0 rounded bg-violet-500/20 px-2 py-0.5 font-mono text-[10px] text-violet-300">
                {activeAgentRole}
              </span>
            )}
          </div>
          <div className="flex items-center gap-2">
            <select
              value={selectedMode}
              onChange={(e) => void handleModeChange(e.target.value as SessionMode)}
              disabled={streaming}
              title="实时切换当前会话的 Agent 路由模式"
              className="rounded-md border border-slate-700 bg-slate-950 px-2 py-1 text-[11px] text-slate-200 focus:border-sky-500 focus:outline-none disabled:opacity-50"
            >
              <option value="auto">智能路由 (Auto)</option>
              <option value="operator">锁定 Operator / CRD</option>
              <option value="manifest">锁定 Manifest / Helm</option>
              <option value="debug">锁定只读诊断 (Debug)</option>
            </select>
            <select
              value={selectedClusterId}
              onChange={(e) => void handleClusterChange(e.target.value)}
              disabled={streaming}
              title="实时切换当前会话绑定的 K8s 目标集群"
              className="rounded-md border border-slate-700 bg-slate-950 px-2 py-1 text-[11px] text-slate-200 focus:border-sky-500 focus:outline-none disabled:opacity-50"
            >
              <option value="">离线模式（无集群）</option>
              {clusters.map((c) => (
                <option key={c.id} value={c.id}>
                  集群: {c.name} ({c.environment})
                </option>
              ))}
            </select>
          </div>
        </header>
        {statusText && (
          <div className="border-b border-slate-800/80 bg-slate-900/30 px-4 py-1 font-mono text-[11px] text-sky-400">
            <span className="animate-pulse">{statusText}</span>
          </div>
        )}

        <div className="flex-1 space-y-4 overflow-y-auto p-4">
          {messages.length === 0 && !streaming && (
            <div className="mx-auto mt-12 max-w-xl text-center">
              <Sparkles className="mx-auto mb-3 h-10 w-10 text-sky-400" />
              <h2 className="text-lg font-semibold text-slate-100">K8s 云原生研发智能体</h2>
              <p className="mt-1 text-xs text-slate-400">
                支持自动感知集群上下文、生成生产级 Manifest/Helm/Operator 代码、执行静态安全校验与 Server-Side Dry-Run，并通过 L2 审批门禁安全交付。
              </p>
              <div className="mt-6 space-y-2 text-left">
                {STARTER_PROMPTS.map((p, idx) => (
                  <button
                    key={idx}
                    onClick={() => void handleSend(p)}
                    className="block w-full rounded-xl border border-slate-800 bg-slate-900/60 px-4 py-3 text-xs text-slate-300 transition hover:border-sky-500/60 hover:bg-slate-900"
                  >
                    {p}
                  </button>
                ))}
              </div>
            </div>
          )}

          {messages.map((m) => {
            if (m.role === 'tool') {
              return (
                <details
                  key={m.id}
                  className="rounded-lg border border-slate-800 bg-slate-900/40 px-3 py-2 text-xs text-slate-400"
                >
                  <summary className="flex cursor-pointer items-center gap-2 font-mono text-[11px] text-slate-300">
                    <Wrench className="h-3.5 w-3.5 text-sky-400" />
                    <span>Tool: {m.tool_name}</span>
                    <CheckCircle2 className="ml-auto h-3.5 w-3.5 text-emerald-400" />
                  </summary>
                  <pre className="mt-2 max-h-48 overflow-auto rounded bg-slate-950 p-2 font-mono text-[11px] text-slate-400">
                    {m.content}
                  </pre>
                </details>
              );
            }
            const isUser = m.role === 'user';
            return (
              <div key={m.id} className={`flex ${isUser ? 'justify-end' : 'justify-start'}`}>
                <div
                  className={`max-w-[88%] rounded-2xl px-4 py-3 text-xs leading-relaxed ${
                    isUser
                      ? 'whitespace-pre-wrap bg-sky-600 text-white'
                      : 'border border-slate-800 bg-slate-900/80 text-slate-200'
                  }`}
                >
                  {isUser ? m.content : <MarkdownView content={m.content} onLoadYAML={setActiveYAML} />}
                </div>
              </div>
            );
          })}

          {/* Live Tool Trace Cards */}
          {liveTools.map((t, i) => (
            <div key={i} className="rounded-lg border border-sky-900/60 bg-slate-900/70 p-2.5 text-xs">
              <div className="flex items-center gap-2 font-mono text-[11px]">
                <Wrench className="h-3.5 w-3.5 text-sky-400" />
                {t.agentRole && (
                  <span className="rounded bg-violet-500/20 px-1.5 py-0.5 text-[10px] text-violet-300">
                    {t.agentRole}
                  </span>
                )}
                <span className="font-semibold text-slate-200">{t.toolName}</span>
                <span
                  className={`rounded px-1.5 py-0.5 text-[10px] ${
                    t.risk === 'L2'
                      ? 'bg-amber-500/20 text-amber-300'
                      : t.risk === 'L1'
                      ? 'bg-sky-500/20 text-sky-300'
                      : 'bg-emerald-500/20 text-emerald-300'
                  }`}
                >
                  {t.risk}
                </span>
                <span className="ml-auto text-[10px] text-slate-400">{t.done ? 'done' : 'running...'}</span>
              </div>
              {t.result && (
                <pre className="mt-1.5 max-h-32 overflow-auto rounded bg-slate-950 p-2 font-mono text-[10px] text-slate-400">
                  {t.result}
                </pre>
              )}
            </div>
          ))}

          {/* Live Streaming Assistant Response */}
          {streamContent && (
            <div className="flex justify-start">
              <div className="max-w-[88%] rounded-2xl border border-slate-800 bg-slate-900/80 px-4 py-3 text-xs leading-relaxed text-slate-200">
                <MarkdownView content={streamContent} onLoadYAML={setActiveYAML} />
              </div>
            </div>
          )}

          <div ref={chatEndRef} />
        </div>

        {/* Input Composer */}
        <div className="border-t border-slate-800 bg-slate-900/50 p-3">
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void handleSend();
            }}
            className="flex items-end gap-2"
          >
            <textarea
              rows={2}
              value={input}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault();
                  void handleSend();
                }
              }}
              placeholder="输入 K8s 开发需求（Enter 发送，Shift+Enter 换行）..."
              className="flex-1 resize-none rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-xs text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none"
            />
            {streaming ? (
              <button
                type="button"
                onClick={() => abortRef.current?.abort()}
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
      </main>

      {/* Right Workbench Pane */}
      <section className="w-[46%] min-w-[440px] max-w-[720px] shrink-0">
        <WorkbenchPane
          activeYAML={activeYAML}
          onChangeYAML={setActiveYAML}
          approvals={approvals}
          auditLogs={auditLogs}
          workspaceRefresh={workspaceRefresh}
          onApprovalUpdated={(updated) => {
            setApprovals((prev) => prev.map((a) => (a.id === updated.id ? updated : a)));
          }}
          onRetryApprovalWithAgent={(approval) => {
            const prompt = `上次 L2 审批执行失败（${approval.summary}，namespace=${approval.namespace}）。错误信息：\n${approval.execution_output || 'unknown error'}\n\n请根据错误根因修正该 YAML，重新运行 manifest_validate 和 manifest_dry_run_diff，并提交新的 L2 审批单。`;
            void handleSend(prompt);
          }}
          onRefreshAudit={() => {
            void api.listAuditLogs(40).then(setAuditLogs);
          }}
        />
      </section>

      <ClusterModal
        open={clusterModalOpen}
        onClose={() => setClusterModalOpen(false)}
        onCreated={(c) => {
          setClusters((prev) => [c, ...prev]);
          void handleClusterChange(c.id);
        }}
      />
    </div>
  );
}
