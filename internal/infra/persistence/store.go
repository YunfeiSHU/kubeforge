package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

type Store struct {
	db *gorm.DB
}

func NewStore(db *gorm.DB) *Store {
	return &Store{db: db}
}

// --- ClusterRepository ---

func (s *Store) CreateCluster(ctx context.Context, c *domain.Cluster) error {
	m := ClusterModel{
		ID:            c.ID,
		Name:          c.Name,
		Environment:   string(c.Environment),
		Source:        c.Source,
		ContextName:   c.ContextName,
		ServerURL:     c.ServerURL,
		Namespace:     c.Namespace,
		KubeconfigEnc: c.KubeconfigEnc,
		ReadOnly:      c.ReadOnly,
		DeliveryMode:  c.DeliveryMode,
		GitRepo:       c.GitRepo,
		GitBranch:     c.GitBranch,
		GitPathPrefix: c.GitPathPrefix,
		GitAPIBaseURL: c.GitAPIBaseURL,
		GitTokenEnc:   c.GitTokenEnc,
		CreatedAt:     c.CreatedAt,
		UpdatedAt:     c.UpdatedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) GetClusterByID(ctx context.Context, id string) (*domain.Cluster, error) {
	var m ClusterModel
	err := s.db.WithContext(ctx).First(&m, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return toDomainCluster(&m), nil
}

func (s *Store) ListClusters(ctx context.Context) ([]*domain.Cluster, error) {
	var models []ClusterModel
	if err := s.db.WithContext(ctx).Order("created_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.Cluster, 0, len(models))
	for i := range models {
		out = append(out, toDomainCluster(&models[i]))
	}
	return out, nil
}

func (s *Store) DeleteCluster(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Delete(&ClusterModel{}, "id = ?", id).Error
}

func toDomainCluster(m *ClusterModel) *domain.Cluster {
	mode := m.DeliveryMode
	if mode == "" {
		mode = "direct_apply"
	}
	return &domain.Cluster{
		ID:            m.ID,
		Name:          m.Name,
		Environment:   domain.ClusterEnv(m.Environment),
		Source:        m.Source,
		ContextName:   m.ContextName,
		ServerURL:     m.ServerURL,
		Namespace:     m.Namespace,
		KubeconfigEnc: m.KubeconfigEnc,
		ReadOnly:      m.ReadOnly,
		DeliveryMode:  mode,
		GitRepo:       m.GitRepo,
		GitBranch:     m.GitBranch,
		GitPathPrefix: m.GitPathPrefix,
		GitAPIBaseURL: m.GitAPIBaseURL,
		GitTokenEnc:   m.GitTokenEnc,
		CreatedAt:     m.CreatedAt,
		UpdatedAt:     m.UpdatedAt,
	}
}

// --- SessionRepository ---

func (s *Store) CreateSession(ctx context.Context, sess *domain.Session) error {
	m := SessionModel{
		ID:        sess.ID,
		Title:     sess.Title,
		ClusterID: sess.ClusterID,
		Mode:      sess.Mode,
		CreatedAt: sess.CreatedAt,
		UpdatedAt: sess.UpdatedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) GetSessionByID(ctx context.Context, id string) (*domain.Session, error) {
	var m SessionModel
	err := s.db.WithContext(ctx).First(&m, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return toDomainSession(&m), nil
}

func (s *Store) ListSessions(ctx context.Context) ([]*domain.Session, error) {
	var models []SessionModel
	if err := s.db.WithContext(ctx).Order("updated_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.Session, 0, len(models))
	for i := range models {
		out = append(out, toDomainSession(&models[i]))
	}
	return out, nil
}

func (s *Store) UpdateSession(ctx context.Context, sess *domain.Session) error {
	return s.db.WithContext(ctx).Model(&SessionModel{}).Where("id = ?", sess.ID).Updates(map[string]any{
		"title":      sess.Title,
		"cluster_id": sess.ClusterID,
		"mode":       sess.Mode,
		"updated_at": sess.UpdatedAt,
	}).Error
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&MessageModel{}, "session_id = ?", id).Error; err != nil {
			return err
		}
		if err := tx.Delete(&ApprovalModel{}, "session_id = ?", id).Error; err != nil {
			return err
		}
		return tx.Delete(&SessionModel{}, "id = ?", id).Error
	})
}

func toDomainSession(m *SessionModel) *domain.Session {
	return &domain.Session{
		ID:        m.ID,
		Title:     m.Title,
		ClusterID: m.ClusterID,
		Mode:      m.Mode,
		CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt,
	}
}

// --- MessageRepository ---

func (s *Store) CreateMessage(ctx context.Context, msg *domain.Message) error {
	m := MessageModel{
		ID:           msg.ID,
		SessionID:    msg.SessionID,
		Role:         string(msg.Role),
		Content:      msg.Content,
		ToolName:     msg.ToolName,
		ToolCallID:   msg.ToolCallID,
		ToolArgsJSON: msg.ToolArgsJSON,
		ArtifactYAML: msg.ArtifactYAML,
		CreatedAt:    msg.CreatedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) ListMessagesBySession(ctx context.Context, sessionID string) ([]*domain.Message, error) {
	var models []MessageModel
	if err := s.db.WithContext(ctx).Where("session_id = ?", sessionID).Order("created_at asc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.Message, 0, len(models))
	for i := range models {
		out = append(out, &domain.Message{
			ID:           models[i].ID,
			SessionID:    models[i].SessionID,
			Role:         domain.MessageRole(models[i].Role),
			Content:      models[i].Content,
			ToolName:     models[i].ToolName,
			ToolCallID:   models[i].ToolCallID,
			ToolArgsJSON: models[i].ToolArgsJSON,
			ArtifactYAML: models[i].ArtifactYAML,
			CreatedAt:    models[i].CreatedAt,
		})
	}
	return out, nil
}

// --- ApprovalRepository ---

func (s *Store) CreateApproval(ctx context.Context, a *domain.ApprovalRequest) error {
	if a.Version <= 0 {
		a.Version = 1
	}
	m := approvalToModel(a)
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) GetApprovalByID(ctx context.Context, id string) (*domain.ApprovalRequest, error) {
	var m ApprovalModel
	err := s.db.WithContext(ctx).First(&m, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if m.ContentDigest == "" || m.ContentDigest != m.digest() {
		return nil, domain.ErrConflict
	}
	return toDomainApproval(&m), nil
}

func (s *Store) ListApprovalsBySession(ctx context.Context, sessionID string) ([]*domain.ApprovalRequest, error) {
	var models []ApprovalModel
	if err := s.db.WithContext(ctx).Where("session_id = ?", sessionID).Order("created_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.ApprovalRequest, 0, len(models))
	for i := range models {
		out = append(out, toDomainApproval(&models[i]))
	}
	return out, nil
}

func (s *Store) ListPendingApprovals(ctx context.Context) ([]*domain.ApprovalRequest, error) {
	var models []ApprovalModel
	if err := s.db.WithContext(ctx).Where("status = ?", string(domain.ApprovalPending)).Order("created_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.ApprovalRequest, 0, len(models))
	for i := range models {
		out = append(out, toDomainApproval(&models[i]))
	}
	return out, nil
}

func (s *Store) ClaimPendingApproval(ctx context.Context, id string, nextStatus domain.ApprovalStatus, comment string) (bool, error) {
	tx := s.db.WithContext(ctx).Model(&ApprovalModel{}).
		Where("id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)", id, string(domain.ApprovalPending), time.Now().UTC()).
		Updates(map[string]any{
			"status":           string(nextStatus),
			"reviewer_comment": comment,
			"updated_at":       time.Now(),
		})
	if tx.Error != nil {
		return false, tx.Error
	}
	return tx.RowsAffected == 1, nil
}

func (s *Store) UpdateApproval(ctx context.Context, a *domain.ApprovalRequest) error {
	return s.db.WithContext(ctx).Model(&ApprovalModel{}).Where("id = ?", a.ID).Updates(map[string]any{
		"status":           string(a.Status),
		"reviewer_comment": a.ReviewerComment,
		"execution_output": a.ExecutionOutput,
		"pr_url":           a.PRURL,
		"rollback_status":  a.RollbackStatus,
		"interrupt_id":     a.InterruptID,
		"updated_at":       a.UpdatedAt,
	}).Error
}

// SetApprovalInterruptID updates only the interrupt_id anchor without touching status/version.
func (s *Store) SetApprovalInterruptID(ctx context.Context, id, interruptID string) error {
	tx := s.db.WithContext(ctx).Model(&ApprovalModel{}).Where("id = ?", id).Updates(map[string]any{
		"interrupt_id": interruptID,
		"updated_at":   time.Now().UTC(),
	})
	if tx.Error != nil {
		return tx.Error
	}
	if tx.RowsAffected == 0 {
		var count int64
		if err := s.db.WithContext(ctx).Model(&ApprovalModel{}).Where("id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			return domain.ErrNotFound
		}
	}
	return nil
}

const defaultApprovalTTL = 30 * time.Minute

// UpsertByRunStep creates at most one approval per (run_id, step_seq).
// Legacy approvals with an empty run_id are stored with NULL run_id/step_seq and never collide.
func (s *Store) UpsertApprovalByRunStep(ctx context.Context, req *domain.ApprovalRequest) (*domain.ApprovalRequest, error) {
	if req == nil {
		return nil, domain.ErrInvalidInput
	}
	now := time.Now().UTC()
	if req.ID == "" {
		req.ID = uuid.NewString()
	}
	if req.Status == "" {
		req.Status = domain.ApprovalPending
	}
	if req.Version <= 0 {
		req.Version = 1
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = now
	} else {
		req.CreatedAt = req.CreatedAt.UTC()
	}
	if req.UpdatedAt.IsZero() {
		req.UpdatedAt = now
	} else {
		req.UpdatedAt = req.UpdatedAt.UTC()
	}
	if req.ExpiresAt == nil {
		exp := now.Add(defaultApprovalTTL)
		req.ExpiresAt = &exp
	} else {
		exp := req.ExpiresAt.UTC()
		req.ExpiresAt = &exp
	}

	if req.RunID != "" {
		if existing, err := s.findApprovalByRunStep(ctx, req.RunID, req.StepSeq); err == nil {
			return existing, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
	}

	m := approvalToModel(req)
	if err := s.db.WithContext(ctx).Create(&m).Error; err != nil {
		// Another writer may have won the unique (run_id, step_seq) race; return the winner.
		if req.RunID != "" {
			if existing, findErr := s.findApprovalByRunStep(ctx, req.RunID, req.StepSeq); findErr == nil {
				return existing, nil
			}
		}
		return nil, err
	}
	return toDomainApproval(&m), nil
}

func (s *Store) findApprovalByRunStep(ctx context.Context, runID string, stepSeq int) (*domain.ApprovalRequest, error) {
	var m ApprovalModel
	q := s.db.WithContext(ctx).Where("run_id = ?", runID)
	if stepSeq == 0 {
		q = q.Where("step_seq IS NULL")
	} else {
		q = q.Where("step_seq = ?", stepSeq)
	}
	err := q.First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return toDomainApproval(&m), nil
}

// TransitionStatusCAS applies an atomic optimistic-lock transition on an approval.
func (s *Store) TransitionApprovalStatusCAS(ctx context.Context, id string, expectedVersion int, fromStatus, toStatus domain.ApprovalStatus, patch domain.ApprovalTransitionPatch) (*domain.ApprovalRequest, error) {
	now := time.Now().UTC()
	var current ApprovalModel
	err := s.db.WithContext(ctx).First(&current, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if current.ContentDigest == "" || current.ContentDigest != current.digest() {
		return nil, domain.ErrConflict
	}
	if current.ExpiresAt != nil && now.After(current.ExpiresAt.UTC()) {
		return nil, domain.ErrApprovalExpired
	}
	if current.Status != string(fromStatus) || current.Version != expectedVersion {
		return nil, domain.ErrConflict
	}

	updates := map[string]any{
		"status":     string(toStatus),
		"version":    gorm.Expr("version + 1"),
		"updated_at": now,
	}
	if patch.ReviewerComment != "" {
		updates["reviewer_comment"] = patch.ReviewerComment
	}
	if patch.ExecutionOutput != "" {
		updates["execution_output"] = patch.ExecutionOutput
	}
	if patch.PRURL != "" {
		updates["pr_url"] = patch.PRURL
	}
	if patch.RollbackStatus != "" {
		updates["rollback_status"] = patch.RollbackStatus
	}
	if patch.InterruptID != "" {
		updates["interrupt_id"] = patch.InterruptID
	}

	tx := s.db.WithContext(ctx).Model(&ApprovalModel{}).
		Where("id = ? AND status = ? AND version = ?", id, string(fromStatus), expectedVersion).
		Updates(updates)
	if tx.Error != nil {
		return nil, tx.Error
	}
	if tx.RowsAffected != 1 {
		return nil, domain.ErrConflict
	}
	return s.GetApprovalByID(ctx, id)
}

// ExpirePending marks all pending approvals whose expires_at is at or before now as expired.
func (s *Store) ExpirePendingApprovals(ctx context.Context, now time.Time) (int64, error) {
	tx := s.db.WithContext(ctx).Model(&ApprovalModel{}).
		Where("status = ? AND expires_at IS NOT NULL AND expires_at <= ?", string(domain.ApprovalPending), now.UTC()).
		Updates(map[string]any{
			"status":     string(domain.ApprovalExpired),
			"version":    gorm.Expr("version + 1"),
			"updated_at": now.UTC(),
		})
	if tx.Error != nil {
		return 0, tx.Error
	}
	return tx.RowsAffected, nil
}

func (a ApprovalModel) digest() string {
	var expiry int64
	if a.ExpiresAt != nil {
		expiry = a.ExpiresAt.Unix()
	}
	data, _ := json.Marshal([]any{a.ID, a.RunID, a.StepSeq, a.ClusterID, a.Action, a.Namespace, a.TargetKind, a.TargetName, a.TargetUID, a.TargetResourceVersion, a.DeliveryChannel, a.GitOpsManagedBy, a.ManifestYAML, a.PreviousYAML, a.ProjectedYAML, a.UnifiedDiff, expiry})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// QuarantineStale never replays a write with an unknown outcome.
func (s *Store) QuarantineStale(ctx context.Context, before time.Time) error {
	return s.db.WithContext(ctx).Model(&ApprovalModel{}).Where("updated_at < ? AND (status IN ? OR rollback_status = ?)", before, []string{"executing", "approved"}, "rolling_back").Updates(map[string]any{"status": "needs_review", "execution_output": "unknown write outcome; reconcile live state before a new proposal", "version": gorm.Expr("version+1"), "rollback_status": gorm.Expr("CASE WHEN rollback_status = 'rolling_back' THEN 'needs_review' ELSE rollback_status END")}).Error
}

func approvalToModel(a *domain.ApprovalRequest) ApprovalModel {
	var runID *string
	if a.RunID != "" {
		v := a.RunID
		runID = &v
	}
	var stepSeq *int
	if a.StepSeq != 0 {
		v := a.StepSeq
		stepSeq = &v
	}
	var expiresAt *time.Time
	if a.ExpiresAt != nil {
		v := a.ExpiresAt.UTC()
		expiresAt = &v
	}
	model := ApprovalModel{
		ID:                    a.ID,
		SessionID:             a.SessionID,
		ClusterID:             a.ClusterID,
		RunID:                 runID,
		StepSeq:               stepSeq,
		InterruptID:           a.InterruptID,
		Version:               a.Version,
		Action:                a.Action,
		Namespace:             a.Namespace,
		Summary:               a.Summary,
		RiskLevel:             string(a.RiskLevel),
		RiskNotes:             a.RiskNotes,
		ManifestYAML:          a.ManifestYAML,
		PreviousYAML:          a.PreviousYAML,
		ProjectedYAML:         a.ProjectedYAML,
		UnifiedDiff:           a.UnifiedDiff,
		ValidationNotes:       a.ValidationNotes,
		Status:                string(a.Status),
		ReviewerComment:       a.ReviewerComment,
		ExecutionOutput:       a.ExecutionOutput,
		TargetKind:            a.TargetKind,
		TargetName:            a.TargetName,
		TargetUID:             a.TargetUID,
		TargetResourceVersion: a.TargetResourceVersion,
		DeliveryChannel:       a.DeliveryChannel,
		GitOpsManagedBy:       a.GitOpsManagedBy,
		PRURL:                 a.PRURL,
		ExpiresAt:             expiresAt,
		RollbackStatus:        a.RollbackStatus,
		CreatedAt:             a.CreatedAt.UTC(),
		UpdatedAt:             a.UpdatedAt.UTC(),
	}
	model.ContentDigest = model.digest()
	return model
}

func toDomainApproval(m *ApprovalModel) *domain.ApprovalRequest {
	runID := ""
	if m.RunID != nil {
		runID = *m.RunID
	}
	stepSeq := 0
	if m.StepSeq != nil {
		stepSeq = *m.StepSeq
	}
	version := m.Version
	if version <= 0 {
		version = 1
	}
	var expiresAt *time.Time
	if m.ExpiresAt != nil {
		v := *m.ExpiresAt
		expiresAt = &v
	}
	return &domain.ApprovalRequest{
		ID:                    m.ID,
		SessionID:             m.SessionID,
		ClusterID:             m.ClusterID,
		RunID:                 runID,
		StepSeq:               stepSeq,
		InterruptID:           m.InterruptID,
		Version:               version,
		Action:                m.Action,
		Namespace:             m.Namespace,
		Summary:               m.Summary,
		RiskLevel:             domain.RiskLevel(m.RiskLevel),
		RiskNotes:             m.RiskNotes,
		ManifestYAML:          m.ManifestYAML,
		PreviousYAML:          m.PreviousYAML,
		ProjectedYAML:         m.ProjectedYAML,
		UnifiedDiff:           m.UnifiedDiff,
		ValidationNotes:       m.ValidationNotes,
		Status:                domain.ApprovalStatus(m.Status),
		ReviewerComment:       m.ReviewerComment,
		ExecutionOutput:       m.ExecutionOutput,
		TargetKind:            m.TargetKind,
		TargetName:            m.TargetName,
		TargetUID:             m.TargetUID,
		TargetResourceVersion: m.TargetResourceVersion,
		DeliveryChannel:       m.DeliveryChannel,
		GitOpsManagedBy:       m.GitOpsManagedBy,
		PRURL:                 m.PRURL,
		ExpiresAt:             expiresAt,
		RollbackStatus:        m.RollbackStatus,
		CreatedAt:             m.CreatedAt,
		UpdatedAt:             m.UpdatedAt,
	}
}

// --- AuditRepository ---

func (s *Store) CreateAuditLog(ctx context.Context, log *domain.AuditLog) error {
	m := AuditLogModel{
		ID:        log.ID,
		SessionID: log.SessionID,
		ClusterID: log.ClusterID,
		Actor:     log.Actor,
		Action:    log.Action,
		RiskLevel: string(log.RiskLevel),
		Detail:    log.Detail,
		Status:    log.Status,
		CreatedAt: log.CreatedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) ListRecentAuditLogs(ctx context.Context, limit int) ([]*domain.AuditLog, error) {
	if limit <= 0 {
		limit = 50
	}
	var models []AuditLogModel
	if err := s.db.WithContext(ctx).Order("created_at desc").Limit(limit).Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.AuditLog, 0, len(models))
	for i := range models {
		out = append(out, &domain.AuditLog{
			ID:        models[i].ID,
			SessionID: models[i].SessionID,
			ClusterID: models[i].ClusterID,
			Actor:     models[i].Actor,
			Action:    models[i].Action,
			RiskLevel: domain.RiskLevel(models[i].RiskLevel),
			Detail:    models[i].Detail,
			Status:    models[i].Status,
			CreatedAt: models[i].CreatedAt,
		})
	}
	return out, nil
}

// Adapter wrappers satisfying domain repository interfaces cleanly.

type ClusterRepo struct{ *Store }

func (r ClusterRepo) Create(ctx context.Context, c *domain.Cluster) error {
	return r.CreateCluster(ctx, c)
}
func (r ClusterRepo) GetByID(ctx context.Context, id string) (*domain.Cluster, error) {
	return r.GetClusterByID(ctx, id)
}
func (r ClusterRepo) List(ctx context.Context) ([]*domain.Cluster, error) { return r.ListClusters(ctx) }
func (r ClusterRepo) Delete(ctx context.Context, id string) error         { return r.DeleteCluster(ctx, id) }

type SessionRepo struct{ *Store }

func (r SessionRepo) Create(ctx context.Context, s *domain.Session) error {
	return r.CreateSession(ctx, s)
}
func (r SessionRepo) GetByID(ctx context.Context, id string) (*domain.Session, error) {
	return r.GetSessionByID(ctx, id)
}
func (r SessionRepo) List(ctx context.Context) ([]*domain.Session, error) { return r.ListSessions(ctx) }
func (r SessionRepo) Update(ctx context.Context, s *domain.Session) error {
	return r.UpdateSession(ctx, s)
}
func (r SessionRepo) Delete(ctx context.Context, id string) error { return r.DeleteSession(ctx, id) }

type MessageRepo struct{ *Store }

func (r MessageRepo) Create(ctx context.Context, m *domain.Message) error {
	return r.CreateMessage(ctx, m)
}
func (r MessageRepo) ListBySession(ctx context.Context, sessionID string) ([]*domain.Message, error) {
	return r.ListMessagesBySession(ctx, sessionID)
}

type ApprovalRepo struct{ *Store }

func (r ApprovalRepo) Create(ctx context.Context, a *domain.ApprovalRequest) error {
	return r.CreateApproval(ctx, a)
}
func (r ApprovalRepo) GetByID(ctx context.Context, id string) (*domain.ApprovalRequest, error) {
	return r.GetApprovalByID(ctx, id)
}
func (r ApprovalRepo) ListBySession(ctx context.Context, sessionID string) ([]*domain.ApprovalRequest, error) {
	return r.ListApprovalsBySession(ctx, sessionID)
}
func (r ApprovalRepo) ListPending(ctx context.Context) ([]*domain.ApprovalRequest, error) {
	return r.ListPendingApprovals(ctx)
}
func (r ApprovalRepo) ClaimPending(ctx context.Context, id string, nextStatus domain.ApprovalStatus, comment string) (bool, error) {
	return r.ClaimPendingApproval(ctx, id, nextStatus, comment)
}
func (r ApprovalRepo) Update(ctx context.Context, a *domain.ApprovalRequest) error {
	return r.UpdateApproval(ctx, a)
}
func (r ApprovalRepo) UpsertByRunStep(ctx context.Context, req *domain.ApprovalRequest) (*domain.ApprovalRequest, error) {
	return r.UpsertApprovalByRunStep(ctx, req)
}
func (r ApprovalRepo) TransitionStatusCAS(ctx context.Context, id string, expectedVersion int, fromStatus, toStatus domain.ApprovalStatus, patch domain.ApprovalTransitionPatch) (*domain.ApprovalRequest, error) {
	return r.TransitionApprovalStatusCAS(ctx, id, expectedVersion, fromStatus, toStatus, patch)
}
func (r ApprovalRepo) ExpirePending(ctx context.Context, now time.Time) (int64, error) {
	return r.ExpirePendingApprovals(ctx, now)
}
func (r ApprovalRepo) SetInterruptID(ctx context.Context, id, interruptID string) error {
	return r.SetApprovalInterruptID(ctx, id, interruptID)
}

type AuditRepo struct{ *Store }

func (r AuditRepo) Create(ctx context.Context, l *domain.AuditLog) error {
	return r.CreateAuditLog(ctx, l)
}
func (r AuditRepo) ListRecent(ctx context.Context, limit int) ([]*domain.AuditLog, error) {
	return r.ListRecentAuditLogs(ctx, limit)
}
