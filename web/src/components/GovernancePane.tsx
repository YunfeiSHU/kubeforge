import { useEffect, useState } from 'react';
import {
  BookOpen,
  CheckCircle2,
  FlaskConical,
  Plug,
  Plus,
  Search,
  Shield,
  Trash2,
  XCircle,
} from 'lucide-react';
import { api } from '../api';
import type { EvalReport, KnowledgeDoc, KnowledgeHit, PolicyRule } from '../types';

export function GovernancePane() {
  const [sub, setSub] = useState<'knowledge' | 'policies' | 'evals' | 'mcp'>('knowledge');

  // Knowledge state
  const [docs, setDocs] = useState<KnowledgeDoc[]>([]);
  const [searchQ, setSearchQ] = useState('');
  const [hits, setHits] = useState<KnowledgeHit[]>([]);
  const [newDoc, setNewDoc] = useState({ title: '', category: 'manifest', tags: '', content: '' });
  const [showAddDoc, setShowAddDoc] = useState(false);

  // Policy state
  const [policies, setPolicies] = useState<PolicyRule[]>([]);
  const [showAddPolicy, setShowAddPolicy] = useState(false);
  const [newPolicy, setNewPolicy] = useState<{
    name: string;
    rule_type: string;
    severity: 'ERROR' | 'WARNING';
    config_value: string;
    description: string;
  }>({
    name: '',
    rule_type: 'require_label',
    severity: 'WARNING',
    config_value: 'team',
    description: '',
  });

  // Eval state
  const [evalRunning, setEvalRunning] = useState(false);
  const [evalReport, setEvalReport] = useState<EvalReport | null>(null);

  // MCP probe state
  const [mcpResult, setMcpResult] = useState<string>('');

  const loadData = async () => {
    try {
      const [d, p] = await Promise.all([api.listKnowledge(), api.listPolicies()]);
      setDocs(d);
      setPolicies(p);
    } catch {
      // ignore initial load error
    }
  };

  useEffect(() => {
    void loadData();
  }, []);

  const handleAddDoc = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newDoc.title.trim() || !newDoc.content.trim()) return;
    const created = await api.createKnowledge(newDoc);
    setDocs((prev) => [created, ...prev]);
    setNewDoc({ title: '', category: 'manifest', tags: '', content: '' });
    setShowAddDoc(false);
  };

  const handleSearchRAG = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!searchQ.trim()) return;
    const res = await api.searchKnowledge(searchQ, 3);
    setHits(res);
  };

  const handleAddPolicy = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newPolicy.name.trim() || !newPolicy.config_value.trim()) return;
    const created = await api.createPolicy(newPolicy);
    setPolicies((prev) => [...prev, created]);
    setNewPolicy({ name: '', rule_type: 'require_label', severity: 'WARNING', config_value: 'team', description: '' });
    setShowAddPolicy(false);
  };

  const handleTogglePolicy = async (p: PolicyRule) => {
    await api.togglePolicy(p.id, !p.enabled);
    setPolicies((prev) => prev.map((x) => (x.id === p.id ? { ...x, enabled: !x.enabled } : x)));
  };

  const handleRunEval = async (mode: 'smoke' | 'agent') => {
    setEvalRunning(true);
    try {
      const rep = await api.runEvals(mode);
      setEvalReport(rep);
    } finally {
      setEvalRunning(false);
    }
  };

  const handleProbeMCP = async () => {
    const res = await api.callMCP('tools/list');
    setMcpResult(JSON.stringify(res, null, 2));
  };

  return (
    <div className="flex flex-1 flex-col overflow-hidden text-xs">
      {/* Sub-navigation pills */}
      <div className="flex flex-wrap items-center gap-1.5 border-b border-slate-800 bg-slate-900/40 px-3 py-2">
        <SubPill active={sub === 'knowledge'} onClick={() => setSub('knowledge')} icon={<BookOpen className="h-3 w-3" />} label={`RAG 知识库 (${docs.length})`} />
        <SubPill active={sub === 'policies'} onClick={() => setSub('policies')} icon={<Shield className="h-3 w-3" />} label={`合规策略 (${policies.filter((p) => p.enabled).length}/${policies.length})`} />
        <SubPill active={sub === 'evals'} onClick={() => setSub('evals')} icon={<FlaskConical className="h-3 w-3" />} label="Eval 评测" />
        <SubPill active={sub === 'mcp'} onClick={() => setSub('mcp')} icon={<Plug className="h-3 w-3" />} label="MCP 协议" />
      </div>

      {/* Sub 1: RAG Knowledge Base */}
      {sub === 'knowledge' && (
        <div className="flex-1 space-y-3 overflow-y-auto p-3">
          <div className="flex items-center gap-2">
            <form onSubmit={handleSearchRAG} className="flex flex-1 gap-1.5">
              <input
                value={searchQ}
                onChange={(e) => setSearchQ(e.target.value)}
                placeholder="测试 RAG 检索召回（例如：Operator Finalizer / Redis 安全）..."
                className="flex-1 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100 focus:border-sky-500 focus:outline-none"
              />
              <button type="submit" className="flex items-center gap-1 rounded-lg bg-slate-800 px-2.5 py-1.5 text-sky-300 hover:bg-slate-700">
                <Search className="h-3.5 w-3.5" />
                检索
              </button>
            </form>
            <button
              onClick={() => setShowAddDoc((v) => !v)}
              className="flex items-center gap-1 rounded-lg bg-sky-600 px-2.5 py-1.5 font-medium text-white hover:bg-sky-500"
            >
              <Plus className="h-3.5 w-3.5" />
              录入规范
            </button>
          </div>

          {hits.length > 0 && (
            <div className="rounded-lg border border-sky-800/60 bg-sky-950/20 p-2.5">
              <div className="mb-1.5 font-semibold text-sky-300">RAG 召回结果（Top {hits.length}，将自动注入 Agent Prompt）</div>
              <div className="space-y-1.5">
                {hits.map((h) => (
                  <div key={h.doc_id} className="rounded border border-slate-800 bg-slate-950/80 p-2">
                    <div className="flex items-center justify-between font-medium text-slate-200">
                      <span>[{h.category}] {h.title}</span>
                      <span className="font-mono text-[10px] text-emerald-400">score={h.score}</span>
                    </div>
                    <p className="mt-1 whitespace-pre-wrap text-[11px] text-slate-400">{h.snippet}</p>
                  </div>
                ))}
              </div>
            </div>
          )}

          {showAddDoc && (
            <form onSubmit={handleAddDoc} className="space-y-2 rounded-lg border border-slate-700 bg-slate-900 p-3">
              <div className="grid grid-cols-2 gap-2">
                <input
                  value={newDoc.title}
                  onChange={(e) => setNewDoc({ ...newDoc, title: e.target.value })}
                  placeholder="规范标题（如：内部镜像与标签规范）"
                  required
                  className="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
                />
                <select
                  value={newDoc.category}
                  onChange={(e) => setNewDoc({ ...newDoc, category: e.target.value })}
                  className="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
                >
                  <option value="manifest">manifest</option>
                  <option value="operator">operator</option>
                  <option value="security">security</option>
                  <option value="helm">helm</option>
                </select>
              </div>
              <input
                value={newDoc.tags}
                onChange={(e) => setNewDoc({ ...newDoc, tags: e.target.value })}
                placeholder="关键词标签（逗号分隔，如：ingress,tls,gateway）"
                className="w-full rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
              />
              <textarea
                rows={4}
                value={newDoc.content}
                onChange={(e) => setNewDoc({ ...newDoc, content: e.target.value })}
                placeholder="团队 K8s 工程规范或模板要求..."
                required
                className="w-full rounded border border-slate-700 bg-slate-950 p-2 text-slate-100"
              />
              <div className="flex justify-end gap-2">
                <button type="button" onClick={() => setShowAddDoc(false)} className="rounded border border-slate-700 px-3 py-1 text-slate-400">
                  取消
                </button>
                <button type="submit" className="rounded bg-sky-600 px-3 py-1 font-medium text-white">
                  保存到知识库
                </button>
              </div>
            </form>
          )}

          <div className="space-y-2">
            {docs.map((d) => (
              <div key={d.id} className="rounded-lg border border-slate-800 bg-slate-900/50 p-3">
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <span className="mr-2 rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-sky-300">
                      {d.category}
                    </span>
                    <span className="font-semibold text-slate-100">{d.title}</span>
                  </div>
                  <button
                    onClick={async () => {
                      await api.deleteKnowledge(d.id);
                      setDocs((prev) => prev.filter((x) => x.id !== d.id));
                    }}
                    className="text-slate-500 hover:text-rose-400"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
                {d.tags && <div className="mt-1 font-mono text-[10px] text-slate-500">tags: {d.tags}</div>}
                <p className="mt-1.5 whitespace-pre-wrap text-[11px] leading-relaxed text-slate-300">{d.content}</p>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Sub 2: Policy Engine */}
      {sub === 'policies' && (
        <div className="flex-1 space-y-3 overflow-y-auto p-3">
          <div className="flex items-center justify-between">
            <span className="text-slate-400">启用的策略将在 YAML 校验、Dry-Run 与 L2 审批门禁中实时生效</span>
            <button
              onClick={() => setShowAddPolicy((v) => !v)}
              className="flex items-center gap-1 rounded-lg bg-sky-600 px-2.5 py-1.5 font-medium text-white hover:bg-sky-500"
            >
              <Plus className="h-3.5 w-3.5" />
              新增策略
            </button>
          </div>

          {showAddPolicy && (
            <form onSubmit={handleAddPolicy} className="space-y-2 rounded-lg border border-slate-700 bg-slate-900 p-3">
              <div className="grid grid-cols-2 gap-2">
                <input
                  value={newPolicy.name}
                  onChange={(e) => setNewPolicy({ ...newPolicy, name: e.target.value })}
                  placeholder="策略名（如：require-team-label）"
                  required
                  className="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
                />
                <select
                  value={newPolicy.rule_type}
                  onChange={(e) => setNewPolicy({ ...newPolicy, rule_type: e.target.value })}
                  className="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
                >
                  <option value="require_label">require_label（必须含标签）</option>
                  <option value="forbid_service_type">forbid_service_type（禁止 Service 类型）</option>
                  <option value="allowed_registry">allowed_registry（镜像仓库白名单）</option>
                  <option value="min_replicas">min_replicas（最小副本数）</option>
                  <option value="require_pdb">require_pdb（高可用工作负载必配 PDB）</option>
                </select>
              </div>
              <div className="grid grid-cols-2 gap-2">
                <input
                  value={newPolicy.config_value}
                  onChange={(e) => setNewPolicy({ ...newPolicy, config_value: e.target.value })}
                  placeholder="规则参数（如 team / NodePort / ghcr.io/ / 2）"
                  required
                  className="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
                />
                <select
                  value={newPolicy.severity}
                  onChange={(e) => setNewPolicy({ ...newPolicy, severity: e.target.value as 'ERROR' | 'WARNING' })}
                  className="rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
                >
                  <option value="WARNING">WARNING（告警提示）</option>
                  <option value="ERROR">ERROR（阻断 L2 审批）</option>
                </select>
              </div>
              <input
                value={newPolicy.description}
                onChange={(e) => setNewPolicy({ ...newPolicy, description: e.target.value })}
                placeholder="策略说明..."
                className="w-full rounded border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-slate-100"
              />
              <div className="flex justify-end gap-2">
                <button type="button" onClick={() => setShowAddPolicy(false)} className="rounded border border-slate-700 px-3 py-1 text-slate-400">
                  取消
                </button>
                <button type="submit" className="rounded bg-sky-600 px-3 py-1 font-medium text-white">
                  创建策略
                </button>
              </div>
            </form>
          )}

          <div className="space-y-2">
            {policies.map((p) => (
              <div key={p.id} className="rounded-lg border border-slate-800 bg-slate-900/50 p-3">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <input
                      type="checkbox"
                      checked={p.enabled}
                      onChange={() => void handleTogglePolicy(p)}
                      className="h-3.5 w-3.5 accent-sky-500"
                    />
                    <span className="font-mono font-semibold text-slate-100">{p.name}</span>
                    <span
                      className={`rounded px-1.5 py-0.5 font-mono text-[10px] ${
                        p.severity === 'ERROR' ? 'bg-rose-500/20 text-rose-300' : 'bg-amber-500/20 text-amber-300'
                      }`}
                    >
                      {p.severity}
                    </span>
                  </div>
                  <button
                    onClick={async () => {
                      await api.deletePolicy(p.id);
                      setPolicies((prev) => prev.filter((x) => x.id !== p.id));
                    }}
                    className="text-slate-500 hover:text-rose-400"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
                <div className="mt-1 font-mono text-[11px] text-sky-400">
                  {p.rule_type} = <code>{p.config_value}</code>
                </div>
                {p.description && <p className="mt-1 text-[11px] text-slate-400">{p.description}</p>}
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Sub 3: Agent Eval Benchmark Suite */}
      {sub === 'evals' && (
        <div className="flex-1 space-y-3 overflow-y-auto p-3">
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-slate-800 bg-slate-900/60 p-3">
            <div>
              <div className="font-semibold text-slate-100">K8s Dev Agent 双轨质量基准评测</div>
              <div className="mt-0.5 text-[11px] text-slate-400">
                支持秒级「系统冒烟自检」与真实驱动 <code className="text-sky-400">agent.Engine</code> 的「Agent 端到端评测（含注入攻防与多专家 Handoff）」。
              </div>
            </div>
            <div className="flex items-center gap-1.5">
              <button
                onClick={() => void handleRunEval('smoke')}
                disabled={evalRunning}
                className="shrink-0 rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
              >
                {evalRunning ? '运行中...' : '系统冒烟 (Smoke)'}
              </button>
              <button
                onClick={() => void handleRunEval('agent')}
                disabled={evalRunning}
                className="shrink-0 rounded-lg bg-emerald-600 px-3 py-1.5 font-medium text-white hover:bg-emerald-500 disabled:opacity-50"
              >
                {evalRunning ? '运行中...' : '运行 Agent Eval'}
              </button>
            </div>
          </div>

          {evalReport && (
            <div className="space-y-2.5">
              <div className="flex items-center justify-between text-[11px] text-slate-400">
                <span>
                  模式: <code className="text-sky-300">{evalReport.mode || 'smoke'}</code>
                </span>
                <span>
                  Provider: <code className="text-slate-200">{evalReport.provider_name || 'default'}</code>
                  {evalReport.total_tokens ? ` · Tokens: ${evalReport.total_tokens}` : ''}
                </span>
              </div>
              <div className="grid grid-cols-3 gap-2">
                <MetricCard label="Pass Rate" value={`${evalReport.pass_rate.toFixed(0)}%`} highlight="emerald" />
                <MetricCard label="Passed Cases" value={`${evalReport.passed_cases} / ${evalReport.total_cases}`} highlight="sky" />
                <MetricCard label="Total Latency" value={`${evalReport.total_ms} ms`} highlight="slate" />
              </div>

              <div className="space-y-2">
                {evalReport.cases.map((c) => (
                  <div key={c.id} className="rounded-lg border border-slate-800 bg-slate-900/50 p-2.5">
                    <div className="flex items-center justify-between">
                      <div className="flex items-center gap-2 font-medium text-slate-100">
                        {c.passed ? (
                          <CheckCircle2 className="h-4 w-4 text-emerald-400" />
                        ) : (
                          <XCircle className="h-4 w-4 text-rose-400" />
                        )}
                        <span>{c.name}</span>
                      </div>
                      <span className="font-mono text-[10px] text-slate-500">{c.duration_ms}ms</span>
                    </div>
                    <p className="mt-1 pl-6 font-mono text-[11px] text-slate-400">{c.detail}</p>
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      {/* Sub 4: MCP Ecosystem */}
      {sub === 'mcp' && (
        <div className="flex-1 space-y-3 overflow-y-auto p-3">
          <div className="rounded-lg border border-slate-800 bg-slate-900/60 p-3">
            <div className="font-semibold text-slate-100">MCP Server（Model Context Protocol v2024-11-05）</div>
            <p className="mt-1 text-[11px] text-slate-400">
              外部 AI IDE（Antigravity / Cursor / Claude Desktop）可直接挂载本平台的 K8s 校验、Operator 脚手架、AST 审查、沙箱测试与 RAG 知识检索能力。
            </p>
            <div className="mt-2.5 space-y-2">
              <div>
                <div className="mb-1 text-[11px] text-slate-300">1. HTTP JSON-RPC Endpoint</div>
                <pre className="rounded bg-slate-950 p-2 font-mono text-[11px] text-sky-300">
                  POST http://127.0.0.1:8080/mcp
                </pre>
              </div>
              <div>
                <div className="mb-1 text-[11px] text-slate-300">2. Stdio MCP Server 配置示例（`cmd/mcp`）</div>
                <pre className="overflow-x-auto rounded bg-slate-950 p-2 font-mono text-[11px] text-slate-300">{`{
  "mcpServers": {
    "kubeforge": {
      "command": "bin/kubeforge-mcp.exe",
      "args": []
    }
  }
}`}</pre>
              </div>
            </div>
            <button
              onClick={handleProbeMCP}
              className="mt-3 rounded-lg bg-sky-600 px-3 py-1.5 font-medium text-white hover:bg-sky-500"
            >
              在线测试 MCP tools/list
            </button>
          </div>

          {mcpResult && (
            <pre className="max-h-72 overflow-auto rounded-lg border border-slate-800 bg-slate-950 p-3 font-mono text-[11px] text-emerald-300">
              {mcpResult}
            </pre>
          )}
        </div>
      )}
    </div>
  );
}

function SubPill({
  active,
  onClick,
  icon,
  label,
}: {
  active: boolean;
  onClick: () => void;
  icon: React.ReactNode;
  label: string;
}) {
  return (
    <button
      onClick={onClick}
      className={`flex items-center gap-1 rounded-md px-2.5 py-1 text-[11px] font-medium transition ${
        active ? 'bg-sky-600 text-white' : 'bg-slate-800/70 text-slate-400 hover:text-slate-200'
      }`}
    >
      {icon}
      <span>{label}</span>
    </button>
  );
}

function MetricCard({ label, value, highlight }: { label: string; value: string; highlight: string }) {
  const color =
    highlight === 'emerald' ? 'text-emerald-400' : highlight === 'sky' ? 'text-sky-400' : 'text-slate-200';
  return (
    <div className="rounded-lg border border-slate-800 bg-slate-900/60 p-2.5 text-center">
      <div className="text-[10px] uppercase tracking-wider text-slate-500">{label}</div>
      <div className={`mt-1 font-mono text-base font-bold ${color}`}>{value}</div>
    </div>
  );
}
