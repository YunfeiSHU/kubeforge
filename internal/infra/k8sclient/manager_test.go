package k8sclient

import (
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func TestResolveClusterIdentityRejectsEmptyLocalContext(t *testing.T) {
	mgr := NewManager(crypto.NewCipher("test-key"), false)
	_, _, _, err := mgr.ResolveClusterIdentity("local_default", "", "")
	if !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for empty local context (anti-drift), got: %v", err)
	}
}

func TestResolveClusterIdentityFromPastedKubeconfig(t *testing.T) {
	mgr := NewManager(crypto.NewCipher("test-key"), false)
	sample := `apiVersion: v1
kind: Config
current-context: dev-ctx
clusters:
- name: dev-cluster
  cluster:
    server: https://10.0.0.10:6443
contexts:
- name: dev-ctx
  context:
    cluster: dev-cluster
    user: dev-user
    namespace: payments
users:
- name: dev-user
  user:
    token: dummy
`
	ctxName, serverURL, ns, err := mgr.ResolveClusterIdentity("kubeconfig", "", sample)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ctxName != "dev-ctx" || serverURL != "https://10.0.0.10:6443" || ns != "payments" {
		t.Fatalf("unexpected identity: ctx=%q server=%q ns=%q", ctxName, serverURL, ns)
	}
}

func TestSanitizeResourceRedactsSecretsAndManagedFields(t *testing.T) {
	sec := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata": map[string]any{
				"name":          "db-creds",
				"namespace":     "prod",
				"managedFields": []any{map[string]any{"manager": "kubectl"}},
			},
			"data": map[string]any{
				"password": "c3VwZXItc2VjcmV0",
			},
			"stringData": map[string]any{
				"token": "raw-token-value",
			},
		},
	}

	out := sanitizeResourceForInspection(sec)
	if strings.Contains(out, "c3VwZXItc2VjcmV0") || strings.Contains(out, "raw-token-value") {
		t.Fatalf("Secret values were NOT redacted:\n%s", out)
	}
	if strings.Contains(out, "managedFields") {
		t.Fatalf("managedFields should be stripped:\n%s", out)
	}
	if !strings.Contains(out, "<REDACTED>") {
		t.Fatalf("expected <REDACTED> marker in sanitized Secret YAML:\n%s", out)
	}
}
