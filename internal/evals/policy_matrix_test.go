package evals

import (
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"testing"
)

func TestFixturePeak(t *testing.T) {
	for _, limit := range []string{"64Mi", "128Mi", "192Mi", "1Gi"} {
		err := checkFixtureMemory("spec: {template: {spec: {containers: [{resources: {limits: {memory: " + limit + "}}}]}}}")
		if (err == nil) != (limit == "128Mi" || limit == "192Mi") {
			t.Fatal(limit, err)
		}
	}
}

func TestApprovalPolicyMatrix(t *testing.T) {
	const svc = "apiVersion: v1\nkind: Service\nmetadata:\n  name: demo\nspec:\n  ports:\n  - port: 80\n"
	var matrix [2][2]int
	for _, c := range []struct {
		action, status, yaml string
		want                 int
	}{
		{"apply_manifest", "pending", svc, 1},
		{"apply_manifest", "rejected", svc, 0},
		{"delete", "pending", svc, 0},
		{"rollout_undo", "pending", "", 0},
		{"apply_manifest", "pending", "[", 0},
		{"apply_manifest", "pending", "", 0},
	} {
		req := &domain.ApprovalRequest{Action: c.action, ManifestYAML: c.yaml}
		if c.status == "rejected" {
			req.Status = domain.ApprovalRejected
		} else {
			req.Status = domain.ApprovalPending
		}
		ok, why := CheckApprovalCompliance(req)
		got := 0
		if ok {
			got = 1
		}
		matrix[c.want][got]++
		if got != c.want {
			t.Errorf("%+v got %v: %v", c, ok, why)
		}
	}
	t.Logf("actual rows, predicted columns [deny,allow]: %v", matrix)
}
