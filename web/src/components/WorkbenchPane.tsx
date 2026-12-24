import { useEffect, useState } from 'react';
import { DiffEditor } from '@monaco-editor/react';
import {
  AlertTriangle,
  CheckCircle2,
  Clock,
  FileDiff,
  GitCompare,
  GitPullRequest,
  Hash,
  RotateCcw,
  Shield,
  ShieldAlert,
  XCircle,
  Zap,
} from 'lucide-react';
import { api } from '../api';
import { GovernancePane } from './GovernancePane';
import type { ApprovalRequest, ApprovalStatus, AuditLog } from '../types';

interface Props {
  approvals: ApprovalRequest[];
  auditLogs: AuditLog[];
  onApprovalUpdated: (updated: ApprovalRequest) => void;
  onRefreshAudit: () => void;
}

type DiffView = 'projected' | 'manifest' | 'unified';

function describeExpiry(expiresAt?: string) {
  if (!expiresAt) {
    return { label: '未设置', absolute: '—', expired: false, soon: false };
  }
  const date = new Date(expiresAt);
  if (!Number.isFinite(date.getTime())) {
    return { label: '无效时间', absolute: expiresAt, expired: false, soon: false };
  }
  const ms = date.getTime() - Date.now();
  const absolute = date.toLocaleString();
  if (ms <= 0) {
    return { label: '已过期', absolute, expired: true, soon: false };
  }
  const totalSec = Math.floor(ms / 1000);
  const hours = Math.floor(totalSec / 3600);
  const minutes = Math.floor((totalSec % 3600) / 60);
  const seconds = totalSec % 60;
  const label = hours > 0 ? `${hours}h ${minutes}m` : `${minutes}m ${seconds}s`;
  return { label, absolute, expired: false, soon: totalSec < 300 };
}

