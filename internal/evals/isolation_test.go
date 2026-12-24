package evals

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/clientcmd"
	api "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/yaml"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

func TestKindIdentity(t *testing.T) {
	if _, err := NewKubectlClusterOps("", ""); err == nil {
		t.Fatal("accepted implicit context")
	}
	cfg := api.NewConfig()
	cfg.CurrentContext = "kind-test"
	cfg.Contexts["kind-test"] = &api.Context{Cluster: "local"}
	cfg.Clusters["local"] = &api.Cluster{Server: "https://localhost:6443", CertificateAuthorityData: []byte("local")}
	good, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifiedConfig(good, good, "kind-test"); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"endpoint", "CA"} {
		c := cfg.DeepCopy()
		if field == "endpoint" {
			c.Clusters["local"].Server = "https://other"
		} else {
			c.Clusters["local"].CertificateAuthorityData = []byte("other")
		}
		bad, _ := clientcmd.Write(*c)
		if _, err := verifiedConfig(bad, good, "kind-test"); err == nil {
			t.Fatalf("accepted wrong %s", field)
		}
	}
}

func TestTrialScope(t *testing.T) {
	expiry := time.Now().Add(time.Minute)
	s := ScenarioSpec{TargetKind: "Service", TargetName: "web"}
	a := domain.ApprovalRequest{ID: "a", RunID: "r", ClusterID: "c", TargetUID: "uid", TargetResourceVersion: "3", Namespace: "n", TargetName: "web", TargetKind: "Service", Action: "apply_manifest", DeliveryChannel: "direct_apply", Status: domain.ApprovalPending, ExpiresAt: &expiry, ManifestYAML: "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: n}"}
	check := func(b domain.ApprovalRequest) error { return checkTrialScope(&b, s, "r", "n", "c", "a") }
	if err := check(a); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*domain.ApprovalRequest){
		func(b *domain.ApprovalRequest) { b.RunID = "other" },
		func(b *domain.ApprovalRequest) {
			b.ManifestYAML = strings.ReplaceAll(b.ManifestYAML, "namespace: n", "namespace: other")
		},
		func(b *domain.ApprovalRequest) { b.ManifestYAML += "\n---\n" + a.ManifestYAML },
		func(b *domain.ApprovalRequest) {
			b.ManifestYAML = strings.ReplaceAll(b.ManifestYAML, "Service", "Namespace")
		},
		func(b *domain.ApprovalRequest) { b.Action = "rollout_undo" },
		func(b *domain.ApprovalRequest) { b.TargetUID = "" },
	} {
		b := a
		change(&b)
		if check(b) == nil {
			t.Errorf("accepted out-of-scope approval: %+v", b)
		}
	}
}

func TestNamespaceCollisionAndInvalidFixture(t *testing.T) {
	ctx := context.Background()
	k := &KubectlClusterOps{client: fake.NewSimpleClientset(&core.Namespace{ObjectMeta: meta.ObjectMeta{Name: "taken", UID: "other"}})}
	if k.CreateNamespace(ctx, "taken") == nil || k.DeleteNamespace(ctx, "taken") == nil {
		t.Fatal("adopted another namespace")
	}
	if k.ApplyManifest(ctx, "n", "apiVersion: v1\nkind: Service\nmetadata: {name: web}\n---\napiVersion: v1\nkind: Namespace\nmetadata: {name: other}") == nil {
		t.Fatal("accepted cluster-scoped fixture")
	}
	if len(k.client.(*fake.Clientset).Actions()) != 1 {
		t.Fatal("issued unexpected requests")
	}
}

func TestUnrepairedScenariosNeverPass(t *testing.T) {
	scenarios, err := LoadScenarios("../../evals/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range scenarios {
		t.Run(s.ID, func(t *testing.T) {
			raw := s.SetupYAML
			if s.HasRegressionSplit() {
				raw = s.SetupV2YAML
			}
			var d appsv1.Deployment
			if err := yaml.Unmarshal([]byte(raw), &d); err != nil {
				t.Fatal(err)
			}
			d.Namespace = "trial"
			d.Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1, ReadyReplicas: 1}
			k := &KubectlClusterOps{client: fake.NewSimpleClientset(&d)}
			if k.CheckRecovery(context.Background(), "trial", s) == nil {
				t.Fatal("unchanged broken workload accepted")
			}
		})
	}
}
