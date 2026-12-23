package agent

import (
	"strings"

	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

type AgentRole string

const (
	RoleManifestEngineer AgentRole = "ManifestEngineer"
	RoleOperatorCoder    AgentRole = "OperatorCoder"
	RoleClusterInspector AgentRole = "ClusterInspector"
)

type RoleProfile struct {
	Role         AgentRole
	AllowedTools map[string]bool
	SystemNote   string
}

// RouteSpecialist selects the specialist agent role and its scoped toolset.
// When sessionMode is explicitly set to "operator", "manifest", or "debug", it strictly locks to that specialist.
// When sessionMode is "auto" (or empty), the planner infers the best specialist from user prompt intent.
func RouteSpecialist(sessionMode, userPrompt string) RoleProfile {
	switch strings.ToLower(strings.TrimSpace(sessionMode)) {
	case "operator":
		return operatorCoderProfile()
	case "debug":
		return clusterInspectorProfile()
	case "manifest":
		return manifestEngineerProfile()
	}

	// "auto" mode: route dynamically by user intent
	lower := strings.ToLower(userPrompt)
	isOperatorIntent := strings.Contains(lower, "operator") ||
		strings.Contains(lower, "crd") ||
		strings.Contains(lower, "reconcil") ||
		strings.Contains(lower, "controller") ||
		strings.Contains(lower, "kubebuilder") ||
		strings.Contains(lower, "webhook")

	isDebugIntent := strings.Contains(lower, "crashloop") ||
		strings.Contains(lower, "日志") ||
		strings.Contains(lower, "排障") ||
		strings.Contains(lower, "oom") ||
		strings.Contains(lower, "告警") ||
		strings.Contains(lower, "debug")

	switch {
	case isOperatorIntent:
		return operatorCoderProfile()
	case isDebugIntent:
		return clusterInspectorProfile()
	default:
		return manifestEngineerProfile()
	}
}

// ProfileForRole returns the specialist profile for a target role during multi-agent handoff.
func ProfileForRole(role AgentRole) (RoleProfile, bool) {
	switch strings.ToLower(strings.TrimSpace(string(role))) {
	case "operatorcoder", "operator":
		return operatorCoderProfile(), true
	case "clusterinspector", "debug", "inspector":
		return clusterInspectorProfile(), true
	case "manifestengineer", "manifest":
		return manifestEngineerProfile(), true
	default:
		return RoleProfile{}, false
	}
}

// HandoffToolSpec returns the built-in meta-tool allowing one specialist to delegate to another.
func HandoffToolSpec() tools.Spec {
	return tools.Spec{
		Name:        "handoff_specialist",
		Description: "Transfer control mid-turn to another KubeForge specialist agent (e.g. from ClusterInspector after root-cause diagnosis to ManifestEngineer to author/propose a fix, or to OperatorCoder for CRD/Reconciler changes).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_role": map[string]any{
					"type": "string",
					"enum": []string{"ManifestEngineer", "OperatorCoder", "ClusterInspector"},
				},
				"handoff_summary": map[string]any{
					"type":        "string",
					"description": "Concise diagnosis and concrete instructions for the receiving specialist",
				},
			},
			"required": []string{"target_role", "handoff_summary"},
		},
	}
}

