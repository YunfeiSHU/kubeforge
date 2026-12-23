export type RiskLevel = 'L0' | 'L1' | 'L2';
export type ClusterEnv = 'dev' | 'staging' | 'prod';

export interface HealthInfo {
  status: string;
  service: string;
  llm_provider: string;
  db_driver: string;
  auth_required?: boolean;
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

export type SessionMode = 'auto' | 'manifest' | 'operator' | 'debug';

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

export interface ApprovalRequest {
  id: string;
  session_id: string;
  cluster_id: string;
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
  status: 'pending' | 'approved' | 'rejected' | 'executed' | 'failed';
  reviewer_comment?: string;
  execution_output?: string;
  created_at: string;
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
  type: 'status' | 'token' | 'tool_start' | 'tool_result' | 'artifact' | 'approval' | 'workspace_changed' | 'done' | 'error';
  agent_role?: string;
  content?: string;
  tool_name?: string;
  tool_risk?: RiskLevel;
  tool_args?: string;
  tool_result?: string;
  approval?: ApprovalRequest;
  iteration?: number;
}

export interface WorkspaceFileEntry {
  path: string;
  size: number;
  language: string;
}

export interface WorkspaceOverview {
  projects: string[];
  files: WorkspaceFileEntry[];
}

export interface ASTFinding {
  severity: 'ERROR' | 'WARNING' | 'INFO';
  file: string;
  rule: string;
  message: string;
}

export interface ASTReport {
  valid: boolean;
  files_scanned: number;
  has_crd_markers: boolean;
  has_reconcile_method: boolean;
  has_finalizer_logic: boolean;
  has_rbac_markers: boolean;
  has_webhook_logic: boolean;
  has_status_subresource?: boolean;
  has_not_found_handling?: boolean;
  has_owner_reference?: boolean;
  findings: ASTFinding[];
}

export interface SandboxRunResult {
  command: string;
  work_dir: string;
  driver: string;
  passed: boolean;
  exit_code: number;
  duration_ms: number;
  output: string;
}

export interface KnowledgeDoc {
  id: string;
  title: string;
  category: string;
  tags: string;
  content: string;
  created_at: string;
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
