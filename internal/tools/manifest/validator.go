package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

type FindingSeverity string

const (
	SeverityError   FindingSeverity = "ERROR"
	SeverityWarning FindingSeverity = "WARNING"
)

type Finding struct {
	Severity FindingSeverity `json:"severity"`
	Rule     string          `json:"rule"`
	Resource string          `json:"resource"`
	Message  string          `json:"message"`
}

type ResourceSummary struct {
	APIVersion string `json:"api_version"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace,omitempty"`
}

type ValidationReport struct {
	Valid     bool              `json:"valid"`
	Resources []ResourceSummary `json:"resources"`
	Findings  []Finding         `json:"findings"`
	RiskNotes []string          `json:"risk_notes"`
}

func (r *ValidationReport) SummaryText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Valid: %v | Resources: %d | Findings: %d\n", r.Valid, len(r.Resources), len(r.Findings))
	for _, res := range r.Resources {
		ns := res.Namespace
		if ns == "" {
			ns = "(default/cluster)"
		}
		fmt.Fprintf(&b, "- %s/%s (%s) in %s\n", res.Kind, res.Name, res.APIVersion, ns)
	}
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "[%s] %s (%s): %s\n", f.Severity, f.Rule, f.Resource, f.Message)
	}
	return strings.TrimSpace(b.String())
}

// SplitYAMLDocuments splits a multi-document Kubernetes YAML string into trimmed non-empty docs.
func SplitYAMLDocuments(raw string) ([]string, error) {
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var docs []string
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("yaml syntax error: %w", err)
		}
		if node.Kind == 0 || (node.Kind == yaml.DocumentNode && len(node.Content) == 0) {
			continue
		}
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(&node); err != nil {
			return nil, err
		}
		_ = enc.Close()
		trimmed := strings.TrimSpace(buf.String())
		if trimmed != "" && trimmed != "null" && trimmed != "{}" {
			docs = append(docs, trimmed)
		}
	}
	return docs, nil
}

// Validate performs static Kubernetes schema basics, security guardrails, and production best-practice linting.
func Validate(rawYAML string) *ValidationReport {
	report := &ValidationReport{
		Valid:     true,
		Resources: []ResourceSummary{},
		Findings:  []Finding{},
		RiskNotes: []string{},
	}

	if strings.TrimSpace(rawYAML) == "" {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "empty-manifest",
			Resource: "document",
			Message:  "Manifest YAML is empty",
		})
		return report
	}

	docs, err := SplitYAMLDocuments(rawYAML)
	if err != nil {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "yaml-syntax",
			Resource: "document",
			Message:  err.Error(),
		})
		return report
	}
	if len(docs) == 0 {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "no-resources",
			Resource: "document",
			Message:  "No Kubernetes resource objects found in YAML",
		})
		return report
	}

	for idx, doc := range docs {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			report.Valid = false
			report.Findings = append(report.Findings, Finding{
				Severity: SeverityError,
				Rule:     "yaml-decode",
				Resource: fmt.Sprintf("doc#%d", idx+1),
				Message:  err.Error(),
			})
			continue
		}

		apiVersion, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		ns, _ := meta["namespace"].(string)
		resLabel := fmt.Sprintf("%s/%s", kind, name)
		if kind == "" || name == "" {
			resLabel = fmt.Sprintf("doc#%d", idx+1)
		}

		if apiVersion == "" {
			report.Valid = false
			report.Findings = append(report.Findings, Finding{
				Severity: SeverityError,
				Rule:     "missing-apiversion",
				Resource: resLabel,
				Message:  "Missing required field 'apiVersion'",
			})
		}
		if kind == "" {
			report.Valid = false
			report.Findings = append(report.Findings, Finding{
				Severity: SeverityError,
				Rule:     "missing-kind",
				Resource: resLabel,
				Message:  "Missing required field 'kind'",
			})
		}
		if name == "" {
			report.Valid = false
			report.Findings = append(report.Findings, Finding{
				Severity: SeverityError,
				Rule:     "missing-metadata-name",
				Resource: resLabel,
				Message:  "Missing required field 'metadata.name'",
			})
		}

		report.Resources = append(report.Resources, ResourceSummary{
			APIVersion: apiVersion,
			Kind:       kind,
			Name:       name,
			Namespace:  ns,
		})

		switch kind {
		case "Deployment", "StatefulSet", "DaemonSet":
			lintWorkload(obj, resLabel, false, report)
		case "Job":
			lintWorkload(obj, resLabel, true, report)
		case "CronJob":
			lintCronJob(obj, resLabel, report)
		case "Pod":
			if spec, ok := obj["spec"].(map[string]any); ok {
				lintPodSpec(spec, resLabel, false, report)
			}
		case "ClusterRole", "Role":
			lintRBAC(obj, kind, resLabel, report)
		case "ClusterRoleBinding":
			report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("%s grants cluster-wide RBAC permissions", resLabel))
		}
	}

	return report
}

