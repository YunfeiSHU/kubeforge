package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

const (
	defaultIncidentWorkers     = 4
	defaultIncidentQueueSize   = 256
	defaultRunEventBufferSize  = 128
	incidentResumeTimeout      = 3 * time.Minute
	estimatedInputTokenCostUSD = 0.5 / 1_000_000
	estimatedOutputTokenCost   = 1.5 / 1_000_000
)

// IncidentRunner is implemented by *agent.IncidentRunner and test doubles.
type IncidentRunner interface {
	Start(ctx context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error)
	Resume(ctx context.Context, runID, interruptID string, decision agent.ApprovalDecision) (*agent.IncidentRunOutput, error)
}

// RollbackExecutor performs a snapshot-based rollback for an approval request.
type RollbackExecutor interface {
	Rollback(ctx context.Context, approval *domain.ApprovalRequest) (string, error)
}

var (
	_ IncidentRunner     = (*agent.IncidentRunner)(nil)
	_ agent.RunEventSink = (*RunEventHub)(nil)
)

// StartRunInput starts (or deduplicates) an asynchronous incident run.
type StartRunInput struct {
	SessionID  string `json:"session_id"`
	ClusterID  string `json:"cluster_id"`
	Namespace  string `json:"namespace"`
	TargetKind string `json:"target_kind"`
	TargetName string `json:"target_name"`
	UserPrompt string `json:"user_prompt"`
}

type runJob struct {
	run *domain.AgentRun
}

type runEventSubscriber struct {
	ch chan *domain.RunEvent
}

// RunEventHub persists run events and fans them out to live SSE subscribers.
type RunEventHub struct {
	mu       sync.Mutex
	emitMu   sync.Mutex
	repo     domain.RunEventRepository
	subs     map[string]map[*runEventSubscriber]struct{}
	localSeq int64
}

func NewRunEventHub(repo domain.RunEventRepository) *RunEventHub {
	return &RunEventHub{
		repo: repo,
		subs: make(map[string]map[*runEventSubscriber]struct{}),
	}
}

func (h *RunEventHub) setRepository(repo domain.RunEventRepository) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.repo = repo
	h.mu.Unlock()
}

// Emit implements agent.RunEventSink.
func (h *RunEventHub) Emit(ctx context.Context, runID, eventType string, payload any) {
	_, _ = h.Append(ctx, runID, eventType, payload)
}

// Append persists an event and broadcasts it to active subscribers.
func (h *RunEventHub) Append(ctx context.Context, runID, eventType string, payload any) (*domain.RunEvent, error) {
	if h == nil || strings.TrimSpace(runID) == "" {
		return nil, fmt.Errorf("%w: run_id is required for run event", domain.ErrInvalidInput)
	}
	raw, err := marshalEventPayload(payload)
	if err != nil {
		return nil, err
	}
	ev := &domain.RunEvent{
		RunID:       runID,
		EventType:   eventType,
		PayloadJSON: raw,
		CreatedAt:   time.Now().UTC(),
	}
	h.emitMu.Lock()
	defer h.emitMu.Unlock()
	h.mu.Lock()
	repo := h.repo
	h.mu.Unlock()
	if repo != nil {
		seq, err := repo.Append(ctx, ev)
		if err != nil {
			return nil, err
		}
		ev.Seq = seq
	} else {
		h.mu.Lock()
		h.localSeq++
		ev.Seq = h.localSeq
		h.mu.Unlock()
	}
	h.broadcast(runID, ev)
	return ev, nil
}

func marshalEventPayload(payload any) (string, error) {
	if payload == nil {
		return "{}", nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf(`{"message":%q}`, fmt.Sprint(payload)), nil
	}
	return string(raw), nil
}

func (h *RunEventHub) broadcast(runID string, ev *domain.RunEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := h.subs[runID]
	for sub := range subs {
		select {
		case sub.ch <- ev:
		default:
			// Slow consumers can recover via Last-Event-ID replay; never block the worker.
		}
	}
}

func (h *RunEventHub) subscribe(runID string) *runEventSubscriber {
	h.mu.Lock()
	defer h.mu.Unlock()
	sub := &runEventSubscriber{ch: make(chan *domain.RunEvent, defaultRunEventBufferSize)}
	if h.subs[runID] == nil {
		h.subs[runID] = make(map[*runEventSubscriber]struct{})
	}
	h.subs[runID][sub] = struct{}{}
	return sub
}

func (h *RunEventHub) unsubscribe(runID string, sub *runEventSubscriber) {
	if h == nil || sub == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if subs := h.subs[runID]; subs != nil {
		if _, ok := subs[sub]; ok {
			delete(subs, sub)
			close(sub.ch)
		}
		if len(subs) == 0 {
			delete(h.subs, runID)
		}
	}
}

