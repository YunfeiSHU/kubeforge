package agent

import (
	"github.com/cloudwego/eino/schema"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

// IncidentRunInput starts a fresh incident diagnosis/remediation run.
type IncidentRunInput struct {
	RunID      string `json:"run_id"`
	SessionID  string `json:"session_id"`
	ClusterID  string `json:"cluster_id"`
	Namespace  string `json:"namespace"`
	TargetKind string `json:"target_kind,omitempty"`
	TargetName string `json:"target_name,omitempty"`
	UserPrompt string `json:"user_prompt"`
}

// IncidentRunOutput is the final or interrupt snapshot returned by IncidentRunner.
type IncidentRunOutput struct {
	RunID            string                 `json:"run_id"`
	Status           string                 `json:"status"`
	Interrupted      bool                   `json:"interrupted,omitempty"`
	InterruptID      string                 `json:"interrupt_id,omitempty"`
	ApprovalID       string                 `json:"approval_id,omitempty"`
	FinalReport      string                 `json:"final_report,omitempty"`
	ExecutionResult  string                 `json:"execution_result,omitempty"`
	Verification     *VerifyReport          `json:"verification,omitempty"`
	InputTokens      int                    `json:"input_tokens,omitempty"`
	OutputTokens     int                    `json:"output_tokens,omitempty"`
	CachedTokens     int                    `json:"cached_tokens,omitempty"`
	StepCount        int                    `json:"step_count,omitempty"`
	TraceID          string                 `json:"trace_id,omitempty"`
	EstimatedCostUSD float64                `json:"estimated_cost_usd,omitempty"`
	Proposal         *RemediationProposal   `json:"proposal,omitempty"`
	Interrupt        *ApprovalInterruptInfo `json:"interrupt,omitempty"`
	Error            string                 `json:"error,omitempty"`
}

// RunbookSnippet is a matched structured incident runbook prompt fragment.
type RunbookSnippet struct {
	ID       string  `json:"id,omitempty"`
	Title    string  `json:"title"`
	Category string  `json:"category,omitempty"`
	Snippet  string  `json:"snippet"`
	Score    float64 `json:"score,omitempty"`
}

// RemediationProposal is the normalized L2 mutation proposal anchored across Interrupt/Resume.
type RemediationProposal struct {
	Action                string           `json:"action"`
	Summary               string           `json:"summary"`
	Namespace             string           `json:"namespace,omitempty"`
	TargetKind            string           `json:"target_kind,omitempty"`
	TargetName            string           `json:"target_name,omitempty"`
	ManifestYAML          string           `json:"manifest_yaml,omitempty"`
	PreviousYAML          string           `json:"previous_yaml,omitempty"`
	ProjectedYAML         string           `json:"projected_yaml,omitempty"`
	UnifiedDiff           string           `json:"unified_diff,omitempty"`
	ValidationNotes       string           `json:"validation_notes,omitempty"`
	RiskLevel             domain.RiskLevel `json:"risk_level,omitempty"`
	RiskNotes             string           `json:"risk_notes,omitempty"`
	TargetUID             string           `json:"target_uid,omitempty"`
	TargetResourceVersion string           `json:"target_resource_version,omitempty"`
	DeliveryChannel       string           `json:"delivery_channel,omitempty"`
	GitOpsManagedBy       string           `json:"gitops_managed_by,omitempty"`
	ApprovalID            string           `json:"approval_id,omitempty"`
	StepSeq               int              `json:"step_seq,omitempty"`
	ExpiresAtUnix         int64            `json:"expires_at_unix,omitempty"`
	RollbackToRevision    int              `json:"rollback_to_revision,omitempty"`
}

// ApprovalInterruptInfo is exposed to the caller and persisted as Eino interrupt state.
type ApprovalInterruptInfo struct {
	TargetUID             string `json:"target_uid,omitempty"`
	ApprovalID            string `json:"approval_id"`
	RunID                 string `json:"run_id"`
	SessionID             string `json:"session_id,omitempty"`
	ClusterID             string `json:"cluster_id,omitempty"`
	StepSeq               int    `json:"step_seq"`
	Action                string `json:"action"`
	Summary               string `json:"summary"`
	Namespace             string `json:"namespace,omitempty"`
	TargetKind            string `json:"target_kind,omitempty"`
	TargetName            string `json:"target_name,omitempty"`
	TargetResourceVersion string `json:"target_resource_version,omitempty"`
	DeliveryChannel       string `json:"delivery_channel"`
	GitOpsManagedBy       string `json:"gitops_managed_by,omitempty"`
	ManifestYAML          string `json:"manifest_yaml,omitempty"`
	PreviousYAML          string `json:"previous_yaml,omitempty"`
	ProjectedYAML         string `json:"projected_yaml,omitempty"`
	UnifiedDiff           string `json:"unified_diff,omitempty"`
	ValidationNotes       string `json:"validation_notes,omitempty"`
	RiskNotes             string `json:"risk_notes,omitempty"`
	ExpiresAtUnix         int64  `json:"expires_at_unix,omitempty"`
}

// ApprovalDecision is provided when resuming an approval interrupt.
type ApprovalDecision struct {
	Approved      bool   `json:"approved"`
	Comment       string `json:"comment,omitempty"`
	Reviewer      string `json:"reviewer,omitempty"`
	DecidedAtUnix int64  `json:"decided_at_unix,omitempty"`
}

// VerifyReport captures PostFixVerifier rollout steady-state checks.
type VerifyReport struct {
	Passed                 bool     `json:"passed"`
	Summary                string   `json:"summary"`
	TargetKind             string   `json:"target_kind,omitempty"`
	TargetName             string   `json:"target_name,omitempty"`
	DesiredReplicas        int      `json:"desired_replicas,omitempty"`
	UpdatedReplicas        int      `json:"updated_replicas,omitempty"`
	ReadyReplicas          int      `json:"ready_replicas,omitempty"`
	AvailableReplicas      int      `json:"available_replicas,omitempty"`
	Generation             int64    `json:"generation,omitempty"`
	ObservedGeneration     int64    `json:"observed_generation,omitempty"`
	RestartCountDelta      int      `json:"restart_count_delta,omitempty"`
	WarningEvents          []string `json:"warning_events,omitempty"`
	RollbackRecommendation string   `json:"rollback_recommendation,omitempty"`
	CheckedAtUnix          int64    `json:"checked_at_unix,omitempty"`
}

// IncidentState is strictly serializable and persisted by Eino's CheckPointStore.
// No clients, repositories, callbacks or other non-serializable dependencies belong here.
type IncidentState struct {
	RunID      string `json:"run_id"`
	SessionID  string `json:"session_id"`
	ClusterID  string `json:"cluster_id"`
	Namespace  string `json:"namespace"`
	TargetKind string `json:"target_kind,omitempty"`
	TargetName string `json:"target_name,omitempty"`
	UserPrompt string `json:"user_prompt"`

	// DeterministicPreflight products.
	PreflightSummary string           `json:"preflight_summary"`
	GitOpsManagedBy  string           `json:"gitops_managed_by,omitempty"`
	DeliveryMode     string           `json:"delivery_mode,omitempty"`
	MatchedRunbooks  []RunbookSnippet `json:"matched_runbooks,omitempty"`

	// Conversation and context-engineering state (never contains the static system prompt).
	Messages         []*schema.Message `json:"messages"`
	CompactedSummary string            `json:"compacted_summary,omitempty"`
	OffloadedBlobs   map[string]string `json:"offloaded_blobs,omitempty"`

	// Three-tier circuit breaker state.
	StepCount        int            `json:"step_count"`
	ToolCallCounts   map[string]int `json:"tool_call_counts"`
	DeadlineUnix     int64          `json:"deadline_unix"`
	L1WrapUp         bool           `json:"l1_wrap_up,omitempty"`
	BlockedToolCalls int            `json:"blocked_tool_calls,omitempty"`
	TimeoutToolCalls int            `json:"timeout_tool_calls,omitempty"`

	// Interrupt / approval resume anchors.
	PendingProposal *RemediationProposal `json:"pending_proposal,omitempty"`
	ApprovalID      string               `json:"approval_id,omitempty"`
	ResumeDecision  *ApprovalDecision    `json:"resume_decision,omitempty"`

	// Execution and verification results.
	ExecutionResult string        `json:"execution_result,omitempty"`
	Verification    *VerifyReport `json:"verification,omitempty"`
	FinalReport     string        `json:"final_report,omitempty"`
	Status          string        `json:"status,omitempty"`
	Error           string        `json:"error,omitempty"`

	// Frozen static prefix and token accounting.
	ToolSpecs          []tools.Spec `json:"tool_specs,omitempty"`
	StaticPrefixDigest string       `json:"static_prefix_digest,omitempty"`
	InputTokens        int          `json:"input_tokens,omitempty"`
	OutputTokens       int          `json:"output_tokens,omitempty"`
	CachedTokens       int          `json:"cached_tokens,omitempty"`

	// Internal graph routing token.
	NextRoute string `json:"next_route,omitempty"`
}

func init() {
	schema.RegisterName[IncidentState]("kubeforge_incident_state")
	schema.RegisterName[IncidentRunInput]("kubeforge_incident_run_input")
	schema.RegisterName[IncidentRunOutput]("kubeforge_incident_run_output")
	schema.RegisterName[RunbookSnippet]("kubeforge_runbook_snippet")
	schema.RegisterName[RemediationProposal]("kubeforge_remediation_proposal")
	schema.RegisterName[ApprovalInterruptInfo]("kubeforge_approval_interrupt_info")
	schema.RegisterName[ApprovalDecision]("kubeforge_approval_decision")
	schema.RegisterName[VerifyReport]("kubeforge_verify_report")
}