func lintWorkload(obj map[string]any, resLabel string, isBatchJob bool, report *ValidationReport) {
	spec, _ := obj["spec"].(map[string]any)
	if spec == nil {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "missing-spec",
			Resource: resLabel,
			Message:  "Workload is missing 'spec'",
		})
		return
	}
	tpl, _ := spec["template"].(map[string]any)
	podSpec, _ := tpl["spec"].(map[string]any)
	if podSpec == nil {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "missing-pod-template",
			Resource: resLabel,
			Message:  "Workload is missing 'spec.template.spec'",
		})
		return
	}
	lintPodSpec(podSpec, resLabel, isBatchJob, report)
}

func lintCronJob(obj map[string]any, resLabel string, report *ValidationReport) {
	spec, _ := obj["spec"].(map[string]any)
	if spec == nil {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "missing-spec",
			Resource: resLabel,
			Message:  "CronJob is missing 'spec'",
		})
		return
	}
	jobTpl, _ := spec["jobTemplate"].(map[string]any)
	jobSpec, _ := jobTpl["spec"].(map[string]any)
	podTpl, _ := jobSpec["template"].(map[string]any)
	podSpec, _ := podTpl["spec"].(map[string]any)
	if podSpec == nil {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "missing-pod-template",
			Resource: resLabel,
			Message:  "CronJob is missing 'spec.jobTemplate.spec.template.spec'",
		})
		return
	}
	lintPodSpec(podSpec, resLabel, true, report)
}

func lintPodSpec(podSpec map[string]any, resLabel string, isBatchJob bool, report *ValidationReport) {
	if hostNet, _ := podSpec["hostNetwork"].(bool); hostNet {
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityWarning,
			Rule:     "security-host-network",
			Resource: resLabel,
			Message:  "Avoid enabling hostNetwork unless strictly required",
		})
		report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("%s enables hostNetwork", resLabel))
	}
	if hostPID, _ := podSpec["hostPID"].(bool); hostPID {
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityWarning,
			Rule:     "security-host-pid",
			Resource: resLabel,
			Message:  "Avoid enabling hostPID unless strictly required",
		})
		report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("%s enables hostPID", resLabel))
	}

	podSec, _ := podSpec["securityContext"].(map[string]any)
	podRunAsNonRoot, _ := podSec["runAsNonRoot"].(bool)

	containers, _ := podSpec["containers"].([]any)
	if len(containers) == 0 {
		report.Valid = false
		report.Findings = append(report.Findings, Finding{
			Severity: SeverityError,
			Rule:     "empty-containers",
			Resource: resLabel,
			Message:  "Pod spec has no containers defined",
		})
		return
	}

	lintContainerList(containers, "container", resLabel, podRunAsNonRoot, !isBatchJob, true, report)
	if initContainers, _ := podSpec["initContainers"].([]any); len(initContainers) > 0 {
		lintContainerList(initContainers, "initContainer", resLabel, podRunAsNonRoot, false, false, report)
	}
	if ephContainers, _ := podSpec["ephemeralContainers"].([]any); len(ephContainers) > 0 {
		lintContainerList(ephContainers, "ephemeralContainer", resLabel, podRunAsNonRoot, false, false, report)
	}
}

