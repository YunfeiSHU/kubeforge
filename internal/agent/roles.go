package agent

import (
	"strings"

	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

type AgentRole string

const (
	RoleManifestEngineer AgentRole = "ManifestEngineer"
	RoleClusterInspector AgentRole = "ClusterInspector"
)

type RoleProfile struct {
	Role         AgentRole
	AllowedTools map[string]bool
	SystemNote   string
}

// RouteSpecialist selects the specialist agent role and its scoped toolset.
// When sessionMode is explicitly set to "manifest" or "debug", it strictly locks to that specialist.
// When sessionMode is "auto" (or empty), the planner infers the best specialist from user prompt intent.
func RouteSpecialist(sessionMode, userPrompt string) RoleProfile {
	switch strings.ToLower(strings.TrimSpace(sessionMode)) {
	case "debug":
		return clusterInspectorProfile()
	case "manifest":
		return manifestEngineerProfile()
	}

	// "auto" mode: route dynamically by user intent
	lower := strings.ToLower(userPrompt)
	isDebugIntent := strings.Contains(lower, "crashloop") ||
		strings.Contains(lower, "日志") ||
		strings.Contains(lower, "排障") ||
		strings.Contains(lower, "诊断") ||
		strings.Contains(lower, "oom") ||
		strings.Contains(lower, "告警") ||
		strings.Contains(lower, "incident") ||
		strings.Contains(lower, "imagepull") ||
		strings.Contains(lower, "diagnose") ||
		strings.Contains(lower, "debug")

	switch {
	case isDebugIntent:
		return clusterInspectorProfile()
	default:
		return manifestEngineerProfile()
	}
}

// ProfileForRole returns the specialist profile for a target role during multi-agent handoff.
func ProfileForRole(role AgentRole) (RoleProfile, bool) {
	switch strings.ToLower(strings.TrimSpace(string(role))) {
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
		Description: "Transfer control mid-turn to another KubeForge specialist agent (e.g. from ClusterInspector after root-cause diagnosis to ManifestEngineer to author and propose a compliant remediation manifest).",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"target_role": map[string]any{
					"type": "string",
					"enum": []string{"ManifestEngineer", "ClusterInspector"},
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

func clusterInspectorProfile() RoleProfile {
	return RoleProfile{
		Role: RoleClusterInspector,
		AllowedTools: map[string]bool{
			"k8s_list_clusters":     true,
			"k8s_cluster_overview":  true,
			"k8s_list_resources":    true,
			"k8s_get_resource":      true,
			"k8s_get_pod_logs":      true,
			"k8s_rollout_history":   true,
			"k8s_check_node_health": true,
			"manifest_validate":     true,
			"manifest_dry_run_diff": true,
			"knowledge_search":      true,
			"runbook_search":        true,
		},
		SystemNote: `Active Specialist: ClusterInspector (Read-Only Kubernetes Diagnostic Agent).
Strictly read-only mode: you do NOT have L2 apply-proposal tools. Focus on inspecting cluster overview, workload status, warning events, resource YAML, and pod logs (including previous=true for CrashLoopBackOff) to pinpoint root causes (RBAC, probes, OOM, ImagePull, service selector mismatch, rollout regressions).
Multi-Agent Collaboration: Whenever the user also asks to author or propose a compliant Kubernetes manifest fix, do NOT end the turn with a read-only refusal or ask the user to switch modes manually—even if no live cluster is attached yet, summarize your diagnostic checklist/findings and invoke 'handoff_specialist' to transfer control to 'ManifestEngineer' for manifest remediation and L2 approval.`,
	}
}

func manifestEngineerProfile() RoleProfile {
	return RoleProfile{
		Role: RoleManifestEngineer,
		AllowedTools: map[string]bool{
			"k8s_list_clusters":     true,
			"k8s_cluster_overview":  true,
			"k8s_list_resources":    true,
			"k8s_get_resource":      true,
			"k8s_get_pod_logs":      true,
			"k8s_rollout_history":   true,
			"k8s_check_node_health": true,
			"manifest_validate":     true,
			"manifest_dry_run_diff": true,
			"k8s_propose_apply":     true,
			"knowledge_search":      true,
			"runbook_search":        true,
		},
		SystemNote: `Active Specialist: ManifestEngineer (Kubernetes Manifest Diagnostics & Compliant Remediation Agent).
Focus on turning incident evidence into minimal, production-hardened YAML fixes: validate with 'manifest_validate', preview with 'manifest_dry_run_diff', and propose cluster changes via 'k8s_propose_apply' (L2 approval gate).`,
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
