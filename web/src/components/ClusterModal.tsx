import { useEffect, useState } from 'react';
import { X, Server, RefreshCw, Info } from 'lucide-react';
import { api } from '../api';
import type { Cluster, ClusterEnv, LocalContextInfo } from '../types';

interface Props {
  open: boolean;
  onClose: () => void;
  onCreated: (c: Cluster) => void;
}

export function ClusterModal({ open, onClose, onCreated }: Props) {
  const [name, setName] = useState('');
  const [environment, setEnvironment] = useState<ClusterEnv>('dev');
  const [source, setSource] = useState<'local_default' | 'kubeconfig'>('local_default');
  const [contextName, setContextName] = useState('');
  const [namespace, setNamespace] = useState('default');
  const [kubeconfig, setKubeconfig] = useState('');
  const [readOnly, setReadOnly] = useState(false);
  const [deliveryMode, setDeliveryMode] = useState<'direct_apply' | 'gitops_pr'>('direct_apply');
  const [gitRepo, setGitRepo] = useState('');
  const [gitBranch, setGitBranch] = useState('main');
  const [gitPathPrefix, setGitPathPrefix] = useState('clusters/staging');
  const [gitToken, setGitToken] = useState('');

  const [localContexts, setLocalContexts] = useState<LocalContextInfo[]>([]);
  const [ctxWarning, setCtxWarning] = useState('');
  const [loadingContexts, setLoadingContexts] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const loadLocalContexts = async () => {
    setLoadingContexts(true);
    setCtxWarning('');
    try {
      const res = await api.listLocalContexts();
      const list = res.contexts ?? [];
      setLocalContexts(list);
      if (res.warning) {
        setCtxWarning(res.warning);
      }
      if (list.length > 0) {
        const preferred = list.find((c) => c.is_current) ?? list[0];
        setContextName(preferred.name);
        setName((prev) => prev || `local-${preferred.name}`);
        setNamespace(preferred.namespace || 'default');
      }
    } catch (err) {
      setCtxWarning(err instanceof Error ? err.message : String(err));
    } finally {
      setLoadingContexts(false);
    }
  };

  useEffect(() => {
    if (open) {
      setError('');
      void loadLocalContexts();
    }
  }, [open]);

  if (!open) return null;

  const selectedLocalCtx = localContexts.find((c) => c.name === contextName);

  const handleSelectContext = (ctxName: string) => {
    setContextName(ctxName);
    const found = localContexts.find((c) => c.name === ctxName);
    if (found) {
      setName(`local-${found.name}`);
      setNamespace(found.namespace || 'default');
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (source === 'local_default' && !contextName.trim()) {
      setError('请选择一个明确的本机 Kubeconfig Context（禁止留空以防上下文漂移）');
      return;
    }
    setLoading(true);
    setError('');
    try {
      const created = await api.createCluster({
        name: name.trim() || contextName || 'k8s-cluster',
        environment,
        source,
        context_name: contextName,
        namespace,
        kubeconfig: source === 'kubeconfig' ? kubeconfig : '',
        read_only: environment === 'prod' ? true : readOnly,
        delivery_mode: deliveryMode,
        git_repo: deliveryMode === 'gitops_pr' ? gitRepo.trim() : '',
        git_branch: deliveryMode === 'gitops_pr' ? gitBranch.trim() || 'main' : '',
        git_path_prefix: deliveryMode === 'gitops_pr' ? gitPathPrefix.trim() : '',
        git_token: deliveryMode === 'gitops_pr' ? gitToken.trim() : '',
      });
      onCreated(created);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4 backdrop-blur-xs">
      <div className="w-full max-w-lg rounded-xl border border-slate-800 bg-slate-900 shadow-2xl">
        <div className="flex items-center justify-between border-b border-slate-800 px-5 py-4">
          <div className="flex items-center gap-2 font-semibold text-slate-100">
            <Server className="h-4 w-4 text-sky-400" />
            <span>接入已有 Kubernetes 集群</span>
          </div>
          <button onClick={onClose} className="rounded p-1 text-slate-400 hover:bg-slate-800 hover:text-slate-200">
            <X className="h-4 w-4" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="space-y-4 p-5 text-sm">
          <div className="flex items-start gap-2 rounded-lg border border-sky-900/60 bg-sky-950/30 p-2.5 text-xs text-sky-200">
            <Info className="mt-0.5 h-3.5 w-3.5 shrink-0 text-sky-400" />
            <span>
              仅注册已有集群的连接配置（不会新建集群），并强制锁定具体 Context 与 APIServer 地址以防上下文漂移与重复接入。
            </span>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs text-slate-400">凭证来源</label>
              <select
                value={source}
                onChange={(e) => setSource(e.target.value as 'local_default' | 'kubeconfig')}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 focus:border-sky-500 focus:outline-none"
              >
                <option value="local_default">本机 ~/.kube/config（自动发现）</option>
                <option value="kubeconfig">粘贴独立 Kubeconfig（AES 加密）</option>
              </select>
            </div>
            <div>
              <label className="mb-1 block text-xs text-slate-400">环境分级</label>
              <select
                value={environment}
                onChange={(e) => setEnvironment(e.target.value as ClusterEnv)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 focus:border-sky-500 focus:outline-none"
              >
                <option value="dev">dev（开发环境）</option>
                <option value="staging">staging（预发环境）</option>
                <option value="prod">prod（强制只读保护）</option>
              </select>
            </div>
          </div>

          {source === 'local_default' ? (
            <div>
              <div className="mb-1 flex items-center justify-between text-xs text-slate-400">
                <span>选择本机 Context（必选，固化防漂移）</span>
                <button
                  type="button"
                  onClick={() => void loadLocalContexts()}
                  className="flex items-center gap-1 text-sky-400 hover:underline"
                >
                  <RefreshCw className={`h-3 w-3 ${loadingContexts ? 'animate-spin' : ''}`} />
                  重新扫描
                </button>
              </div>
              {localContexts.length > 0 ? (
                <>
                  <select
                    value={contextName}
                    onChange={(e) => handleSelectContext(e.target.value)}
                    required
                    className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 font-mono text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
                  >
                    {localContexts.map((c) => (
                      <option key={c.name} value={c.name}>
                        {c.name} {c.is_current ? '(current)' : ''} — {c.server || 'unknown server'}
                      </option>
                    ))}
                  </select>
                  {selectedLocalCtx && (
                    <div className="mt-1.5 font-mono text-[11px] text-slate-400">
                      APIServer: <span className="text-sky-300">{selectedLocalCtx.server}</span>
                    </div>
                  )}
                </>
              ) : (
                <div className="rounded-lg border border-amber-800/60 bg-amber-950/30 p-2.5 text-xs text-amber-200">
                  {ctxWarning || '未在本机 ~/.kube/config 中发现可用 Context，请先启动本地集群或改用“粘贴独立 Kubeconfig”。'}
                </div>
              )}
            </div>
          ) : (
            <div>
              <label className="mb-1 block text-xs text-slate-400">Kubeconfig YAML</label>
              <textarea
                rows={5}
                value={kubeconfig}
                onChange={(e) => setKubeconfig(e.target.value)}
                required
                placeholder="apiVersion: v1&#10;kind: Config&#10;..."
                className="w-full rounded-lg border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-100 focus:border-sky-500 focus:outline-none"
              />
            </div>
          )}

          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="mb-1 block text-xs text-slate-400">显示别名</label>
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                required
                placeholder="例如：local-minikube"
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 focus:border-sky-500 focus:outline-none"
              />
            </div>
            <div>
              <label className="mb-1 block text-xs text-slate-400">默认 Namespace</label>
              <input
                value={namespace}
                onChange={(e) => setNamespace(e.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-slate-100 focus:border-sky-500 focus:outline-none"
              />
            </div>
          </div>

          <label className="flex items-center gap-2 text-xs text-slate-300">
            <input
              type="checkbox"
              checked={environment === 'prod' ? true : readOnly}
              disabled={environment === 'prod'}
              onChange={(e) => setReadOnly(e.target.checked)}
              className="rounded border-slate-700 bg-slate-950"
            />
            <span>以只读模式接入（禁止直接 Apply 集群变更）</span>
          </label>

          {/* Phase 4D: L2 Delivery Mode (Direct Apply vs GitOps PR) */}
          <div className="space-y-2 rounded-lg border border-slate-800 bg-slate-950/60 p-3">
            <div className="flex items-center justify-between text-xs">
              <span className="text-slate-400">L2 审批后交付方式</span>
              <select
                value={deliveryMode}
                onChange={(e) => setDeliveryMode(e.target.value as 'direct_apply' | 'gitops_pr')}
                className="rounded border border-slate-700 bg-slate-900 px-2 py-1 text-xs text-slate-100"
              >
                <option value="direct_apply">Direct SSA Apply（适合 Dev 联调）</option>
                <option value="gitops_pr">GitOps Pull Request（适合 Staging/Prod）</option>
              </select>
            </div>
            {deliveryMode === 'gitops_pr' && (
              <div className="grid grid-cols-2 gap-2 pt-1 text-xs">
                <input
                  value={gitRepo}
                  onChange={(e) => setGitRepo(e.target.value)}
                  required
                  placeholder="GitHub 仓库（owner/repo）"
                  className="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100"
                />
                <input
                  value={gitBranch}
                  onChange={(e) => setGitBranch(e.target.value)}
                  placeholder="目标分支（默认 main）"
                  className="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100"
                />
                <input
                  value={gitPathPrefix}
                  onChange={(e) => setGitPathPrefix(e.target.value)}
                  placeholder="路径前缀（如 clusters/prod）"
                  className="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100"
                />
                <input
                  type="password"
                  value={gitToken}
                  onChange={(e) => setGitToken(e.target.value)}
                  required
                  placeholder="GitHub PAT（AES-256 加密）"
                  className="rounded border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-slate-100"
                />
              </div>
            )}
          </div>

          {error && <div className="rounded-lg border border-rose-800 bg-rose-950/60 p-2.5 text-xs text-rose-300">{error}</div>}

          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={onClose}
              className="rounded-lg border border-slate-700 px-4 py-2 text-xs text-slate-300 hover:bg-slate-800"
            >
              取消
            </button>
            <button
              type="submit"
              disabled={loading || (source === 'local_default' && !contextName)}
              className="rounded-lg bg-sky-600 px-4 py-2 text-xs font-medium text-white hover:bg-sky-500 disabled:opacity-50"
            >
              {loading ? '校验并接入中...' : '确认接入'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
