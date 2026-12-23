import { useEffect, useMemo, useState } from 'react';
import Editor from '@monaco-editor/react';
import {
  ChevronDown,
  ChevronRight,
  FileCode2,
  FilePlus2,
  Folder,
  FolderGit2,
  Play,
  RefreshCw,
  Save,
  ShieldCheck,
  Terminal,
  Trash2,
  CheckCircle2,
  XCircle,
} from 'lucide-react';
import { api } from '../api';
import type { ASTReport, SandboxRunResult, WorkspaceFileEntry, WorkspaceOverview } from '../types';

interface Props {
  refreshSignal: number;
}

export function WorkspaceIDE({ refreshSignal }: Props) {
  const [overview, setOverview] = useState<WorkspaceOverview>({ projects: [], files: [] });
  const [selectedProject, setSelectedProject] = useState('');
  const [selectedFile, setSelectedFile] = useState('');
  const [selectedLang, setSelectedLang] = useState('go');
  const [code, setCode] = useState('');
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);

  const [collapsedDirs, setCollapsedDirs] = useState<Record<string, boolean>>({});
  const [creatingFile, setCreatingFile] = useState(false);
  const [newFilePath, setNewFilePath] = useState('');

  const [runningSandbox, setRunningSandbox] = useState(false);
  const [sandboxRes, setSandboxRes] = useState<SandboxRunResult | null>(null);
  const [astReport, setAstReport] = useState<ASTReport | null>(null);
  const [errMsg, setErrMsg] = useState('');

  const loadWorkspace = async () => {
    try {
      const ov = await api.listWorkspace();
      setOverview(ov);
      if (ov.projects.length > 0 && !selectedProject) {
        setSelectedProject(ov.projects[0]);
      }
      if (ov.files.length > 0 && !selectedFile) {
        const firstGo = ov.files.find((f) => f.path.endsWith('_controller.go')) ?? ov.files[0];
        await openFile(firstGo.path, firstGo.language);
      }
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    }
  };

  useEffect(() => {
    void loadWorkspace();
  }, [refreshSignal]);

  const groupedByDir = useMemo(() => {
    const groups = new Map<string, WorkspaceFileEntry[]>();
    for (const f of overview.files) {
      const idx = f.path.lastIndexOf('/');
      const dir = idx === -1 ? '(root)' : f.path.slice(0, idx);
      const list = groups.get(dir) ?? [];
      list.push(f);
      groups.set(dir, list);
    }
    return Array.from(groups.entries()).sort((a, b) => a[0].localeCompare(b[0]));
  }, [overview.files]);

  const openFile = async (path: string, lang: string) => {
    try {
      const res = await api.readWorkspaceFile(path);
      setSelectedFile(path);
      setSelectedLang(lang);
      setCode(res.content);
      setDirty(false);
      setErrMsg('');
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSave = async () => {
    if (!selectedFile) return;
    setSaving(true);
    try {
      await api.writeWorkspaceFile(selectedFile, code);
      setDirty(false);
      setErrMsg('');
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  };

  const handleCreateFile = async (e: React.FormEvent) => {
    e.preventDefault();
    const rel = newFilePath.trim();
    if (!rel) return;
    try {
      await api.writeWorkspaceFile(rel, '');
      setNewFilePath('');
      setCreatingFile(false);
      await loadWorkspace();
      const lang = rel.endsWith('.go') ? 'go' : rel.endsWith('.yaml') || rel.endsWith('.yml') ? 'yaml' : 'plaintext';
      await openFile(rel, lang);
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    }
  };

  const handleDeleteFile = async (path: string) => {
    try {
      await api.deleteWorkspaceFile(path);
      if (selectedFile === path) {
        setSelectedFile('');
        setCode('');
        setDirty(false);
      }
      await loadWorkspace();
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    }
  };

  const handleRunSandbox = async () => {
    const proj = selectedProject || overview.projects[0];
    if (!proj) return;
    setRunningSandbox(true);
    setErrMsg('');
    try {
      const [ast, run] = await Promise.all([
        api.inspectOperatorAST(proj),
        api.runSandboxCheck(proj, 'all'),
      ]);
      setAstReport(ast);
      setSandboxRes(run);
    } catch (err) {
      setErrMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setRunningSandbox(false);
    }
  };

  if (overview.files.length === 0 && !creatingFile) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center p-8 text-center text-slate-500">
        <FolderGit2 className="mb-3 h-10 w-10 text-slate-700" />
        <p className="text-sm font-medium text-slate-300">工作区暂无 Operator / Chart 工程</p>
        <p className="mt-1 max-w-xs text-xs text-slate-500">
          切换到 <code className="text-sky-400">Operator / CRD</code> 模式或发送研发需求，Agent 将自动生成代码并在此展示。
        </p>
        {errMsg && (
          <div className="mt-3 max-w-sm rounded-lg border border-rose-800 bg-rose-950/60 px-3 py-2 text-xs text-rose-300">
            加载工作区失败：{errMsg}
          </div>
        )}
        <div className="mt-4 flex items-center gap-2">
          <button
            onClick={() => setCreatingFile(true)}
            className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs text-white hover:bg-sky-500"
          >
            <FilePlus2 className="h-3.5 w-3.5" />
            新建文件
          </button>
          <button
            onClick={() => void loadWorkspace()}
            className="flex items-center gap-1.5 rounded-lg border border-slate-700 px-3 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
          >
            <RefreshCw className="h-3.5 w-3.5" />
            刷新工作区
          </button>
        </div>
      </div>
    );
  }

  return (
    <div className="flex flex-1 flex-col overflow-hidden">
      {/* Toolbar */}
      <div className="flex flex-wrap items-center gap-2 border-b border-slate-800 bg-slate-900/40 px-3 py-2 text-xs">
        <select
          value={selectedProject}
          onChange={(e) => setSelectedProject(e.target.value)}
          className="rounded border border-slate-700 bg-slate-950 px-2 py-1 text-slate-200"
        >
          {overview.projects.length === 0 ? (
            <option value="">无 Go 模块</option>
          ) : (
            overview.projects.map((p) => (
              <option key={p} value={p}>
                {p}
              </option>
            ))
          )}
        </select>

        <button
          onClick={handleRunSandbox}
          disabled={runningSandbox || overview.projects.length === 0}
          className="flex items-center gap-1 rounded-md bg-emerald-600 px-2.5 py-1 font-medium text-white hover:bg-emerald-500 disabled:opacity-50"
        >
          <Play className="h-3 w-3" />
          <span>{runningSandbox ? '沙箱执行中...' : '沙箱 AST + go test'}</span>
        </button>

        {selectedFile && (
          <button
            onClick={handleSave}
            disabled={!dirty || saving}
            className="flex items-center gap-1 rounded-md bg-sky-600 px-2.5 py-1 font-medium text-white hover:bg-sky-500 disabled:opacity-40"
          >
            <Save className="h-3 w-3" />
            <span>{saving ? '保存中...' : dirty ? '保存修改' : '已保存'}</span>
          </button>
        )}

        <div className="ml-auto flex items-center gap-1">
          <button
            onClick={() => setCreatingFile((v) => !v)}
            className="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-sky-300"
            title="新建工作区文件"
          >
            <FilePlus2 className="h-3.5 w-3.5" />
          </button>
          <button
            onClick={() => void loadWorkspace()}
            className="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-slate-200"
            title="刷新文件列表"
          >
            <RefreshCw className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      {creatingFile && (
        <form
          onSubmit={(e) => void handleCreateFile(e)}
          className="flex items-center gap-2 border-b border-slate-800 bg-slate-900/70 px-3 py-2 text-xs"
        >
          <input
            value={newFilePath}
            onChange={(e) => setNewFilePath(e.target.value)}
            placeholder="相对路径（如 manifests/app/deploy.yaml）"
            className="flex-1 rounded border border-slate-700 bg-slate-950 px-2 py-1 font-mono text-[11px] text-slate-100 focus:border-sky-500 focus:outline-none"
          />
          <button type="submit" className="rounded bg-sky-600 px-2.5 py-1 text-white hover:bg-sky-500">
            创建
          </button>
          <button
            type="button"
            onClick={() => setCreatingFile(false)}
            className="rounded border border-slate-700 px-2 py-1 text-slate-400"
          >
            取消
          </button>
        </form>
      )}

      {/* Collapsible Directory Tree + Editor Split */}
      <div className="flex min-h-0 flex-1 overflow-hidden">
        <div className="w-52 shrink-0 overflow-y-auto border-r border-slate-800 bg-slate-900/30 p-2">
          <div className="mb-1.5 px-1 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Workspace ({overview.files.length})
          </div>
          <div className="space-y-1">
            {groupedByDir.map(([dir, files]) => {
              const collapsed = !!collapsedDirs[dir];
              return (
                <div key={dir}>
                  <button
                    type="button"
                    onClick={() => setCollapsedDirs((prev) => ({ ...prev, [dir]: !prev[dir] }))}
                    className="flex w-full items-center gap-1 rounded px-1 py-1 text-left font-mono text-[10px] text-slate-400 hover:bg-slate-800/50 hover:text-slate-200"
                    title={dir}
                  >
                    {collapsed ? (
                      <ChevronRight className="h-3 w-3 shrink-0" />
                    ) : (
                      <ChevronDown className="h-3 w-3 shrink-0" />
                    )}
                    <Folder className="h-3 w-3 shrink-0 text-amber-400/80" />
                    <span className="truncate">{dir}</span>
                  </button>
                  {!collapsed && (
                    <div className="ml-2.5 space-y-0.5 border-l border-slate-800/80 pl-1.5">
                      {files.map((f) => {
                        const base = f.path.includes('/') ? f.path.slice(f.path.lastIndexOf('/') + 1) : f.path;
                        return (
                          <div
                            key={f.path}
                            className={`group flex items-center rounded px-1.5 py-1 font-mono text-[11px] transition ${
                              selectedFile === f.path
                                ? 'bg-sky-950/70 text-sky-300'
                                : 'text-slate-400 hover:bg-slate-800/60 hover:text-slate-200'
                            }`}
                          >
                            <button
                              type="button"
                              onClick={() => void openFile(f.path, f.language)}
                              className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                              title={f.path}
                            >
                              <FileCode2 className="h-3 w-3 shrink-0 text-slate-500" />
                              <span className="truncate">{base}</span>
                            </button>
                            <button
                              type="button"
                              onClick={() => void handleDeleteFile(f.path)}
                              className="ml-1 opacity-0 text-slate-500 hover:text-rose-400 group-hover:opacity-100"
                              title={`删除 ${f.path}`}
                            >
                              <Trash2 className="h-3 w-3" />
                            </button>
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </div>

        <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
          {selectedFile && (
            <div className="border-b border-slate-800 bg-slate-950 px-3 py-1 font-mono text-[11px] text-slate-400">
              workspace/{selectedFile}
            </div>
          )}
          <div className="flex-1 overflow-hidden">
            <Editor
              height="100%"
              language={selectedLang}
              theme="vs-dark"
              value={code}
              onChange={(val) => {
                setCode(val ?? '');
                setDirty(true);
              }}
              options={{
                minimap: { enabled: false },
                fontSize: 12,
                scrollBeyondLastLine: false,
              }}
            />
          </div>
        </div>
      </div>

      {/* Sandbox & AST Console */}
      {(sandboxRes || astReport || errMsg) && (
        <div className="max-h-60 overflow-y-auto border-t border-slate-800 bg-slate-950 p-3 text-xs">
          {errMsg && <div className="mb-2 rounded bg-rose-950/60 p-2 text-rose-300">{errMsg}</div>}

          {astReport && (
            <div className="mb-2 space-y-1.5">
              <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                <span className="flex items-center gap-1 font-semibold text-slate-300">
                  <ShieldCheck className="h-3.5 w-3.5 text-sky-400" />
                  AST 语义审计 ({astReport.files_scanned} files):
                </span>
                <Pill ok={astReport.has_crd_markers} label="CRD Markers" />
                <Pill ok={astReport.has_reconcile_method} label="Reconcile" />
                <Pill ok={astReport.has_finalizer_logic} label="Finalizer" />
                <Pill ok={astReport.has_rbac_markers} label="RBAC" />
                <Pill ok={astReport.has_webhook_logic} label="Webhook" />
                <Pill ok={!!astReport.has_status_subresource} label="Status Subresource" />
                <Pill ok={!!astReport.has_not_found_handling} label="NotFound" />
                <Pill ok={!!astReport.has_owner_reference} label="OwnerRef" />
              </div>
              {astReport.findings.length > 0 && (
                <ul className="space-y-1 text-[11px]">
                  {astReport.findings.map((f, i) => (
                    <li
                      key={i}
                      className={`rounded border px-2 py-1 font-mono ${
                        f.severity === 'ERROR'
                          ? 'border-rose-800/70 bg-rose-950/40 text-rose-200'
                          : f.severity === 'WARNING'
                          ? 'border-amber-800/60 bg-amber-950/30 text-amber-200'
                          : 'border-slate-800 bg-slate-900/60 text-slate-300'
                      }`}
                    >
                      [{f.severity}] {f.rule} ({f.file}): {f.message}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}

          {sandboxRes && (
            <div>
              <div className="mb-1.5 flex items-center gap-2 font-mono text-[11px]">
                <Terminal className="h-3.5 w-3.5 text-slate-400" />
                <span className="text-slate-300">{sandboxRes.command}</span>
                {sandboxRes.passed ? (
                  <span className="flex items-center gap-1 text-emerald-400">
                    <CheckCircle2 className="h-3.5 w-3.5" /> PASS ({sandboxRes.duration_ms}ms)
                  </span>
                ) : (
                  <span className="flex items-center gap-1 text-rose-400">
                    <XCircle className="h-3.5 w-3.5" /> FAIL (exit {sandboxRes.exit_code})
                  </span>
                )}
                <span className="ml-auto text-[10px] text-slate-500">driver={sandboxRes.driver}</span>
              </div>
              <pre className="max-h-36 overflow-auto rounded border border-slate-800 bg-slate-900/80 p-2 font-mono text-[11px] text-slate-300">
                {sandboxRes.output || '(no output)'}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function Pill({ ok, label }: { ok: boolean; label: string }) {
  return (
    <span
      className={`rounded px-1.5 py-0.5 font-mono text-[10px] ${
        ok ? 'bg-emerald-500/15 text-emerald-300' : 'bg-slate-800 text-slate-500'
      }`}
    >
      {ok ? '✓' : '·'} {label}
    </span>
  );
}