func lintContainerList(
	containers []any,
	kindLabel string,
	resLabel string,
	podRunAsNonRoot bool,
	requireProbes bool,
	requireResources bool,
	report *ValidationReport,
) {
	for _, rawC := range containers {
		c, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		cName, _ := c["name"].(string)
		cLabel := fmt.Sprintf("%s[%s=%s]", resLabel, kindLabel, cName)

		// Image tag check (handles registry ports such as registry.internal:5000/app and @sha256 digests)
		if img, _ := c["image"].(string); img != "" {
			if !hasPinnedImageVersion(img) {
				report.Findings = append(report.Findings, Finding{
					Severity: SeverityWarning,
					Rule:     "image-tag-pinned",
					Resource: cLabel,
					Message:  fmt.Sprintf("Image '%s' should pin an explicit immutable version tag or digest instead of ':latest'", img),
				})
			}
		}

		// Resources requests & limits check
		if requireResources {
			res, _ := c["resources"].(map[string]any)
			if res == nil || res["requests"] == nil || res["limits"] == nil {
				report.Findings = append(report.Findings, Finding{
					Severity: SeverityWarning,
					Rule:     "missing-resources",
					Resource: cLabel,
					Message:  "Define both resources.requests and resources.limits for predictable scheduling and QoS",
				})
			}
		}

		// Probes check (only for long-running workloads)
		if requireProbes {
			if c["readinessProbe"] == nil {
				report.Findings = append(report.Findings, Finding{
					Severity: SeverityWarning,
					Rule:     "missing-readiness-probe",
					Resource: cLabel,
					Message:  "Add a readinessProbe to ensure zero-downtime traffic routing",
				})
			}
			if c["livenessProbe"] == nil {
				report.Findings = append(report.Findings, Finding{
					Severity: SeverityWarning,
					Rule:     "missing-liveness-probe",
					Resource: cLabel,
					Message:  "Add a livenessProbe to auto-recover deadlocked containers",
				})
			}
		}

		// SecurityContext checks
		sc, _ := c["securityContext"].(map[string]any)
		if sc != nil {
			if priv, _ := sc["privileged"].(bool); priv {
				report.Valid = false
				report.Findings = append(report.Findings, Finding{
					Severity: SeverityError,
					Rule:     "security-no-privileged",
					Resource: cLabel,
					Message:  "Privileged containers are blocked by security guardrail",
				})
				report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("%s requests privileged mode", cLabel))
			}
		}
		cRunAsNonRoot, _ := sc["runAsNonRoot"].(bool)
		if !podRunAsNonRoot && !cRunAsNonRoot {
			report.Findings = append(report.Findings, Finding{
				Severity: SeverityWarning,
				Rule:     "security-run-as-non-root",
				Resource: cLabel,
				Message:  "Set securityContext.runAsNonRoot: true for defense-in-depth",
			})
		}
	}
}

// hasPinnedImageVersion returns true if the image uses an immutable digest (@sha256:...)
// or an explicit non-latest tag on the final path segment (correctly handling registry:port/repo).
func hasPinnedImageVersion(img string) bool {
	img = strings.TrimSpace(img)
	if img == "" {
		return false
	}
	if idx := strings.Index(img, "@"); idx != -1 {
		return len(img[idx+1:]) > 0
	}
	lastSlash := strings.LastIndex(img, "/")
	tail := img
	if lastSlash != -1 {
		tail = img[lastSlash+1:]
	}
	colon := strings.LastIndex(tail, ":")
	if colon == -1 {
		return false
	}
	tag := strings.TrimSpace(tail[colon+1:])
	return tag != "" && !strings.EqualFold(tag, "latest")
}

func lintRBAC(obj map[string]any, kind, resLabel string, report *ValidationReport) {
	if kind == "ClusterRole" {
		report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("%s defines cluster-scoped RBAC rules", resLabel))
	}
	rules, _ := obj["rules"].([]any)
	for _, rawRule := range rules {
		r, ok := rawRule.(map[string]any)
		if !ok {
			continue
		}
		for _, field := range []string{"verbs", "resources", "apiGroups"} {
			items, _ := r[field].([]any)
			for _, item := range items {
				if s, _ := item.(string); s == "*" {
					report.Findings = append(report.Findings, Finding{
						Severity: SeverityWarning,
						Rule:     "rbac-no-wildcard",
						Resource: resLabel,
						Message:  fmt.Sprintf("RBAC rule uses wildcard '*' in '%s'; follow least-privilege principle", field),
					})
					report.RiskNotes = append(report.RiskNotes, fmt.Sprintf("%s uses wildcard RBAC in %s", resLabel, field))
					break
				}
			}
		}
	}
}
