package application

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

// IncidentRuntimeAdapter adapts existing K8s/Policy/GitOps/RAG implementations to the
// dependency interfaces consumed by the Eino incident StateGraph.
type IncidentRuntimeAdapter struct {
	k8sMgr    *k8sclient.Manager
	clusters  domain.ClusterRepository
	policies  domain.PolicyRepository
	approvals domain.ApprovalRepository
	retriever *rag.Retriever
	registry  *tools.Registry
	deliverer *gitops.Deliverer
}

var (
	_ agent.PreflightFetcher     = (*IncidentRuntimeAdapter)(nil)
	_ agent.ReadOnlyToolExecutor = (*IncidentRuntimeAdapter)(nil)
	_ agent.DryRunPolicyChecker  = (*IncidentRuntimeAdapter)(nil)
	_ agent.RemediationExecutor  = (*IncidentRuntimeAdapter)(nil)
)

func NewIncidentRuntimeAdapter(
	k8sMgr *k8sclient.Manager,
	clusters domain.ClusterRepository,
	policies domain.PolicyRepository,
	approvals domain.ApprovalRepository,
	retriever *rag.Retriever,
	registry *tools.Registry,
	deliverer *gitops.Deliverer,
) *IncidentRuntimeAdapter {
	return &IncidentRuntimeAdapter{
		k8sMgr:    k8sMgr,
		clusters:  clusters,
		policies:  policies,
		approvals: approvals,
		retriever: retriever,
		registry:  registry,
		deliverer: deliverer,
	}
}

