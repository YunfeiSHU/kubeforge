package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/k8sdiff"
)

// RegisterBuiltins registers all L0/L2 Kubernetes diagnostic and remediation tools.
func RegisterBuiltins(
	reg *Registry,
	k8sMgr *k8sclient.Manager,
	approvalRepo domain.ApprovalRepository,
	auditRepo domain.AuditRepository,
	workspaceDir string,
) {
	RegisterBuiltinsWithGovernance(reg, k8sMgr, approvalRepo, auditRepo, nil, nil, workspaceDir)
}

// RegisterBuiltinsWithGovernance registers builtin tools with optional dynamic Policy Engine & RAG knowledge search.
func RegisterBuiltinsWithGovernance(
	reg *Registry,
	k8sMgr *k8sclient.Manager,
	approvalRepo domain.ApprovalRepository,
	auditRepo domain.AuditRepository,
	policyRepo domain.PolicyRepository,
	retriever *rag.Retriever,
	workspaceDir string,
) {
	RegisterBuiltinsWithAllDeps(reg, k8sMgr, nil, approvalRepo, auditRepo, policyRepo, retriever, workspaceDir)
}

// RegisterBuiltinsWithAllDeps registers all builtin K8s, Manifest, Governance, and Cluster Directory tools.
func RegisterBuiltinsWithAllDeps(
	reg *Registry,
	k8sMgr *k8sclient.Manager,
	clusterRepo domain.ClusterRepository,
	approvalRepo domain.ApprovalRepository,
	auditRepo domain.AuditRepository,
	policyRepo domain.PolicyRepository,
	retriever *rag.Retriever,
	workspaceDir string,
) {
	if clusterRepo != nil {
		reg.Register(&listClustersTool{clusterRepo: clusterRepo})
	}
	reg.Register(&clusterOverviewTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo})
	reg.Register(&listResourcesTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo})
	reg.Register(&getResourceTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo})
	reg.Register(&getPodLogsTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo})
	reg.Register(&rolloutHistoryTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo})
	reg.Register(&checkNodeHealthTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo})
	reg.Register(&validateManifestTool{policyRepo: policyRepo})
	reg.Register(&dryRunDiffTool{k8sMgr: k8sMgr, clusterRepo: clusterRepo, policyRepo: policyRepo})
	reg.Register(&proposeApplyTool{
		k8sMgr:       k8sMgr,
		clusterRepo:  clusterRepo,
		approvalRepo: approvalRepo,
		auditRepo:    auditRepo,
		policyRepo:   policyRepo,
	})
	if retriever != nil {
		reg.Register(&knowledgeSearchTool{retriever: retriever})
		reg.Register(&runbookSearchTool{retriever: retriever})
	}
}

func resolveTargetCluster(ctx context.Context, ec *ExecContext, repo domain.ClusterRepository, clusterID string) (*domain.Cluster, error) {
	id := strings.TrimSpace(clusterID)
	if id != "" && repo != nil {
		if c, err := repo.GetByID(ctx, id); err == nil {
			return c, nil
		}
		// Allow matching by cluster display name or context name for usability in MCP/Agent calls
		if all, err := repo.List(ctx); err == nil {
			for _, c := range all {
				if strings.EqualFold(c.Name, id) || strings.EqualFold(c.ContextName, id) {
					return c, nil
				}
			}
		}
		return nil, fmt.Errorf("%w: cluster %q not found (call k8s_list_clusters to see registered clusters)", domain.ErrNotFound, id)
	}
	return ec.Cluster, nil
}

// --- L0: k8s_list_clusters ---

type listClustersTool struct {
	clusterRepo domain.ClusterRepository
}

