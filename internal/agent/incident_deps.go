package agent

import (
	"context"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	"go.opentelemetry.io/otel/trace"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

const (
	DefaultMaxSteps         = 10
	DefaultMaxSameToolCalls = 2
	DefaultToolTimeout      = 15 * time.Second
	DefaultLLMTimeout       = 45 * time.Second
	DefaultRunTimeout       = 180 * time.Second
)

// CircuitBreakerConfig configures L1 step, L2 duplicate-tool and L3 timeout circuit breakers.
type CircuitBreakerConfig struct {
	MaxSteps         int           `json:"max_steps"`
	MaxSameToolCalls int           `json:"max_same_tool_calls"`
	ToolTimeout      time.Duration `json:"tool_timeout"`
	LLMTimeout       time.Duration `json:"llm_timeout"`
	RunTimeout       time.Duration `json:"run_timeout"`
}

// DefaultCircuitBreakerConfig returns the V2 design defaults.
func DefaultCircuitBreakerConfig() CircuitBreakerConfig {
	return CircuitBreakerConfig{
		MaxSteps:         DefaultMaxSteps,
		MaxSameToolCalls: DefaultMaxSameToolCalls,
		ToolTimeout:      DefaultToolTimeout,
		LLMTimeout:       DefaultLLMTimeout,
		RunTimeout:       DefaultRunTimeout,
	}
}

func (c CircuitBreakerConfig) withDefaults() CircuitBreakerConfig {
	d := DefaultCircuitBreakerConfig()
	if c.MaxSteps <= 0 {
		c.MaxSteps = d.MaxSteps
	}
	if c.MaxSameToolCalls <= 0 {
		c.MaxSameToolCalls = d.MaxSameToolCalls
	}
	if c.ToolTimeout <= 0 {
		c.ToolTimeout = d.ToolTimeout
	}
	if c.LLMTimeout <= 0 {
		c.LLMTimeout = d.LLMTimeout
	}
	if c.RunTimeout <= 0 {
		c.RunTimeout = d.RunTimeout
	}
	return c
}

// PreflightFetcher deterministically gathers cluster snapshots, GitOps ownership and runbooks.
type PreflightFetcher interface {
	Fetch(ctx context.Context, in IncidentRunInput) (*PreflightResult, error)
}

// PreflightResult is the zero-token deterministic preflight snapshot.
type PreflightResult struct {
	Summary         string
	GitOpsManagedBy string
	DeliveryMode    string
	Runbooks        []RunbookSnippet
}

// ReadOnlyToolExecutor exposes frozen L0/MCP read-only tools to the planner.
type ReadOnlyToolExecutor interface {
	ListTools() []tools.Spec
	Execute(ctx context.Context, in IncidentRunInput, toolName, argsJSON string) (string, error)
}

// RemediationCheckInput bundles the target run and proposal for validation/dry-run.
type RemediationCheckInput struct {
	Run      IncidentRunInput
	Proposal RemediationProposal
}

// DryRunResult contains the server-side dry-run diff and resourceVersion anchor.
type DryRunResult struct {
	PreparedManifest      string
	PreviousYAML          string
	ProjectedYAML         string
	UnifiedDiff           string
	TargetKind            string
	TargetName            string
	TargetUID             string
	TargetResourceVersion string
	DeliveryChannel       string
	ValidationNotes       string
	RiskNotes             []string
}

// DryRunPolicyChecker performs static/policy compliance checks and SSA dry-run diffing.
type DryRunPolicyChecker interface {
	Validate(ctx context.Context, req RemediationCheckInput) (*manifest.ValidationReport, error)
	DryRunDiff(ctx context.Context, req RemediationCheckInput) (*DryRunResult, error)
}

// RemediationExecutor performs approved delivery and post-change verification.
type RemediationExecutor interface {
	CheckResourceVersion(ctx context.Context, in IncidentRunInput, targetKind, targetName string) (string, error)
	DirectApply(ctx context.Context, in IncidentRunInput, proposal *RemediationProposal) (string, error)
	RolloutUndo(ctx context.Context, in IncidentRunInput, proposal *RemediationProposal) (string, error)
	CreateGitOpsPR(ctx context.Context, in IncidentRunInput, proposal *RemediationProposal) (string, error)
	VerifyRollout(ctx context.Context, in IncidentRunInput, proposal *RemediationProposal) (*VerifyReport, error)
}

// RunEventSink receives persisted/streamed run lifecycle events.
type RunEventSink interface {
	Emit(ctx context.Context, runID, eventType string, payload any)
}

// IncidentDeps holds all external dependencies injected into graph nodes.
// Dependencies are deliberately kept outside IncidentState for checkpoint serialization.
type IncidentDeps struct {
	ChatModel   einomodel.ToolCallingChatModel
	Preflight   PreflightFetcher
	Tools       ReadOnlyToolExecutor
	Policy      DryRunPolicyChecker
	Remediation RemediationExecutor
	Approvals   domain.ApprovalRepository
	Events      RunEventSink
	Config      CircuitBreakerConfig
	// ContextBudget optionally overrides the default Tier 1/2/3 context compaction thresholds.
	ContextBudget ContextBudgetConfig
	// ModelName is the configured LLM model name used for GenAI span attribution and cost estimation.
	ModelName string
	// Tracer is the OTel tracer used to build the run -> node -> llm/tool span tree.
	// Nil disables OTel callback instrumentation.
	Tracer trace.Tracer
	// TraceSpans is the local trace_spans repository dual-written by the OTel callback.
	TraceSpans domain.TraceSpanRepository
}