func (a *IncidentRuntimeAdapter) resolveCluster(ctx context.Context, clusterID string) (*domain.Cluster, error) {
	if a.clusters == nil {
		return nil, fmt.Errorf("cluster repository not configured")
	}
	id := strings.TrimSpace(clusterID)
	if id == "" {
		return nil, fmt.Errorf("%w: cluster_id is required", domain.ErrInvalidInput)
	}
	if c, err := a.clusters.GetByID(ctx, id); err == nil {
		return c, nil
	}
	if all, err := a.clusters.List(ctx); err == nil {
		for _, c := range all {
			if strings.EqualFold(c.Name, id) || strings.EqualFold(c.ContextName, id) {
				return c, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: cluster %q not found", domain.ErrNotFound, id)
}

// --- PreflightFetcher ---

func (a *IncidentRuntimeAdapter) Fetch(ctx context.Context, in agent.IncidentRunInput) (*agent.PreflightResult, error) {
	res := &agent.PreflightResult{}
	var b strings.Builder
	ns := strings.TrimSpace(in.Namespace)
	cluster, clusterErr := a.resolveCluster(ctx, in.ClusterID)
	if clusterErr != nil {
		fmt.Fprintf(&b, "Cluster lookup warning: %v\n", clusterErr)
	} else {
		if ns == "" {
			ns = cluster.Namespace
		}
		if ns == "" {
			ns = "default"
		}
		fmt.Fprintf(&b, "Cluster: %s (id=%s env=%s namespace=%s read_only=%v delivery_mode=%s)\n",
			cluster.Name, cluster.ID, cluster.Environment, ns, cluster.ReadOnly, cluster.DeliveryMode)
		res.DeliveryMode = cluster.DeliveryMode
		if a.k8sMgr != nil {
			if ov, err := a.k8sMgr.GetClusterOverview(ctx, cluster, ns); err != nil {
				fmt.Fprintf(&b, "Overview warning: %v\n", err)
			} else if ov != nil {
				raw, _ := json.MarshalIndent(ov, "", "  ")
				b.WriteString("Cluster overview:\n")
				b.Write(raw)
				b.WriteString("\n")
			}
			if strings.TrimSpace(in.TargetKind) != "" && strings.TrimSpace(in.TargetName) != "" {
				if yamlText, err := a.k8sMgr.GetResourceYAML(ctx, cluster, in.TargetKind, in.TargetName, ns); err != nil {
					fmt.Fprintf(&b, "Target snapshot warning: %v\n", err)
				} else if strings.TrimSpace(yamlText) != "" {
					clean := k8sclient.StripNoisyManifestFields(yamlText)
					b.WriteString("Target resource snapshot:\n")
					b.WriteString(clean)
					b.WriteString("\n")
					var obj unstructured.Unstructured
					if err := sigsyaml.Unmarshal([]byte(clean), &obj.Object); err == nil {
						res.GitOpsManagedBy = k8sclient.DetectGitOpsOwner(&obj)
					}
				}
			}
		}
		if res.GitOpsManagedBy != "" || strings.EqualFold(res.DeliveryMode, agent.ChannelGitOpsPR) {
			res.DeliveryMode = agent.ChannelGitOpsPR
		}
		if res.DeliveryMode == "" {
			res.DeliveryMode = agent.ChannelDirectApply
		}
	}

	if a.retriever != nil {
		query := strings.TrimSpace(in.UserPrompt + " " + in.TargetKind + " " + in.TargetName)
		if query != "" {
			if hits, err := a.retriever.Search(ctx, query, 4); err == nil {
				for _, h := range hits {
					res.Runbooks = append(res.Runbooks, agent.RunbookSnippet{
						ID:       h.DocID,
						Title:    h.Title,
						Category: h.Category,
						Snippet:  h.Snippet,
						Score:    h.Score,
					})
				}
			}
		}
	}
	res.Summary = strings.TrimSpace(b.String())
	return res, nil
}

// --- ReadOnlyToolExecutor ---

func (a *IncidentRuntimeAdapter) ListTools() []tools.Spec {
	out := make([]tools.Spec, 0, 16)
	seen := make(map[string]struct{})
	if a.registry != nil {
		for _, spec := range a.registry.Specs() {
			tool, ok := a.registry.Get(spec.Name)
			if !ok || tool.RiskLevel() != domain.RiskL0ReadOnly {
				continue
			}
			if _, dup := seen[spec.Name]; dup {
				continue
			}
			seen[spec.Name] = struct{}{}
			out = append(out, spec)
		}
		// Ensure the incident runner always sees the dedicated runbook retrieval entrypoint
		// even when the registry only registered the legacy knowledge_search tool.
		if _, hasRunbookSearch := seen["runbook_search"]; !hasRunbookSearch {
			if tool, ok := a.registry.Get("knowledge_search"); ok && tool.RiskLevel() == domain.RiskL0ReadOnly {
				seen["runbook_search"] = struct{}{}
				out = append(out, tools.Spec{
					Name:        "runbook_search",
					Description: "Search structured Kubernetes incident troubleshooting runbooks (Scope, ExclusionRules, evidence steps) by symptom or error code.",
					Parameters: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"query":   map[string]any{"type": "string", "description": "Symptom, error code, or troubleshooting keywords"},
							"symptom": map[string]any{"type": "string", "description": "Optional alias for query"},
							"top_k":   map[string]any{"type": "integer", "description": "Max runbooks to return (default 3)"},
						},
					},
				})
			}
		}
	}
	if _, exists := seen[agent.ToolProposeRemediation]; !exists {
		out = append(out, tools.Spec{
			Name:        agent.ToolProposeRemediation,
			Description: "[L2] Propose a Kubernetes remediation (apply_manifest or rollout_undo) for policy validation, dry-run diff, and human approval.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":               map[string]any{"type": "string", "enum": []string{"apply_manifest", "rollout_undo"}},
					"summary":              map[string]any{"type": "string"},
					"manifest_yaml":        map[string]any{"type": "string"},
					"namespace":            map[string]any{"type": "string"},
					"target_kind":          map[string]any{"type": "string"},
					"target_name":          map[string]any{"type": "string"},
					"rollback_to_revision": map[string]any{"type": "integer"},
				},
				"required": []string{"summary"},
			},
		})
	}
	return out
}