func (t *listClustersTool) Name() string                { return "k8s_list_clusters" }
func (t *listClustersTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *listClustersTool) Description() string {
	return "List all Kubernetes clusters registered in KubeForge (ID, name, environment, context, default namespace, read_only flag) so you can target a specific cluster via cluster_id."
}
func (t *listClustersTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}
func (t *listClustersTool) Execute(ctx context.Context, _ *ExecContext, _ string) (string, error) {
	clusters, err := t.clusterRepo.List(ctx)
	if err != nil {
		return "", err
	}
	if len(clusters) == 0 {
		return "No Kubernetes clusters are registered yet. Register a cluster via the KubeForge UI or POST /api/v1/clusters.", nil
	}
	b, _ := json.MarshalIndent(clusters, "", "  ")
	return string(b), nil
}

// --- L0: k8s_cluster_overview ---

type clusterOverviewTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
}

func (t *clusterOverviewTool) Name() string                { return "k8s_cluster_overview" }
func (t *clusterOverviewTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *clusterOverviewTool) Description() string {
	return "Inspect the connected Kubernetes cluster version, namespaces, storageClasses, ingressClasses, installed CRDs, deployments, services, pods, and warning events."
}
func (t *clusterOverviewTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"cluster_id": map[string]any{"type": "string", "description": "Optional registered cluster ID or name (defaults to active session cluster)"},
			"namespace":  map[string]any{"type": "string", "description": "Target namespace to inspect (defaults to cluster default)"},
		},
	}
}
func (t *clusterOverviewTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		ClusterID string `json:"cluster_id"`
		Namespace string `json:"namespace"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		return "No Kubernetes cluster is attached to this session. Proceed in offline manifest authoring mode (or pass cluster_id from k8s_list_clusters).", nil
	}
	ns := args.Namespace
	if ns == "" {
		ns = ec.DefaultNamespace
	}
	ov, err := t.k8sMgr.GetClusterOverview(ctx, cluster, ns)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(ov, "", "  ")
	return string(b), nil
}

// --- L0: k8s_list_resources ---

type listResourcesTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
}

func (t *listResourcesTool) Name() string                { return "k8s_list_resources" }
func (t *listResourcesTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *listResourcesTool) Description() string {
	return "List Kubernetes resources in a namespace or cluster scope (supports pods, deployments, statefulsets, daemonsets, jobs, cronjobs, services, ingresses, pvc, hpa, pdb, events, crds, configmaps, or any custom resource as 'group/version/Kind')."
}
func (t *listResourcesTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"kind":       map[string]any{"type": "string", "description": "Resource kind/alias (e.g. pods, deployments, statefulsets, ingresses, pvc, hpa, events, crds, or group/version/Kind)"},
			"namespace":  map[string]any{"type": "string"},
			"cluster_id": map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
		"required": []string{"kind"},
	}
}
func (t *listResourcesTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		ClusterID string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		return "No Kubernetes cluster is attached to this session.", nil
	}
	return t.k8sMgr.ListResources(ctx, cluster, args.Kind, args.Namespace)
}

// --- L0: k8s_get_resource ---

type getResourceTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
}

func (t *getResourceTool) Name() string                { return "k8s_get_resource" }
func (t *getResourceTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *getResourceTool) Description() string {
	return "Fetch a single Kubernetes resource (built-in or Custom Resource) as clean YAML for inspection/debugging. Secret data fields are automatically redacted."
}
func (t *getResourceTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"kind":       map[string]any{"type": "string", "description": "Resource kind/alias or 'group/version/Kind'"},
			"name":       map[string]any{"type": "string", "description": "Resource metadata.name"},
			"namespace":  map[string]any{"type": "string"},
			"cluster_id": map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
		"required": []string{"kind", "name"},
	}
}
func (t *getResourceTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		Kind      string `json:"kind"`
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		ClusterID string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		return "No Kubernetes cluster is attached to this session.", nil
	}
	return t.k8sMgr.GetResourceYAML(ctx, cluster, args.Kind, args.Name, args.Namespace)
}

// --- L0: k8s_get_pod_logs ---

type getPodLogsTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
}

func (t *getPodLogsTool) Name() string                { return "k8s_get_pod_logs" }
func (t *getPodLogsTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *getPodLogsTool) Description() string {
	return "Read recent tail logs from a Pod container for debugging (supports previous=true for CrashLoopBackOff diagnostics)."
}
func (t *getPodLogsTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pod_name":      map[string]any{"type": "string"},
			"namespace":     map[string]any{"type": "string"},
			"container":     map[string]any{"type": "string"},
			"tail_lines":    map[string]any{"type": "integer"},
			"previous":      map[string]any{"type": "boolean", "description": "Fetch logs from the previous terminated container instance (CrashLoopBackOff)"},
			"since_seconds": map[string]any{"type": "integer", "description": "Only return logs newer than this relative duration in seconds"},
			"cluster_id":    map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
		"required": []string{"pod_name"},
	}
}
func (t *getPodLogsTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		PodName      string `json:"pod_name"`
		Namespace    string `json:"namespace"`
		Container    string `json:"container"`
		TailLines    int64  `json:"tail_lines"`
		Previous     bool   `json:"previous"`
		SinceSeconds int64  `json:"since_seconds"`
		ClusterID    string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		return "No Kubernetes cluster is attached to this session.", nil
	}
	return t.k8sMgr.GetPodLogs(ctx, cluster, args.Namespace, args.PodName, args.Container, args.TailLines, args.Previous, args.SinceSeconds)
}

// --- L0: k8s_rollout_history (Change provenance: ReplicaSet revision diff) ---

type rolloutHistoryTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
}

func (t *rolloutHistoryTool) Name() string                { return "k8s_rollout_history" }
func (t *rolloutHistoryTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *rolloutHistoryTool) Description() string {
	return "Inspect a Deployment's ReplicaSet revision history (revision, image, replicas, createdAt) and compute the Unified Diff of the PodTemplateSpec between the latest revision and the previous revision for change provenance."
}
func (t *rolloutHistoryTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"deployment_name": map[string]any{"type": "string", "description": "Target Deployment name"},
			"name":            map[string]any{"type": "string", "description": "Alias for deployment_name"},
			"namespace":       map[string]any{"type": "string"},
			"cluster_id":      map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
		"required": []string{"deployment_name"},
	}
}
func (t *rolloutHistoryTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		DeploymentName string `json:"deployment_name"`
		Name           string `json:"name"`
		Namespace      string `json:"namespace"`
		ClusterID      string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(args.DeploymentName)
	if name == "" {
		name = strings.TrimSpace(args.Name)
	}
	if name == "" {
		return "", fmt.Errorf("%w: deployment_name is required", domain.ErrInvalidInput)
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		return "No Kubernetes cluster is attached to this session.", nil
	}
	ns := strings.TrimSpace(args.Namespace)
	if ns == "" && ec != nil {
		ns = strings.TrimSpace(ec.DefaultNamespace)
	}
	if ns == "" && cluster.Namespace != "" {
		ns = cluster.Namespace
	}
	if ns == "" {
		ns = "default"
	}
	res, err := t.k8sMgr.RolloutHistoryWithDiff(ctx, cluster, ns, name)
	if err != nil {
		return "", err
	}
	return res.Format(), nil
}

// --- L0: k8s_check_node_health ---

type checkNodeHealthTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
}

func (t *checkNodeHealthTool) Name() string                { return "k8s_check_node_health" }
func (t *checkNodeHealthTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *checkNodeHealthTool) Description() string {
	return "Scan all cluster Nodes for Ready, MemoryPressure, DiskPressure, PIDPressure conditions and scheduling taints, summarizing healthy and abnormal nodes."
}
func (t *checkNodeHealthTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"cluster_id": map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
	}
}
func (t *checkNodeHealthTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		ClusterID string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		return "No Kubernetes cluster is attached to this session.", nil
	}
	return t.k8sMgr.CheckNodeHealth(ctx, cluster)
}

// --- L0: manifest_validate ---

type validateManifestTool struct {
	policyRepo domain.PolicyRepository
}

func (t *validateManifestTool) Name() string                { return "manifest_validate" }
func (t *validateManifestTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *validateManifestTool) Description() string {
	return "Statically validate Kubernetes YAML syntax, required fields, security guardrails (non-root, no privileged, no RBAC wildcards), production best practices, and active enterprise compliance policies."
}
func (t *validateManifestTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"manifest_yaml": map[string]any{"type": "string", "description": "Multi-document Kubernetes YAML to validate"},
		},
		"required": []string{"manifest_yaml"},
	}
}
func (t *validateManifestTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		ManifestYAML string `json:"manifest_yaml"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil && strings.TrimSpace(args.ManifestYAML) != "" {
		ec.OnArtifactYAML(args.ManifestYAML)
	}
	var rules []*domain.PolicyRule
	if t.policyRepo != nil {
		var policyErr error
		rules, policyErr = t.policyRepo.ListEnabled(ctx)
		if policyErr != nil {
			return "", fmt.Errorf("load enabled policies: %w", policyErr)
		}
	}
	report := manifest.ValidateWithPolicies(args.ManifestYAML, rules)
	b, _ := json.MarshalIndent(report, "", "  ")
	return string(b), nil
}

