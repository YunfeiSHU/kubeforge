package operator

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/sandbox"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/pkg/safepath"
)

// RegisterTools registers all Phase 2 Operator/CRD, Workspace, AST, and Sandbox tools.
func RegisterTools(reg *tools.Registry, workspaceDir string, runner *sandbox.Runner) {
	reg.Register(&scaffoldTool{workspaceDir: workspaceDir})
	reg.Register(&listFilesTool{workspaceDir: workspaceDir})
	reg.Register(&readFileTool{workspaceDir: workspaceDir})
	reg.Register(&writeFileTool{workspaceDir: workspaceDir})
	reg.Register(&astInspectTool{workspaceDir: workspaceDir})
	reg.Register(&sandboxGoCheckTool{runner: runner})
}

func safeWorkspacePath(workspaceDir, rel string) (string, string, error) {
	target, cleanRel, err := safepath.Resolve(workspaceDir, rel, true)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", domain.ErrForbidden, err)
	}
	return target, cleanRel, nil
}

// --- L1: operator_scaffold ---

type scaffoldTool struct{ workspaceDir string }

func (t *scaffoldTool) Name() string               { return "operator_scaffold" }
func (t *scaffoldTool) RiskLevel() domain.RiskLevel { return domain.RiskL1Sandbox }
func (t *scaffoldTool) Description() string {
	return "Scaffold a complete kubebuilder-compliant Kubernetes Operator project (CRD Go Types, idempotent Reconciler with Finalizer & Status Conditions, Defaulting/Validating Webhook, unit tests, CRD YAML, and least-privilege RBAC) inside the workspace."
}
func (t *scaffoldTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project_name":  map[string]any{"type": "string", "description": "Workspace folder slug, e.g. redis-operator"},
			"group":         map[string]any{"type": "string", "description": "CRD API group, e.g. cache.kubeforge.io"},
			"version":       map[string]any{"type": "string", "description": "CRD API version, e.g. v1alpha1"},
			"kind":          map[string]any{"type": "string", "description": "PascalCase CRD Kind, e.g. RedisCluster"},
			"default_image": map[string]any{"type": "string", "description": "Pinned default container image"},
			"default_port":  map[string]any{"type": "integer", "description": "Default container port"},
			"mode":          map[string]any{"type": "string", "enum": []string{"lightweight", "controller-runtime"}, "description": "lightweight (default, zero external dependencies — immediately passes offline sandbox go vet & go test) or controller-runtime (Kubebuilder v4 export template importing sigs.k8s.io/controller-runtime; requires external 'go mod tidy' / network access outside the offline sandbox, only choose when user explicitly asks for controller-runtime)"},
		},
		"required": []string{"kind"},
	}
}
func (t *scaffoldTool) Execute(_ context.Context, ec *tools.ExecContext, argsJSON string) (string, error) {
	var spec ScaffoldSpec
	if err := json.Unmarshal([]byte(argsJSON), &spec); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	res, err := ScaffoldProject(t.workspaceDir, spec)
	if err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil && res.CRDYAML != "" {
		ec.OnArtifactYAML(res.CRDYAML)
	}
	mode := strings.ToLower(strings.TrimSpace(spec.Mode))
	if mode == "" {
		mode = "lightweight"
	}
	b, _ := json.MarshalIndent(map[string]any{
		"project_dir":   res.ProjectDir,
		"mode":          mode,
		"files_created": res.FilesCreated,
		"next_step":     fmt.Sprintf("Run operator_ast_inspect and sandbox_run_go_check on project_dir=%q", res.ProjectDir),
	}, "", "  ")
	return string(b), nil
}

// --- L0: workspace_list_files ---

type listFilesTool struct{ workspaceDir string }