func (a *IncidentRuntimeAdapter) Execute(ctx context.Context, in agent.IncidentRunInput, toolName, argsJSON string) (string, error) {
	if toolName == agent.ToolProposeRemediation {
		// propose_remediation is handled by the graph's policy gate, never executed as a raw tool.
		return argsJSON, nil
	}
	if a.registry == nil {
		return "", fmt.Errorf("tool registry not configured")
	}
	tool, ok := a.registry.Get(toolName)
	if !ok && toolName == "runbook_search" {
		// Compatibility alias when only the legacy knowledge_search tool is registered.
		tool, ok = a.registry.Get("knowledge_search")
	}
	if !ok {
		return "", fmt.Errorf("%w: tool %q is not registered", domain.ErrNotFound, toolName)
	}
	if tool.RiskLevel() != domain.RiskL0ReadOnly {
		return "", fmt.Errorf("%w: tool %q is not read-only", domain.ErrForbidden, toolName)
	}
	cluster, err := a.resolveCluster(ctx, in.ClusterID)
	if err != nil {
		return "", err
	}
	ns := in.Namespace
	if ns == "" {
		ns = cluster.Namespace
	}
	out, err := tool.Execute(ctx, &tools.ExecContext{
		SessionID:        in.SessionID,
		Cluster:          cluster,
		DefaultNamespace: ns,
	}, argsJSON)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(toolName, "k8s_get_resource") {
		out = k8sclient.StripNoisyManifestFields(out)
	}
	return out, nil
}

// --- DryRunPolicyChecker ---

func (a *IncidentRuntimeAdapter) Validate(ctx context.Context, req agent.RemediationCheckInput) (*manifest.ValidationReport, error) {
	proposal := req.Proposal
	if proposal.Action != "apply_manifest" && proposal.Action != "rollout_undo" {
		return nil, fmt.Errorf("unsupported remediation action")
	}
	if req.Run.Namespace != "" && proposal.Namespace != req.Run.Namespace ||
		req.Run.TargetKind != "" && !strings.EqualFold(proposal.TargetKind, req.Run.TargetKind) ||
		req.Run.TargetName != "" && proposal.TargetName != req.Run.TargetName {
		return nil, fmt.Errorf("proposal differs from run target")
	}
	if strings.EqualFold(strings.TrimSpace(proposal.Action), "rollout_undo") && strings.TrimSpace(proposal.ManifestYAML) == "" {
		report := &manifest.ValidationReport{Valid: true}
		kind := firstNonEmpty(proposal.TargetKind, req.Run.TargetKind)
		name := firstNonEmpty(proposal.TargetName, req.Run.TargetName)
		ns := firstNonEmpty(proposal.Namespace, req.Run.Namespace)
		if kind != "" || name != "" {
			report.Resources = append(report.Resources, manifest.ResourceSummary{
				APIVersion: "apps/v1",
				Kind:       kind,
				Name:       name,
				Namespace:  ns,
			})
		}
		return report, nil
	}
	if err := manifest.CheckTarget(proposal.ManifestYAML, proposal.Namespace, proposal.TargetKind, proposal.TargetName); err != nil {
		return nil, err
	}
	if a.policies == nil {
		return nil, fmt.Errorf("policy repository unavailable")
	}
	rules, err := a.policies.ListEnabled(ctx)
	if err != nil {
		return nil, err
	}
	return manifest.ValidateWithPolicies(proposal.ManifestYAML, rules), nil
}