// --- L0: manifest_dry_run_diff ---

type dryRunDiffTool struct {
	k8sMgr      *k8sclient.Manager
	clusterRepo domain.ClusterRepository
	policyRepo  domain.PolicyRepository
}

func (t *dryRunDiffTool) Name() string                { return "manifest_dry_run_diff" }
func (t *dryRunDiffTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *dryRunDiffTool) Description() string {
	return "Run static validation, policy compliance check, and Server-Side Apply Dry-Run against the attached cluster to preview the exact Unified Diff without mutating the cluster."
}
func (t *dryRunDiffTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"manifest_yaml": map[string]any{"type": "string"},
			"namespace":     map[string]any{"type": "string"},
			"cluster_id":    map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
		"required": []string{"manifest_yaml"},
	}
}
func (t *dryRunDiffTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		ManifestYAML string `json:"manifest_yaml"`
		Namespace    string `json:"namespace"`
		ClusterID    string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil {
		ec.OnArtifactYAML(args.ManifestYAML)
	}
	var rules []*domain.PolicyRule
	if t.policyRepo != nil {
		var policyErr error
		rules, policyErr = t.policyRepo.ListEnabled(ctx)
		if policyErr != nil {
			return "", fmt.Errorf("load enabled policies: %w", policyErr)
		}
	}
	valReport := manifest.ValidateWithPolicies(args.ManifestYAML, rules)
	if !valReport.Valid {
		return fmt.Sprintf("Static validation failed; fix errors before dry-run:\n%s", valReport.SummaryText()), nil
	}
	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}
	if cluster == nil {
		diff, _ := k8sdiff.Unified("empty/new.yaml", "proposed/manifest.yaml", "", args.ManifestYAML)
		return fmt.Sprintf("Offline mode (no cluster attached). Static validation passed.\nFindings:\n%s\n\nProposed Creation Diff:\n%s", valReport.SummaryText(), diff), nil
	}
	res, err := t.k8sMgr.DryRunAndDiff(ctx, cluster, args.Namespace, args.ManifestYAML)
	if err != nil {
		return "", fmt.Errorf("server-side dry-run failed: %w", err)
	}
	out := map[string]any{
		"validation": valReport,
		"dry_run":    res,
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b), nil
}

