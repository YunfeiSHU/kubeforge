package operator_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/sandbox"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/operator"
)

func TestScaffoldInspectAndSandboxGoTest(t *testing.T) {
	wsDir := t.TempDir()

	res, err := operator.ScaffoldProject(wsDir, operator.ScaffoldSpec{
		ProjectName: "redis-operator",
		Group:       "cache.kubeforge.io",
		Version:     "v1alpha1",
		Kind:        "RedisCluster",
	})
	if err != nil {
		t.Fatalf("ScaffoldProject failed: %v", err)
	}
	if len(res.FilesCreated) < 7 {
		t.Fatalf("expected >=7 scaffolded files, got %d: %v", len(res.FilesCreated), res.FilesCreated)
	}

	// 1. Validate generated CRD YAML with Phase 1 manifest validator
	crdReport := manifest.Validate(res.CRDYAML)
	if !crdReport.Valid {
		t.Fatalf("generated CRD YAML failed validation: %+v", crdReport.Findings)
	}

	// 2. AST inspect the generated Operator project
	projPath := filepath.Join(wsDir, res.ProjectDir)
	astReport, err := operator.InspectProjectAST(projPath)
	if err != nil {
		t.Fatalf("InspectProjectAST failed: %v", err)
	}
	if !astReport.Valid || !astReport.HasCRDMarkers || !astReport.HasReconcileMethod || !astReport.HasFinalizerLogic || !astReport.HasRBACMarkers || !astReport.HasWebhookLogic {
		t.Fatalf("AST report missing required Operator constructs: %+v", astReport)
	}

	// 3. Execute real `go vet ./... && go test -v ./...` inside sandbox runner
	runner := sandbox.NewRunner(wsDir, config.SandboxConfig{
		Driver:         "local",
		TimeoutSeconds: 45,
	})
	runRes, err := runner.RunGoCheck(context.Background(), res.ProjectDir, "all")
	if err != nil {
		t.Fatalf("RunGoCheck failed: %v", err)
	}
	if !runRes.Passed {
		t.Fatalf("expected scaffolded Operator go vet + go test to pass, got exit=%d output:\n%s", runRes.ExitCode, runRes.Output)
	}
	if !strings.Contains(runRes.Output, "TestReconcileLifecycleAndFinalizer") {
		t.Fatalf("expected test output to include TestReconcileLifecycleAndFinalizer, got:\n%s", runRes.Output)
	}

	// 4. Verify sandbox catches a broken file (self-healing feedback loop signal)
	ctrlFile := filepath.Join(projPath, "internal", "controller", "rediscluster_controller.go")
	origBytes, err := os.ReadFile(ctrlFile)
	if err != nil {
		t.Fatalf("read controller: %v", err)
	}
	if err := os.WriteFile(ctrlFile, append(origBytes, []byte("\nfunc brokenSyntax( { }\n")...), 0o644); err != nil {
		t.Fatalf("inject syntax error: %v", err)
	}
	failRes, err := runner.RunGoCheck(context.Background(), res.ProjectDir, "all")
	if err != nil {
		t.Fatalf("RunGoCheck after fault injection returned unexpected error: %v", err)
	}
	if failRes.Passed {
		t.Fatalf("expected sandbox check to fail on syntax error")
	}
}

func TestControllerRuntimeScaffoldPassesDeepASTSemantics(t *testing.T) {
	wsDir := t.TempDir()
	res, err := operator.ScaffoldProject(wsDir, operator.ScaffoldSpec{
		ProjectName: "pg-operator",
		Group:       "db.kubeforge.io",
		Version:     "v1alpha1",
		Kind:        "PostgresCluster",
		Image:       "postgres:16.4-alpine",
		Port:        5432,
		Mode:        "controller-runtime",
	})
	if err != nil {
		t.Fatalf("ScaffoldProject(controller-runtime) failed: %v", err)
	}
	if len(res.FilesCreated) < 12 {
		t.Fatalf("expected >=12 kubebuilder v4 files, got %d: %v", len(res.FilesCreated), res.FilesCreated)
	}

	projPath := filepath.Join(wsDir, res.ProjectDir)
	goMod, err := os.ReadFile(filepath.Join(projPath, "go.mod"))
	if err != nil || !strings.Contains(string(goMod), "sigs.k8s.io/controller-runtime") {
		t.Fatalf("expected controller-runtime dependency in go.mod, got: %s (err=%v)", string(goMod), err)
	}

	astRep, err := operator.InspectProjectAST(projPath)
	if err != nil {
		t.Fatalf("InspectProjectAST failed: %v", err)
	}
	if !astRep.Valid ||
		!astRep.HasCRDMarkers ||
		!astRep.HasReconcileMethod ||
		!astRep.HasFinalizerLogic ||
		!astRep.HasRBACMarkers ||
		!astRep.HasWebhookLogic ||
		!astRep.HasStatusSubresource ||
		!astRep.HasNotFoundHandling ||
		!astRep.HasOwnerReference {
		t.Fatalf("controller-runtime scaffold failed deep AST checks: %+v", astRep)
	}
	if len(astRep.Findings) != 0 {
		t.Fatalf("expected 0 AST findings on production scaffold, got: %+v", astRep.Findings)
	}
}

func TestASTInspectorCatchesSemanticAntiPatterns(t *testing.T) {
	dir := t.TempDir()
	badCtrl := `package controller

import (
	"context"
	"time"
)

type BadReconciler struct{}

func (r *BadReconciler) Reconcile(ctx context.Context) error {
	finalizer := "unused-string-should-not-count"
	_ = finalizer
	time.Sleep(5 * time.Second)
	return nil
}
`
	if err := os.WriteFile(filepath.Join(dir, "bad_controller.go"), []byte(badCtrl), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := operator.InspectProjectAST(dir)
	if err != nil {
		t.Fatalf("InspectProjectAST error: %v", err)
	}
	if rep.HasFinalizerLogic {
		t.Fatalf("stray finalizer variable should NOT satisfy HasFinalizerLogic")
	}
	if rep.HasStatusSubresource || rep.HasNotFoundHandling || rep.HasOwnerReference {
		t.Fatalf("expected semantic flags to be false for bad controller, got: %+v", rep)
	}
	rules := make(map[string]bool)
	for _, f := range rep.Findings {
		rules[f.Rule] = true
	}
	for _, wantRule := range []string{"no-blocking-sleep-in-reconcile", "missing-notfound-handling", "missing-status-subresource-update"} {
		if !rules[wantRule] {
			t.Fatalf("expected AST finding rule %q, got rules=%v", wantRule, rules)
		}
	}
}