func (a *IncidentRuntimeAdapter) DryRunDiff(ctx context.Context, req agent.RemediationCheckInput) (*agent.DryRunResult, error) {
	proposal := req.Proposal
	cluster, err := a.resolveCluster(ctx, req.Run.ClusterID)
	if err != nil {
		return nil, err
	}
	ns := firstNonEmpty(proposal.Namespace, req.Run.Namespace, cluster.Namespace, "default")
	if a.k8sMgr == nil {
		return nil, fmt.Errorf("missing k8s manager")
	}
	if proposal.Action == "rollout_undo" {
		if proposal.ManifestYAML != "" {
			return nil, fmt.Errorf("undo requires a revision, not a supplied manifest")
		}
		proposal.ManifestYAML, err = a.k8sMgr.UndoManifest(ctx, cluster, proposal.TargetKind, ns, proposal.TargetName, proposal.RollbackToRevision)
		if err != nil {
			return nil, err
		}
		req.Proposal = proposal
		report, err := a.Validate(ctx, req)
		if err != nil {
			return nil, err
		}
		if !report.Valid {
			return nil, fmt.Errorf("undo blocked: %s", report.SummaryText())
		}
	}
	dry, err := a.k8sMgr.DryRunDiffWithMetadata(ctx, cluster, ns, proposal.ManifestYAML)
	if err != nil {
		return nil, err
	}
	if dry == nil ||
		dry.TargetUID == "" ||
		dry.TargetResourceVersion == "" ||
		dry.TargetNamespace != ns ||
		dry.TargetName != proposal.TargetName ||
		!strings.EqualFold(dry.TargetKind, proposal.TargetKind) {
		return nil, fmt.Errorf("dry run requires the existing approved target")
	}
	if proposal.Action == "apply_manifest" && strings.EqualFold(dry.TargetKind, "Deployment") {
		if err := checkRepairScope(dry.PreviousYAML, dry.ProjectedYAML); err != nil {
			return nil, err
		}
	}
	return &agent.DryRunResult{
		PreparedManifest: proposal.ManifestYAML, TargetUID: dry.TargetUID, PreviousYAML: dry.PreviousYAML,
		ProjectedYAML:         dry.ProjectedYAML,
		UnifiedDiff:           dry.UnifiedDiff,
		TargetKind:            dry.TargetKind,
		TargetName:            dry.TargetName,
		TargetResourceVersion: dry.TargetResourceVersion,
		DeliveryChannel:       resolveAdapterChannel(cluster, dry.GitOpsManagedBy),
		RiskNotes:             append([]string(nil), dry.Messages...),
	}, nil
}

func resolveAdapterChannel(cluster *domain.Cluster, gitOpsOwner string) string {
	if strings.TrimSpace(gitOpsOwner) != "" {
		return agent.ChannelGitOpsPR
	}
	if cluster != nil && strings.EqualFold(strings.TrimSpace(cluster.DeliveryMode), agent.ChannelGitOpsPR) {
		return agent.ChannelGitOpsPR
	}
	return agent.ChannelDirectApply
}

// --- RemediationExecutor ---

func (a *IncidentRuntimeAdapter) CheckResourceVersion(ctx context.Context, in agent.IncidentRunInput, targetKind, targetName string) (string, error) {
	cluster, err := a.resolveCluster(ctx, in.ClusterID)
	if err != nil {
		return "", err
	}
	ns := firstNonEmpty(in.Namespace, cluster.Namespace, "default")
	return a.k8sMgr.GetResourceVersion(ctx, cluster, targetKind, ns, targetName)
}

func (a *IncidentRuntimeAdapter) DirectApply(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	cluster, err := a.resolveCluster(ctx, in.ClusterID)
	if err != nil {
		return "", err
	}
	bound, err := a.boundApproval(ctx, in, proposal, cluster)
	if err != nil {
		return "", err
	}
	res, err := a.k8sMgr.ApplyApproved(ctx, cluster, bound)
	if err != nil {
		return "", err
	}
	if res == nil || len(res.Messages) == 0 {
		return "server-side apply succeeded", nil
	}
	return strings.Join(res.Messages, "\n"), nil
}

func (a *IncidentRuntimeAdapter) RolloutUndo(ctx context.Context, in agent.IncidentRunInput, p *agent.RemediationProposal) (string, error) {
	return a.DirectApply(ctx, in, p)
}

func (a *IncidentRuntimeAdapter) boundApproval(ctx context.Context, in agent.IncidentRunInput, p *agent.RemediationProposal, c *domain.Cluster) (*domain.ApprovalRequest, error) {
	if a.approvals == nil || p.ApprovalID == "" || c.ID != in.ClusterID {
		return nil, domain.ErrForbidden
	}
	b, err := a.approvals.GetByID(ctx, p.ApprovalID)
	if err != nil {
		return nil, err
	}
	if b == nil ||
		b.Status != domain.ApprovalExecuting ||
		b.ExpiresAt == nil ||
		!time.Now().Before(*b.ExpiresAt) ||
		b.RunID != in.RunID ||
		b.ClusterID != c.ID ||
		b.TargetUID == "" ||
		b.TargetUID != p.TargetUID ||
		b.TargetResourceVersion != p.TargetResourceVersion ||
		b.Action != p.Action ||
		b.Namespace != p.Namespace ||
		b.TargetKind != p.TargetKind ||
		b.TargetName != p.TargetName ||
		b.ManifestYAML != p.ManifestYAML ||
		b.DeliveryChannel != p.DeliveryChannel {
		return nil, fmt.Errorf("%w: approval and checkpoint mismatch", domain.ErrForbidden)
	}
	report, err := a.Validate(ctx, agent.RemediationCheckInput{Run: in, Proposal: *p})
	if err != nil {
		return nil, err
	}
	if !report.Valid {
		return nil, fmt.Errorf("%w: %s", domain.ErrForbidden, report.SummaryText())
	}
	return b, nil
}