// AttachIncidentRuntime wires the durable repositories, event hub and Eino runner into Service.
func (s *Service) AttachIncidentRuntime(
	runs domain.RunRepository,
	events domain.RunEventRepository,
	traces domain.TraceSpanRepository,
	checkpoints domain.CheckPointStore,
	runner IncidentRunner,
) {
	s.runs = runs
	s.runEvents = events
	s.traces = traces
	s.checkpoints = checkpoints
	s.incident = runner
	if s.runHub == nil {
		s.runHub = NewRunEventHub(events)
	} else {
		s.runHub.setRepository(events)
	}
	if s.runQueue == nil {
		q := make(chan runJob, defaultIncidentQueueSize)
		s.runQueue = q
		for i := 0; i < defaultIncidentWorkers; i++ {
			go s.runWorker(q)
		}
	}
}

// SetRunEventHub allows main/tests to share the same hub with the Eino RunEventSink.
func (s *Service) SetRunEventHub(hub *RunEventHub) {
	s.runHub = hub
	if hub != nil && s.runEvents != nil {
		hub.setRepository(s.runEvents)
	}
}

// SetRollbackExecutor overrides snapshot rollback execution (useful for tests / custom runtimes).
func (s *Service) SetRollbackExecutor(exec RollbackExecutor) {
	s.rollback = exec
}

