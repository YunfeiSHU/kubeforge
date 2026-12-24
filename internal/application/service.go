package application

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

type Service struct {
	clusters  domain.ClusterRepository
	sessions  domain.SessionRepository
	messages  domain.MessageRepository
	approvals domain.ApprovalRepository
	audits    domain.AuditRepository
	knowledge domain.KnowledgeRepository
	policies  domain.PolicyRepository
	retriever *rag.Retriever
	mcpServer *mcp.Server
	evalSuite *evals.Suite
	k8sMgr    *k8sclient.Manager
	engine    *agent.Engine
	cipher    *crypto.Cipher

	// Phase 2B incident runtime dependencies.
	runs        domain.RunRepository
	runEvents   domain.RunEventRepository
	traces      domain.TraceSpanRepository
	checkpoints domain.CheckPointStore
	incident    IncidentRunner
	runHub      *RunEventHub
	runQueue    chan runJob
	runStartMu  sync.Mutex
	rollback    RollbackExecutor
}

func NewService(
	clusters domain.ClusterRepository,
	sessions domain.SessionRepository,
	messages domain.MessageRepository,
	approvals domain.ApprovalRepository,
	audits domain.AuditRepository,
	k8sMgr *k8sclient.Manager,
	engine *agent.Engine,
	cipher *crypto.Cipher,
) *Service {
	return &Service{
		clusters:  clusters,
		sessions:  sessions,
		messages:  messages,
		approvals: approvals,
		audits:    audits,
		k8sMgr:    k8sMgr,
		engine:    engine,
		cipher:    cipher,
	}
}

// --- Clusters ---

type CreateClusterInput struct {
	Name          string            `json:"name" binding:"required"`
	Environment   domain.ClusterEnv `json:"environment"`
	Source        string            `json:"source"` // "kubeconfig" | "local_default" | "in_cluster"
	ContextName   string            `json:"context_name"`
	Namespace     string            `json:"namespace"`
	Kubeconfig    string            `json:"kubeconfig"`
	ReadOnly      bool              `json:"read_only"`
	DeliveryMode  string            `json:"delivery_mode"` // "direct_apply" | "gitops_pr"
	GitRepo       string            `json:"git_repo"`
	GitBranch     string            `json:"git_branch"`
	GitPathPrefix string            `json:"git_path_prefix"`
	GitAPIBaseURL string            `json:"git_api_base_url"`
	GitToken      string            `json:"git_token"`
}

func (s *Service) ListLocalContexts() ([]k8sclient.LocalContextInfo, error) {
	return s.k8sMgr.ListLocalContexts()
}

