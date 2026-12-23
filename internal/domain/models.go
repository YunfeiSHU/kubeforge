package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound         = errors.New("resource not found")
	ErrForbidden        = errors.New("operation forbidden")
	ErrInvalidInput     = errors.New("invalid input")
	ErrApprovalRequired = errors.New("human approval required")
	ErrApprovalNotReady = errors.New("approval is not in pending state")
)

// RiskLevel defines the 3-tier execution governance model from the blueprint.
type RiskLevel string

const (
	RiskL0ReadOnly RiskLevel = "L0" // Auto-executed read-only / dry-run / lint
	RiskL1Sandbox  RiskLevel = "L1" // Local workspace generation / sandbox test
	RiskL2Mutate   RiskLevel = "L2" // Cluster apply/patch/delete -> requires human approval
)

// ClusterEnv restricts mutation behavior by environment.
type ClusterEnv string

const (
	EnvDev     ClusterEnv = "dev"
	EnvStaging ClusterEnv = "staging"
	EnvProd    ClusterEnv = "prod"
)

// Cluster represents a registered Kubernetes cluster configuration.
type Cluster struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Environment   ClusterEnv `json:"environment"`
	Source        string     `json:"source"` // "kubeconfig" | "local_default" | "in_cluster"
	ContextName   string     `json:"context_name"`
	ServerURL     string     `json:"server_url"`
	Namespace     string     `json:"namespace"`
	KubeconfigEnc string     `json:"-"` // AES-256-GCM encrypted kubeconfig YAML
	ReadOnly      bool       `json:"read_only"`
	DeliveryMode  string     `json:"delivery_mode"` // "direct_apply" | "gitops_pr"
	GitRepo       string     `json:"git_repo,omitempty"`
	GitBranch     string     `json:"git_branch,omitempty"`
	GitPathPrefix string     `json:"git_path_prefix,omitempty"`
	GitAPIBaseURL string     `json:"git_api_base_url,omitempty"`
	GitTokenEnc   string     `json:"-"` // AES-256-GCM encrypted Git PAT
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Session represents a K8s development conversation session.
type Session struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	ClusterID string    `json:"cluster_id"`
	Mode      string    `json:"mode"` // "manifest" | "operator" | "debug"
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// MessageRole identifies the author of a session message.
type MessageRole string

const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleTool      MessageRole = "tool"
	RoleSystem    MessageRole = "system"
)

// Message stores conversation turns and structured tool traces.
type Message struct {
	ID           string      `json:"id"`
	SessionID    string      `json:"session_id"`
	Role         MessageRole `json:"role"`
	Content      string      `json:"content"`
	ToolName     string      `json:"tool_name,omitempty"`
	ToolCallID   string      `json:"tool_call_id,omitempty"`
	ToolArgsJSON string      `json:"tool_args_json,omitempty"`
	ArtifactYAML string      `json:"artifact_yaml,omitempty"`
	CreatedAt    time.Time   `json:"created_at"`
}

// ApprovalStatus tracks L2 Human-in-the-Loop change governance.
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	ApprovalRejected ApprovalStatus = "rejected"
	ApprovalExecuted ApprovalStatus = "executed"
	ApprovalFailed   ApprovalStatus = "failed"
)

// ApprovalRequest represents a gated L2 cluster mutation awaiting human sign-off.
type ApprovalRequest struct {
	ID              string         `json:"id"`
	SessionID       string         `json:"session_id"`
	ClusterID       string         `json:"cluster_id"`
	Action          string         `json:"action"` // e.g., "k8s_apply_manifest"
	Namespace       string         `json:"namespace"`
	Summary         string         `json:"summary"`
	RiskLevel       RiskLevel      `json:"risk_level"`
	RiskNotes       string         `json:"risk_notes"`
	ManifestYAML    string         `json:"manifest_yaml"`
	PreviousYAML    string         `json:"previous_yaml"`
	ProjectedYAML   string         `json:"projected_yaml,omitempty"`
	UnifiedDiff     string         `json:"unified_diff"`
	ValidationNotes string         `json:"validation_notes"`
	Status          ApprovalStatus `json:"status"`
	ReviewerComment string         `json:"reviewer_comment,omitempty"`
	ExecutionOutput string         `json:"execution_output,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// AuditLog records every L0/L1/L2 action and approval decision for traceability.
type AuditLog struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	ClusterID string    `json:"cluster_id"`
	Actor     string    `json:"actor"` // "agent" | "user"
	Action    string    `json:"action"`
	RiskLevel RiskLevel `json:"risk_level"`
	Detail    string    `json:"detail"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// Repository interfaces (Dependency Inversion: implemented by internal/infra/persistence).
type ClusterRepository interface {
	Create(ctx context.Context, c *Cluster) error
	GetByID(ctx context.Context, id string) (*Cluster, error)
	List(ctx context.Context) ([]*Cluster, error)
	Delete(ctx context.Context, id string) error
}

type SessionRepository interface {
	Create(ctx context.Context, s *Session) error
	GetByID(ctx context.Context, id string) (*Session, error)
	List(ctx context.Context) ([]*Session, error)
	Update(ctx context.Context, s *Session) error
	Delete(ctx context.Context, id string) error
}

type MessageRepository interface {
	Create(ctx context.Context, m *Message) error
	ListBySession(ctx context.Context, sessionID string) ([]*Message, error)
}

type ApprovalRepository interface {
	Create(ctx context.Context, a *ApprovalRequest) error
	GetByID(ctx context.Context, id string) (*ApprovalRequest, error)
	ListBySession(ctx context.Context, sessionID string) ([]*ApprovalRequest, error)
	ListPending(ctx context.Context) ([]*ApprovalRequest, error)
	ClaimPending(ctx context.Context, id string, nextStatus ApprovalStatus, comment string) (bool, error)
	Update(ctx context.Context, a *ApprovalRequest) error
}

type AuditRepository interface {
	Create(ctx context.Context, log *AuditLog) error
	ListRecent(ctx context.Context, limit int) ([]*AuditLog, error)
}