// StartIncidentRun creates or reuses an in-flight run and asynchronously executes the Eino graph.
func (s *Service) StartIncidentRun(ctx context.Context, in StartRunInput) (*domain.AgentRun, bool, error) {
	if s.runs == nil || s.runQueue == nil || s.incident == nil {
		return nil, false, fmt.Errorf("incident runtime not configured")
	}
	if strings.TrimSpace(in.UserPrompt) == "" {
		return nil, false, fmt.Errorf("%w: user_prompt is required", domain.ErrInvalidInput)
	}
	ns := strings.TrimSpace(in.Namespace)
	if ns == "" {
		ns = "default"
	}
	now := time.Now().UTC()
	run := &domain.AgentRun{
		ID:         uuid.NewString(),
		SessionID:  strings.TrimSpace(in.SessionID),
		ClusterID:  strings.TrimSpace(in.ClusterID),
		Namespace:  ns,
		TargetKind: strings.TrimSpace(in.TargetKind),
		TargetName: strings.TrimSpace(in.TargetName),
		UserPrompt: in.UserPrompt,
		Status:     domain.RunQueued,
		TraceID:    strings.ReplaceAll(uuid.NewString(), "-", ""),
		Version:    1,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	s.runStartMu.Lock()
	saved, deduplicated, err := s.runs.CreateOrFindActive(ctx, run)
	s.runStartMu.Unlock()
	if err != nil {
		return nil, false, err
	}
	if deduplicated {
		return saved, true, nil
	}
	_ = s.emitRunEvent(ctx, saved.ID, "status", map[string]any{
		"status": string(domain.RunQueued),
		"run_id": saved.ID,
	})
	select {
	case s.runQueue <- runJob{run: saved}:
	case <-ctx.Done():
		return saved, false, ctx.Err()
	}
	return saved, false, nil
}

func (s *Service) runWorker(queue <-chan runJob) {
	for job := range queue {
		if job.run == nil {
			continue
		}
		s.executeStartRun(job.run)
	}
}

func (s *Service) executeStartRun(run *domain.AgentRun) {
	ctx, cancel := context.WithTimeout(context.Background(), incidentResumeTimeout)
	defer cancel()
	updated, err := s.transitionRunStatus(ctx, run.ID, domain.RunRunning, domain.RunStatusPatch{})
	if err != nil || updated == nil {
		return
	}
	_ = s.emitRunEvent(ctx, run.ID, "status", map[string]any{
		"status": string(domain.RunRunning),
		"run_id": run.ID,
	})
	out, startErr := s.incident.Start(ctx, agent.IncidentRunInput{
		RunID:      updated.ID,
		SessionID:  updated.SessionID,
		ClusterID:  updated.ClusterID,
		Namespace:  updated.Namespace,
		TargetKind: updated.TargetKind,
		TargetName: updated.TargetName,
		UserPrompt: updated.UserPrompt,
	})
	if startErr != nil {
		errText := startErr.Error()
		now := time.Now().UTC()
		_, _ = s.transitionRunStatus(ctx, run.ID, domain.RunFailed, domain.RunStatusPatch{
			ErrorMessage: &errText,
			FinishedAt:   &now,
		})
		_ = s.emitRunEvent(ctx, run.ID, "error", map[string]any{
			"run_id": run.ID,
			"error":  errText,
			"status": string(domain.RunFailed),
		})
		s.recordRunSpan(ctx, updated, nil, "error", time.Now(), 0)
		return
	}
	if _, err := s.applyRunOutcome(ctx, run.ID, out, nil, false); err != nil {
		errText := err.Error()
		now := time.Now().UTC()
		_, _ = s.transitionRunStatus(ctx, run.ID, domain.RunFailed, domain.RunStatusPatch{
			ErrorMessage: &errText,
			FinishedAt:   &now,
		})
		_ = s.emitRunEvent(ctx, run.ID, "error", map[string]any{
			"run_id": run.ID,
			"error":  errText,
		})
	}
}

func (s *Service) applyRunOutcome(
	ctx context.Context,
	runID string,
	out *agent.IncidentRunOutput,
	decision *agent.ApprovalDecision,
	resumed bool,
) (*domain.AgentRun, error) {
	if out == nil {
		out = &agent.IncidentRunOutput{RunID: runID, Status: "failed", Error: "nil incident runner output"}
	}
	if s.runs != nil && out.RunID == "" {
		out.RunID = runID
	}
	if s.runs != nil {
		cost := out.EstimatedCostUSD
		if cost <= 0 {
			cost = estimateIncidentCostUSD(out.InputTokens, out.OutputTokens)
		}
		_ = s.runs.UpdateMetrics(ctx, runID, out.InputTokens, out.OutputTokens, out.CachedTokens, cost)
	}
	if out.Interrupted || out.Status == "waiting_approval" || out.Status == "waiting" {
		approvalID := extractApprovalID(out)
		interruptID := strings.TrimSpace(out.InterruptID)
		if approvalID != "" && interruptID != "" {
			s.persistApprovalInterruptID(ctx, approvalID, interruptID)
		}
		waitPatch := domain.RunStatusPatch{}
		if traceID := strings.TrimSpace(out.TraceID); traceID != "" {
			waitPatch.TraceID = &traceID
		}
		updatedRun, err := s.transitionRunStatus(ctx, runID, domain.RunWaitingApproval, waitPatch)
		if updatedRun == nil {
			updatedRun = &domain.AgentRun{ID: runID, Status: domain.RunWaitingApproval}
		}
		_ = s.emitRunEvent(ctx, runID, "status", map[string]any{
			"status":       string(domain.RunWaitingApproval),
			"run_id":       runID,
			"approval_id":  approvalID,
			"interrupt_id": interruptID,
			"step_count":   out.StepCount,
			"input_tokens": out.InputTokens,
		})
		if updatedRun != nil {
			s.recordRunSpan(ctx, updatedRun, out, "interrupted", time.Now(), 0)
		}
		return updatedRun, err
	}

	status := mapOutputRunStatus(out)
	errText := strings.TrimSpace(out.Error)
	if status == domain.RunFailed && errText == "" {
		errText = strings.TrimSpace(out.ExecutionResult)
		if errText == "" {
			errText = "incident run failed"
		}
	}
	now := time.Now().UTC()
	patch := domain.RunStatusPatch{
		FinishedAt: &now,
	}
	if status == domain.RunAwaitingMerge {
		patch.FinishedAt = nil
	}
	if traceID := strings.TrimSpace(out.TraceID); traceID != "" {
		patch.TraceID = &traceID
	}
	if errText != "" {
		patch.ErrorMessage = &errText
	}
	updatedRun, err := s.transitionRunStatus(ctx, runID, status, patch)
	if updatedRun == nil {
		updatedRun = &domain.AgentRun{ID: runID, Status: status}
	}
	eventType := "done"
	if status == domain.RunFailed || status == domain.RunAborted {
		eventType = "error"
	}
	payload := map[string]any{
		"run_id":             runID,
		"status":             string(status),
		"final_report":       out.FinalReport,
		"execution_result":   out.ExecutionResult,
		"approval_id":        extractApprovalID(out),
		"error":              out.Error,
		"input_tokens":       out.InputTokens,
		"output_tokens":      out.OutputTokens,
		"cached_tokens":      out.CachedTokens,
		"step_count":         out.StepCount,
		"trace_id":           out.TraceID,
		"estimated_cost_usd": out.EstimatedCostUSD,
	}
	if out.Verification != nil {
		payload["verification"] = out.Verification
	}
	if decision != nil {
		payload["decision"] = decision
	}
	_ = s.emitRunEvent(ctx, runID, eventType, payload)
	if updatedRun != nil {
		s.recordRunSpan(ctx, updatedRun, out, spanStatusForRunStatus(status), time.Now(), 0)
	}
	return updatedRun, err
}

func (s *Service) approveIncidentRun(ctx context.Context, req *domain.ApprovalRequest, comment string) (*domain.ApprovalRequest, error) {
	decision := agent.ApprovalDecision{
		Approved:      true,
		Comment:       comment,
		Reviewer:      "user",
		DecidedAtUnix: time.Now().Unix(),
	}
	return s.resumeIncidentApproval(ctx, req, decision)
}

func (s *Service) rejectIncidentRun(ctx context.Context, req *domain.ApprovalRequest, comment string) (*domain.ApprovalRequest, error) {
	decision := agent.ApprovalDecision{
		Approved:      false,
		Comment:       comment,
		Reviewer:      "user",
		DecidedAtUnix: time.Now().Unix(),
	}
	return s.resumeIncidentApproval(ctx, req, decision)
}

func (s *Service) resumeIncidentApproval(ctx context.Context, req *domain.ApprovalRequest, decision agent.ApprovalDecision) (*domain.ApprovalRequest, error) {
	if req == nil {
		return nil, domain.ErrInvalidInput
	}
	if req.Status != domain.ApprovalPending {
		return nil, domain.ErrConflict
	}
	now := time.Now().UTC()
	if req.ExpiresAt != nil && !now.Before(req.ExpiresAt.UTC()) {
		_, _ = s.approvals.ExpirePending(ctx, now)
		return nil, domain.ErrApprovalExpired
	}
	executing, err := s.approvals.TransitionStatusCAS(
		ctx, req.ID, req.Version,
		domain.ApprovalPending, domain.ApprovalExecuting,
		domain.ApprovalTransitionPatch{ReviewerComment: decision.Comment},
	)
	if err != nil {
		return nil, err
	}
	req = executing

	interruptID := strings.TrimSpace(req.InterruptID)
	if interruptID == "" && s.runs != nil && req.RunID != "" {
		// Tiny grace window: the worker persists InterruptID immediately after Interrupt returns.
		for i := 0; i < 10; i++ {
			reloaded, getErr := s.approvals.GetByID(ctx, req.ID)
			if getErr == nil && reloaded != nil && strings.TrimSpace(reloaded.InterruptID) != "" {
				interruptID = strings.TrimSpace(reloaded.InterruptID)
				req = reloaded
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if interruptID == "" {
		missingErr := fmt.Errorf("%w: approval %s has no interrupt_id for run %s", domain.ErrInvalidInput, req.ID, req.RunID)
		failedReq, _ := s.finalizeIncidentApproval(ctx, req, nil, decision, missingErr)
		errText := missingErr.Error()
		_, _ = s.transitionRunStatus(ctx, req.RunID, domain.RunFailed, domain.RunStatusPatch{
			ErrorMessage: &errText,
			FinishedAt:   timePtr(time.Now().UTC()),
		})
		_ = s.emitRunEvent(ctx, req.RunID, "error", map[string]any{"approval_id": req.ID, "error": errText})
		s.writeResumeAudit(ctx, failedReq, decision, "failed", errText)
		return failedReq, missingErr
	}

	_, _ = s.transitionRunStatus(ctx, req.RunID, domain.RunResuming, domain.RunStatusPatch{})
	_ = s.emitRunEvent(ctx, req.RunID, "status", map[string]any{
		"status":      string(domain.RunResuming),
		"run_id":      req.RunID,
		"approval_id": req.ID,
	})

	resumeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), incidentResumeTimeout)
	defer cancel()
	out, resumeErr := s.incident.Resume(resumeCtx, req.RunID, interruptID, decision)
	if resumeErr != nil {
		errText := resumeErr.Error()
		failedReq, _ := s.finalizeIncidentApproval(ctx, req, nil, decision, resumeErr)
		if failedReq == nil {
			failedReq = req
		}
		_, _ = s.transitionRunStatus(ctx, req.RunID, domain.RunFailed, domain.RunStatusPatch{
			ErrorMessage: &errText,
			FinishedAt:   timePtr(time.Now().UTC()),
		})
		_ = s.emitRunEvent(ctx, req.RunID, "error", map[string]any{
			"approval_id": req.ID,
			"run_id":      req.RunID,
			"error":       errText,
			"status":      string(domain.RunFailed),
		})
		s.writeResumeAudit(ctx, failedReq, decision, "failed", errText)
		return failedReq, resumeErr
	}

	_, _ = s.applyRunOutcome(ctx, req.RunID, out, &decision, true)
	finalApproval, finalErr := s.finalizeIncidentApproval(ctx, req, out, decision, nil)
	if finalApproval == nil {
		finalApproval = req
	}
	auditStatus := string(finalApproval.Status)
	if auditStatus == "" {
		auditStatus = "executed"
	}
	detail := fmt.Sprintf("Approval %s run=%s interrupt=%s approved=%v decision=%s final_status=%s",
		req.ID, req.RunID, interruptID, decision.Approved, decision.Comment, finalApproval.Status)
	if finalErr != nil {
		detail += " warning=" + finalErr.Error()
	}
	s.writeResumeAudit(ctx, finalApproval, decision, auditStatus, detail)
	return finalApproval, nil
}

func (s *Service) finalizeIncidentApproval(
	ctx context.Context,
	req *domain.ApprovalRequest,
	out *agent.IncidentRunOutput,
	decision agent.ApprovalDecision,
	resumeErr error,
) (*domain.ApprovalRequest, error) {
	if s.approvals == nil || req == nil {
		return req, nil
	}
	current, err := s.approvals.GetByID(ctx, req.ID)
	if err != nil {
		return req, err
	}
	if out != nil && out.Interrupted && strings.TrimSpace(out.InterruptID) != "" {
		if newApprovalID := extractApprovalID(out); newApprovalID != "" && newApprovalID != current.ID {
			s.persistApprovalInterruptID(ctx, newApprovalID, out.InterruptID)
		}
	}
	if current.Status != domain.ApprovalExecuting {
		return current, nil
	}
	desired := domain.ApprovalExecuted
	if resumeErr != nil {
		desired = domain.ApprovalFailed
	} else if !decision.Approved {
		desired = domain.ApprovalRejected
	} else if out == nil {
		desired = domain.ApprovalFailed
	} else if strings.EqualFold(strings.TrimSpace(out.ExecutionResult), "drift_aborted") ||
		strings.EqualFold(strings.TrimSpace(out.Status), "drift_aborted") {
		desired = domain.ApprovalDriftAborted
	} else {
		switch strings.ToLower(strings.TrimSpace(out.Status)) {
		case "failed", "verification_failed":
			desired = domain.ApprovalFailed
		case "expired":
			desired = domain.ApprovalExpired
		default:
			desired = domain.ApprovalExecuted
		}
	}
	patch := domain.ApprovalTransitionPatch{ReviewerComment: decision.Comment}
	if resumeErr != nil {
		patch.ExecutionOutput = resumeErr.Error()
	} else if out != nil {
		execOut := strings.TrimSpace(out.ExecutionResult)
		if execOut == "" {
			execOut = strings.TrimSpace(out.FinalReport)
		}
		patch.ExecutionOutput = execOut
		if url := extractPRURL(out.ExecutionResult); url != "" {
			patch.PRURL = url
		}
	}
	updated, casErr := s.approvals.TransitionStatusCAS(
		ctx, current.ID, current.Version,
		domain.ApprovalExecuting, desired, patch,
	)
	if casErr == nil && updated != nil {
		return updated, nil
	}
	reloaded, _ := s.approvals.GetByID(ctx, req.ID)
	if reloaded != nil {
		return reloaded, casErr
	}
	return current, casErr
}

func (s *Service) writeResumeAudit(ctx context.Context, req *domain.ApprovalRequest, decision agent.ApprovalDecision, status, detail string) {
	if s.audits == nil || req == nil {
		return
	}
	action := "approve_and_resume"
	if !decision.Approved {
		action = "reject_and_resume"
	}
	_ = s.audits.Create(ctx, &domain.AuditLog{
		ID:        uuid.NewString(),
		SessionID: req.SessionID,
		ClusterID: req.ClusterID,
		Actor:     "user",
		Action:    action,
		RiskLevel: domain.RiskL2Mutate,
		Detail:    detail,
		Status:    status,
		CreatedAt: time.Now().UTC(),
	})
}

// RollbackApproval applies approval.PreviousYAML back to the cluster and records an audit trail.
func (s *Service) RollbackApproval(ctx context.Context, approvalID, comment string) (*domain.ApprovalRequest, error) {
	if s.approvals == nil {
		return nil, fmt.Errorf("approval repository not configured")
	}
	req, err := s.approvals.GetByID(ctx, approvalID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if req.Status != domain.ApprovalExecuted || req.DeliveryChannel != agent.ChannelDirectApply || req.GitOpsManagedBy != "" || req.PRURL != "" || req.RollbackStatus != "" && req.RollbackStatus != "none" {
		return nil, domain.ErrConflict
	}
	if err := manifest.CheckTarget(req.PreviousYAML, req.Namespace, req.TargetKind, req.TargetName); err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrInvalidInput, err)
	}
	req, err = s.approvals.TransitionStatusCAS(ctx, req.ID, req.Version, domain.ApprovalExecuted, domain.ApprovalExecuted, domain.ApprovalTransitionPatch{RollbackStatus: "rolling_back"})
	if err != nil {
		return nil, err
	}

	var (
		output      string
		rollbackErr error
	)
	switch {
	case s.rollback != nil:
		output, rollbackErr = s.rollback.Rollback(ctx, req)
	default:
		if rb, ok := s.incident.(interface {
			Rollback(ctx context.Context, approval *domain.ApprovalRequest) (string, error)
		}); ok {
			output, rollbackErr = rb.Rollback(ctx, req)
		} else {
			var child *domain.ApprovalRequest
			child, rollbackErr = s.requestRollback(ctx, req)
			if rollbackErr == nil {
				req.RollbackStatus = "pending_approval"
				if err := s.approvals.Update(ctx, req); err != nil {
					return child, err
				}
				s.writeRollbackAudit(ctx, req, "pending_approval", "reverse approval "+child.ID)
				return child, nil
			}
		}
	}

	status := "rolled_back"
	if rollbackErr != nil {
		status = "rollback_failed"
		if strings.TrimSpace(output) == "" {
			output = rollbackErr.Error()
		}
	}
	req.RollbackStatus = status
	req.UpdatedAt = now
	if err := s.approvals.Update(ctx, req); err != nil {
		return req, err
	}
	detail := fmt.Sprintf("Approval %s rollback status=%s comment=%s output=%s", req.ID, status, comment, output)
	s.writeRollbackAudit(ctx, req, status, detail)
	if rollbackErr != nil {
		return req, rollbackErr
	}
	return req, nil
}

func (s *Service) requestRollback(ctx context.Context, req *domain.ApprovalRequest) (*domain.ApprovalRequest, error) {
	if s.k8sMgr == nil || s.clusters == nil {
		return nil, fmt.Errorf("rollback executor not configured")
	}
	cluster, err := s.clusters.GetByID(ctx, req.ClusterID)
	if err != nil {
		return nil, err
	}
	if !s.ValidateManifestWithPolicies(ctx, req.PreviousYAML).Valid {
		return nil, domain.ErrForbidden
	}
	dry, err := s.k8sMgr.DryRunDiffWithMetadata(ctx, cluster, req.Namespace, req.PreviousYAML)
	if err != nil {
		return nil, err
	}
	if req.TargetUID == "" || req.TargetUID != dry.TargetUID || req.ProjectedYAML == "" || req.ProjectedYAML != dry.PreviousYAML || dry.GitOpsManagedBy != "" {
		return nil, domain.ErrConflict
	}
	expiry := time.Now().UTC().Add(30 * time.Minute)
	child := &domain.ApprovalRequest{ID: "reverse-" + req.ID, SessionID: req.SessionID, ClusterID: req.ClusterID, Action: "k8s_apply_manifest", Namespace: req.Namespace, Summary: "Rollback " + req.ID, RiskLevel: domain.RiskL2Mutate, Status: domain.ApprovalPending, DeliveryChannel: agent.ChannelDirectApply, TargetKind: req.TargetKind, TargetName: req.TargetName, TargetUID: req.TargetUID, TargetResourceVersion: dry.TargetResourceVersion, ManifestYAML: req.PreviousYAML, PreviousYAML: dry.PreviousYAML, ProjectedYAML: dry.ProjectedYAML, UnifiedDiff: dry.UnifiedDiff, ExpiresAt: &expiry}
	if err := s.approvals.Create(ctx, child); err != nil {
		return nil, err
	}
	return child, nil
}

func (s *Service) writeRollbackAudit(ctx context.Context, req *domain.ApprovalRequest, status, detail string) {
	if s.audits == nil || req == nil {
		return
	}
	_ = s.audits.Create(ctx, &domain.AuditLog{
		ID:        uuid.NewString(),
		SessionID: req.SessionID,
		ClusterID: req.ClusterID,
		Actor:     "user",
		Action:    "rollback_approval",
		RiskLevel: domain.RiskL2Mutate,
		Detail:    detail,
		Status:    status,
		CreatedAt: time.Now().UTC(),
	})
}

// StartExpiryCleaner periodically expires pending approvals and removes stale checkpoints.
func (s *Service) StartExpiryCleaner(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if s.approvals != nil {
					_, _ = s.approvals.ExpirePending(ctx, time.Now().UTC())
				}
				if s.checkpoints != nil {
					_, _ = s.checkpoints.DeleteExpired(ctx)
				}
			}
		}
	}()
}