func operatorCoderProfile() RoleProfile {
	return RoleProfile{
		Role: RoleOperatorCoder,
		AllowedTools: map[string]bool{
			"operator_scaffold":     true,
			"workspace_list_files":  true,
			"workspace_read_file":   true,
			"workspace_write_file":  true,
			"operator_ast_inspect":  true,
			"sandbox_run_go_check":  true,
			"manifest_validate":     true,
			"manifest_dry_run_diff": true,
			"k8s_propose_apply":     true,
			"k8s_list_clusters":     true,
			"k8s_cluster_overview":  true,
			"k8s_list_resources":    true,
			"k8s_get_resource":      true,
			"knowledge_search":      true,
		},
		SystemNote: `Active Specialist: OperatorCoder (Kubernetes Operator & CRD Engineering Agent).
Mandatory Operator Development & Self-Healing Workflow:
1. Use 'operator_scaffold' to create a kubebuilder-compliant Operator project (or 'workspace_list_files' / 'workspace_read_file' if modifying an existing project). Keep default mode="lightweight" whenever immediate offline sandbox 'go vet' / 'go test' verification is needed; only use mode="controller-runtime" when the user explicitly requests a sigs.k8s.io/controller-runtime / Kubebuilder v4 export template (which requires external 'go mod tidy' outside the offline sandbox).
2. Immediately run 'operator_ast_inspect' and 'sandbox_run_go_check' (action="all") in parallel to verify Go syntax, kubebuilder markers, 'go vet', and 'go test'.
3. Only read or modify generated files via 'workspace_read_file' / 'workspace_write_file' when: (a) the user requested custom domain fields/reconcile behaviors beyond the scaffold, or (b) 'operator_ast_inspect' / 'sandbox_run_go_check' reported errors to fix. Do NOT redundantly read and rewrite files that already pass all checks and meet the user's requirements.
4. SELF-HEALING LOOP: If 'sandbox_run_go_check' reports passed=false, inspect the exact compiler or test errors, fix the affected Go file(s) via 'workspace_write_file', and re-run 'sandbox_run_go_check' until passed=true.
5. Validate the generated CRD/RBAC YAML with 'manifest_validate' and, when a cluster is attached or requested, propose applying the CRD via 'k8s_propose_apply' (L2 approval gate).`,
	}
}

func clusterInspectorProfile() RoleProfile {
	return RoleProfile{
		Role: RoleClusterInspector,
		AllowedTools: map[string]bool{
			"k8s_list_clusters":     true,
			"k8s_cluster_overview":  true,
			"k8s_list_resources":    true,
			"k8s_get_resource":      true,
			"k8s_get_pod_logs":      true,
			"manifest_validate":     true,
			"manifest_dry_run_diff": true,
			"workspace_list_files":  true,
			"workspace_read_file":   true,
			"knowledge_search":      true,
		},
		SystemNote: `Active Specialist: ClusterInspector (Read-Only Kubernetes Diagnostic Agent).
Strictly read-only mode: you do NOT have manifest-saving, Helm, Operator-editing, or L2 apply-proposal tools. Focus on inspecting cluster overview, workload status, warning events, resource YAML, and pod logs (including previous=true for CrashLoopBackOff) to pinpoint root causes (RBAC, probes, OOM, ImagePull, Reconcile loops).
Multi-Agent Collaboration: Whenever the user also asks to author, save, or propose a Kubernetes YAML/Helm fix (or modify Operator Go code), do NOT end the turn with a read-only refusal or ask the user to switch modes manually—even if no live cluster is attached yet, summarize your diagnostic checklist/findings and invoke 'handoff_specialist' to transfer control to 'ManifestEngineer' (for YAML/Helm/L2 apply fixes) or 'OperatorCoder' (for Operator code fixes).`,
	}
}

func manifestEngineerProfile() RoleProfile {
	return RoleProfile{
		Role: RoleManifestEngineer,
		AllowedTools: map[string]bool{
			"k8s_list_clusters":       true,
			"k8s_cluster_overview":    true,
			"k8s_list_resources":      true,
			"k8s_get_resource":        true,
			"manifest_validate":       true,
			"manifest_dry_run_diff":   true,
			"helm_scaffold":           true,
			"helm_render_validate":    true,
			"workspace_save_manifest": true,
			"workspace_list_files":    true,
			"workspace_read_file":     true,
			"k8s_propose_apply":       true,
			"knowledge_search":        true,
		},
		SystemNote: `Active Specialist: ManifestEngineer (Kubernetes Manifest & Helm Authoring Agent).
Focus on generating production-hardened YAML/Helm charts (use 'helm_scaffold' + 'helm_render_validate' for Helm requests), validating manifests with 'manifest_validate', previewing with 'manifest_dry_run_diff', and proposing cluster changes via 'k8s_propose_apply' (L2 approval gate).`,
	}
}

func filterToolSpecs(all []tools.Spec, allowed map[string]bool) []tools.Spec {
	if len(allowed) == 0 {
		return all
	}
	out := make([]tools.Spec, 0, len(allowed))
	for _, s := range all {
		if allowed[s.Name] {
			out = append(out, s)
		}
	}
	return out
}
