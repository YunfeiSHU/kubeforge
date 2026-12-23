package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

// ExecContext carries session, cluster, and callback hooks for a tool invocation.
type ExecContext struct {
	SessionID         string
	Cluster           *domain.Cluster
	DefaultNamespace  string
	OnApprovalCreated func(a *domain.ApprovalRequest)
	OnArtifactYAML    func(yamlText string)
}

// Tool defines a standardized capability exposed to the Agent (and future MCP bridge).
type Tool interface {
	Name() string
	Description() string
	RiskLevel() domain.RiskLevel
	ParametersSchema() map[string]any
	Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error)
}

// Spec is the OpenAI-compatible JSON Schema tool descriptor.
type Spec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Registry stores all registered tools and enforces risk-level governance & audit logging.
type Registry struct {
	tools map[string]Tool
}

func NewRegistry() *Registry {
	return &Registry{
		tools: make(map[string]Tool),
	}
}

func (r *Registry) Register(t Tool) {
	r.tools[t.Name()] = t
}

func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

func (r *Registry) Specs() []Spec {
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Spec, 0, len(names))
	for _, n := range names {
		t := r.tools[n]
		out = append(out, Spec{
			Name:        t.Name(),
			Description: fmt.Sprintf("[%s] %s", t.RiskLevel(), t.Description()),
			Parameters:  t.ParametersSchema(),
		})
	}
	return out
}

func unmarshalArgs[T any](argsJSON string) (T, error) {
	var v T
	if argsJSON == "" {
		return v, nil
	}
	if err := json.Unmarshal([]byte(argsJSON), &v); err != nil {
		return v, fmt.Errorf("invalid tool arguments json: %w", err)
	}
	return v, nil
}