// GetRun returns a durable run record.
func (s *Service) GetRun(ctx context.Context, runID string) (*domain.AgentRun, error) {
	if s.runs == nil {
		return nil, fmt.Errorf("incident runtime not configured")
	}
	return s.runs.GetByID(ctx, runID)
}

// ListRuns returns all durable run records ordered by creation time desc.
func (s *Service) ListRuns(ctx context.Context) ([]*domain.AgentRun, error) {
	if s.runs == nil {
		return nil, fmt.Errorf("incident runtime not configured")
	}
	return s.runs.List(ctx)
}

// TraceNode is one node in the Run -> Node -> LLM/Tool latency tree.
type TraceNode struct {
	Span     *domain.TraceSpan `json:"span"`
	Children []*TraceNode      `json:"children,omitempty"`
}

// RunTrace is the response payload for GET /api/v1/runs/:id/trace.
type RunTrace struct {
	RunID            string              `json:"run_id"`
	TraceID          string              `json:"trace_id,omitempty"`
	Status           domain.RunStatus    `json:"status,omitempty"`
	Spans            []*domain.TraceSpan `json:"spans"`
	Tree             []*TraceNode        `json:"tree"`
	TotalLatencyMs   int64               `json:"total_latency_ms"`
	InputTokens      int                 `json:"input_tokens"`
	OutputTokens     int                 `json:"output_tokens"`
	CachedTokens     int                 `json:"cached_tokens"`
	EstimatedCostUSD float64             `json:"estimated_cost_usd"`
	KVCacheHitRatio  float64             `json:"kv_cache_hit_ratio"`
}

