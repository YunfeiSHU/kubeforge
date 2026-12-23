package helm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/safepath"
)

// RegisterTools registers Helm Chart authoring and render/validation tools.
func RegisterTools(reg *tools.Registry, workspaceDir string, policyRepo domain.PolicyRepository) {
	reg.Register(&scaffoldChartTool{workspaceDir: workspaceDir})
	reg.Register(&renderValidateTool{workspaceDir: workspaceDir, policyRepo: policyRepo})
}

type ScaffoldSpec struct {
	ChartName  string `json:"chart_name"`
	Image      string `json:"image"`
	Port       int    `json:"port"`
	Replicas   int    `json:"replicas"`
	AppVersion string `json:"app_version"`
}

type ScaffoldResult struct {
	ChartDir     string   `json:"chart_dir"`
	FilesCreated []string `json:"files_created"`
	ValuesYAML   string   `json:"values_yaml"`
}

type chartTplData struct {
	ChartName  string
	ImageRepo  string
	ImageTag   string
	Port       int
	Replicas   int
	AppVersion string
}

// ScaffoldChart generates a production-hardened Helm v2 chart inside workspace/charts/<chart_name>.
func ScaffoldChart(workspaceDir string, spec ScaffoldSpec) (*ScaffoldResult, error) {
	slug := sanitizeChartName(spec.ChartName)
	if spec.Port <= 0 || spec.Port > 65535 {
		spec.Port = 8080
	}
	if spec.Replicas <= 0 {
		spec.Replicas = 2
	}
	if strings.TrimSpace(spec.AppVersion) == "" {
		spec.AppVersion = "1.0.0"
	}
	repo, tag := splitImageRepoTag(spec.Image)

	relChartDir := filepath.ToSlash(filepath.Join("charts", slug))
	absChartDir, cleanRelDir, err := safepath.Resolve(workspaceDir, relChartDir, false)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrForbidden, err)
	}

	data := chartTplData{
		ChartName:  slug,
		ImageRepo:  repo,
		ImageTag:   tag,
		Port:       spec.Port,
		Replicas:   spec.Replicas,
		AppVersion: strings.TrimSpace(spec.AppVersion),
	}

	files := []struct {
		rel      string
		content  string
		template bool
	}{
		{"Chart.yaml", chartYamlTpl, true},
		{"values.yaml", valuesYamlTpl, true},
		{".helmignore", helmIgnoreTpl, false},
		{"templates/_helpers.tpl", helpersTpl, false},
		{"templates/serviceaccount.yaml", serviceAccountTpl, false},
		{"templates/deployment.yaml", deploymentTpl, false},
		{"templates/service.yaml", serviceTpl, false},
		{"templates/pdb.yaml", pdbTpl, false},
	}

	var created []string
	var valuesContent string
	for _, f := range files {
		outText := f.content
		if f.template {
			var err error
			outText, err = renderGoTemplate(f.rel, f.content, data)
			if err != nil {
				return nil, fmt.Errorf("render %s: %w", f.rel, err)
			}
		}
		fullPath := filepath.Join(absChartDir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(fullPath, []byte(outText), 0o644); err != nil {
			return nil, err
		}
		created = append(created, filepath.ToSlash(filepath.Join(cleanRelDir, f.rel)))
		if f.rel == "values.yaml" {
			valuesContent = outText
		}
	}

	return &ScaffoldResult{
		ChartDir:     cleanRelDir,
		FilesCreated: created,
		ValuesYAML:   valuesContent,
	}, nil
}

type RenderValidateReport struct {
	ChartDir         string                     `json:"chart_dir"`
	Valid            bool                       `json:"valid"`
	HelmCLIAvailable bool                       `json:"helm_cli_available"`
	ChartName        string                     `json:"chart_name"`
	ChartVersion     string                     `json:"chart_version"`
	LintOutput       string                     `json:"lint_output,omitempty"`
	StaticErrors     []string                   `json:"static_errors,omitempty"`
	StaticWarnings   []string                   `json:"static_warnings,omitempty"`
	RenderedYAML     string                     `json:"rendered_yaml,omitempty"`
	ManifestReport   *manifest.ValidationReport `json:"manifest_report,omitempty"`
}

