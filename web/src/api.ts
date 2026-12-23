import type {
  AgentRun,
  ApprovalRequest,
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
  RunEvent,
  RunTrace,
  Session,
  StartRunInput,
  StartRunResponse,
  StreamEvent,
  ValidationReport,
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

interface SSEMessage {
  id: string;
  event: string;
  data: string;
}

async function readSSE(
  url: string,
  init: RequestInit,
  onMessage: (msg: SSEMessage) => void
): Promise<void> {
  const res = await fetch(url, init);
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
    buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');

    const blocks = buffer.split('\n\n');
    buffer = blocks.pop() ?? '';

    for (const block of blocks) {
      let id = '';
      let event = '';
      let data = '';
      for (const line of block.split('\n')) {
        if (line.startsWith('id:')) {
          id += line.slice(3).trim();
        } else if (line.startsWith('event:')) {
          event += line.slice(6).trim();
        } else if (line.startsWith('data:')) {
          data += line.slice(5).trim();
        }
      }
      if (data) {
        onMessage({ id, event, data });
      }
    }
  }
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

  listPendingApprovals: async () =>
    (await jsonReq<{ approvals: ApprovalRequest[] }>('/approvals/pending')).approvals ?? [],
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
  rollbackApproval: (id: string, comment = '') =>
    jsonReq<ApprovalRequest>(`/approvals/${id}/rollback`, {
      method: 'POST',
      body: JSON.stringify({ comment }),
    }),

  // Phase 2B/4: Incident Runs, SSE & OTel Trace
  startIncidentRun: (payload: StartRunInput) =>
    jsonReq<StartRunResponse>('/runs', { method: 'POST', body: JSON.stringify(payload) }),
  listRuns: async () => (await jsonReq<{ runs: AgentRun[] }>('/runs')).runs ?? [],
  getRun: (id: string) => jsonReq<AgentRun>(`/runs/${id}`),
  getRunTrace: (id: string) => jsonReq<RunTrace>(`/runs/${id}/trace`),
  streamRunEvents: async (
    runId: string,
    onEvent: (ev: RunEvent) => void,
    opts?: { afterSeq?: number; signal?: AbortSignal }
  ): Promise<void> => {
    const afterSeq = Math.max(0, opts?.afterSeq ?? 0);
    await readSSE(
      `${API_BASE}/runs/${encodeURIComponent(runId)}/stream?after_seq=${afterSeq}`,
      {
        method: 'GET',
        headers: { Accept: 'text/event-stream', ...authHeaders() },
        signal: opts?.signal,
      },
      ({ id, event, data }) => {
        let payload: Record<string, unknown> = {};
        try {
          payload = JSON.parse(data) as Record<string, unknown>;
        } catch {
          payload = {};
        }
        const parsedSeq = Number.parseInt(id, 10);
        const ev: RunEvent = {
          seq: Number.isFinite(parsedSeq) ? parsedSeq : 0,
          run_id: typeof payload.run_id === 'string' ? payload.run_id : runId,
          event_type: event || (typeof payload.event_type === 'string' ? payload.event_type : 'message'),
          payload_json: data,
          created_at: typeof payload.created_at === 'string' ? payload.created_at : new Date().toISOString(),
        };
        onEvent(ev);
      }
    );
  },

  listAuditLogs: async (limit = 40) =>
    (await jsonReq<{ audit_logs: AuditLog[] }>(`/audit-logs?limit=${limit}`)).audit_logs ?? [],

  // Phase 3: Knowledge Base (structured Incident Runbooks)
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

  // Phase 3/4: Evals & MCP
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
    await readSSE(
      `${API_BASE}/sessions/${sessionId}/chat/stream`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ message }),
        signal,
      },
      ({ data }) => {
        try {
          const ev = JSON.parse(data) as StreamEvent;
          onEvent(ev);
        } catch {
          // ignore malformed chunks
        }
      }
    );
  },
};