// GetRunTrace builds the flat + tree latency/cost view for a run.
func (s *Service) GetRunTrace(ctx context.Context, runID string) (*RunTrace, error) {
	run, err := s.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	resp := &RunTrace{
		RunID:            run.ID,
		TraceID:          run.TraceID,
		Status:           run.Status,
		Spans:            []*domain.TraceSpan{},
		Tree:             []*TraceNode{},
		InputTokens:      run.InputTokens,
		OutputTokens:     run.OutputTokens,
		CachedTokens:     run.CachedTokens,
		EstimatedCostUSD: run.EstimatedCostUSD,
	}
	if resp.InputTokens > 0 {
		resp.KVCacheHitRatio = float64(resp.CachedTokens) / float64(resp.InputTokens)
	}
	if s.traces != nil {
		spans, listErr := s.traces.ListByRun(ctx, runID)
		if listErr != nil {
			return nil, listErr
		}
		resp.Spans = spans
	}
	if resp.TraceID == "" && len(resp.Spans) > 0 {
		resp.TraceID = resp.Spans[0].TraceID
	}
	for _, sp := range resp.Spans {
		if sp.LatencyMs > resp.TotalLatencyMs {
			resp.TotalLatencyMs = sp.LatencyMs
		}
	}
	resp.Tree = buildTraceTree(resp.Spans)
	return resp, nil
}