// ValidateChart performs Chart structure/YAML validation, plus `helm lint` + `helm template` + Policy check when Helm CLI is available.
func ValidateChart(ctx context.Context, workspaceDir, chartRelDir, releaseName, namespace string, rules []*domain.PolicyRule) (*RenderValidateReport, error) {
	absDir, cleanRel, err := safepath.Resolve(workspaceDir, chartRelDir, false)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrForbidden, err)
	}
	if strings.TrimSpace(releaseName) == "" {
		releaseName = "preview"
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = "default"
	}

	rep := &RenderValidateReport{
		ChartDir: cleanRel,
		Valid:    true,
	}

	// 1. Validate Chart.yaml
	chartBytes, err := os.ReadFile(filepath.Join(absDir, "Chart.yaml"))
	if err != nil {
		rep.Valid = false
		rep.StaticErrors = append(rep.StaticErrors, fmt.Sprintf("missing Chart.yaml: %v", err))
		return rep, nil
	}
	var chartMeta struct {
		APIVersion string `yaml:"apiVersion"`
		Name       string `yaml:"name"`
		Version    string `yaml:"version"`
	}
	if err := yaml.Unmarshal(chartBytes, &chartMeta); err != nil {
		rep.Valid = false
		rep.StaticErrors = append(rep.StaticErrors, fmt.Sprintf("invalid Chart.yaml: %v", err))
		return rep, nil
	}
	rep.ChartName = chartMeta.Name
	rep.ChartVersion = chartMeta.Version
	if chartMeta.APIVersion == "" || chartMeta.Name == "" || chartMeta.Version == "" {
		rep.Valid = false
		rep.StaticErrors = append(rep.StaticErrors, "Chart.yaml must define apiVersion, name, and version")
	}

	// 2. Validate values.yaml if present
	if valBytes, err := os.ReadFile(filepath.Join(absDir, "values.yaml")); err == nil {
		var vals map[string]any
		if err := yaml.Unmarshal(valBytes, &vals); err != nil {
			rep.Valid = false
			rep.StaticErrors = append(rep.StaticErrors, fmt.Sprintf("invalid values.yaml: %v", err))
		}
	}

	// 3. Check templates/ directory
	tplEntries, err := os.ReadDir(filepath.Join(absDir, "templates"))
	if err != nil || len(tplEntries) == 0 {
		rep.Valid = false
		rep.StaticErrors = append(rep.StaticErrors, "templates/ directory is missing or empty")
		return rep, nil
	}

	// 4. If `helm` CLI exists, run `helm lint` + `helm template` and pipe rendered YAML through manifest+policy validation
	if helmPath, lookErr := exec.LookPath("helm"); lookErr == nil {
		rep.HelmCLIAvailable = true
		runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()

		lintCmd := exec.CommandContext(runCtx, helmPath, "lint", absDir)
		lintOut, lintErr := lintCmd.CombinedOutput()
		rep.LintOutput = strings.TrimSpace(string(lintOut))
		if lintErr != nil {
			rep.Valid = false
			rep.StaticErrors = append(rep.StaticErrors, fmt.Sprintf("helm lint failed: %v", lintErr))
		}

		tplCmd := exec.CommandContext(runCtx, helmPath, "template", releaseName, absDir, "--namespace", namespace)
		var stdout, stderr bytes.Buffer
		tplCmd.Stdout = &stdout
		tplCmd.Stderr = &stderr
		if err := tplCmd.Run(); err != nil {
			rep.Valid = false
			rep.StaticErrors = append(rep.StaticErrors, fmt.Sprintf("helm template failed: %s (%v)", strings.TrimSpace(stderr.String()), err))
		} else {
			rendered := strings.TrimSpace(stdout.String())
			rep.RenderedYAML = rendered
			if rendered != "" {
				mRep := manifest.ValidateWithPolicies(rendered, rules)
				rep.ManifestReport = mRep
				if !mRep.Valid {
					rep.Valid = false
				}
			}
		}
		return rep, nil
	}

	// 5. Offline fallback when `helm` CLI is not installed on host: static guardrails over template & values files
	rep.StaticWarnings = append(rep.StaticWarnings, "helm CLI not found on host; ran built-in static Chart/values security inspection (install helm CLI to unlock full template rendering)")
	for _, entry := range tplEntries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yaml") && !strings.HasSuffix(entry.Name(), ".yml")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(absDir, "templates", entry.Name()))
		if err != nil {
			continue
		}
		text := string(raw)
		if strings.Contains(text, "privileged: true") {
			rep.Valid = false
			rep.StaticErrors = append(rep.StaticErrors, fmt.Sprintf("templates/%s: privileged: true is blocked by security guardrail", entry.Name()))
		}
		if strings.Contains(text, ":latest") {
			rep.StaticWarnings = append(rep.StaticWarnings, fmt.Sprintf("templates/%s: avoid ':latest' image tag", entry.Name()))
		}
	}
	if valBytes, err := os.ReadFile(filepath.Join(absDir, "values.yaml")); err == nil {
		if strings.Contains(string(valBytes), "tag: \"latest\"") || strings.Contains(string(valBytes), "tag: latest") {
			rep.StaticWarnings = append(rep.StaticWarnings, "values.yaml: avoid 'latest' image tag")
		}
	}
	return rep, nil
}