func (t *listFilesTool) Name() string               { return "workspace_list_files" }
func (t *listFilesTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *listFilesTool) Description() string {
	return "List files inside the sandboxed workspace directory or a specific project subdirectory."
}
func (t *listFilesTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"sub_dir": map[string]any{"type": "string", "description": "Optional relative subdirectory"},
		},
	}
}
func (t *listFilesTool) Execute(_ context.Context, _ *tools.ExecContext, argsJSON string) (string, error) {
	var args struct {
		SubDir string `json:"sub_dir"`
	}
	if argsJSON != "" {
		_ = json.Unmarshal([]byte(argsJSON), &args)
	}
	target, _, err := safeWorkspacePath(t.workspaceDir, args.SubDir)
	if err != nil {
		return "", err
	}
	rootAbs, _ := filepath.Abs(t.workspaceDir)
	var files []string
	_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(rootAbs, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if len(files) == 0 {
		return "Workspace is currently empty.", nil
	}
	return strings.Join(files, "\n"), nil
}

// --- L0: workspace_read_file ---

type readFileTool struct{ workspaceDir string }

func (t *readFileTool) Name() string               { return "workspace_read_file" }
func (t *readFileTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *readFileTool) Description() string {
	return "Read the contents of a Go or YAML file inside the workspace directory."
}
func (t *readFileTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"relative_path": map[string]any{"type": "string"},
		},
		"required": []string{"relative_path"},
	}
}
func (t *readFileTool) Execute(_ context.Context, _ *tools.ExecContext, argsJSON string) (string, error) {
	var args struct {
		RelativePath string `json:"relative_path"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", err
	}
	target, _, err := safeWorkspacePath(t.workspaceDir, args.RelativePath)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	if len(data) > 32*1024 {
		return string(data[:32*1024]) + "\n...[truncated]", nil
	}
	return string(data), nil
}

// --- L1: workspace_write_file ---

type writeFileTool struct{ workspaceDir string }

func (t *writeFileTool) Name() string               { return "workspace_write_file" }
func (t *writeFileTool) RiskLevel() domain.RiskLevel { return domain.RiskL1Sandbox }
func (t *writeFileTool) Description() string {
	return "Create or update a Go source file, test file, or YAML manifest inside the sandboxed workspace directory."
}
func (t *writeFileTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"relative_path": map[string]any{"type": "string"},
			"content":       map[string]any{"type": "string"},
		},
		"required": []string{"relative_path", "content"},
	}
}
func (t *writeFileTool) Execute(_ context.Context, ec *tools.ExecContext, argsJSON string) (string, error) {
	var args struct {
		RelativePath string `json:"relative_path"`
		Content      string `json:"content"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", err
	}
	target, cleanRel, err := safeWorkspacePath(t.workspaceDir, args.RelativePath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(target, []byte(args.Content), 0o644); err != nil {
		return "", err
	}
	if ec.OnArtifactYAML != nil && (strings.HasSuffix(cleanRel, ".yaml") || strings.HasSuffix(cleanRel, ".yml")) {
		ec.OnArtifactYAML(args.Content)
	}
	return fmt.Sprintf("Wrote %d bytes to workspace/%s", len(args.Content), cleanRel), nil
}

// --- L0: operator_ast_inspect ---

type astInspectTool struct{ workspaceDir string }

func (t *astInspectTool) Name() string               { return "operator_ast_inspect" }
func (t *astInspectTool) RiskLevel() domain.RiskLevel { return domain.RiskL0ReadOnly }
func (t *astInspectTool) Description() string {
	return "Statically inspect an Operator Go project using go/ast for syntax errors, kubebuilder CRD/RBAC markers, Reconcile method, Finalizer handling, and anti-patterns like blocking time.Sleep."
}
func (t *astInspectTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project_dir": map[string]any{"type": "string", "description": "Workspace relative Operator directory, e.g. redis-operator"},
		},
		"required": []string{"project_dir"},
	}
}
func (t *astInspectTool) Execute(_ context.Context, _ *tools.ExecContext, argsJSON string) (string, error) {
	var args struct {
		ProjectDir string `json:"project_dir"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", err
	}
	target, _, err := safeWorkspacePath(t.workspaceDir, args.ProjectDir)
	if err != nil {
		return "", err
	}
	report, err := InspectProjectAST(target)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(report, "", "  ")
	return string(b), nil
}

// --- L1: sandbox_run_go_check ---

type sandboxGoCheckTool struct{ runner *sandbox.Runner }

func (t *sandboxGoCheckTool) Name() string               { return "sandbox_run_go_check" }
func (t *sandboxGoCheckTool) RiskLevel() domain.RiskLevel { return domain.RiskL1Sandbox }
func (t *sandboxGoCheckTool) Description() string {
	return "Execute allowlisted Go toolchain verification ('vet', 'test', 'build', or 'all') inside the isolated sandbox on a workspace Operator project. Use the compiler/test output to iteratively self-heal failures."
}
func (t *sandboxGoCheckTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"project_dir": map[string]any{"type": "string", "description": "Workspace relative Operator directory, e.g. redis-operator"},
			"action":      map[string]any{"type": "string", "enum": []string{"all", "vet", "test", "build"}},
		},
		"required": []string{"project_dir"},
	}
}
func (t *sandboxGoCheckTool) Execute(ctx context.Context, _ *tools.ExecContext, argsJSON string) (string, error) {
	var args struct {
		ProjectDir string `json:"project_dir"`
		Action     string `json:"action"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", err
	}
	if args.Action == "" {
		args.Action = "all"
	}
	res, err := t.runner.RunGoCheck(ctx, args.ProjectDir, args.Action)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return string(b), nil
}