func buildTraceTree(spans []*domain.TraceSpan) []*TraceNode {
	if len(spans) == 0 {
		return []*TraceNode{}
	}
	nodes := make(map[string]*TraceNode, len(spans))
	for _, sp := range spans {
		if sp == nil || sp.SpanID == "" {
			continue
		}
		nodes[sp.SpanID] = &TraceNode{Span: sp}
	}
	roots := make([]*TraceNode, 0)
	for _, sp := range spans {
		if sp == nil || sp.SpanID == "" {
			continue
		}
		node := nodes[sp.SpanID]
		if sp.ParentSpanID != "" {
			if parent, ok := nodes[sp.ParentSpanID]; ok {
				parent.Children = append(parent.Children, node)
				continue
			}
		}
		roots = append(roots, node)
	}
	var sortNodes func(list []*TraceNode)
	sortNodes = func(list []*TraceNode) {
		sort.SliceStable(list, func(i, j int) bool {
			return list[i].Span.StartedAt.Before(list[j].Span.StartedAt)
		})
		for _, n := range list {
			sortNodes(n.Children)
		}
	}
	sortNodes(roots)
	return roots
}

// SubscribeRunEvents replays persisted events after afterSeq then switches seamlessly
// to the live hub until the run terminates or enters waiting_approval.
func (s *Service) SubscribeRunEvents(ctx context.Context, runID string, afterSeq int64) (<-chan *domain.RunEvent, error) {
	if s.runs == nil || s.runHub == nil {
		return nil, fmt.Errorf("incident runtime not configured")
	}
	if afterSeq < 0 {
		afterSeq = 0
	}
	if _, err := s.runs.GetByID(ctx, runID); err != nil {
		return nil, err
	}
	sub := s.runHub.subscribe(runID)
	var history []*domain.RunEvent
	if s.runEvents != nil {
		var err error
		history, err = s.runEvents.ListAfterSeq(ctx, runID, afterSeq)
		if err != nil {
			s.runHub.unsubscribe(runID, sub)
			return nil, err
		}
	}
	out := make(chan *domain.RunEvent, len(history)+16)
	go s.pumpRunEvents(ctx, runID, afterSeq, history, sub, out)
	return out, nil
}