// --- L1 Tool: helm_scaffold ---

type scaffoldChartTool struct{ workspaceDir string }

func (t *scaffoldChartTool) Name() string               { return "helm_scaffold" }
func (t *scaffoldChartTool) RiskLevel() domain.RiskLevel { return domain.RiskL1Sandbox }
func (t *scaffoldChartTool) Description() string {
	return "Scaffold a production-hardened Helm v2 Chart (Chart.yaml, values.yaml, Deployment with non-root securityContext/probes/resources, ClusterIP Service, ServiceAccount, and PDB) inside workspace/charts/<name>."
}
func (t *scaffoldChartTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"chart_name":  map[string]any{"type": "string", "description": "Chart slug name, e.g. payment-api"},
			"image":       map[string]any{"type": "string", "description": "Pinned container image (repo:tag), e.g. ghcr.io/org/payment-api:1.2.0"},
			"port":        map[string]any{"type": "integer", "description": "Container port (default 8080)"},
			"replicas":    map[string]any{"type": "integer", "description": "Initial replica count (default 2)"},
			"app_version": map[string]any{"type": "string", "description": "Chart appVersion (default 1.0.0)"},
		},
		"required": []string{"chart_name"},
	}
}
func (t *scaffoldChartTool) Execute(_ context.Context, ec *tools.ExecContext, argsJSON string) (string, error) {
	var spec ScaffoldSpec
	if err := json.Unmarshal([]byte(argsJSON), &spec); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	res, err := ScaffoldChart(t.workspaceDir, spec)
	if err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil && res.ValuesYAML != "" {
		ec.OnArtifactYAML(res.ValuesYAML)
	}
	b, _ := json.MarshalIndent(map[string]any{
		"chart_dir":     res.ChartDir,
		"files_created": res.FilesCreated,
		"next_step":     fmt.Sprintf("Run helm_render_validate on chart_dir=%q to lint and validate rendered manifests", res.ChartDir),
	}, "", "  ")
	return string(b), nil
}

// --- L0 Tool: helm_render_validate ---

type renderValidateTool struct {
	workspaceDir string
	policyRepo   domain.PolicyRepository
}