export function WorkbenchPane({
  approvals,
  auditLogs,
  onApprovalUpdated,
  onRefreshAudit,
}: Props) {
  const [tab, setTab] = useState<'approvals' | 'governance'>('approvals');
  const [selectedApprovalId, setSelectedApprovalId] = useState('');
  const [diffView, setDiffView] = useState<DiffView>('projected');
  const [comment, setComment] = useState('');
  const [busyId, setBusyId] = useState('');
  const [actionErr, setActionErr] = useState('');
  const monacoReady = true;

  const activeApproval =
    approvals.find((a) => a.id === selectedApprovalId) ?? approvals[0] ?? null;
  const pendingCount = approvals.filter((a) => a.status === 'pending').length;
  const isGitOps = Boolean(
    activeApproval &&
      (activeApproval.delivery_channel === 'gitops_pr' || activeApproval.gitops_managed_by)
  );
  const expiry = describeExpiry(activeApproval?.expires_at);

  const handleApprove = async (id: string) => {
    setBusyId(id);
    setActionErr('');
    try {
      const updated = await api.approveRequest(id, comment || 'Approved via Incident Workbench');
      onApprovalUpdated(updated);
      setComment('');
      onRefreshAudit();
    } catch (err) {
      setActionErr(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyId('');
    }
  };

  const handleReject = async (id: string) => {
    setBusyId(id);
    setActionErr('');
    try {
      const updated = await api.rejectRequest(id, comment || 'Rejected by reviewer');
      onApprovalUpdated(updated);
      setComment('');
      onRefreshAudit();
    } catch (err) {
      setActionErr(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyId('');
    }
  };

  const handleRollback = async (id: string) => {
    if (!window.confirm('确认生成独立回滚审批单？审批通过后才会执行。')) return;
    setBusyId(id);
    setActionErr('');
    try {
      const updated = await api.rollbackApproval(id, comment || 'Requested rollback via Incident Workbench');
      setSelectedApprovalId(updated.id);
      onApprovalUpdated(updated);
      setComment('');
      onRefreshAudit();
    } catch (err) {
      setActionErr(err instanceof Error ? err.message : String(err));
      onRefreshAudit();
    } finally {
      setBusyId('');
    }
  };

  return (
    <div className="flex h-full flex-col border-l border-slate-800 bg-slate-950" data-testid="right-pane">
      <div className="flex items-center gap-1 border-b border-slate-800 bg-slate-900/60 px-3 py-2 text-xs">
        <button
          type="button"
          data-testid="tab-approvals"
          onClick={() => setTab('approvals')}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'approvals' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <GitCompare className="h-3.5 w-3.5" />
          <span>审批与变更</span>
          {pendingCount > 0 && (
            <span
              data-testid="pending-approval-count"
              className="rounded-full bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-300"
            >
              {pendingCount}
            </span>
          )}
        </button>
        <button
          type="button"
          data-testid="tab-governance"
          onClick={() => setTab('governance')}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'governance' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <Shield className="h-3.5 w-3.5" />
          <span>治理与 Runbook</span>
        </button>
      </div>

      {tab === 'approvals' && (
        <div className="flex flex-1 flex-col overflow-hidden" data-testid="approval-panel">
          {approvals.length === 0 ? (
            <div className="flex flex-1 flex-col items-center justify-center p-8 text-center text-slate-500">
              <ShieldAlert className="mb-3 h-10 w-10 text-slate-700" />
              <p className="text-sm font-medium text-slate-300">暂无待处理变更审批单</p>
              <p className="mt-1 max-w-sm text-xs text-slate-500">
                Incident Run 调用 <code className="text-sky-400">propose_remediation</code>{' '}
                后，会在此展示 PreviousYAML 与 ProjectedYAML 的安全 Diff、交付通道与人工审批门禁。
              </p>
            </div>
          ) : (
            <div className="flex flex-1 flex-col overflow-hidden">
              <div className="flex gap-2 overflow-x-auto border-b border-slate-800 p-2.5">
                {approvals.map((approval) => (
                  <button
                    key={approval.id}
                    type="button"
                    data-testid="approval-selector-item"
                    onClick={() => {
                      setSelectedApprovalId(approval.id);
                      setActionErr('');
                    }}
                    className={`shrink-0 rounded-lg border px-3 py-1.5 text-left text-xs transition ${
                      activeApproval?.id === approval.id
                        ? 'border-sky-500/70 bg-sky-950/40 text-slate-100'
                        : 'border-slate-800 bg-slate-900/60 text-slate-400 hover:border-slate-700'
                    }`}
                  >
                    <div className="flex items-center gap-1.5 font-medium">
                      <StatusBadge status={approval.status} />
                      <span className="max-w-[190px] truncate">{approval.summary}</span>
                    </div>
                    <div className="mt-0.5 text-[10px] text-slate-500">
                      ns: {approval.namespace} · {approval.risk_level}
                      {approval.target_resource_version ? ` · rv:${approval.target_resource_version}` : ''}
                    </div>
                  </button>
                ))}
              </div>

              {activeApproval && (
                <>
                  <div className="space-y-2 border-b border-slate-800 bg-slate-900/40 p-3 text-xs">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <div className="font-semibold text-slate-100">{activeApproval.summary}</div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-slate-400">
                          <span>
                            Action: <code className="text-sky-400">{activeApproval.action}</code>
                          </span>
                          <span>
                            Namespace: <code className="text-slate-200">{activeApproval.namespace}</code>
                          </span>
                          {activeApproval.target_kind && (
                            <span>
                              Target:{' '}
                              <code className="text-slate-200">
                                {activeApproval.target_kind}
                                {activeApproval.target_name ? `/${activeApproval.target_name}` : ''}
                              </code>
                            </span>
                          )}
                          {activeApproval.run_id && (
                            <span className="font-mono text-[10px] text-slate-500">
                              run:{activeApproval.run_id.slice(0, 8)}
                            </span>
                          )}
                        </div>
                      </div>
                      <StatusBadge status={activeApproval.status} />
                    </div>

                    {/* Delivery channel + drift/RV/TTL anchors */}
                    <div
                      data-testid="delivery-channel-banner"
                      className={`rounded-lg border p-2.5 ${
                        isGitOps
                          ? 'border-violet-700/60 bg-violet-950/30'
                          : 'border-emerald-800/60 bg-emerald-950/25'
                      }`}
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        {isGitOps ? (
                          <GitPullRequest className="h-4 w-4 text-violet-300" />
                        ) : (
                          <Zap className="h-4 w-4 text-emerald-300" />
                        )}
                        <span
                          data-testid="delivery-channel-label"
                          className={`font-semibold ${isGitOps ? 'text-violet-200' : 'text-emerald-200'}`}
                        >
                          {isGitOps ? 'GitOps PR' : 'Direct Apply'}
                        </span>
                        {isGitOps && activeApproval.gitops_managed_by && (
                          <span
                            data-testid="gitops-managed-by"
                            className="rounded border border-violet-500/40 bg-violet-500/15 px-1.5 py-0.5 font-mono text-[10px] text-violet-200"
                          >
                            {activeApproval.gitops_managed_by}
                          </span>
                        )}
                        <span className="ml-auto font-mono text-[10px] text-slate-400">
                          {isGitOps ? '批准后创建修复 PR' : '批准后 Server-Side Apply'}
                        </span>
                      </div>

                      <div className="mt-2 grid grid-cols-2 gap-2 text-[11px]">
                        <div className="rounded-md border border-slate-800/80 bg-slate-950/60 px-2 py-1.5">
                          <div className="flex items-center gap-1 text-[10px] text-slate-500">
                            <Hash className="h-3 w-3 text-sky-400" />
                            <span>target_resource_version</span>
                          </div>
                          <div
                            data-testid="target-resource-version"
                            className="mt-0.5 truncate font-mono text-slate-200"
                          >
                            {activeApproval.target_resource_version || '—'}
                          </div>
                        </div>
                        <div className="rounded-md border border-slate-800/80 bg-slate-950/60 px-2 py-1.5">
                          <div className="flex items-center gap-1 text-[10px] text-slate-500">
                            <Clock className="h-3 w-3 text-amber-400" />
                            <span>TTL / expires_at</span>
                          </div>
                          <div
                            data-testid="approval-ttl"
                            className={`mt-0.5 font-mono ${
                              expiry.expired
                                ? 'text-rose-300'
                                : expiry.soon
                                ? 'text-amber-300'
                                : 'text-slate-200'
                            }`}
                          >
                            {expiry.label}
                            <span className="ml-1 text-[10px] text-slate-500">{expiry.absolute}</span>
                          </div>
                        </div>
                      </div>

                      {activeApproval.pr_url && (
                        <a
                          data-testid="pr-url-link"
                          href={activeApproval.pr_url}
                          target="_blank"
                          rel="noreferrer"
                          className="mt-2 flex items-center gap-1.5 truncate rounded-md border border-violet-700/50 bg-violet-950/40 px-2 py-1 font-mono text-[11px] text-violet-200 hover:underline"
                        >
                          <GitPullRequest className="h-3.5 w-3.5 shrink-0" />
                          <span className="truncate">{activeApproval.pr_url}</span>
                        </a>
                      )}

                      {activeApproval.rollback_status && (
                        <div className="mt-2 flex items-center gap-2 text-[11px]">
                          <span className="text-slate-400">Rollback status:</span>
                          <span
                            data-testid="rollback-status"
                            className={`rounded px-1.5 py-0.5 font-mono text-[10px] ${
                              activeApproval.rollback_status === 'rolled_back'
                                ? 'bg-emerald-500/15 text-emerald-300'
                                : activeApproval.rollback_status === 'rollback_failed'
                                ? 'bg-rose-500/15 text-rose-300'
                                : 'bg-slate-800 text-slate-300'
                            }`}
                          >
                            {activeApproval.rollback_status}
                          </span>
                        </div>
                      )}
                    </div>

                    {activeApproval.risk_notes && (
                      <div className="flex items-start gap-2 rounded-md border border-amber-800/60 bg-amber-950/30 p-2 text-amber-200">
                        <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-amber-400" />
                        <span>{activeApproval.risk_notes}</span>
                      </div>
                    )}

                    {activeApproval.validation_notes && (
                      <div className="rounded-md border border-slate-800 bg-slate-950/70 p-2 text-[11px] text-slate-400">
                        <div className="mb-0.5 font-medium text-slate-300">合规校验说明</div>
                        <p className="whitespace-pre-wrap">{activeApproval.validation_notes}</p>
                      </div>
                    )}

                    {activeApproval.reviewer_comment && (
                      <div className="rounded-md border border-slate-800 bg-slate-950/70 px-2.5 py-1.5 text-[11px] text-slate-400">
                        审批备注：{activeApproval.reviewer_comment}
                      </div>
                    )}

                    {activeApproval.execution_output && (
                      <div className="space-y-1.5 rounded-md border border-slate-800 bg-slate-950 p-2 font-mono text-[11px] text-slate-300">
                        <div className="whitespace-pre-wrap">{activeApproval.execution_output}</div>
                      </div>
                    )}

                    {actionErr && (
                      <div
                        data-testid="approval-action-error"
                        className="rounded-md border border-rose-800 bg-rose-950/50 p-2 text-rose-300"
                      >
                        {actionErr}
                      </div>
                    )}

                    <div className="flex items-center justify-between pt-0.5 text-[11px] text-slate-400">
                      <span className="flex items-center gap-1">
                        <FileDiff className="h-3.5 w-3.5 text-sky-400" />
                        <span>Diff 视图</span>
                      </span>
                      <div className="flex overflow-hidden rounded border border-slate-700">
                        {activeApproval.projected_yaml && (
                          <button
                            type="button"
                            onClick={() => setDiffView('projected')}
                            className={`px-2 py-0.5 ${
                              diffView === 'projected'
                                ? 'bg-sky-600 text-white'
                                : 'bg-slate-950 text-slate-400'
                            }`}
                          >
                            Projected Diff
                          </button>
                        )}
                        <button
                          type="button"
                          onClick={() => setDiffView('manifest')}
                          className={`px-2 py-0.5 ${
                            diffView === 'manifest' || (diffView === 'projected' && !activeApproval.projected_yaml)
                              ? 'bg-sky-600 text-white'
                              : 'bg-slate-950 text-slate-400'
                          }`}
                        >
                          原始 Manifest
                        </button>
                        <button
                          type="button"
                          onClick={() => setDiffView('unified')}
                          className={`px-2 py-0.5 ${
                            diffView === 'unified' ? 'bg-sky-600 text-white' : 'bg-slate-950 text-slate-400'
                          }`}
                        >
                          UnifiedDiff
                        </button>
                      </div>
                    </div>
                  </div>

                  {diffView === 'unified' ? (
                    <div className="flex-1 overflow-auto bg-slate-950 p-3" data-testid="unified-diff-view">
                      <pre className="whitespace-pre-wrap font-mono text-[11px] leading-relaxed text-slate-300">
                        {activeApproval.unified_diff || '# 暂无 Unified Diff'}
                      </pre>
                    </div>
                  ) : (
                    <div className="flex-1 overflow-hidden">
                      {monacoReady ? (
                        <DiffEditor
                          height="100%"
                          language="yaml"
                          theme="vs-dark"
                          original={activeApproval.previous_yaml || '# (New resource - not yet in cluster)\n'}
                          modified={
                            diffView === 'projected' && activeApproval.projected_yaml
                              ? activeApproval.projected_yaml
                              : activeApproval.manifest_yaml
                          }
                          options={{
                            readOnly: true,
                            renderSideBySide: false,
                            minimap: { enabled: false },
                            fontSize: 12,
                            scrollBeyondLastLine: false,
                          }}
                        />
                      ) : (
                        <div
                          data-testid="monaco-loading"
                          className="flex h-full items-center justify-center text-[11px] text-slate-500"
                        >
                          正在加载本地 Monaco Diff 引擎...
                        </div>
                      )}
                    </div>
                  )}

                  {activeApproval.status === 'pending' && (
                    <div className="flex items-center gap-2 border-t border-slate-800 bg-slate-900/80 p-3">
                      <input
                        value={comment}
                        onChange={(e) => setComment(e.target.value)}
                        placeholder="审批备注（可选）..."
                        className="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
                      />
                      <button
                        type="button"
                        onClick={() => void handleReject(activeApproval.id)}
                        disabled={busyId === activeApproval.id}
                        className="flex items-center gap-1 rounded-lg border border-rose-800 bg-rose-950/60 px-3 py-1.5 text-xs font-medium text-rose-200 hover:bg-rose-900/60 disabled:opacity-50"
                      >
                        <XCircle className="h-3.5 w-3.5" />
                        <span>{busyId === activeApproval.id ? '处理中...' : 'Reject'}</span>
                      </button>
                      <button
                        type="button"
                        data-testid="approve-button"
                        onClick={() => void handleApprove(activeApproval.id)}
                        disabled={busyId === activeApproval.id}
                        className="flex items-center gap-1 rounded-lg bg-emerald-600 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50"
                      >
                        <CheckCircle2 className="h-3.5 w-3.5" />
                        <span>
                          {busyId === activeApproval.id
                            ? '执行中...'
                            : isGitOps
                            ? 'Approve & Create PR'
                            : 'Approve & Apply'}
                        </span>
                      </button>
                    </div>
                  )}

                  {activeApproval.status === 'executed' && activeApproval.delivery_channel === 'direct_apply' &&
                    !activeApproval.gitops_managed_by && !activeApproval.pr_url && activeApproval.previous_yaml &&
                    (!activeApproval.rollback_status || ['none', 'rolled_back'].includes(activeApproval.rollback_status)) && (
                    <div className="flex items-center gap-2 border-t border-slate-800 bg-slate-900/80 p-3">
                      {activeApproval.rollback_status === 'rolled_back' ? (
                        <div className="flex flex-1 items-center gap-2 text-xs text-emerald-300">
                          <CheckCircle2 className="h-4 w-4" />
                          <span>已通过 PreviousYAML 快照完成一键回滚</span>
                        </div>
                      ) : (
                        <>
                          <input
                            value={comment}
                            onChange={(e) => setComment(e.target.value)}
                            placeholder="回滚备注（可选）..."
                            className="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100 focus:border-amber-500 focus:outline-none"
                          />
                          <button
                            type="button"
                            data-testid="rollback-button"
                            onClick={() => void handleRollback(activeApproval.id)}
                            disabled={busyId === activeApproval.id}
                            className="flex items-center gap-1 rounded-lg border border-amber-700 bg-amber-950/60 px-3.5 py-1.5 text-xs font-medium text-amber-200 hover:bg-amber-900/60 disabled:opacity-50"
                          >
                            <RotateCcw className={`h-3.5 w-3.5 ${busyId === activeApproval.id ? 'animate-spin' : ''}`} />
                            <span>
                              {busyId === activeApproval.id
                                ? '回滚中...'
                                : '申请回滚'}
                            </span>
                          </button>
                        </>
                      )}
                    </div>
                  )}
                </>
              )}
            </div>
          )}
        </div>
      )}

      {tab === 'governance' && (
        <GovernancePane auditLogs={auditLogs} onRefreshAudit={onRefreshAudit} />
      )}
    </div>
  );
}

function StatusBadge({ status }: { status: ApprovalStatus }) {
  const map: Record<string, string> = {
    pending: 'bg-amber-500/20 text-amber-300 border-amber-500/40',
    approved: 'bg-sky-500/20 text-sky-300 border-sky-500/40',
    executing: 'bg-violet-500/20 text-violet-300 border-violet-500/40',
    executed: 'bg-emerald-500/20 text-emerald-300 border-emerald-500/40',
    rejected: 'bg-slate-700/60 text-slate-300 border-slate-600',
    failed: 'bg-rose-500/20 text-rose-300 border-rose-500/40',
    expired: 'bg-slate-700/60 text-slate-400 border-slate-600',
    drift_aborted: 'bg-amber-500/20 text-amber-300 border-amber-500/40',
  };
  return (
    <span
      className={`rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase ${
        map[status] ?? 'bg-slate-800 text-slate-300 border-slate-700'
      }`}
    >
      {status}
    </span>
  );
}