func (s *Service) pumpRunEvents(
	ctx context.Context,
	runID string,
	afterSeq int64,
	history []*domain.RunEvent,
	sub *runEventSubscriber,
	out chan<- *domain.RunEvent,
) {
	defer close(out)
	defer s.runHub.unsubscribe(runID, sub)
	lastSeq := afterSeq
	for _, ev := range history {
		if ev == nil || ev.Seq <= lastSeq {
			continue
		}
		lastSeq = ev.Seq
		select {
		case out <- ev:
		case <-ctx.Done():
			return
		}
		if isRunStreamStopEvent(ev) {
			return
		}
	}
	if current, err := s.runs.GetByID(ctx, runID); err == nil && isRunStreamDoneStatus(current.Status) {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.ch:
			if !ok {
				return
			}
			if ev == nil || ev.Seq <= lastSeq {
				continue
			}
			lastSeq = ev.Seq
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			if isRunStreamStopEvent(ev) {
				return
			}
		}
	}
}

func isRunStreamStopEvent(ev *domain.RunEvent) bool {
	if ev == nil {
		return false
	}
	switch ev.EventType {
	case "done", "error":
		return true
	case "status":
		var payload struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(ev.PayloadJSON), &payload); err == nil {
			if domain.RunStatus(payload.Status) == domain.RunWaitingApproval {
				return true
			}
		}
	}
	return false
}

func isRunStreamDoneStatus(status domain.RunStatus) bool {
	switch status {
	case domain.RunAwaitingSync, domain.RunAwaitingMerge, domain.RunWaitingApproval, domain.RunSucceeded, domain.RunFailed, domain.RunExpired, domain.RunAborted:
		return true
	default:
		return false
	}
}

func (s *Service) emitRunEvent(ctx context.Context, runID, eventType string, payload any) error {
	if s.runHub == nil {
		return nil
	}
	_, err := s.runHub.Append(ctx, runID, eventType, payload)
	return err
}

func (s *Service) persistApprovalInterruptID(ctx context.Context, approvalID, interruptID string) {
	if s.approvals == nil || strings.TrimSpace(approvalID) == "" || strings.TrimSpace(interruptID) == "" {
		return
	}
	if updater, ok := s.approvals.(interface {
		SetInterruptID(ctx context.Context, id, interruptID string) error
	}); ok {
		_ = updater.SetInterruptID(ctx, approvalID, interruptID)
		return
	}
	req, err := s.approvals.GetByID(ctx, approvalID)
	if err != nil || req == nil || req.InterruptID == interruptID {
		return
	}
	req.InterruptID = interruptID
	req.UpdatedAt = time.Now().UTC()
	_ = s.approvals.Update(ctx, req)
}