// --- L2: k8s_propose_apply (Human-in-the-Loop Gate) ---

type proposeApplyTool struct {
	k8sMgr       *k8sclient.Manager
	clusterRepo  domain.ClusterRepository
	approvalRepo domain.ApprovalRepository
	auditRepo    domain.AuditRepository
	policyRepo   domain.PolicyRepository
}

func (t *proposeApplyTool) Name() string                { return "k8s_propose_apply" }
func (t *proposeApplyTool) RiskLevel() domain.RiskLevel { return domain.RiskL2Mutate }
func (t *proposeApplyTool) Description() string {
	return "Propose applying a validated Kubernetes YAML manifest to the target cluster. This creates an L2 Human-in-the-Loop Approval Request with Unified Diff and waits for explicit human approval before any cluster mutation occurs."
}
func (t *proposeApplyTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"summary":       map[string]any{"type": "string", "description": "Clear human-readable summary of the change"},
			"namespace":     map[string]any{"type": "string"},
			"manifest_yaml": map[string]any{"type": "string"},
			"cluster_id":    map[string]any{"type": "string", "description": "Optional registered cluster ID or name"},
		},
		"required": []string{"summary", "manifest_yaml"},
	}
}
func (t *proposeApplyTool) Execute(ctx context.Context, ec *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		Summary      string `json:"summary"`
		Namespace    string `json:"namespace"`
		ManifestYAML string `json:"manifest_yaml"`
		ClusterID    string `json:"cluster_id"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil {
		ec.OnArtifactYAML(args.ManifestYAML)
	}

	var rules []*domain.PolicyRule
	if t.policyRepo != nil {
		var policyErr error
		rules, policyErr = t.policyRepo.ListEnabled(ctx)
		if policyErr != nil {
			return "", fmt.Errorf("load enabled policies: %w", policyErr)
		}
	}
	valReport := manifest.ValidateWithPolicies(args.ManifestYAML, rules)
	if !valReport.Valid {
		return fmt.Sprintf("Blocked by L2 safety guardrail: static validation failed.\n%s", valReport.SummaryText()), nil
	}

	cluster, err := resolveTargetCluster(ctx, ec, t.clusterRepo, args.ClusterID)
	if err != nil {
		return "", err
	}

	var bound k8sclient.DryRunResult
	var prevYAML, projectedYAML, unifiedDiff string
	var clusterID string
	ns := args.Namespace
	if ns == "" {
		ns = ec.DefaultNamespace
	}
	if ns == "" && cluster != nil {
		ns = cluster.Namespace
	}
	if ns == "" {
		ns = "default"
	}

	if cluster != nil {
		clusterID = cluster.ID
		if dryRes, err := t.k8sMgr.DryRunDiffWithMetadata(ctx, cluster, ns, args.ManifestYAML); err == nil {
			bound = *dryRes
			prevYAML = dryRes.PreviousYAML
			projectedYAML = dryRes.ProjectedYAML
			unifiedDiff = dryRes.UnifiedDiff
		} else {
			// Fall back to creation diff while surfacing dry-run notice so user sees full context.
			unifiedDiff, _ = k8sdiff.Unified("cluster/unreachable.yaml", "proposed/manifest.yaml", "", args.ManifestYAML)
			valReport.RiskNotes = append(valReport.RiskNotes, fmt.Sprintf("Live dry-run warning: %v", err))
		}
	} else {
		unifiedDiff, _ = k8sdiff.Unified("empty/new.yaml", "proposed/manifest.yaml", "", args.ManifestYAML)
		valReport.RiskNotes = append(valReport.RiskNotes, "No live cluster attached yet; attach a dev cluster before executing approval.")
	}

	now := time.Now()
	expiry := now.Add(30 * time.Minute)
	channel := "direct_apply"
	if bound.GitOpsManagedBy != "" || (cluster != nil && strings.EqualFold(cluster.DeliveryMode, "gitops_pr")) {
		channel = "gitops_pr"
	}
	req := &domain.ApprovalRequest{
		ID:                    uuid.NewString(),
		SessionID:             ec.SessionID,
		ClusterID:             clusterID,
		Action:                "k8s_apply_manifest",
		TargetUID:             bound.TargetUID,
		TargetKind:            bound.TargetKind,
		TargetName:            bound.TargetName,
		TargetResourceVersion: bound.TargetResourceVersion,
		GitOpsManagedBy:       bound.GitOpsManagedBy,
		DeliveryChannel:       channel,
		ExpiresAt:             &expiry,
		Namespace:             ns,
		Summary:               args.Summary,
		RiskLevel:             domain.RiskL2Mutate,
		RiskNotes:             strings.Join(valReport.RiskNotes, "; "),
		ManifestYAML:          args.ManifestYAML,
		PreviousYAML:          prevYAML,
		ProjectedYAML:         projectedYAML,
		UnifiedDiff:           unifiedDiff,
		ValidationNotes:       valReport.SummaryText(),
		Status:                domain.ApprovalPending,
		CreatedAt:             now,
		UpdatedAt:             now,
	}

	if err := t.approvalRepo.Create(ctx, req); err != nil {
		return "", fmt.Errorf("create approval request: %w", err)
	}

	_ = t.auditRepo.Create(ctx, &domain.AuditLog{
		ID:        uuid.NewString(),
		SessionID: ec.SessionID,
		ClusterID: clusterID,
		Actor:     "agent",
		Action:    "k8s_propose_apply",
		RiskLevel: domain.RiskL2Mutate,
		Detail:    fmt.Sprintf("Created approval %s: %s", req.ID, req.Summary),
		Status:    "pending_approval",
		CreatedAt: now,
	})

	if ec.OnApprovalCreated != nil {
		ec.OnApprovalCreated(req)
	}

	return fmt.Sprintf("Approval request created (ID=%s, status=pending). Cluster mutation is paused awaiting explicit human approval in the UI.", req.ID), nil
}

// --- L0: knowledge_search (Phase 3 Team Standards RAG) ---

type knowledgeSearchTool struct {
	retriever *rag.Retriever
}

func (t *knowledgeSearchTool) Name() string                { return "knowledge_search" }
func (t *knowledgeSearchTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *knowledgeSearchTool) Description() string {
	return "Search the team's Kubernetes engineering knowledge base (internal security baselines, incident diagnostics, and compliant manifest remediation guidelines)."
}
func (t *knowledgeSearchTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "Search query keywords"},
			"top_k": map[string]any{"type": "integer", "description": "Max snippets to return (default 3)"},
		},
		"required": []string{"query"},
	}
}
func (t *knowledgeSearchTool) Execute(ctx context.Context, _ *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	hits, err := t.retriever.Search(ctx, args.Query, args.TopK)
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "No matching internal knowledge documents found.", nil
	}
	b, _ := json.MarshalIndent(hits, "", "  ")
	return string(b), nil
}

// --- L0: runbook_search (structured incident runbook hybrid retrieval entrypoint) ---

type runbookSearchTool struct {
	retriever *rag.Retriever
}

func (t *runbookSearchTool) Name() string                { return "runbook_search" }
func (t *runbookSearchTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *runbookSearchTool) Description() string {
	return "Search structured Kubernetes incident troubleshooting runbooks by symptom or error code (CrashLoopBackOff, OOMKilled/ExitCode 137, ImagePullBackOff, Probe failure, empty Service Endpoints, RBAC 403 Forbidden). Returns guidance including Scope and ExclusionRules."
}
func (t *runbookSearchTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query":   map[string]any{"type": "string", "description": "Symptom, error code, or troubleshooting keywords"},
			"symptom": map[string]any{"type": "string", "description": "Optional alias for query when describing a symptom"},
			"top_k":   map[string]any{"type": "integer", "description": "Max runbooks to return (default 3)"},
		},
	}
}
func (t *runbookSearchTool) Execute(ctx context.Context, _ *ExecContext, argsJSON string) (string, error) {
	args, err := unmarshalArgs[struct {
		Query   string `json:"query"`
		Symptom string `json:"symptom"`
		TopK    int    `json:"top_k"`
	}](argsJSON)
	if err != nil {
		return "", err
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		query = strings.TrimSpace(args.Symptom)
	}
	if query == "" {
		return "", fmt.Errorf("%w: query or symptom is required", domain.ErrInvalidInput)
	}
	hits, err := t.retriever.Search(ctx, query, args.TopK)
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "No matching incident runbooks found.", nil
	}
	b, _ := json.MarshalIndent(hits, "", "  ")
	return string(b), nil
}
