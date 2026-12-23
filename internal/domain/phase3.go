package domain

import (
	"context"
	"time"
)

// KnowledgeDoc stores team K8s engineering standards, incident runbooks, and compliance guidelines for RAG.
type KnowledgeDoc struct {
	ID              string    `json:"id"`
	Title           string    `json:"title"`
	Category        string    `json:"category"` // "manifest" | "incident" | "security" | "operator"
	Tags            string    `json:"tags"`
	Content         string    `json:"content"`
	SymptomPatterns string    `json:"symptom_patterns,omitempty"`
	Scope           string    `json:"scope,omitempty"`
	ExclusionRules  string    `json:"exclusion_rules,omitempty"`
	EmbeddingJSON   string    `json:"-"` // Optional JSON-serialized dense vector embedding
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// KnowledgeHit represents a ranked RAG retrieval snippet injected into Agent prompts.
type KnowledgeHit struct {
	DocID    string  `json:"doc_id"`
	Title    string  `json:"title"`
	Category string  `json:"category"`
	Snippet  string  `json:"snippet"`
	Score    float64 `json:"score"`
}

// PolicyRule defines a team-customizable Kubernetes compliance policy rule (lightweight OPA/Kyverno style).
type PolicyRule struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	RuleType    string    `json:"rule_type"` // "require_label" | "allowed_registry" | "forbid_service_type" | "require_pdb"
	Severity    string    `json:"severity"`  // "ERROR" | "WARNING"
	ConfigValue string    `json:"config_value"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type KnowledgeRepository interface {
	Create(ctx context.Context, doc *KnowledgeDoc) error
	List(ctx context.Context) ([]*KnowledgeDoc, error)
	UpdateEmbedding(ctx context.Context, id, embeddingJSON string) error
	Delete(ctx context.Context, id string) error
}

type PolicyRepository interface {
	Create(ctx context.Context, rule *PolicyRule) error
	List(ctx context.Context) ([]*PolicyRule, error)
	ListEnabled(ctx context.Context) ([]*PolicyRule, error)
	Update(ctx context.Context, rule *PolicyRule) error
	Delete(ctx context.Context, id string) error
}