func (s *Service) transitionRunStatus(ctx context.Context, runID string, to domain.RunStatus, patch domain.RunStatusPatch) (*domain.AgentRun, error) {
	if s.runs == nil {
		return nil, nil
	}
	var lastErr error
	for i := 0; i < 4; i++ {
		current, err := s.runs.GetByID(ctx, runID)
		if err != nil {
			return nil, err
		}
		if current.Status == to {
			return current, nil
		}
		updated, err := s.runs.UpdateStatusCAS(ctx, runID, current.Version, current.Status, to, patch)
		if err == nil {
			return updated, nil
		}
		if !errors.Is(err, domain.ErrConflict) {
			return nil, err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = domain.ErrConflict
	}
	return nil, lastErr
}

func mapOutputRunStatus(out *agent.IncidentRunOutput) domain.RunStatus {
	if out == nil {
		return domain.RunFailed
	}
	if out.Interrupted {
		return domain.RunWaitingApproval
	}
	switch strings.ToLower(strings.TrimSpace(out.Status)) {
	case "waiting_approval", "waiting":
		return domain.RunWaitingApproval
	case "awaiting_merge":
		return domain.RunAwaitingMerge
	case "succeeded", "ok":
		return domain.RunSucceeded
	case "expired":
		return domain.RunExpired
	case "aborted":
		return domain.RunAborted
	case "failed", "verification_failed":
		return domain.RunFailed
	default:
		if strings.TrimSpace(out.Error) != "" {
			return domain.RunFailed
		}
		return domain.RunSucceeded
	}
}

func spanStatusForRunStatus(status domain.RunStatus) string {
	switch status {
	case domain.RunSucceeded, domain.RunAwaitingMerge:
		return "ok"
	case domain.RunWaitingApproval:
		return "interrupted"
	default:
		return "error"
	}
}

func (s *Service) recordRunSpan(ctx context.Context, run *domain.AgentRun, out *agent.IncidentRunOutput, status string, started time.Time, _ time.Duration) {
	if s.traces == nil || run == nil {
		return
	}
	if out != nil && strings.TrimSpace(out.TraceID) != "" {
		// The OTel callback already dual-wrote the complete k8s_agent.run span tree.
		return
	}
	if started.IsZero() {
		started = time.Now().UTC()
	}
	span := &domain.TraceSpan{
		SpanID:    strings.ReplaceAll(uuid.NewString(), "-", ""),
		TraceID:   run.TraceID,
		RunID:     run.ID,
		Kind:      "run",
		Name:      "incident-run",
		Status:    status,
		StartedAt: started.UTC(),
	}
	if span.TraceID == "" {
		span.TraceID = strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	if out != nil {
		span.InputTokens = out.InputTokens
		span.OutputTokens = out.OutputTokens
		span.CachedTokens = out.CachedTokens
		span.CostUSD = estimateIncidentCostUSD(out.InputTokens, out.OutputTokens)
		span.LatencyMs = time.Since(started).Milliseconds()
		if span.LatencyMs < 0 {
			span.LatencyMs = 0
		}
		attrs, _ := json.Marshal(map[string]any{
			"k8s_agent.run_id":           run.ID,
			"k8s_agent.status":           status,
			"k8s_agent.approval_id":      extractApprovalID(out),
			"gen_ai.usage.input_tokens":  out.InputTokens,
			"gen_ai.usage.output_tokens": out.OutputTokens,
		})
		span.AttrsJSON = string(attrs)
	}
	_ = s.traces.Create(ctx, span)
}

func extractApprovalID(out *agent.IncidentRunOutput) string {
	if out == nil {
		return ""
	}
	if strings.TrimSpace(out.ApprovalID) != "" {
		return out.ApprovalID
	}
	if out.Interrupt != nil && strings.TrimSpace(out.Interrupt.ApprovalID) != "" {
		return out.Interrupt.ApprovalID
	}
	if out.Proposal != nil && strings.TrimSpace(out.Proposal.ApprovalID) != "" {
		return out.Proposal.ApprovalID
	}
	return ""
}

func extractPRURL(executionResult string) string {
	if idx := strings.Index(executionResult, "http://"); idx >= 0 {
		return strings.TrimSpace(executionResult[idx:])
	}
	if idx := strings.Index(executionResult, "https://"); idx >= 0 {
		return strings.TrimSpace(executionResult[idx:])
	}
	return ""
}

func estimateIncidentCostUSD(inputTokens, outputTokens int) float64 {
	cost := float64(inputTokens)*estimatedInputTokenCostUSD + float64(outputTokens)*estimatedOutputTokenCost
	return float64(int64(cost*1_000_000+0.5)) / 1_000_000
}

func timePtr(t time.Time) *time.Time {
	return &t
}
