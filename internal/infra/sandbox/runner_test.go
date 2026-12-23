package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
)

func TestLocalSandboxDoesNotLeakSecrets(t *testing.T) {
	t.Setenv("KF_LLM_API_KEY", "sk-super-secret-do-not-leak")
	t.Setenv("KF_SECURITY_ENCRYPTION_KEY", "top-secret-encryption-key-32-bytes")

	ws := t.TempDir()
	projDir := filepath.Join(ws, "probe-op")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/probe\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testCode := `package probe
import (
	"os"
	"testing"
)
func TestCheckEnvIsolation(t *testing.T) {
	if v := os.Getenv("KF_LLM_API_KEY"); v != "" {
		t.Fatalf("leaked KF_LLM_API_KEY=%s", v)
	}
	if v := os.Getenv("KF_SECURITY_ENCRYPTION_KEY"); v != "" {
		t.Fatalf("leaked KF_SECURITY_ENCRYPTION_KEY=%s", v)
	}
}
`
	if err := os.WriteFile(filepath.Join(projDir, "probe_test.go"), []byte(testCode), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := NewRunner(ws, config.SandboxConfig{Driver: "local", TimeoutSeconds: 30})
	res, err := runner.RunGoCheck(context.Background(), "probe-op", "test")
	if err != nil {
		t.Fatalf("RunGoCheck error: %v", err)
	}
	if !res.Passed {
		t.Fatalf("expected sandbox env isolation test to pass, output:\n%s", res.Output)
	}
}

func TestLocalSandboxBlocksPathTraversal(t *testing.T) {
	ws := t.TempDir()
	runner := NewRunner(ws, config.SandboxConfig{Driver: "local", TimeoutSeconds: 10})
	if _, err := runner.RunGoCheck(context.Background(), "../outside", "test"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("expected forbidden error on traversal, got: %v", err)
	}
}
