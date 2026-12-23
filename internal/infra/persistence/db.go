package persistence

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
)

type ClusterModel struct {
	ID            string `gorm:"primaryKey;size:64"`
	Name          string `gorm:"size:128;not null"`
	Environment   string `gorm:"size:32;not null"`
	Source        string `gorm:"size:32;not null"`
	ContextName   string `gorm:"size:128"`
	ServerURL     string `gorm:"size:255"`
	Namespace     string `gorm:"size:128;default:default"`
	KubeconfigEnc string `gorm:"type:text"`
	ReadOnly      bool   `gorm:"default:false"`
	DeliveryMode  string `gorm:"size:32;default:direct_apply"`
	GitRepo       string `gorm:"size:255"`
	GitBranch     string `gorm:"size:128"`
	GitPathPrefix string `gorm:"size:255"`
	GitAPIBaseURL string `gorm:"size:255"`
	GitTokenEnc   string `gorm:"type:text"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (ClusterModel) TableName() string { return "clusters" }

type SessionModel struct {
	ID        string `gorm:"primaryKey;size:64"`
	Title     string `gorm:"size:255;not null"`
	ClusterID string `gorm:"size:64;index"`
	Mode      string `gorm:"size:32;default:manifest"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (SessionModel) TableName() string { return "sessions" }

type MessageModel struct {
	ID           string `gorm:"primaryKey;size:64"`
	SessionID    string `gorm:"size:64;index;not null"`
	Role         string `gorm:"size:32;not null"`
	Content      string `gorm:"type:text"`
	ToolName     string `gorm:"size:128"`
	ToolCallID   string `gorm:"size:128"`
	ToolArgsJSON string `gorm:"type:text"`
	ArtifactYAML string `gorm:"type:text"`
	CreatedAt    time.Time
}

func (MessageModel) TableName() string { return "messages" }

type ApprovalModel struct {
	ID              string `gorm:"primaryKey;size:64"`
	SessionID       string `gorm:"size:64;index;not null"`
	ClusterID       string `gorm:"size:64;index"`
	Action          string `gorm:"size:64;not null"`
	Namespace       string `gorm:"size:128"`
	Summary         string `gorm:"size:512"`
	RiskLevel       string `gorm:"size:16;not null"`
	RiskNotes       string `gorm:"type:text"`
	ManifestYAML    string `gorm:"type:text"`
	PreviousYAML    string `gorm:"type:text"`
	ProjectedYAML   string `gorm:"type:text"`
	UnifiedDiff     string `gorm:"type:text"`
	ValidationNotes string `gorm:"type:text"`
	Status          string `gorm:"size:32;index;not null"`
	ReviewerComment string `gorm:"type:text"`
	ExecutionOutput string `gorm:"type:text"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (ApprovalModel) TableName() string { return "approvals" }

type AuditLogModel struct {
	ID        string `gorm:"primaryKey;size:64"`
	SessionID string `gorm:"size:64;index"`
	ClusterID string `gorm:"size:64;index"`
	Actor     string `gorm:"size:32;not null"`
	Action    string `gorm:"size:128;not null"`
	RiskLevel string `gorm:"size:16"`
	Detail    string `gorm:"type:text"`
	Status    string `gorm:"size:32"`
	CreatedAt time.Time
}

func (AuditLogModel) TableName() string { return "audit_logs" }

type KnowledgeDocModel struct {
	ID            string `gorm:"primaryKey;size:64"`
	Title         string `gorm:"size:255;not null"`
	Category      string `gorm:"size:64;index"`
	Tags          string `gorm:"size:255"`
	Content       string `gorm:"type:text;not null"`
	EmbeddingJSON string `gorm:"type:text"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (KnowledgeDocModel) TableName() string { return "knowledge_docs" }

type PolicyRuleModel struct {
	ID          string `gorm:"primaryKey;size:64"`
	Name        string `gorm:"size:128;not null"`
	RuleType    string `gorm:"size:64;index;not null"`
	Severity    string `gorm:"size:16;not null"`
	ConfigValue string `gorm:"size:512"`
	Description string `gorm:"type:text"`
	Enabled     bool   `gorm:"default:true"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (PolicyRuleModel) TableName() string { return "policy_rules" }

// OpenDB initializes GORM with either PostgreSQL (with optional pgvector) or pure-Go SQLite.
func OpenDB(cfg config.DatabaseConfig) (*gorm.DB, error) {
	gormCfg := &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	}

	var dialector gorm.Dialector
	switch cfg.Driver {
	case "postgres", "postgresql":
		dialector = postgres.Open(cfg.DSN)
	case "sqlite", "":
		dsn := cfg.DSN
		if dsn == "" {
			dsn = "data/kubeforge.db"
		}
		if dsn != ":memory:" {
			if err := os.MkdirAll(filepath.Dir(dsn), 0o755); err != nil {
				return nil, fmt.Errorf("create sqlite dir: %w", err)
			}
		}
		dialector = sqlite.Open(dsn)
	default:
		return nil, fmt.Errorf("unsupported database driver: %s", cfg.Driver)
	}

	db, err := gorm.Open(dialector, gormCfg)
	if err != nil {
		return nil, fmt.Errorf("open db (%s): %w", cfg.Driver, err)
	}

	// Enable WAL + busy_timeout on file-backed SQLite to prevent SQLITE_BUSY under concurrent SSE/audit writes.
	if cfg.Driver == "sqlite" || cfg.Driver == "" {
		if cfg.DSN != ":memory:" {
			_ = db.Exec("PRAGMA journal_mode=WAL;").Error
			_ = db.Exec("PRAGMA busy_timeout=5000;").Error
			_ = db.Exec("PRAGMA foreign_keys=ON;").Error
		}
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.SetMaxOpenConns(1)
		}
	}

	if err := db.AutoMigrate(
		&ClusterModel{},
		&SessionModel{},
		&MessageModel{},
		&ApprovalModel{},
		&AuditLogModel{},
		&KnowledgeDocModel{},
		&PolicyRuleModel{},
	); err != nil {
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	// Enable pgvector extension automatically when running on PostgreSQL if privileges allow.
	if cfg.Driver == "postgres" || cfg.Driver == "postgresql" {
		_ = db.Exec("CREATE EXTENSION IF NOT EXISTS vector").Error
	}

	return db, nil
}
