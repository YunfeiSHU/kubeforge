package helm

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScaffoldAndValidateHelmChart(t *testing.T) {
	ws := t.TempDir()
	res, err := ScaffoldChart(ws, ScaffoldSpec{
		ChartName: "payment-api",
		Image:     "ghcr.io/kubeforge/payment-api:1.2.3",
		Port:      8080,
		Replicas:  2,
	})
	if err != nil {
		t.Fatalf("ScaffoldChart failed: %v", err)
	}
	if res.ChartDir != "charts/payment-api" {
		t.Fatalf("ChartDir = %q, want charts/payment-api", res.ChartDir)
	}
	if len(res.FilesCreated) < 7 {
		t.Fatalf("expected at least 7 chart files, got %d", len(res.FilesCreated))
	}

	rep, err := ValidateChart(context.Background(), ws, res.ChartDir, "payment", "dev", nil)
	if err != nil {
		t.Fatalf("ValidateChart failed: %v", err)
	}
	if !rep.Valid {
		t.Fatalf("expected scaffolded chart to be valid, got errors=%v manifest=%+v", rep.StaticErrors, rep.ManifestReport)
	}
	if rep.ChartName != "payment-api" || rep.ChartVersion != "0.1.0" {
		t.Fatalf("unexpected chart metadata: %+v", rep)
	}

	// Inject privileged: true into template and ensure it is caught regardless of helm CLI availability
	deployPath := filepath.Join(ws, "charts", "payment-api", "templates", "deployment.yaml")
	raw, err := os.ReadFile(deployPath)
	if err != nil {
		t.Fatal(err)
	}
	bad := string(raw) + "\n          # injected\n          securityContext:\n            privileged: true\n"
	if err := os.WriteFile(deployPath, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	badRep, err := ValidateChart(context.Background(), ws, res.ChartDir, "payment", "dev", nil)
	if err != nil {
		t.Fatalf("ValidateChart error: %v", err)
	}
	if badRep.Valid {
		t.Fatalf("expected chart with privileged: true to fail validation")
	}
}