func (s *Service) CreateCluster(ctx context.Context, in CreateClusterInput) (*domain.Cluster, error) {
	if in.Environment == "" {
		in.Environment = domain.EnvDev
	}
	if in.Source == "" {
		if strings.TrimSpace(in.Kubeconfig) != "" {
			in.Source = "kubeconfig"
		} else {
			in.Source = "local_default"
		}
	}

	resolvedCtx, serverURL, detectedNS, err := s.k8sMgr.ResolveClusterIdentity(in.Source, in.ContextName, in.Kubeconfig)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Namespace) == "" {
		in.Namespace = detectedNS
	}
	if in.Namespace == "" {
		in.Namespace = "default"
	}

	// Prevent registering the same underlying cluster twice
	existing, err := s.clusters.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, ex := range existing {
		if in.Source == "local_default" && ex.Source == "local_default" && ex.ContextName == resolvedCtx {
			return nil, fmt.Errorf("%w: Context %q 已接入为集群 %q，请勿重复接入", domain.ErrInvalidInput, resolvedCtx, ex.Name)
		}
		if serverURL != "" && ex.ServerURL != "" && strings.EqualFold(strings.TrimRight(ex.ServerURL, "/"), strings.TrimRight(serverURL, "/")) {
			return nil, fmt.Errorf("%w: 相同 APIServer (%s) 已接入为集群 %q，请勿重复接入", domain.ErrInvalidInput, serverURL, ex.Name)
		}
	}

	// Production clusters default to ReadOnly for safety.
	if in.Environment == domain.EnvProd {
		in.ReadOnly = true
	}

	enc, err := s.cipher.Encrypt(in.Kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("encrypt kubeconfig: %w", err)
	}
	deliveryMode := strings.ToLower(strings.TrimSpace(in.DeliveryMode))
	if deliveryMode == "" {
		deliveryMode = "direct_apply"
	}
	if deliveryMode != "direct_apply" && deliveryMode != "gitops_pr" {
		return nil, fmt.Errorf("%w: unsupported delivery_mode %q", domain.ErrInvalidInput, in.DeliveryMode)
	}
	gitTokenEnc, err := s.cipher.Encrypt(strings.TrimSpace(in.GitToken))
	if err != nil {
		return nil, fmt.Errorf("encrypt git token: %w", err)
	}

	now := time.Now()
	c := &domain.Cluster{
		ID:            uuid.NewString(),
		Name:          strings.TrimSpace(in.Name),
		Environment:   in.Environment,
		Source:        in.Source,
		ContextName:   resolvedCtx,
		ServerURL:     serverURL,
		Namespace:     in.Namespace,
		KubeconfigEnc: enc,
		ReadOnly:      in.ReadOnly,
		DeliveryMode:  deliveryMode,
		GitRepo:       strings.TrimSpace(in.GitRepo),
		GitBranch:     strings.TrimSpace(in.GitBranch),
		GitPathPrefix: strings.TrimSpace(in.GitPathPrefix),
		GitAPIBaseURL: strings.TrimSpace(in.GitAPIBaseURL),
		GitTokenEnc:   gitTokenEnc,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.clusters.Create(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Service) ListClusters(ctx context.Context) ([]*domain.Cluster, error) {
	return s.clusters.List(ctx)
}

func (s *Service) DeleteCluster(ctx context.Context, id string) error {
	s.k8sMgr.Invalidate(id)
	return s.clusters.Delete(ctx, id)
}

func (s *Service) TestCluster(ctx context.Context, id string) (*k8sclient.ConnectionStatus, error) {
	c, err := s.clusters.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.k8sMgr.TestConnection(ctx, c), nil
}

func (s *Service) GetClusterOverview(ctx context.Context, id, namespace string) (*k8sclient.ClusterOverview, error) {
	c, err := s.clusters.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.k8sMgr.GetClusterOverview(ctx, c, namespace)
}

// --- Sessions & Chat ---

type CreateSessionInput struct {
	Title     string `json:"title"`
	ClusterID string `json:"cluster_id"`
	Mode      string `json:"mode"`
}

func (s *Service) CreateSession(ctx context.Context, in CreateSessionInput) (*domain.Session, error) {
	if strings.TrimSpace(in.Title) == "" {
		in.Title = "New K8s Dev Session"
	}
	if in.Mode == "" {
		in.Mode = "auto"
	}
	now := time.Now()
	sess := &domain.Session{
		ID:        uuid.NewString(),
		Title:     in.Title,
		ClusterID: in.ClusterID,
		Mode:      in.Mode,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.sessions.Create(ctx, sess); err != nil {
		return nil, err
	}
	return sess, nil
}

type UpdateSessionInput struct {
	Title     *string `json:"title"`
	ClusterID *string `json:"cluster_id"`
	Mode      *string `json:"mode"`
}

func (s *Service) UpdateSession(ctx context.Context, id string, in UpdateSessionInput) (*domain.Session, error) {
	sess, err := s.sessions.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Title != nil && strings.TrimSpace(*in.Title) != "" {
		sess.Title = strings.TrimSpace(*in.Title)
	}
	if in.ClusterID != nil {
		sess.ClusterID = *in.ClusterID
	}
	if in.Mode != nil {
		switch *in.Mode {
		case "auto", "manifest", "debug":
			sess.Mode = *in.Mode
		default:
			return nil, fmt.Errorf("%w: unsupported mode %q", domain.ErrInvalidInput, *in.Mode)
		}
	}
	sess.UpdatedAt = time.Now()
	if err := s.sessions.Update(ctx, sess); err != nil {
		return nil, err
	}
	return sess, nil
}

func (s *Service) ListSessions(ctx context.Context) ([]*domain.Session, error) {
	return s.sessions.List(ctx)
}

func (s *Service) DeleteSession(ctx context.Context, id string) error {
	return s.sessions.Delete(ctx, id)
}

func (s *Service) GetSessionDetail(ctx context.Context, id string) (*domain.Session, []*domain.Message, []*domain.ApprovalRequest, error) {
	sess, err := s.sessions.GetByID(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	msgs, err := s.messages.ListBySession(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	approvals, err := s.approvals.ListBySession(ctx, id)
	if err != nil {
		return nil, nil, nil, err
	}
	return sess, msgs, approvals, nil
}

func (s *Service) RunChatTurn(ctx context.Context, sessionID, userPrompt string, onEvent func(ev agent.StreamEvent)) error {
	sess, err := s.sessions.GetByID(ctx, sessionID)
	if err != nil {
		return err
	}
	history, err := s.messages.ListBySession(ctx, sessionID)
	if err != nil {
		return err
	}

	var cluster *domain.Cluster
	if sess.ClusterID != "" {
		cluster, _ = s.clusters.GetByID(ctx, sess.ClusterID)
	}

	// Save user message first.
	userMsg := &domain.Message{
		ID:        uuid.NewString(),
		SessionID: sessionID,
		Role:      domain.RoleUser,
		Content:   userPrompt,
		CreatedAt: time.Now(),
	}
	if err := s.messages.Create(ctx, userMsg); err != nil {
		return err
	}

	// Auto-title session from first user prompt.
	if len(history) == 0 && (sess.Title == "New K8s Dev Session" || sess.Title == "") {
		runes := []rune(strings.TrimSpace(userPrompt))
		if len(runes) > 36 {
			sess.Title = string(runes[:36]) + "..."
		} else if len(runes) > 0 {
			sess.Title = string(runes)
		}
		sess.UpdatedAt = time.Now()
		_ = s.sessions.Update(ctx, sess)
	}

	out, err := s.engine.Run(ctx, agent.RunInput{
		Session:    sess,
		Cluster:    cluster,
		History:    history,
		UserPrompt: userPrompt,
		OnEvent:    onEvent,
		OnSaveMsg: func(msg *domain.Message) error {
			return s.messages.Create(ctx, msg)
		},
	})
	if err != nil {
		return err
	}

	assistantMsg := &domain.Message{
		ID:           uuid.NewString(),
		SessionID:    sessionID,
		Role:         domain.RoleAssistant,
		Content:      out.FinalContent,
		ArtifactYAML: out.ArtifactYAML,
		CreatedAt:    time.Now(),
	}
	if err := s.messages.Create(ctx, assistantMsg); err != nil {
		return err
	}

	sess.UpdatedAt = time.Now()
	_ = s.sessions.Update(ctx, sess)
	return nil
}

// --- Direct Manifest Validation & Approvals (L2 HITL) ---

func (s *Service) ValidateManifest(rawYAML string) *manifest.ValidationReport {
	return manifest.Validate(rawYAML)
}

func (s *Service) ListPendingApprovals(ctx context.Context) ([]*domain.ApprovalRequest, error) {
	return s.approvals.ListPending(ctx)
}

func (s *Service) ApproveAndExecute(ctx context.Context, approvalID, comment string) (*domain.ApprovalRequest, error) {
	return s.ApproveAndExecuteWithOptions(ctx, approvalID, comment, false)
}

func (s *Service) ApproveAndExecuteWithOptions(ctx context.Context, approvalID, comment string, forceConflicts bool) (*domain.ApprovalRequest, error) {
	req, err := s.approvals.GetByID(ctx, approvalID)
	if err != nil {
		return nil, err
	}
	if req.RunID != "" && s.incident != nil {
		return s.approveIncidentRun(ctx, req, comment)
	}
	if req.Status != domain.ApprovalPending {
		return nil, domain.ErrApprovalNotReady
	}
	if req.ClusterID == "" {
		return nil, fmt.Errorf("%w: no target cluster bound to this approval request", domain.ErrInvalidInput)
	}

	// Re-validate manifest against currently active compliance policies (prevents TOCTOU policy bypass).
	valReport := s.ValidateManifestWithPolicies(ctx, req.ManifestYAML)
	if !valReport.Valid {
		_ = s.audits.Create(ctx, &domain.AuditLog{
			ID:        uuid.NewString(),
			SessionID: req.SessionID,
			ClusterID: req.ClusterID,
			Actor:     "user",
			Action:    "approve_policy_recheck",
			RiskLevel: domain.RiskL2Mutate,
			Detail:    fmt.Sprintf("Approval %s blocked by active compliance policy: %s", req.ID, valReport.SummaryText()),
			Status:    "blocked",
			CreatedAt: time.Now(),
		})
		return nil, fmt.Errorf("%w: blocked by active compliance policy re-check:\n%s", domain.ErrForbidden, valReport.SummaryText())
	}

	cluster, err := s.clusters.GetByID(ctx, req.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("load target cluster: %w", err)
	}

	if req.Action != "k8s_apply_manifest" || req.RunID != "" || req.ExpiresAt == nil || !time.Now().Before(*req.ExpiresAt) || forceConflicts {
		return nil, domain.ErrForbidden
	}
	// Atomic CAS claim prevents concurrent duplicate execution.
	claimed, err := s.approvals.ClaimPending(ctx, approvalID, domain.ApprovalApproved, comment)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, domain.ErrApprovalNotReady
	}
	req.ReviewerComment = comment
	req.Status = domain.ApprovalApproved
	req.UpdatedAt = time.Now()

	var execOutput string
	var execAction = "approve_and_apply"
	var execErr error

	if req.DeliveryChannel == "gitops_pr" {
		if err := s.k8sMgr.CheckPRTarget(ctx, cluster, req); err != nil {
			execErr = err
		} else {
			execAction = "approve_and_gitops_pr"
			prRes, prErr := gitops.NewDeliverer(s.cipher).CreateManifestPR(ctx, cluster, req)
			if prErr != nil {
				execErr = prErr
			} else {
				execOutput = fmt.Sprintf("GitOps PR #%d created: %s (branch=%s, file=%s)", prRes.PRNumber, prRes.PRURL, prRes.Branch, prRes.FilePath)
			}
		}
	} else {
		applyRes, applyErr := s.k8sMgr.ApplyApproved(ctx, cluster, req)
		if applyErr != nil {
			execErr = applyErr
		} else {
			execOutput = strings.Join(applyRes.Messages, "\n")
		}
	}

	if execErr != nil {
		req.Status = domain.ApprovalFailed
		req.ExecutionOutput = execErr.Error()
		req.UpdatedAt = time.Now()
		_ = s.approvals.Update(ctx, req)
		_ = s.audits.Create(ctx, &domain.AuditLog{
			ID:        uuid.NewString(),
			SessionID: req.SessionID,
			ClusterID: req.ClusterID,
			Actor:     "user",
			Action:    execAction,
			RiskLevel: domain.RiskL2Mutate,
			Detail:    fmt.Sprintf("Approval %s failed: %v", req.ID, execErr),
			Status:    "failed",
			CreatedAt: time.Now(),
		})
		return req, execErr
	}

	req.Status = domain.ApprovalExecuted
	req.ExecutionOutput = execOutput
	req.UpdatedAt = time.Now()
	if err := s.approvals.Update(ctx, req); err != nil {
		return req, err
	}
	if parentID, ok := strings.CutPrefix(req.ID, "reverse-"); ok {
		parent, err := s.approvals.GetByID(ctx, parentID)
		if err != nil {
			return req, err
		}
		parent.RollbackStatus = "rolled_back"
		if err = s.approvals.Update(ctx, parent); err != nil {
			return req, err
		}
	}

	_ = s.audits.Create(ctx, &domain.AuditLog{
		ID:        uuid.NewString(),
		SessionID: req.SessionID,
		ClusterID: req.ClusterID,
		Actor:     "user",
		Action:    execAction,
		RiskLevel: domain.RiskL2Mutate,
		Detail:    fmt.Sprintf("Approval %s executed: %s", req.ID, req.ExecutionOutput),
		Status:    "executed",
		CreatedAt: time.Now(),
	})

	return req, nil
}

func (s *Service) RejectApproval(ctx context.Context, approvalID, comment string) (*domain.ApprovalRequest, error) {
	req, err := s.approvals.GetByID(ctx, approvalID)
	if err != nil {
		return nil, err
	}
	if req.RunID != "" && s.incident != nil {
		return s.rejectIncidentRun(ctx, req, comment)
	}
	claimed, err := s.approvals.ClaimPending(ctx, approvalID, domain.ApprovalRejected, comment)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, domain.ErrApprovalNotReady
	}
	req.Status = domain.ApprovalRejected
	req.ReviewerComment = comment
	req.UpdatedAt = time.Now()
	_ = s.audits.Create(ctx, &domain.AuditLog{
		ID:        uuid.NewString(),
		SessionID: req.SessionID,
		ClusterID: req.ClusterID,
		Actor:     "user",
		Action:    "reject_approval",
		RiskLevel: domain.RiskL2Mutate,
		Detail:    fmt.Sprintf("Approval %s rejected: %s", req.ID, comment),
		Status:    "rejected",
		CreatedAt: time.Now(),
	})
	return req, nil
}

// ApproveRequest is the canonical service entrypoint for approving an approval request.
// Legacy approvals without a RunID keep using direct manifest apply/GitOps delivery;
// incident approvals perform TTL + CAS + Eino Resume.
func (s *Service) ApproveRequest(ctx context.Context, approvalID, comment string) (*domain.ApprovalRequest, error) {
	return s.ApproveAndExecuteWithOptions(ctx, approvalID, comment, false)
}

// RejectRequest is the canonical service entrypoint for rejecting an approval request.
func (s *Service) RejectRequest(ctx context.Context, approvalID, comment string) (*domain.ApprovalRequest, error) {
	return s.RejectApproval(ctx, approvalID, comment)
}

func (s *Service) ListAuditLogs(ctx context.Context, limit int) ([]*domain.AuditLog, error) {
	return s.audits.ListRecent(ctx, limit)
}
