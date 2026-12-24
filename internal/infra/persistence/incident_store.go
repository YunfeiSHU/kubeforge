package persistence

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

var activeRunStatuses = []string{
	string(domain.RunQueued),
	string(domain.RunRunning),
	string(domain.RunWaitingApproval), string(domain.RunAwaitingMerge), string(domain.RunAwaitingSync),
	string(domain.RunResuming),
	string(domain.RunVerifying),
}

func toModelAgentRun(r *domain.AgentRun) AgentRunModel {
	var finishedAt *time.Time
	if r.FinishedAt != nil {
		v := r.FinishedAt.UTC()
		finishedAt = &v
	}
	return AgentRunModel{
		ID:               r.ID,
		SessionID:        r.SessionID,
		ClusterID:        r.ClusterID,
		Namespace:        r.Namespace,
		TargetKind:       r.TargetKind,
		TargetName:       r.TargetName,
		UserPrompt:       r.UserPrompt,
		Status:           string(r.Status),
		StepCount:        r.StepCount,
		TraceID:          r.TraceID,
		InputTokens:      r.InputTokens,
		OutputTokens:     r.OutputTokens,
		CachedTokens:     r.CachedTokens,
		EstimatedCostUSD: r.EstimatedCostUSD,
		ErrorMessage:     r.ErrorMessage,
		Version:          r.Version,
		CreatedAt:        r.CreatedAt.UTC(),
		UpdatedAt:        r.UpdatedAt.UTC(),
		FinishedAt:       finishedAt,
	}
}

func toDomainAgentRun(m *AgentRunModel) *domain.AgentRun {
	version := m.Version
	if version <= 0 {
		version = 1
	}
	var finishedAt *time.Time
	if m.FinishedAt != nil {
		v := *m.FinishedAt
		finishedAt = &v
	}
	return &domain.AgentRun{
		ID:               m.ID,
		SessionID:        m.SessionID,
		ClusterID:        m.ClusterID,
		Namespace:        m.Namespace,
		TargetKind:       m.TargetKind,
		TargetName:       m.TargetName,
		UserPrompt:       m.UserPrompt,
		Status:           domain.RunStatus(m.Status),
		StepCount:        m.StepCount,
		TraceID:          m.TraceID,
		InputTokens:      m.InputTokens,
		OutputTokens:     m.OutputTokens,
		CachedTokens:     m.CachedTokens,
		EstimatedCostUSD: m.EstimatedCostUSD,
		ErrorMessage:     m.ErrorMessage,
		Version:          version,
		CreatedAt:        m.CreatedAt,
		UpdatedAt:        m.UpdatedAt,
		FinishedAt:       finishedAt,
	}
}

// --- RunRepository ---

