package application

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

// ConfigurePhase3 attaches Knowledge Base RAG, Custom Policy Engine, MCP Server, and Eval Suite to the service.
func (s *Service) ConfigurePhase3(
	knowledge domain.KnowledgeRepository,
	policies domain.PolicyRepository,
	retriever *rag.Retriever,
	mcpServer *mcp.Server,
	evalSuite *evals.Suite,
) {
	s.knowledge = knowledge
	s.policies = policies
	s.retriever = retriever
	s.mcpServer = mcpServer
	s.evalSuite = evalSuite
}

// --- Knowledge Base (RAG) ---

type CreateKnowledgeInput struct {
	Title    string `json:"title" binding:"required"`
	Category string `json:"category"`
	Tags     string `json:"tags"`
	Content  string `json:"content" binding:"required"`
}

func (s *Service) ListKnowledge(ctx context.Context) ([]*domain.KnowledgeDoc, error) {
	if s.knowledge == nil {
		return []*domain.KnowledgeDoc{}, nil
	}
	return s.knowledge.List(ctx)
}

func (s *Service) CreateKnowledge(ctx context.Context, in CreateKnowledgeInput) (*domain.KnowledgeDoc, error) {
	if s.knowledge == nil {
		return nil, fmt.Errorf("knowledge repository not configured")
	}
	if strings.TrimSpace(in.Category) == "" {
		in.Category = "manifest"
	}
	now := time.Now()
	doc := &domain.KnowledgeDoc{
		ID:        uuid.NewString(),
		Title:     strings.TrimSpace(in.Title),
		Category:  strings.TrimSpace(in.Category),
		Tags:      strings.TrimSpace(in.Tags),
		Content:   strings.TrimSpace(in.Content),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if s.retriever != nil {
		doc.EmbeddingJSON = s.retriever.ComputeEmbeddingJSON(ctx, doc)
	}
	if err := s.knowledge.Create(ctx, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (s *Service) DeleteKnowledge(ctx context.Context, id string) error {
	if s.knowledge == nil {
		return nil
	}
	return s.knowledge.Delete(ctx, id)
}

func (s *Service) SearchKnowledge(ctx context.Context, query string, topK int) ([]domain.KnowledgeHit, error) {
	if s.retriever == nil {
		return []domain.KnowledgeHit{}, nil
	}
	return s.retriever.Search(ctx, query, topK)
}

// --- Custom Policy Engine ---

type CreatePolicyInput struct {
	Name        string `json:"name" binding:"required"`
	RuleType    string `json:"rule_type" binding:"required"`
	Severity    string `json:"severity"`
	ConfigValue string `json:"config_value" binding:"required"`
	Description string `json:"description"`
	Enabled     *bool  `json:"enabled"`
}

func (s *Service) ListPolicies(ctx context.Context) ([]*domain.PolicyRule, error) {
	if s.policies == nil {
		return []*domain.PolicyRule{}, nil
	}
	return s.policies.List(ctx)
}

func (s *Service) CreatePolicy(ctx context.Context, in CreatePolicyInput) (*domain.PolicyRule, error) {
	if s.policies == nil {
		return nil, fmt.Errorf("policy repository not configured")
	}
	if in.Severity == "" {
		in.Severity = "WARNING"
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := time.Now()
	rule := &domain.PolicyRule{
		ID:          uuid.NewString(),
		Name:        strings.TrimSpace(in.Name),
		RuleType:    strings.TrimSpace(in.RuleType),
		Severity:    strings.ToUpper(strings.TrimSpace(in.Severity)),
		ConfigValue: strings.TrimSpace(in.ConfigValue),
		Description: strings.TrimSpace(in.Description),
		Enabled:     enabled,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.policies.Create(ctx, rule); err != nil {
		return nil, err
	}
	return rule, nil
}

func (s *Service) TogglePolicy(ctx context.Context, id string, enabled bool) error {
	if s.policies == nil {
		return nil
	}
	all, err := s.policies.List(ctx)
	if err != nil {
		return err
	}
	for _, r := range all {
		if r.ID == id {
			r.Enabled = enabled
			r.UpdatedAt = time.Now()
			return s.policies.Update(ctx, r)
		}
	}
	return domain.ErrNotFound
}

func (s *Service) DeletePolicy(ctx context.Context, id string) error {
	if s.policies == nil {
		return nil
	}
	return s.policies.Delete(ctx, id)
}

func (s *Service) ValidateManifestWithPolicies(ctx context.Context, rawYAML string) *manifest.ValidationReport {
	if s.policies == nil {
		return manifest.Validate(rawYAML)
	}
	rules, err := s.policies.ListEnabled(ctx)
	if err != nil {
		return &manifest.ValidationReport{Valid: false, Findings: []manifest.Finding{{Severity: manifest.SeverityError, Rule: "policy_unavailable", Message: err.Error()}}}
	}
	return manifest.ValidateWithPolicies(rawYAML, rules)
}

// --- MCP & Evals ---

func (s *Service) HandleMCP(ctx context.Context, req mcp.Request) *mcp.Response {
	if s.mcpServer == nil {
		return &mcp.Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &mcp.RPCError{Code: -32603, Message: "MCP server not configured"},
		}
	}
	return s.mcpServer.Handle(ctx, req)
}

func (s *Service) RunEvalSuite(ctx context.Context, mode string) (*evals.EvalReport, error) {
	if s.evalSuite == nil {
		return nil, fmt.Errorf("eval suite not configured")
	}
	return s.evalSuite.RunByMode(ctx, mode), nil
}
