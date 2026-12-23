import type {
  ApprovalRequest,
  ASTReport,
  AuditLog,
  ChatMessage,
  Cluster,
  ClusterEnv,
  ConnectionStatus,
  EvalReport,
  HealthInfo,
  KnowledgeDoc,
  KnowledgeHit,
  LocalContextInfo,
  PolicyRule,
  SandboxRunResult,
  Session,
  StreamEvent,
  ValidationReport,
  WorkspaceOverview,
} from './types';

const API_BASE = '/api/v1';
const API_TOKEN_STORAGE_KEY = 'kubeforge_api_token';

function authHeaders(): Record<string, string> {
  const token = typeof window !== 'undefined' ? window.localStorage.getItem(API_TOKEN_STORAGE_KEY)?.trim() : '';
  return token ? { Authorization: `Bearer ${token}` } : {};
}

async function jsonReq<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, {
    ...init,
    headers: { 'Content-Type': 'application/json', ...authHeaders(), ...(init?.headers ?? {}) },
  });
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    throw new Error(body.error || `HTTP ${res.status}`);
  }
  if (res.status === 204) return undefined as T;
  return res.json() as Promise<T>;
}

export const api = {
  health: () => jsonReq<HealthInfo>('/health'),

  listClusters: async () => (await jsonReq<{ clusters: Cluster[] }>('/clusters')).clusters ?? [],
  listLocalContexts: () =>
    jsonReq<{ contexts: LocalContextInfo[]; warning?: string }>('/clusters/local-contexts'),
  createCluster: (payload: {
    name: string;
    environment: ClusterEnv;
    source: string;
    context_name?: string;
    namespace?: string;
    kubeconfig?: string;
    read_only?: boolean;
    delivery_mode?: 'direct_apply' | 'gitops_pr';
    git_repo?: string;
    git_branch?: string;
    git_path_prefix?: string;
    git_token?: string;
  }) => jsonReq<Cluster>('/clusters', { method: 'POST', body: JSON.stringify(payload) }),
  deleteCluster: (id: string) => jsonReq<void>(`/clusters/${id}`, { method: 'DELETE' }),
  testCluster: (id: string) => jsonReq<ConnectionStatus>(`/clusters/${id}/test`, { method: 'POST' }),

  listSessions: async () => (await jsonReq<{ sessions: Session[] }>('/sessions')).sessions ?? [],
  createSession: (payload: { title?: string; cluster_id?: string; mode?: string }) =>
    jsonReq<Session>('/sessions', { method: 'POST', body: JSON.stringify(payload) }),
  updateSession: (id: string, payload: { title?: string; cluster_id?: string; mode?: string }) =>
    jsonReq<Session>(`/sessions/${id}`, { method: 'PATCH', body: JSON.stringify(payload) }),
  getSession: (id: string) =>
    jsonReq<{ session: Session; messages: ChatMessage[]; approvals: ApprovalRequest[] }>(`/sessions/${id}`),
  deleteSession: (id: string) => jsonReq<void>(`/sessions/${id}`, { method: 'DELETE' }),

  validateManifest: (manifest_yaml: string) =>
    jsonReq<ValidationReport>('/manifests/validate', {
      method: 'POST',
      body: JSON.stringify({ manifest_yaml }),
    }),

  approveRequest: (id: string, comment: string) =>
    jsonReq<ApprovalRequest>(`/approvals/${id}/approve`, {
      method: 'POST',
      body: JSON.stringify({ comment }),
    }),
  rejectRequest: (id: string, comment: string) =>
    jsonReq<ApprovalRequest>(`/approvals/${id}/reject`, {
      method: 'POST',
      body: JSON.stringify({ comment }),
    }),

  listAuditLogs: async (limit = 40) =>
    (await jsonReq<{ audit_logs: AuditLog[] }>(`/audit-logs?limit=${limit}`)).audit_logs ?? [],

  listWorkspace: (prefix?: string) =>
    jsonReq<WorkspaceOverview>(prefix ? `/workspace/files?prefix=${encodeURIComponent(prefix)}` : '/workspace/files'),
  readWorkspaceFile: (path: string) =>
    jsonReq<{ path: string; content: string }>(`/workspace/file?path=${encodeURIComponent(path)}`),
  writeWorkspaceFile: (path: string, content: string) =>
    jsonReq<{ status: string; path: string }>('/workspace/file', {
      method: 'PUT',
      body: JSON.stringify({ path, content }),
    }),
  deleteWorkspaceFile: (path: string) =>
    jsonReq<void>(`/workspace/file?path=${encodeURIComponent(path)}`, {
      method: 'DELETE',
    }),
  inspectOperatorAST: (project_dir: string) =>
    jsonReq<ASTReport>('/workspace/ast-inspect', {
      method: 'POST',
      body: JSON.stringify({ project_dir }),
    }),
  runSandboxCheck: (project_dir: string, action: 'all' | 'vet' | 'test' | 'build' = 'all') =>
    jsonReq<SandboxRunResult>('/workspace/sandbox-check', {
      method: 'POST',
      body: JSON.stringify({ project_dir, action }),
    }),

  // Phase 3: Knowledge Base (RAG)
  listKnowledge: async () => (await jsonReq<{ docs: KnowledgeDoc[] }>('/knowledge')).docs ?? [],
  createKnowledge: (payload: { title: string; category: string; tags: string; content: string }) =>
    jsonReq<KnowledgeDoc>('/knowledge', { method: 'POST', body: JSON.stringify(payload) }),
  deleteKnowledge: (id: string) => jsonReq<void>(`/knowledge/${id}`, { method: 'DELETE' }),
  searchKnowledge: async (query: string, top_k = 3) =>
    (await jsonReq<{ hits: KnowledgeHit[] }>('/knowledge/search', {
      method: 'POST',
      body: JSON.stringify({ query, top_k }),
    })).hits ?? [],

  // Phase 3: Policy Engine
  listPolicies: async () => (await jsonReq<{ policies: PolicyRule[] }>('/policies')).policies ?? [],
  createPolicy: (payload: {
    name: string;
    rule_type: string;
    severity: 'ERROR' | 'WARNING';
    config_value: string;
    description: string;
  }) => jsonReq<PolicyRule>('/policies', { method: 'POST', body: JSON.stringify(payload) }),
  togglePolicy: (id: string, enabled: boolean) =>
    jsonReq<{ id: string; enabled: boolean }>(`/policies/${id}/toggle`, {
      method: 'PATCH',
      body: JSON.stringify({ enabled }),
    }),
  deletePolicy: (id: string) => jsonReq<void>(`/policies/${id}`, { method: 'DELETE' }),

  // Phase 3/4D: Evals & MCP
  runEvals: (mode: 'smoke' | 'agent' = 'smoke') =>
    jsonReq<EvalReport>(`/evals/run?mode=${mode}`, { method: 'POST' }),
  callMCP: async (method: string, params?: Record<string, unknown>) => {
    const res = await fetch('/mcp', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...authHeaders() },
      body: JSON.stringify({ jsonrpc: '2.0', id: Date.now(), method, params }),
    });
    return res.json();
  },

  streamChat: async (
    sessionId: string,
    message: string,
    onEvent: (ev: StreamEvent) => void,
    signal?: AbortSignal
  ): Promise<void> => {
    const res = await fetch(`${API_BASE}/sessions/${sessionId}/chat/stream`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...authHeaders() },
      body: JSON.stringify({ message }),
      signal,
    });
    if (!res.ok || !res.body) {
      const text = await res.text().catch(() => '');
      throw new Error(text || `Stream error (${res.status})`);
    }

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';

    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });

      const blocks = buffer.split('\n\n');
      buffer = blocks.pop() ?? '';

      for (const block of blocks) {
        const lines = block.split('\n');
        let dataLine = '';
        for (const line of lines) {
          if (line.startsWith('data:')) {
            dataLine += line.slice(5).trim();
          }
        }
        if (!dataLine) continue;
        try {
          const ev = JSON.parse(dataLine) as StreamEvent;
          onEvent(ev);
        } catch {
          // ignore partial chunks
        }
      }
    }
  },
};
