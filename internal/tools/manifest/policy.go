package manifest

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

// SeedDefaultPolicies initializes sample enterprise K8s compliance rules when the policy table is empty.
func SeedDefaultPolicies(ctx context.Context, repo domain.PolicyRepository) error {
	if repo == nil {
		return nil
	}
	existing, err := repo.List(ctx)
	if err != nil || len(existing) > 0 {
		return err
	}
	now := time.Now()
	defaults := []*domain.PolicyRule{
		{
			ID:          uuid.NewString(),
			Name:        "forbid-nodeport-service",
			RuleType:    "forbid_service_type",
			Severity:    "WARNING",
			ConfigValue: "NodePort",
			Description: "禁止直接使用 NodePort 暴露服务，请改用 ClusterIP + Ingress / Gateway API",
			Enabled:     true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		{
			ID:          uuid.NewString(),
			Name:        "require-standard-app-label",
			RuleType:    "require_label",
			Severity:    "WARNING",
			ConfigValue: "app.kubernetes.io/name",
			Description: "要求所有核心工作负载声明标准标签 app.kubernetes.io/name 以便可观测性聚合",
			Enabled:     true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		{
			ID:          uuid.NewString(),
			Name:        "allowed-enterprise-registries",
			RuleType:    "allowed_registry",
			Severity:    "ERROR",
			ConfigValue: "ghcr.io/,registry.internal/",
			Description: "强制镜像必须来自企业受信任私有镜像仓库前缀（默认关闭，开启后阻断外部未授权镜像）",
			Enabled:     false,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
	}
	for _, r := range defaults {
		if err := repo.Create(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// ValidateWithPolicies runs built-in static K8s guardrails plus all enabled custom team policy rules.
func ValidateWithPolicies(rawYAML string, rules []*domain.PolicyRule) *ValidationReport {
	report := Validate(rawYAML)
	if len(rules) == 0 || strings.TrimSpace(rawYAML) == "" {
		return report
	}

	docs, err := SplitYAMLDocuments(rawYAML)
	if err != nil {
		return report
	}

	var parsedDocs []map[string]any
	type pdbEntry struct {
		namespace   string
		matchLabels map[string]string
	}
	var pdbs []pdbEntry

	for _, doc := range docs {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			continue
		}
		parsedDocs = append(parsedDocs, obj)
		if kind, _ := obj["kind"].(string); kind == "PodDisruptionBudget" {
			meta, _ := obj["metadata"].(map[string]any)
			ns, _ := meta["namespace"].(string)
			spec, _ := obj["spec"].(map[string]any)
			sel, _ := spec["selector"].(map[string]any)
			ml := toStringMap(sel["matchLabels"])
			if len(ml) > 0 {
				pdbs = append(pdbs, pdbEntry{namespace: ns, matchLabels: ml})
			}
		}
	}

	for _, obj := range parsedDocs {
		kind, _ := obj["kind"].(string)
		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		ns, _ := meta["namespace"].(string)
		resLabel := fmt.Sprintf("%s/%s", kind, name)

		for _, rule := range rules {
			if !rule.Enabled {
				continue
			}
			sev := SeverityWarning
			if strings.EqualFold(rule.Severity, "ERROR") {
				sev = SeverityError
			}

			switch rule.RuleType {
			case "require_label":
				if isWorkloadOrService(kind) {
					labels, _ := meta["labels"].(map[string]any)
					key := strings.TrimSpace(rule.ConfigValue)
					if key != "" && (labels == nil || labels[key] == nil || strings.TrimSpace(fmt.Sprint(labels[key])) == "") {
						addPolicyFinding(report, sev, rule.Name, resLabel, fmt.Sprintf("Policy violation: missing required metadata.labels[%q]", key))
					}
				}

			case "forbid_service_type":
				if kind == "Service" {
					spec, _ := obj["spec"].(map[string]any)
					svcType, _ := spec["type"].(string)
					if strings.EqualFold(svcType, strings.TrimSpace(rule.ConfigValue)) {
						addPolicyFinding(report, sev, rule.Name, resLabel, fmt.Sprintf("Policy violation: Service type %q is forbidden", svcType))
					}
				}

			case "min_replicas":
				if kind == "Deployment" || kind == "StatefulSet" {
					minReq, err := strconv.Atoi(strings.TrimSpace(rule.ConfigValue))
					if err == nil && minReq > 0 {
						spec, _ := obj["spec"].(map[string]any)
						replicas := extractInt(spec["replicas"], 1)
						if replicas < minReq {
							addPolicyFinding(report, sev, rule.Name, resLabel, fmt.Sprintf("Policy violation: spec.replicas=%d is below minimum required %d", replicas, minReq))
						}
					}
				}

			case "allowed_registry":
				prefixes := splitCSV(rule.ConfigValue)
				if len(prefixes) > 0 {
					for _, img := range extractContainerImages(kind, obj) {
						if !matchesAnyPrefix(img, prefixes) && !matchesAnyPrefix(normalizeImageRef(img), prefixes) {
							addPolicyFinding(report, sev, rule.Name, resLabel, fmt.Sprintf("Policy violation: image %q does not match allowed registry prefixes (%s)", img, rule.ConfigValue))
						}
					}
				}

			case "require_pdb":
				if kind == "Deployment" || kind == "StatefulSet" {
					minReplicas := 2
					if parsed, err := strconv.Atoi(strings.TrimSpace(rule.ConfigValue)); err == nil && parsed > 0 {
						minReplicas = parsed
					}
					spec, _ := obj["spec"].(map[string]any)
					replicas := extractInt(spec["replicas"], 1)
					if replicas >= minReplicas {
						podLabels := extractWorkloadPodLabels(obj)
						matched := false
						for _, p := range pdbs {
							if p.namespace == ns && labelsMatchSelector(podLabels, p.matchLabels) {
								matched = true
								break
							}
						}
						if !matched {
							addPolicyFinding(report, sev, rule.Name, resLabel, fmt.Sprintf("Policy violation: %s (replicas=%d >= %d) requires a matching PodDisruptionBudget", resLabel, replicas, minReplicas))
						}
					}
				}
			}
		}
	}

	return report
}

func addPolicyFinding(report *ValidationReport, sev FindingSeverity, ruleName, resLabel, msg string) {
	if sev == SeverityError {
		report.Valid = false
		report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("[policy:%s] %s", ruleName, msg))
	}
	report.Findings = append(report.Findings, Finding{
		Severity: sev,
		Rule:     "policy/" + ruleName,
		Resource: resLabel,
		Message:  msg,
	})
}

func isWorkloadOrService(kind string) bool {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Service", "CronJob", "Job":
		return true
	default:
		return false
	}
}

func extractInt(v any, fallback int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return fallback
	}
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func matchesAnyPrefix(img string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(img, p) {
			return true
		}
	}
	return false
}

func extractContainerImages(kind string, obj map[string]any) []string {
	var podSpec map[string]any
	switch kind {
	case "Pod":
		podSpec, _ = obj["spec"].(map[string]any)
	case "CronJob":
		spec, _ := obj["spec"].(map[string]any)
		jobTpl, _ := spec["jobTemplate"].(map[string]any)
		jobSpec, _ := jobTpl["spec"].(map[string]any)
		tpl, _ := jobSpec["template"].(map[string]any)
		podSpec, _ = tpl["spec"].(map[string]any)
	default:
		spec, _ := obj["spec"].(map[string]any)
		tpl, _ := spec["template"].(map[string]any)
		podSpec, _ = tpl["spec"].(map[string]any)
	}
	if podSpec == nil {
		return nil
	}
	var imgs []string
	for _, listKey := range []string{"containers", "initContainers", "ephemeralContainers"} {
		items, _ := podSpec[listKey].([]any)
		for _, raw := range items {
			if c, ok := raw.(map[string]any); ok {
				if img, _ := c["image"].(string); img != "" {
					imgs = append(imgs, img)
				}
			}
		}
	}
	return imgs
}

func normalizeImageRef(img string) string {
	img = strings.TrimSpace(img)
	if img == "" {
		return ""
	}
	firstSlash := strings.Index(img, "/")
	if firstSlash == -1 {
		return "docker.io/library/" + img
	}
	firstSeg := img[:firstSlash]
	if strings.ContainsAny(firstSeg, ".:") || firstSeg == "localhost" {
		return img
	}
	return "docker.io/" + img
}

func toStringMap(v any) map[string]string {
	raw, ok := v.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, val := range raw {
		out[k] = fmt.Sprint(val)
	}
	return out
}

func extractWorkloadPodLabels(obj map[string]any) map[string]string {
	spec, _ := obj["spec"].(map[string]any)
	tpl, _ := spec["template"].(map[string]any)
	tplMeta, _ := tpl["metadata"].(map[string]any)
	if labels := toStringMap(tplMeta["labels"]); len(labels) > 0 {
		return labels
	}
	meta, _ := obj["metadata"].(map[string]any)
	return toStringMap(meta["labels"])
}

func labelsMatchSelector(labels, selector map[string]string) bool {
	if len(selector) == 0 || len(labels) == 0 {
		return false
	}
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}