func (a *IncidentRuntimeAdapter) CreateGitOpsPR(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	if a.deliverer == nil {
		return "", fmt.Errorf("gitops deliverer not configured")
	}
	cluster, err := a.resolveCluster(ctx, in.ClusterID)
	if err != nil {
		return "", err
	}
	bound, err := a.boundApproval(ctx, in, proposal, cluster)
	if err != nil {
		return "", err
	}
	if err := a.k8sMgr.CheckPRTarget(ctx, cluster, bound); err != nil {
		return "", err
	}
	approvalID := bound.ID
	ns := firstNonEmpty(proposal.Namespace, in.Namespace, cluster.Namespace, "default")
	req := &domain.ApprovalRequest{
		ID:              approvalID,
		SessionID:       in.SessionID,
		ClusterID:       in.ClusterID,
		RunID:           in.RunID,
		Action:          proposal.Action,
		Namespace:       ns,
		Summary:         proposal.Summary,
		RiskLevel:       domain.RiskL2Mutate,
		RiskNotes:       proposal.RiskNotes,
		ManifestYAML:    proposal.ManifestYAML,
		PreviousYAML:    proposal.PreviousYAML,
		ProjectedYAML:   proposal.ProjectedYAML,
		UnifiedDiff:     proposal.UnifiedDiff,
		ValidationNotes: proposal.ValidationNotes,
		Status:          domain.ApprovalExecuted,
		ReviewerComment: "approved via incident run",
		TargetKind:      proposal.TargetKind,
		TargetName:      proposal.TargetName,
		DeliveryChannel: agent.ChannelGitOpsPR,
		GitOpsManagedBy: proposal.GitOpsManagedBy,
		CreatedAt:       time.Now().UTC(),
		UpdatedAt:       time.Now().UTC(),
	}
	res, err := a.deliverer.CreateManifestPR(ctx, cluster, req)
	if err != nil {
		return "", err
	}
	return res.PRURL, nil
}

func (a *IncidentRuntimeAdapter) VerifyRollout(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (*agent.VerifyReport, error) {
	cluster, err := a.resolveCluster(ctx, in.ClusterID)
	if err != nil {
		return nil, err
	}
	kind := firstNonEmpty(proposal.TargetKind, in.TargetKind, "Deployment")
	name := firstNonEmpty(proposal.TargetName, in.TargetName)
	if name == "" {
		return &agent.VerifyReport{
			Passed:  false,
			Summary: "rollout verification skipped: no target workload name",
		}, nil
	}
	ns := firstNonEmpty(proposal.Namespace, in.Namespace, cluster.Namespace, "default")
	report, err := a.k8sMgr.VerifyWorkloadSteadyState(ctx, cluster, kind, ns, name, k8sclient.SteadyStateOptions{})
	if err != nil {
		return nil, err
	}
	if report == nil {
		return &agent.VerifyReport{Passed: false, Summary: "steady-state verification returned no report"}, nil
	}
	return &agent.VerifyReport{
		Passed:                 report.Passed,
		Summary:                report.Summary,
		TargetKind:             report.TargetKind,
		TargetName:             report.TargetName,
		DesiredReplicas:        report.DesiredReplicas,
		UpdatedReplicas:        report.UpdatedReplicas,
		ReadyReplicas:          report.ReadyReplicas,
		AvailableReplicas:      report.AvailableReplicas,
		Generation:             report.Generation,
		ObservedGeneration:     report.ObservedGeneration,
		RestartCountDelta:      report.RestartCountDelta,
		WarningEvents:          append([]string(nil), report.WarningEvents...),
		RollbackRecommendation: report.RollbackRecommendation,
		CheckedAtUnix:          report.CheckedAtUnix,
	}, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
