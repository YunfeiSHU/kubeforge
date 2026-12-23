import { useEffect, useMemo, useState } from 'react';
import {
  BookOpen,
  CheckCircle2,
  HelpCircle,
  History,
  RefreshCw,
  Shield,
  ShieldAlert,
  Tag,
} from 'lucide-react';
import { api } from '../api';
import type { AuditLog, KnowledgeDoc, PolicyRule } from '../types';

interface Props {
  auditLogs: AuditLog[];
  onRefreshAudit: () => void;
}

function splitPatterns(doc: KnowledgeDoc): string[] {
  const raw = doc.symptom_patterns?.trim() || doc.tags?.trim() || '';
  if (!raw) return [];
  return Array.from(
    new Set(
      raw
        .split(/[,，;；]/)
        .map((item) => item.trim())
        .filter(Boolean)
    )
  );
}

export function GovernancePane({ auditLogs, onRefreshAudit }: Props) {
  const [sub, setSub] = useState<'runbooks' | 'policies' | 'audit'>('runbooks');
  const [docs, setDocs] = useState<KnowledgeDoc[]>([]);
  const [policies, setPolicies] = useState<PolicyRule[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  const [policyError, setPolicyError] = useState('');
  const [busyPolicyId, setBusyPolicyId] = useState('');

  const loadData = async () => {
    setLoading(true);
    setLoadError('');
    try {
      const [knowledgeDocs, policyRules] = await Promise.all([api.listKnowledge(), api.listPolicies()]);
      setDocs(knowledgeDocs);
      setPolicies(policyRules);
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    void loadData();
  }, []);

  const runbooks = useMemo(
    () => docs.filter((doc) => doc.category === 'incident'),
    [docs]
  );
  const otherDocs = useMemo(
    () => docs.filter((doc) => doc.category !== 'incident'),
    [docs]
  );
  const enabledPolicies = policies.filter((policy) => policy.enabled).length;

  const handleTogglePolicy = async (policy: PolicyRule) => {
    setBusyPolicyId(policy.id);
    setPolicyError('');
    try {
      await api.togglePolicy(policy.id, !policy.enabled);
      setPolicies((prev) =>
        prev.map((item) => (item.id === policy.id ? { ...item, enabled: !item.enabled } : item))
      );
    } catch (err) {
      setPolicyError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyPolicyId('');
    }
  };

  return (
    <div className="flex flex-1 flex-col overflow-hidden text-xs" data-testid="governance-pane">
      <div className="flex flex-wrap items-center gap-1.5 border-b border-slate-800 bg-slate-900/40 px-3 py-2">
        <SubPill
          active={sub === 'runbooks'}
          onClick={() => setSub('runbooks')}
          icon={<BookOpen className="h-3 w-3" />}
          label={`Incident Runbooks (${runbooks.length || docs.length})`}
          testId="governance-sub-runbooks"
        />
        <SubPill
          active={sub === 'policies'}
          onClick={() => setSub('policies')}
          icon={<Shield className="h-3 w-3" />}
          label={`合规策略 (${enabledPolicies}/${policies.length})`}
          testId="governance-sub-policies"
        />
        <SubPill
          active={sub === 'audit'}
          onClick={() => {
            setSub('audit');
            onRefreshAudit();
          }}
          icon={<History className="h-3 w-3" />}
          label={`审计日志 (${auditLogs.length})`}
          testId="governance-sub-audit"
        />
        <button
          type="button"
          onClick={() => void loadData()}
          title="刷新知识库与合规策略"
          className="ml-auto rounded-md border border-slate-700 bg-slate-900 p-1.5 text-slate-400 hover:text-sky-300"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? 'animate-spin' : ''}`} />
        </button>
      </div>

      {loadError && (
        <div className="mx-3 mt-3 rounded-md border border-rose-800 bg-rose-950/40 px-3 py-2 text-rose-200">
          加载失败：{loadError}
        </div>
      )}

      {sub === 'runbooks' && (
        <div className="flex-1 space-y-3 overflow-y-auto p-3" data-testid="runbook-list">
          <div className="flex items-center justify-between">
            <div>
              <div className="font-semibold text-slate-100">结构化 Incident Runbook</div>
              <p className="mt-0.5 text-[11px] text-slate-500">
                按症状模式召回，展示适用范围与排除规则，供确定性 Preflight 与排障推理使用。
              </p>
            </div>
            <span className="rounded border border-slate-700 bg-slate-900 px-2 py-0.5 font-mono text-[10px] text-sky-300">
              {runbooks.length || docs.length} 份
            </span>
          </div>

          {loading && docs.length === 0 ? (
            <div className="rounded-lg border border-dashed border-slate-800 px-4 py-8 text-center text-slate-500">
              正在加载知识库...
            </div>
          ) : (runbooks.length > 0 ? runbooks : docs).length === 0 ? (
            <div className="rounded-lg border border-dashed border-slate-800 px-4 py-8 text-center text-slate-500">
              暂无 Incident Runbook。
            </div>
          ) : (
            <div className="space-y-2.5">
              {(runbooks.length > 0 ? runbooks : docs).map((doc) => (
                <RunbookCard key={doc.id} doc={doc} />
              ))}
            </div>
          )}

          {runbooks.length > 0 && otherDocs.length > 0 && (
            <div className="space-y-2 pt-1">
              <div className="text-[11px] font-semibold text-slate-400">其他团队规范（{otherDocs.length}）</div>
              {otherDocs.map((doc) => (
                <RunbookCard key={doc.id} doc={doc} compact />
              ))}
            </div>
          )}
        </div>
      )}

      {sub === 'policies' && (
        <div className="flex-1 space-y-3 overflow-y-auto p-3" data-testid="policy-list">
          <div className="flex items-start justify-between gap-3">
            <div>
              <div className="font-semibold text-slate-100">合规策略开关</div>
              <p className="mt-0.5 text-[11px] text-slate-500">
                启用的策略会在 Dry-Run、审批门禁与修复提案校验中实时生效。
              </p>
            </div>
            <span className="shrink-0 rounded border border-slate-700 bg-slate-900 px-2 py-0.5 font-mono text-[10px] text-emerald-300">
              {enabledPolicies} enabled
            </span>
          </div>

          {policyError && (
            <div className="rounded-md border border-rose-800 bg-rose-950/40 px-3 py-2 text-rose-200">
              {policyError}
            </div>
          )}

          <div className="space-y-2">
            {policies.map((policy) => (
              <label
                key={policy.id}
                data-testid="policy-item"
                className="flex cursor-pointer items-start gap-3 rounded-lg border border-slate-800 bg-slate-900/50 p-3 transition hover:border-slate-700"
              >
                <input
                  type="checkbox"
                  data-testid="policy-toggle"
                  checked={policy.enabled}
                  disabled={busyPolicyId === policy.id}
                  onChange={() => void handleTogglePolicy(policy)}
                  className="mt-0.5 h-3.5 w-3.5 accent-sky-500"
                />
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono font-semibold text-slate-100">{policy.name}</span>
                    <span
                      className={`rounded px-1.5 py-0.5 font-mono text-[10px] ${
                        policy.severity === 'ERROR'
                          ? 'bg-rose-500/20 text-rose-300'
                          : 'bg-amber-500/20 text-amber-300'
                      }`}
                    >
                      {policy.severity}
                    </span>
                    <span
                      className={`rounded px-1.5 py-0.5 text-[10px] ${
                        policy.enabled
                          ? 'bg-emerald-500/15 text-emerald-300'
                          : 'bg-slate-800 text-slate-500'
                      }`}
                    >
                      {policy.enabled ? '已启用' : '已停用'}
                    </span>
                  </div>
                  <div className="mt-1 font-mono text-[11px] text-sky-400">
                    {policy.rule_type} = <code>{policy.config_value}</code>
                  </div>
                  {policy.description && <p className="mt-1 text-[11px] text-slate-400">{policy.description}</p>}
                </div>
              </label>
            ))}
            {!loading && policies.length === 0 && (
              <div className="rounded-lg border border-dashed border-slate-800 px-4 py-8 text-center text-slate-500">
                暂无合规策略。
              </div>
            )}
          </div>
        </div>
      )}

      {sub === 'audit' && (
        <div className="flex-1 space-y-2 overflow-y-auto p-3" data-testid="audit-list">
          <div className="flex items-center justify-between">
            <div className="font-semibold text-slate-100">审计日志</div>
            <button
              type="button"
              onClick={onRefreshAudit}
              className="flex items-center gap-1 rounded-md border border-slate-700 bg-slate-900 px-2 py-1 text-[11px] text-slate-300 hover:text-sky-300"
            >
              <RefreshCw className="h-3 w-3" />
              刷新
            </button>
          </div>
          {auditLogs.length === 0 ? (
            <div className="rounded-lg border border-dashed border-slate-800 px-4 py-8 text-center text-slate-500">
              暂无审计记录。
            </div>
          ) : (
            <div className="space-y-2">
              {auditLogs.map((log) => (
                <div
                  key={log.id}
                  data-testid="audit-log-entry"
                  className="rounded-lg border border-slate-800 bg-slate-900/50 p-2.5 text-xs"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <span
                        className={`shrink-0 rounded px-1.5 py-0.5 font-mono text-[10px] ${
                          log.risk_level === 'L2'
                            ? 'bg-amber-500/20 text-amber-300'
                            : log.risk_level === 'L1'
                            ? 'bg-sky-500/20 text-sky-300'
                            : 'bg-emerald-500/20 text-emerald-300'
                        }`}
                      >
                        {log.risk_level}
                      </span>
                      <span className="truncate font-mono font-medium text-slate-200">{log.action}</span>
                      <span className="shrink-0 text-slate-500">by {log.actor}</span>
                    </div>
                    <span className="shrink-0 font-mono text-[10px] text-slate-500">
                      {new Date(log.created_at).toLocaleTimeString()}
                    </span>
                  </div>
                  <p className="mt-1 break-words font-mono text-[11px] text-slate-400">{log.detail}</p>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function RunbookCard({ doc, compact }: { doc: KnowledgeDoc; compact?: boolean }) {
  const patterns = splitPatterns(doc);
  return (
    <article
      data-testid="runbook-card"
      className="rounded-lg border border-slate-800 bg-slate-900/50 p-3"
    >
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-sky-300">
              {doc.category}
            </span>
            <h3 className="font-semibold text-slate-100">{doc.title}</h3>
          </div>
          {doc.tags && (
            <div className="mt-1 font-mono text-[10px] text-slate-500">tags: {doc.tags}</div>
          )}
        </div>
      </div>

      {!compact && patterns.length > 0 && (
        <div className="mt-2.5" data-testid="runbook-symptom-patterns">
          <div className="mb-1 flex items-center gap-1 text-[10px] font-medium text-slate-400">
            <Tag className="h-3 w-3 text-amber-400" />
            <span>SymptomPatterns</span>
          </div>
          <div className="flex flex-wrap gap-1">
            {patterns.map((pattern) => (
              <span
                key={pattern}
                className="rounded border border-amber-500/25 bg-amber-500/10 px-1.5 py-0.5 font-mono text-[10px] text-amber-200"
              >
                {pattern}
              </span>
            ))}
          </div>
        </div>
      )}

      {!compact && (doc.scope || doc.exclusion_rules) && (
        <div className="mt-2.5 space-y-2">
          {doc.scope && (
            <div data-testid="runbook-scope" className="rounded-md border border-sky-900/50 bg-sky-950/20 p-2">
              <div className="mb-0.5 flex items-center gap-1 text-[10px] font-medium text-sky-300">
                <HelpCircle className="h-3 w-3" />
                <span>Scope</span>
              </div>
              <p className="text-[11px] leading-relaxed text-slate-300">{doc.scope}</p>
            </div>
          )}
          {doc.exclusion_rules && (
            <div
              data-testid="runbook-exclusion-rules"
              className="rounded-md border border-rose-900/50 bg-rose-950/20 p-2"
            >
              <div className="mb-0.5 flex items-center gap-1 text-[10px] font-medium text-rose-300">
                <ShieldAlert className="h-3 w-3" />
                <span>ExclusionRules</span>
              </div>
              <p className="text-[11px] leading-relaxed text-slate-300">{doc.exclusion_rules}</p>
            </div>
          )}
        </div>
      )}

      <details className="mt-2.5 rounded-md border border-slate-800 bg-slate-950/60">
        <summary className="flex cursor-pointer items-center gap-1.5 px-2.5 py-1.5 text-[11px] text-slate-400 hover:text-slate-200">
          <CheckCircle2 className="h-3 w-3 text-emerald-400" />
          <span>查看排障步骤全文</span>
        </summary>
        <pre className="max-h-64 overflow-auto whitespace-pre-wrap border-t border-slate-800 px-2.5 py-2 font-sans text-[11px] leading-relaxed text-slate-300">
          {doc.content}
        </pre>
      </details>
    </article>
  );
}

function SubPill({
  active,
  onClick,
  icon,
  label,
  testId,
}: {
  active: boolean;
  onClick: () => void;
  icon: React.ReactNode;
  label: string;
  testId?: string;
}) {
  return (
    <button
      type="button"
      data-testid={testId}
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
