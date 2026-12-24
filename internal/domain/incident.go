package domain

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors for the incident orchestration persistence layer.
var (
	ErrConflict        = errors.New("concurrent modification conflict")
	ErrApprovalExpired = errors.New("approval expired")
	ErrDriftDetected   = errors.New("target resource drift detected")
)

// RunStatus tracks the lifecycle of an asynchronous incident diagnosis run.
type RunStatus string

const (
	RunQueued          RunStatus = "queued"
	RunRunning         RunStatus = "running"
	RunWaitingApproval RunStatus = "waiting_approval"
	RunResuming        RunStatus = "resuming"
	RunVerifying       RunStatus = "verifying"
	RunAwaitingSync    RunStatus = "awaiting_sync"
	RunAwaitingMerge   RunStatus = "awaiting_merge"
	RunSucceeded       RunStatus = "succeeded"
	RunFailed          RunStatus = "failed"
	RunExpired         RunStatus = "expired"
	RunAborted         RunStatus = "aborted"
)

// AgentRun is the durable record of a single incident diagnosis / remediation run.
type AgentRun struct {
	ID               string     `json:"id"`
	SessionID        string     `json:"session_id"`
	ClusterID        string     `json:"cluster_id"`
	Namespace        string     `json:"namespace"`
	TargetKind       string     `json:"target_kind,omitempty"`
	TargetName       string     `json:"target_name,omitempty"`
	UserPrompt       string     `json:"user_prompt"`
	Status           RunStatus  `json:"status"`
	StepCount        int        `json:"step_count"`
	TraceID          string     `json:"trace_id,omitempty"`
	InputTokens      int        `json:"input_tokens"`
	OutputTokens     int        `json:"output_tokens"`
	CachedTokens     int        `json:"cached_tokens"`
	EstimatedCostUSD float64    `json:"estimated_cost_usd"`
	ErrorMessage     string     `json:"error_message,omitempty"`
	Version          int        `json:"version"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

// RunStatusPatch contains optional fields applied atomically with a CAS status transition.
type RunStatusPatch struct {
	StepCount    *int
	TraceID      *string
	ErrorMessage *string
	FinishedAt   *time.Time
}

// RunEvent is one SSE event persisted in the run_events append-only sequence.
type RunEvent struct {
	Seq         int64     `json:"seq"`
	RunID       string    `json:"run_id"`
	EventType   string    `json:"event_type"`
	PayloadJSON string    `json:"payload_json"`
	CreatedAt   time.Time `json:"created_at"`
}

// TraceSpan is a lightweight local OTel span used to rebuild the Run -> Step -> LLM/Tool latency tree.
type TraceSpan struct {
	SpanID       string    `json:"span_id"`
	TraceID      string    `json:"trace_id"`
	ParentSpanID string    `json:"parent_span_id,omitempty"`
	RunID        string    `json:"run_id"`
	Kind         string    `json:"kind"`
	Name         string    `json:"name"`
	Status       string    `json:"status"`
	LatencyMs    int64     `json:"latency_ms"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
	CachedTokens int       `json:"cached_tokens"`
	CostUSD      float64   `json:"cost_usd"`
	AttrsJSON    string    `json:"attrs_json,omitempty"`
	StartedAt    time.Time `json:"started_at"`
}

// RunRepository persists asynchronous incident runs with in-flight deduplication and optimistic locking.
type RunRepository interface {
	CreateOrFindActive(ctx context.Context, run *AgentRun) (*AgentRun, bool, error)
	GetByID(ctx context.Context, id string) (*AgentRun, error)
	List(ctx context.Context) ([]*AgentRun, error)
	ListBySession(ctx context.Context, sessionID string) ([]*AgentRun, error)
	UpdateStatusCAS(ctx context.Context, id string, expectedVersion int, fromStatus, toStatus RunStatus, patch RunStatusPatch) (*AgentRun, error)
	UpdateMetrics(ctx context.Context, id string, inputTokens, outputTokens, cachedTokens int, costUSD float64) error
}

// RunEventRepository persists append-only run events for SSE Last-Event-ID replay.
type RunEventRepository interface {
	Append(ctx context.Context, ev *RunEvent) (int64, error)
	ListAfterSeq(ctx context.Context, runID string, afterSeq int64) ([]*RunEvent, error)
}

// TraceSpanRepository persists lightweight OTel spans keyed by run.
type TraceSpanRepository interface {
	Create(ctx context.Context, span *TraceSpan) error
	ListByRun(ctx context.Context, runID string) ([]*TraceSpan, error)
}

// CheckPointStore is aligned with Eino compose.CheckPointStore and extended with TTL maintenance.
type CheckPointStore interface {
	Get(ctx context.Context, checkPointID string) ([]byte, bool, error)
	Set(ctx context.Context, checkPointID string, checkPoint []byte) error
	SetWithTTL(ctx context.Context, checkPointID, runID string, checkPoint []byte, ttl time.Duration) error
	DeleteExpired(ctx context.Context) (int64, error)
}
