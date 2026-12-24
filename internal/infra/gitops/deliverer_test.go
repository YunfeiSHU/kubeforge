package gitops_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func TestPullState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/repo/pulls/7" || r.Method != "GET" {
			t.Error(r.URL.Path)
		}
		w.Write([]byte(`{"merged":true,"head":{"ref":"kubeforge/approval-12345678"},"base":{"ref":"main"}}`))
	}))
	defer srv.Close()
	c := crypto.NewCipher("test")
	token, _ := c.Encrypt("test")
	cluster := &domain.Cluster{GitAPIBaseURL: srv.URL, GitRepo: "acme/repo", GitTokenEnc: token}
	d := gitops.NewDeliverer(c)
	a := &domain.ApprovalRequest{ID: "12345678", PRURL: srv.URL + "/pull/7"}
	if st, err := d.PullState(context.Background(), cluster, a); err != nil || st != "merged" {
		t.Fatal(st, err)
	}
	a.ID = "other"
	if _, err := d.PullState(context.Background(), cluster, a); err == nil {
		t.Fatal("accepted unrelated PR")
	}
}
func TestCreateManifestPRFlow(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghp_test_token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/k8s-gitops/git/ref/heads/main":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]any{"sha": "abc123base"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/k8s-gitops/git/refs":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/kubeforge/approval-12345678"})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/repos/acme/k8s-gitops/contents/clusters/prod/payments/"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"content": map[string]any{"path": r.URL.Path}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/k8s-gitops/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   42,
				"html_url": "https://github.com/acme/k8s-gitops/pull/42",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cipher := crypto.NewCipher("test-encryption-key-32bytes-123456")
	encToken, err := cipher.Encrypt("ghp_test_token")
	if err != nil {
		t.Fatal(err)
	}

	cluster := &domain.Cluster{
		ID:            "cluster-prod",
		Name:          "prod-eu",
		Environment:   domain.EnvProd,
		ReadOnly:      true,
		DeliveryMode:  "gitops_pr",
		GitRepo:       "acme/k8s-gitops",
		GitBranch:     "main",
		GitPathPrefix: "clusters/prod",
		GitAPIBaseURL: srv.URL,
		GitTokenEnc:   encToken,
	}
	req := &domain.ApprovalRequest{
		ID:              "12345678-aaaa-bbbb",
		Namespace:       "payments",
		Summary:         "Deploy payment-api v2",
		ManifestYAML:    "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: payment-cfg\n",
		ReviewerComment: "LGTM via GitOps",
		ValidationNotes: "Valid: true",
	}

	d := gitops.NewDeliverer(cipher)
	res, err := d.CreateManifestPR(context.Background(), cluster, req)
	if err != nil {
		t.Fatalf("CreateManifestPR failed: %v", err)
	}
	if res.PRNumber != 42 || res.PRURL != "https://github.com/acme/k8s-gitops/pull/42" {
		t.Fatalf("unexpected PR result: %+v", res)
	}
	if len(calls) != 4 {
		t.Fatalf("expected 4 GitHub API calls, got %d: %v", len(calls), calls)
	}
}