func (t *renderValidateTool) Name() string               { return "helm_render_validate" }
func (t *renderValidateTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *renderValidateTool) Description() string {
	return "Validate a Helm Chart in the workspace: checks Chart.yaml/values.yaml structure, runs 'helm lint' + 'helm template' when Helm CLI is available, and validates rendered Kubernetes YAML against security guardrails and active compliance policies."
}
func (t *renderValidateTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"chart_dir":    map[string]any{"type": "string", "description": "Workspace relative chart path, e.g. charts/payment-api"},
			"release_name": map[string]any{"type": "string", "description": "Release name for helm template (default preview)"},
			"namespace":    map[string]any{"type": "string", "description": "Target namespace for helm template"},
		},
		"required": []string{"chart_dir"},
	}
}
func (t *renderValidateTool) Execute(ctx context.Context, ec *tools.ExecContext, argsJSON string) (string, error) {
	var args struct {
		ChartDir    string `json:"chart_dir"`
		ReleaseName string `json:"release_name"`
		Namespace   string `json:"namespace"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	ns := args.Namespace
	if ns == "" {
		ns = ec.DefaultNamespace
	}
	var rules []*domain.PolicyRule
	if t.policyRepo != nil {
		rules, _ = t.policyRepo.ListEnabled(ctx)
	}
	rep, err := ValidateChart(ctx, t.workspaceDir, args.ChartDir, args.ReleaseName, ns, rules)
	if err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil && rep.RenderedYAML != "" {
		ec.OnArtifactYAML(rep.RenderedYAML)
	}
	// Truncate rendered YAML inside tool JSON output so LLM context stays compact.
	outRep := *rep
	if len(outRep.RenderedYAML) > 6000 {
		outRep.RenderedYAML = outRep.RenderedYAML[:6000] + "\n# ...(truncated)"
	}
	b, _ := json.MarshalIndent(outRep, "", "  ")
	return string(b), nil
}

func sanitizeChartName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "app-chart"
	}
	return out
}

func splitImageRepoTag(img string) (string, string) {
	img = strings.TrimSpace(img)
	if img == "" {
		return "nginx", "1.27.3-alpine"
	}
	lastSlash := strings.LastIndex(img, "/")
	colon := strings.LastIndex(img, ":")
	if colon > lastSlash {
		tag := strings.TrimSpace(img[colon+1:])
		if tag != "" && !strings.EqualFold(tag, "latest") {
			return img[:colon], tag
		}
		return img[:colon], "1.0.0"
	}
	return img, "1.0.0"
}

func renderGoTemplate(name, raw string, data chartTplData) (string, error) {
	t, err := template.New(name).Parse(raw)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

const chartYamlTpl = `apiVersion: v2
name: {{.ChartName}}
description: Production-hardened Helm chart for {{.ChartName}} generated by KubeForge Agent
type: application
version: 0.1.0
appVersion: "{{.AppVersion}}"
`

const valuesYamlTpl = `replicaCount: {{.Replicas}}

image:
  repository: {{.ImageRepo}}
  pullPolicy: IfNotPresent
  tag: "{{.ImageTag}}"

serviceAccount:
  create: true
  automount: false

podSecurityContext:
  runAsNonRoot: true
  runAsUser: 10001
  seccompProfile:
    type: RuntimeDefault

securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities:
    drop:
      - ALL

service:
  type: ClusterIP
  port: {{.Port}}

resources:
  requests:
    cpu: 100m
    memory: 128Mi
  limits:
    cpu: 500m
    memory: 512Mi

probes:
  readiness:
    tcpSocket:
      port: http
    initialDelaySeconds: 5
    periodSeconds: 10
  liveness:
    tcpSocket:
      port: http
    initialDelaySeconds: 15
    periodSeconds: 20

pdb:
  enabled: true
  minAvailable: 1
`

const helmIgnoreTpl = `.DS_Store
.git/
.gitignore
*.swp
*.bak
`

const helpersTpl = `{{- define "chart.fullname" -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "chart.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "chart.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
`

const serviceAccountTpl = `{{- if .Values.serviceAccount.create -}}
apiVersion: v1
kind: ServiceAccount
metadata:
  name: {{ include "chart.fullname" . }}
  labels:
    {{- include "chart.labels" . | nindent 4 }}
automountServiceAccountToken: {{ .Values.serviceAccount.automount }}
{{- end }}
`

const deploymentTpl = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "chart.fullname" . }}
  labels:
    {{- include "chart.labels" . | nindent 4 }}
spec:
  replicas: {{ .Values.replicaCount }}
  selector:
    matchLabels:
      {{- include "chart.selectorLabels" . | nindent 6 }}
  template:
    metadata:
      labels:
        {{- include "chart.selectorLabels" . | nindent 8 }}
    spec:
      serviceAccountName: {{ include "chart.fullname" . }}
      securityContext:
        {{- toYaml .Values.podSecurityContext | nindent 8 }}
      containers:
        - name: {{ .Chart.Name }}
          image: "{{ .Values.image.repository }}:{{ .Values.image.tag }}"
          imagePullPolicy: {{ .Values.image.pullPolicy }}
          ports:
            - name: http
              containerPort: {{ .Values.service.port }}
          securityContext:
            {{- toYaml .Values.securityContext | nindent 12 }}
          resources:
            {{- toYaml .Values.resources | nindent 12 }}
          readinessProbe:
            {{- toYaml .Values.probes.readiness | nindent 12 }}
          livenessProbe:
            {{- toYaml .Values.probes.liveness | nindent 12 }}
`

const serviceTpl = `apiVersion: v1
kind: Service
metadata:
  name: {{ include "chart.fullname" . }}
  labels:
    {{- include "chart.labels" . | nindent 4 }}
spec:
  type: {{ .Values.service.type }}
  ports:
    - port: {{ .Values.service.port }}
      targetPort: http
      protocol: TCP
      name: http
  selector:
    {{- include "chart.selectorLabels" . | nindent 4 }}
`

const pdbTpl = `{{- if .Values.pdb.enabled }}
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ include "chart.fullname" . }}-pdb
  labels:
    {{- include "chart.labels" . | nindent 4 }}
spec:
  minAvailable: {{ .Values.pdb.minAvailable }}
  selector:
    matchLabels:
      {{- include "chart.selectorLabels" . | nindent 6 }}
{{- end }}
`
