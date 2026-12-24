export type RiskLevel = 'L0' | 'L1' | 'L2';
export type ClusterEnv = 'dev' | 'staging' | 'prod';

export interface HealthInfo {
  status: string;
  service: string;
  llm_provider: string;
  db_driver: string;
  auth_required?: boolean;
  rag_embedding_model?: string;
  rag_rerank_model?: string;
}

export interface Cluster {
  id: string;
  name: string;
  environment: ClusterEnv;
  source: string;
  context_name: string;
  server_url?: string;
  namespace: string;
  read_only: boolean;
  delivery_mode?: 'direct_apply' | 'gitops_pr';
  git_repo?: string;
  git_branch?: string;
  git_path_prefix?: string;
  created_at: string;
}

export interface LocalContextInfo {
  name: string;
  cluster: string;
  server: string;
  namespace: string;
  is_current: boolean;
}

export interface ConnectionStatus {
  connected: boolean;
  server_version?: string;
  node_count?: number;
  namespaces?: string[];
  error?: string;
}

export type SessionMode = 'auto' | 'manifest' | 'debug';

export interface Session {
  id: string;
  title: string;
  cluster_id: string;
  mode: SessionMode;
  created_at: string;
  updated_at: string;
}

export interface ChatMessage {
  id: string;
  session_id: string;
  role: 'user' | 'assistant' | 'tool' | 'system';
  content: string;
  tool_name?: string;
  tool_call_id?: string;
  tool_args_json?: string;
  artifact_yaml?: string;
  created_at: string;
}

export type ApprovalStatus =
  | 'pending'
  | 'approved'
  | 'executing'
  | 'executed'
  | 'rejected'
  | 'failed'
  | 'expired'
  | 'drift_aborted';

export type DeliveryChannel = 'direct_apply' | 'gitops_pr';

export interface ApprovalRequest {
  id: string;
  session_id: string;
  cluster_id: string;
  run_id?: string;
  step_seq?: number;
  interrupt_id?: string;
  version?: number;
  action: string;
  namespace: string;
  summary: string;
  risk_level: RiskLevel;
  risk_notes: string;
  manifest_yaml: string;
  previous_yaml: string;
  projected_yaml?: string;
  unified_diff: string;
  validation_notes: string;
  status: ApprovalStatus;
  reviewer_comment?: string;
  execution_output?: string;
  target_kind?: string;
  target_name?: string;
  target_resource_version?: string;
  delivery_channel?: DeliveryChannel | string;
  gitops_managed_by?: string;
  pr_url?: string;
  expires_at?: string;
  rollback_status?: string;
  created_at: string;
  updated_at?: string;
}

export interface ValidationFinding {
  severity: 'ERROR' | 'WARNING';
  rule: string;
  resource: string;
  message: string;
}

export interface ValidationReport {
  valid: boolean;
  resources: Array<{
    api_version: string;
    kind: string;
    name: string;
    namespace?: string;
  }>;
  findings: ValidationFinding[];
  risk_notes: string[];
}

export interface AuditLog {
  id: string;
  session_id: string;
  cluster_id: string;
  actor: string;
  action: string;
  risk_level: RiskLevel;
  detail: string;
  status: string;
  created_at: string;
}

export interface StreamEvent {
  type: 'status' | 'token' | 'tool_start' | 'tool_result' | 'artifact' | 'approval' | 'done' | 'error';
  agent_role?: string;
  content?: string;
  tool_name?: string;
  tool_risk?: RiskLevel;
  tool_args?: string;
  tool_result?: string;
  approval?: ApprovalRequest;
  iteration?: number;
}

export interface KnowledgeDoc {
  id: string;
  title: string;
  category: string;
  tags: string;
  content: string;
  symptom_patterns?: string;
  scope?: string;
  exclusion_rules?: string;
  created_at: string;
  updated_at?: string;
}

export interface KnowledgeHit {
  doc_id: string;
  title: string;
  category: string;
  snippet: string;
  score: number;
}

export interface PolicyRule {
  id: string;
  name: string;
  rule_type: string;
  severity: 'ERROR' | 'WARNING';
  config_value: string;
  description: string;
  enabled: boolean;
}

export interface EvalCaseResult {
  id: string;
  name: string;
  category: string;
  passed: boolean;
  duration_ms: number;
  tool_calls?: number;
  tokens?: number;
  detail: string;
}

export interface EvalReport {
  mode?: 'smoke' | 'agent';
  provider_name?: string;
  run_at: string;
  total_cases: number;
  passed_cases: number;
  pass_rate: number;
  total_ms: number;
  total_tokens?: number;
  cases: EvalCaseResult[];
}

export type RunStatus =
  | 'queued'
  | 'running'
  | 'waiting_approval'
  | 'resuming'
  | 'verifying'
  | 'awaiting_merge'
  | 'awaiting_sync'
  | 'succeeded'
  | 'failed'
  | 'expired'
  | 'aborted';

export interface AgentRun {
  id: string;
  session_id: string;
  cluster_id: string;
  namespace: string;
  target_kind?: string;
  target_name?: string;
  user_prompt: string;
  status: RunStatus;
  step_count: number;
  trace_id?: string;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  estimated_cost_usd: number;
  error_message?: string;
  version: number;
  created_at: string;
  updated_at: string;
  finished_at?: string;
}

export interface RunEvent {
  seq: number;
  run_id: string;
  event_type: string;
  payload_json: string;
  created_at: string;
}

export interface TraceSpan {
  span_id: string;
  trace_id: string;
  parent_span_id?: string;
  run_id: string;
  kind: 'run' | 'node' | 'llm' | 'tool' | string;
  name: string;
  status: 'ok' | 'error' | 'interrupted' | string;
  latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cost_usd: number;
  attrs_json?: string;
  started_at: string;
}

export interface TraceNode {
  span: TraceSpan;
  children?: TraceNode[];
}

export interface RunTrace {
  run_id: string;
  trace_id?: string;
  status?: RunStatus;
  spans: TraceSpan[];
  tree?: TraceNode[];
  total_latency_ms: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  estimated_cost_usd: number;
  kv_cache_hit_ratio: number;
}

export interface StartRunInput {
  session_id?: string;
  cluster_id?: string;
  namespace?: string;
  target_kind?: string;
  target_name?: string;
  user_prompt: string;
}

export interface StartRunResponse {
  run_id: string;
  deduplicated: boolean;
  run: AgentRun;
}