// CreateOrFindActiveRun reuses an active in-flight run for the same target workload,
// otherwise creates a new run. The second return value reports whether an existing run was reused.
func (s *Store) CreateOrFindActiveRun(ctx context.Context, run *domain.AgentRun) (*domain.AgentRun, bool, error) {
	if run == nil || run.ID == "" {
		return nil, false, domain.ErrInvalidInput
	}
	now := time.Now().UTC()
	if run.Status == "" {
		run.Status = domain.RunQueued
	}
	if run.Version <= 0 {
		run.Version = 1
	}
	if run.CreatedAt.IsZero() {
		run.CreatedAt = now
	} else {
		run.CreatedAt = run.CreatedAt.UTC()
	}
	if run.UpdatedAt.IsZero() {
		run.UpdatedAt = now
	} else {
		run.UpdatedAt = run.UpdatedAt.UTC()
	}
	if run.FinishedAt != nil {
		v := run.FinishedAt.UTC()
		run.FinishedAt = &v
	}

	var result *domain.AgentRun
	deduplicated := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if run.TargetKind != "" && run.TargetName != "" {
			var existing AgentRunModel
			err := tx.Where(
				"cluster_id = ? AND namespace = ? AND target_kind = ? AND target_name = ? AND status IN ?",
				run.ClusterID, run.Namespace, run.TargetKind, run.TargetName, activeRunStatuses,
			).Order("created_at asc").First(&existing).Error
			if err == nil {
				result = toDomainAgentRun(&existing)
				deduplicated = true
				return nil
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		m := toModelAgentRun(run)
		if err := tx.Create(&m).Error; err != nil {
			return err
		}
		result = toDomainAgentRun(&m)
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return result, deduplicated, nil
}

func (s *Store) GetRunByID(ctx context.Context, id string) (*domain.AgentRun, error) {
	var m AgentRunModel
	err := s.db.WithContext(ctx).First(&m, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return toDomainAgentRun(&m), nil
}

func (s *Store) ListRuns(ctx context.Context) ([]*domain.AgentRun, error) {
	var models []AgentRunModel
	if err := s.db.WithContext(ctx).Order("created_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.AgentRun, 0, len(models))
	for i := range models {
		out = append(out, toDomainAgentRun(&models[i]))
	}
	return out, nil
}

func (s *Store) ListRunsBySession(ctx context.Context, sessionID string) ([]*domain.AgentRun, error) {
	var models []AgentRunModel
	if err := s.db.WithContext(ctx).Where("session_id = ?", sessionID).Order("created_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.AgentRun, 0, len(models))
	for i := range models {
		out = append(out, toDomainAgentRun(&models[i]))
	}
	return out, nil
}

// UpdateRunStatusCAS performs an optimistic-lock status transition.
func (s *Store) UpdateRunStatusCAS(ctx context.Context, id string, expectedVersion int, fromStatus, toStatus domain.RunStatus, patch domain.RunStatusPatch) (*domain.AgentRun, error) {
	now := time.Now().UTC()
	updates := map[string]any{
		"status":     string(toStatus),
		"version":    gorm.Expr("version + 1"),
		"updated_at": now,
	}
	if patch.StepCount != nil {
		updates["step_count"] = *patch.StepCount
	}
	if patch.TraceID != nil {
		updates["trace_id"] = *patch.TraceID
	}
	if patch.ErrorMessage != nil {
		updates["error_message"] = *patch.ErrorMessage
	}
	if patch.FinishedAt != nil {
		updates["finished_at"] = patch.FinishedAt.UTC()
	}
	tx := s.db.WithContext(ctx).Model(&AgentRunModel{}).
		Where("id = ? AND status = ? AND version = ?", id, string(fromStatus), expectedVersion).
		Updates(updates)
	if tx.Error != nil {
		return nil, tx.Error
	}
	if tx.RowsAffected != 1 {
		var count int64
		if err := s.db.WithContext(ctx).Model(&AgentRunModel{}).Where("id = ?", id).Count(&count).Error; err != nil {
			return nil, err
		}
		if count == 0 {
			return nil, domain.ErrNotFound
		}
		return nil, domain.ErrConflict
	}
	return s.GetRunByID(ctx, id)
}

// UpdateRunMetrics refreshes the aggregated token/cost counters for a run.
func (s *Store) UpdateRunMetrics(ctx context.Context, id string, inputTokens, outputTokens, cachedTokens int, costUSD float64) error {
	tx := s.db.WithContext(ctx).Model(&AgentRunModel{}).Where("id = ?", id).Updates(map[string]any{
		"input_tokens":       inputTokens,
		"output_tokens":      outputTokens,
		"cached_tokens":      cachedTokens,
		"estimated_cost_usd": costUSD,
		"updated_at":         time.Now().UTC(),
	})
	if tx.Error != nil {
		return tx.Error
	}
	if tx.RowsAffected == 0 {
		var count int64
		if err := s.db.WithContext(ctx).Model(&AgentRunModel{}).Where("id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return domain.ErrNotFound
		}
	}
	return nil
}

// --- RunEventRepository ---

func (s *Store) AppendRunEvent(ctx context.Context, ev *domain.RunEvent) (int64, error) {
	if ev == nil || ev.RunID == "" {
		return 0, domain.ErrInvalidInput
	}
	createdAt := ev.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	} else {
		createdAt = createdAt.UTC()
	}
	m := RunEventModel{
		RunID:       ev.RunID,
		EventType:   ev.EventType,
		PayloadJSON: ev.PayloadJSON,
		CreatedAt:   createdAt,
	}
	if err := s.db.WithContext(ctx).Create(&m).Error; err != nil {
		return 0, err
	}
	ev.Seq = m.Seq
	ev.CreatedAt = createdAt
	return m.Seq, nil
}

func (s *Store) ListRunEventsAfterSeq(ctx context.Context, runID string, afterSeq int64) ([]*domain.RunEvent, error) {
	var models []RunEventModel
	if err := s.db.WithContext(ctx).
		Where("run_id = ? AND seq > ?", runID, afterSeq).
		Order("seq asc").
		Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.RunEvent, 0, len(models))
	for i := range models {
		out = append(out, &domain.RunEvent{
			Seq:         models[i].Seq,
			RunID:       models[i].RunID,
			EventType:   models[i].EventType,
			PayloadJSON: models[i].PayloadJSON,
			CreatedAt:   models[i].CreatedAt,
		})
	}
	return out, nil
}

// --- TraceSpanRepository ---

func (s *Store) CreateTraceSpan(ctx context.Context, span *domain.TraceSpan) error {
	if span == nil || span.SpanID == "" {
		return domain.ErrInvalidInput
	}
	startedAt := span.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	} else {
		startedAt = startedAt.UTC()
	}
	m := TraceSpanModel{
		SpanID:       span.SpanID,
		TraceID:      span.TraceID,
		ParentSpanID: span.ParentSpanID,
		RunID:        span.RunID,
		Kind:         span.Kind,
		Name:         span.Name,
		Status:       span.Status,
		LatencyMs:    span.LatencyMs,
		InputTokens:  span.InputTokens,
		OutputTokens: span.OutputTokens,
		CachedTokens: span.CachedTokens,
		CostUSD:      span.CostUSD,
		AttrsJSON:    span.AttrsJSON,
		StartedAt:    startedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) ListTraceSpansByRun(ctx context.Context, runID string) ([]*domain.TraceSpan, error) {
	var models []TraceSpanModel
	if err := s.db.WithContext(ctx).
		Where("run_id = ?", runID).
		Order("started_at asc, span_id asc").
		Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.TraceSpan, 0, len(models))
	for i := range models {
		out = append(out, &domain.TraceSpan{
			SpanID:       models[i].SpanID,
			TraceID:      models[i].TraceID,
			ParentSpanID: models[i].ParentSpanID,
			RunID:        models[i].RunID,
			Kind:         models[i].Kind,
			Name:         models[i].Name,
			Status:       models[i].Status,
			LatencyMs:    models[i].LatencyMs,
			InputTokens:  models[i].InputTokens,
			OutputTokens: models[i].OutputTokens,
			CachedTokens: models[i].CachedTokens,
			CostUSD:      models[i].CostUSD,
			AttrsJSON:    models[i].AttrsJSON,
			StartedAt:    models[i].StartedAt,
		})
	}
	return out, nil
}

// Adapter wrappers satisfying domain repository interfaces.

type RunRepo struct{ *Store }

func (r RunRepo) CreateOrFindActive(ctx context.Context, run *domain.AgentRun) (*domain.AgentRun, bool, error) {
	return r.CreateOrFindActiveRun(ctx, run)
}
func (r RunRepo) GetByID(ctx context.Context, id string) (*domain.AgentRun, error) {
	return r.GetRunByID(ctx, id)
}
func (r RunRepo) List(ctx context.Context) ([]*domain.AgentRun, error) {
	return r.ListRuns(ctx)
}
func (r RunRepo) ListBySession(ctx context.Context, sessionID string) ([]*domain.AgentRun, error) {
	return r.ListRunsBySession(ctx, sessionID)
}
func (r RunRepo) UpdateStatusCAS(ctx context.Context, id string, expectedVersion int, fromStatus, toStatus domain.RunStatus, patch domain.RunStatusPatch) (*domain.AgentRun, error) {
	return r.UpdateRunStatusCAS(ctx, id, expectedVersion, fromStatus, toStatus, patch)
}
func (r RunRepo) UpdateMetrics(ctx context.Context, id string, inputTokens, outputTokens, cachedTokens int, costUSD float64) error {
	return r.UpdateRunMetrics(ctx, id, inputTokens, outputTokens, cachedTokens, costUSD)
}

type RunEventRepo struct{ *Store }

func (r RunEventRepo) Append(ctx context.Context, ev *domain.RunEvent) (int64, error) {
	return r.AppendRunEvent(ctx, ev)
}
func (r RunEventRepo) ListAfterSeq(ctx context.Context, runID string, afterSeq int64) ([]*domain.RunEvent, error) {
	return r.ListRunEventsAfterSeq(ctx, runID, afterSeq)
}

type TraceSpanRepo struct{ *Store }

func (r TraceSpanRepo) Create(ctx context.Context, span *domain.TraceSpan) error {
	return r.CreateTraceSpan(ctx, span)
}
func (r TraceSpanRepo) ListByRun(ctx context.Context, runID string) ([]*domain.TraceSpan, error) {
	return r.ListTraceSpansByRun(ctx, runID)
}
