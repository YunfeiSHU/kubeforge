package persistence

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

const defaultCheckpointTTL = 30 * time.Minute

// SQLCheckPointStore implements domain.CheckPointStore on top of agent_checkpoints.
type SQLCheckPointStore struct {
	store      *Store
	defaultTTL time.Duration
}

var _ domain.CheckPointStore = (*SQLCheckPointStore)(nil)

func NewSQLCheckPointStore(store *Store) *SQLCheckPointStore {
	return NewSQLCheckPointStoreWithTTL(store, defaultCheckpointTTL)
}

func NewSQLCheckPointStoreWithTTL(store *Store, ttl time.Duration) *SQLCheckPointStore {
	if ttl <= 0 {
		ttl = defaultCheckpointTTL
	}
	return &SQLCheckPointStore{store: store, defaultTTL: ttl}
}

// Get returns the checkpoint payload unless it is missing or expired (expires_at <= now).
func (s *SQLCheckPointStore) Get(ctx context.Context, checkPointID string) ([]byte, bool, error) {
	var m AgentCheckpointModel
	err := s.store.db.WithContext(ctx).First(&m, "checkpoint_id = ?", checkPointID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !m.ExpiresAt.After(time.Now().UTC()) {
		return nil, false, nil
	}
	return m.Payload, true, nil
}

// Set stores a checkpoint with the store's default TTL.
func (s *SQLCheckPointStore) Set(ctx context.Context, checkPointID string, checkPoint []byte) error {
	return s.SetWithTTL(ctx, checkPointID, checkPointID, checkPoint, s.defaultTTL)
}

// SetWithTTL atomically upserts a checkpoint with an explicit TTL.
func (s *SQLCheckPointStore) SetWithTTL(ctx context.Context, checkPointID, runID string, checkPoint []byte, ttl time.Duration) error {
	if checkPointID == "" {
		return domain.ErrInvalidInput
	}
	if runID == "" {
		runID = checkPointID
	}
	if ttl <= 0 {
		ttl = s.defaultTTL
	}
	now := time.Now().UTC()
	m := AgentCheckpointModel{
		CheckPointID: checkPointID,
		RunID:        runID,
		Payload:      checkPoint,
		ExpiresAt:    now.Add(ttl),
		UpdatedAt:    now,
	}
	return s.store.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "checkpoint_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"run_id", "payload", "expires_at", "updated_at"}),
	}).Create(&m).Error
}

// DeleteExpired removes all expired checkpoints and returns the number of deleted rows.
func (s *SQLCheckPointStore) DeleteExpired(ctx context.Context) (int64, error) {
	tx := s.store.db.WithContext(ctx).
		Where("expires_at <= ?", time.Now().UTC()).
		Delete(&AgentCheckpointModel{})
	if tx.Error != nil {
		return 0, tx.Error
	}
	return tx.RowsAffected, nil
}
