import { useEffect, useState } from 'react';
import Editor, { DiffEditor } from '@monaco-editor/react';
import {
  CheckCircle2,
  XCircle,
  ShieldAlert,
  FileCode2,
  FolderGit2,
  GitCompare,
  History,
  Play,
  Shield,
  AlertTriangle,
} from 'lucide-react';
import { api } from '../api';
import { GovernancePane } from './GovernancePane';
import { WorkspaceIDE } from './WorkspaceIDE';
import type { ApprovalRequest, AuditLog, ValidationReport } from '../types';

interface Props {
  activeYAML: string;
  onChangeYAML: (val: string) => void;
  approvals: ApprovalRequest[];
  auditLogs: AuditLog[];
  workspaceRefresh: number;
  onApprovalUpdated: (updated: ApprovalRequest) => void;
  onRetryApprovalWithAgent?: (approval: ApprovalRequest) => void;
  onRefreshAudit: () => void;
}

export function WorkbenchPane({
  activeYAML,
  onChangeYAML,
  approvals,
  auditLogs,
  workspaceRefresh,
  onApprovalUpdated,
  onRetryApprovalWithAgent,
  onRefreshAudit,
}: Props) {
  const [tab, setTab] = useState<'approvals' | 'workspace' | 'yaml' | 'governance' | 'audit'>('approvals');
  const [selectedApprovalId, setSelectedApprovalId] = useState<string>('');
  const [diffMode, setDiffMode] = useState<'projected' | 'raw'>('projected');
  const [comment, setComment] = useState('');
  const [busyId, setBusyId] = useState('');
  const [actionErr, setActionErr] = useState('');
  const [lintReport, setLintReport] = useState<ValidationReport | null>(null);
  const [linting, setLinting] = useState(false);
  const [workspaceYamls, setWorkspaceYamls] = useState<string[]>([]);
  const [selectedYamlFile, setSelectedYamlFile] = useState('');

  const activeApproval =
    approvals.find((a) => a.id === selectedApprovalId) ?? approvals[0] ?? null;
  const pendingCount = approvals.filter((a) => a.status === 'pending').length;

  const isPlaceholderYAML = (txt: string) =>
    !txt.trim() || txt.trim().startsWith('# 生成或选中 K8s Manifest 后');

  const runLintOn = async (yamlText: string) => {
    if (!yamlText.trim()) return;
    setLinting(true);
    try {
      const report = await api.validateManifest(yamlText);
      setLintReport(report);
    } finally {
      setLinting(false);
    }
  };

  const loadWorkspaceYamlFile = async (path: string) => {
    setSelectedYamlFile(path);
    if (!path) return;
    try {
      const res = await api.readWorkspaceFile(path);
      onChangeYAML(res.content);
      await runLintOn(res.content);
    } catch {
      // ignore read errors
    }
  };

  useEffect(() => {
    const syncWorkspaceYamls = async () => {
      try {
        const ov = await api.listWorkspace();
        const yamls = ov.files
          .filter((f) => f.path.endsWith('.yaml') || f.path.endsWith('.yml'))
          .map((f) => f.path);
        setWorkspaceYamls(yamls);
        if (yamls.length > 0 && isPlaceholderYAML(activeYAML)) {
          await loadWorkspaceYamlFile(yamls[0]);
        }
      } catch {
        // workspace endpoint unavailable
      }
    };
    if (tab === 'yaml') {
      void syncWorkspaceYamls();
    }
  }, [tab, workspaceRefresh]);

  const handleRunLint = async () => {
    await runLintOn(activeYAML);
  };

  const handleApprove = async (id: string) => {
    setBusyId(id);
    setActionErr('');
    try {
      const updated = await api.approveRequest(id, comment || 'Approved via KubeForge Workbench');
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

  return (
    <div className="flex h-full flex-col border-l border-slate-800 bg-slate-950">
      {/* Tab Header */}
      <div className="flex items-center gap-1 border-b border-slate-800 bg-slate-900/60 px-3 py-2 text-xs">
        <button
          onClick={() => setTab('approvals')}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'approvals' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <GitCompare className="h-3.5 w-3.5" />
          <span>L2 审批与 Diff</span>
          {pendingCount > 0 && (
            <span className="rounded-full bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-300">
              {pendingCount}
            </span>
          )}
        </button>

        <button
          onClick={() => setTab('workspace')}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'workspace' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <FolderGit2 className="h-3.5 w-3.5" />
          <span>Operator IDE</span>
        </button>

        <button
          onClick={() => setTab('yaml')}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'yaml' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <FileCode2 className="h-3.5 w-3.5" />
          <span>YAML 校验</span>
        </button>

        <button
          onClick={() => setTab('governance')}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'governance' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <Shield className="h-3.5 w-3.5" />
          <span>治理 & 评测</span>
        </button>

        <button
          onClick={() => {
            setTab('audit');
            onRefreshAudit();
          }}
          className={`flex items-center gap-1.5 rounded-md px-3 py-1.5 font-medium transition ${
            tab === 'audit' ? 'bg-slate-800 text-sky-300' : 'text-slate-400 hover:text-slate-200'
          }`}
        >
          <History className="h-3.5 w-3.5" />
          <span>审计日志</span>
        </button>
      </div>

      {/* Tab 1: Approvals & Diff */}
      {tab === 'approvals' && (
        <div className="flex flex-1 flex-col overflow-hidden">
          {approvals.length === 0 ? (
            <div className="flex flex-1 flex-col items-center justify-center p-8 text-center text-slate-500">
              <ShieldAlert className="mb-3 h-10 w-10 text-slate-700" />
              <p className="text-sm font-medium text-slate-300">暂无 L2 集群变更审批单</p>
              <p className="mt-1 max-w-xs text-xs text-slate-500">
                当 Agent 调用 <code className="text-sky-400">k8s_propose_apply</code> 时，会在此展示完整 Diff、合规报告与人工审批门禁。
              </p>
            </div>
          ) : (
            <div className="flex flex-1 flex-col overflow-hidden">
              {/* Approval selector bar */}
              <div className="flex gap-2 overflow-x-auto border-b border-slate-800 p-2.5">
                {approvals.map((a) => (
                  <button
                    key={a.id}
                    onClick={() => setSelectedApprovalId(a.id)}
                    className={`shrink-0 rounded-lg border px-3 py-1.5 text-left text-xs transition ${
                      activeApproval?.id === a.id
                        ? 'border-sky-500/70 bg-sky-950/40 text-slate-100'
                        : 'border-slate-800 bg-slate-900/60 text-slate-400 hover:border-slate-700'
                    }`}
                  >
                    <div className="flex items-center gap-1.5 font-medium">
                      <StatusBadge status={a.status} />
                      <span className="max-w-[180px] truncate">{a.summary}</span>
                    </div>
                    <div className="mt-0.5 text-[10px] text-slate-500">
                      ns: {a.namespace} · {a.risk_level}
                    </div>
                  </button>
                ))}
              </div>

              {activeApproval && (
                <>
                  {/* Approval Header & Risk Notes */}
                  <div className="space-y-2 border-b border-slate-800 bg-slate-900/40 p-3 text-xs">
                    <div className="flex items-start justify-between gap-2">
                      <div>
                        <div className="font-semibold text-slate-100">{activeApproval.summary}</div>
                        <div className="mt-0.5 text-slate-400">
                          Action: <code className="text-sky-400">{activeApproval.action}</code> · Namespace:{' '}
                          <code className="text-slate-200">{activeApproval.namespace}</code>
                        </div>
                      </div>
                      <StatusBadge status={activeApproval.status} />
                    </div>

                    {activeApproval.risk_notes && (
                      <div className="flex items-start gap-2 rounded-md border border-amber-800/60 bg-amber-950/30 p-2 text-amber-200">
                        <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-amber-400" />
                        <span>{activeApproval.risk_notes}</span>
                      </div>
                    )}

                    {activeApproval.execution_output && (
                      <div className="space-y-1.5 rounded-md border border-slate-800 bg-slate-950 p-2 font-mono text-[11px] text-slate-300">
                        <div>{activeApproval.execution_output}</div>
                        {activeApproval.status === 'failed' && onRetryApprovalWithAgent && (
                          <button
                            type="button"
                            onClick={() => onRetryApprovalWithAgent(activeApproval)}
                            className="rounded bg-sky-600 px-2.5 py-1 font-sans text-[11px] font-medium text-white hover:bg-sky-500"
                          >
                            交回 Agent 自动修复并重提审批
                          </button>
                        )}
                      </div>
                    )}
                    {actionErr && (
                      <div className="rounded-md border border-rose-800 bg-rose-950/50 p-2 text-rose-300">
                        {actionErr}
                      </div>
                    )}
                    {activeApproval.projected_yaml && (
                      <div className="flex items-center justify-between pt-0.5 text-[11px] text-slate-400">
                        <span>Diff 视图基线</span>
                        <div className="flex overflow-hidden rounded border border-slate-700">
                          <button
                            type="button"
                            onClick={() => setDiffMode('projected')}
                            className={`px-2 py-0.5 ${diffMode === 'projected' ? 'bg-sky-600 text-white' : 'bg-slate-950 text-slate-400'}`}
                          >
                            SSA 归一化 Projected
                          </button>
                          <button
                            type="button"
                            onClick={() => setDiffMode('raw')}
                            className={`px-2 py-0.5 ${diffMode === 'raw' ? 'bg-sky-600 text-white' : 'bg-slate-950 text-slate-400'}`}
                          >
                            原始 Manifest
                          </button>
                        </div>
                      </div>
                    )}
                  </div>

                  {/* Monaco Diff Editor */}
                  <div className="flex-1 overflow-hidden">
                    <DiffEditor
                      height="100%"
                      language="yaml"
                      theme="vs-dark"
                      original={activeApproval.previous_yaml || '# (New resource - not yet in cluster)\n'}
                      modified={
                        diffMode === 'projected' && activeApproval.projected_yaml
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
                  </div>

                  {/* Action Footer */}
                  {activeApproval.status === 'pending' && (
                    <div className="flex items-center gap-2 border-t border-slate-800 bg-slate-900/80 p-3">
                      <input
                        value={comment}
                        onChange={(e) => setComment(e.target.value)}
                        placeholder="审批备注（可选）..."
                        className="flex-1 rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
                      />
                      <button
                        onClick={() => handleReject(activeApproval.id)}
                        disabled={busyId === activeApproval.id}
                        className="flex items-center gap-1 rounded-lg border border-rose-800 bg-rose-950/60 px-3 py-1.5 text-xs font-medium text-rose-200 hover:bg-rose-900/60 disabled:opacity-50"
                      >
                        <XCircle className="h-3.5 w-3.5" />
                        <span>拒绝</span>
                      </button>
                      <button
                        onClick={() => handleApprove(activeApproval.id)}
                        disabled={busyId === activeApproval.id}
                        className="flex items-center gap-1 rounded-lg bg-emerald-600 px-3.5 py-1.5 text-xs font-medium text-white hover:bg-emerald-500 disabled:opacity-50"
                      >
                        <CheckCircle2 className="h-3.5 w-3.5" />
                        <span>{busyId === activeApproval.id ? '执行中...' : '批准并 Apply'}</span>
                      </button>
                    </div>
                  )}
                </>
              )}
            </div>
          )}
        </div>
      )}

      {/* Tab 2: Phase 2 Operator IDE & Sandbox */}
      {tab === 'workspace' && <WorkspaceIDE refreshSignal={workspaceRefresh} />}

      {/* Tab 3: YAML Editor + Static Linter */}
      {tab === 'yaml' && (
        <div className="flex flex-1 flex-col overflow-hidden">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 bg-slate-900/40 px-3 py-2 text-xs">
            <div className="flex min-w-0 items-center gap-2">
              {workspaceYamls.length > 0 ? (
                <select
                  value={selectedYamlFile}
                  onChange={(e) => void loadWorkspaceYamlFile(e.target.value)}
                  className="max-w-[260px] truncate rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono text-[11px] text-slate-200 focus:border-sky-500 focus:outline-none"
                >
                  <option value="">-- 选择工作区 YAML ({workspaceYamls.length}) --</option>
                  {workspaceYamls.map((p) => (
                    <option key={p} value={p}>
                      {p}
                    </option>
                  ))}
                </select>
              ) : (
                <span className="text-slate-400">可粘贴任意 K8s YAML 或由 Agent 生成后校验</span>
              )}
            </div>
            <button
              onClick={handleRunLint}
              disabled={linting || !activeYAML.trim()}
              className="flex shrink-0 items-center gap-1 rounded-md bg-sky-600 px-3 py-1 font-medium text-white hover:bg-sky-500 disabled:opacity-50"
            >
              <Play className="h-3 w-3" />
              <span>{linting ? '校验中...' : '运行静态合规校验'}</span>
            </button>
          </div>
          <div className="flex-1 overflow-hidden">
            <Editor
              height="100%"
              language="yaml"
              theme="vs-dark"
              value={activeYAML}
              onChange={(val) => onChangeYAML(val ?? '')}
              options={{
                minimap: { enabled: false },
                fontSize: 12,
                scrollBeyondLastLine: false,
                wordWrap: 'on',
              }}
            />
          </div>
          {lintReport && (
            <div className="max-h-48 overflow-y-auto border-t border-slate-800 bg-slate-900/80 p-3 text-xs">
              <div className="mb-2 flex items-center justify-between">
                <span className={lintReport.valid ? 'font-semibold text-emerald-400' : 'font-semibold text-rose-400'}>
                  {lintReport.valid ? '✓ 静态校验通过' : '✕ 静态校验未通过'}（识别资源 {lintReport.resources.length} 个）
                </span>
                <span className="text-slate-500">问题数: {lintReport.findings.length}</span>
              </div>
              {lintReport.findings.length === 0 ? (
                <p className="text-slate-400">符合非 Root、探针、资源配额与最小权限 RBAC 基线。</p>
              ) : (
                <ul className="space-y-1.5">
                  {lintReport.findings.map((f, i) => (
                    <li
                      key={i}
                      className={`rounded border px-2.5 py-1.5 ${
                        f.severity === 'ERROR'
                          ? 'border-rose-800/80 bg-rose-950/40 text-rose-200'
                          : 'border-amber-800/60 bg-amber-950/30 text-amber-200'
                      }`}
                    >
                      <span className="font-mono font-semibold">[{f.severity}]</span> {f.rule} ({f.resource}):{' '}
                      {f.message}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
        </div>
      )}

      {/* Tab 4: Phase 3 Governance (RAG, Policy, Eval, MCP) */}
      {tab === 'governance' && <GovernancePane />}

      {/* Tab 5: Audit Logs */}
      {tab === 'audit' && (
        <div className="flex-1 overflow-y-auto p-3">
          {auditLogs.length === 0 ? (
            <div className="py-12 text-center text-xs text-slate-500">暂无审计记录</div>
          ) : (
            <div className="space-y-2">
              {auditLogs.map((log) => (
                <div key={log.id} className="rounded-lg border border-slate-800 bg-slate-900/50 p-2.5 text-xs">
                  <div className="flex items-center justify-between">
                    <div className="flex items-center gap-2">
                      <span
                        className={`rounded px-1.5 py-0.5 font-mono text-[10px] ${
                          log.risk_level === 'L2'
                            ? 'bg-amber-500/20 text-amber-300'
                            : log.risk_level === 'L1'
                            ? 'bg-sky-500/20 text-sky-300'
                            : 'bg-emerald-500/20 text-emerald-300'
                        }`}
                      >
                        {log.risk_level}
                      </span>
                      <span className="font-mono font-medium text-slate-200">{log.action}</span>
                      <span className="text-slate-500">by {log.actor}</span>
                    </div>
                    <span className="text-[10px] text-slate-500">
                      {new Date(log.created_at).toLocaleTimeString()}
                    </span>
                  </div>
                  <p className="mt-1 line-clamp-2 font-mono text-[11px] text-slate-400">{log.detail}</p>
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function StatusBadge({ status }: { status: ApprovalRequest['status'] }) {
  const map: Record<ApprovalRequest['status'], string> = {
    pending: 'bg-amber-500/20 text-amber-300 border-amber-500/40',
    approved: 'bg-sky-500/20 text-sky-300 border-sky-500/40',
    executed: 'bg-emerald-500/20 text-emerald-300 border-emerald-500/40',
    rejected: 'bg-slate-700/60 text-slate-300 border-slate-600',
    failed: 'bg-rose-500/20 text-rose-300 border-rose-500/40',
  };
  return (
    <span className={`rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase ${map[status]}`}>
      {status}
    </span>
  );
}
