package k8sclient

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	core "k8s.io/api/core/v1"
	disc "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

func TestApplyBoundToApprovedVersion(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{"kind": "Service", "apiVersion": "v1", "metadata": map[string]any{"name": "web", "namespace": "demo", "uid": "original", "resourceVersion": "17"}}}
	client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), live)
	writes := 0
	client.PrependReactor("patch", "services", func(a kt.Action) (bool, runtime.Object, error) {
		writes++
		var patch unstructured.Unstructured
		if err := json.Unmarshal(a.(kt.PatchAction).GetPatch(), &patch); err != nil {
			t.Fatal(err)
		}
		if patch.GetUID() != "original" || patch.GetResourceVersion() != "17" {
			t.Fatalf("missing write preconditions: %v", patch)
		}
		return true, live, nil
	})
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(live.GroupVersionKind(), meta.RESTScopeNamespace)
	m := NewManager(nil, false)
	m.bundles["test"] = &clusterBundle{dynamic: client, mapper: mapper}
	c := domain.Cluster{ID: "test", Environment: domain.EnvDev}
	a := domain.ApprovalRequest{Status: domain.ApprovalExecuting, ClusterID: c.ID, Namespace: "demo", TargetName: "web", TargetKind: "Service", TargetUID: "original", TargetResourceVersion: "17", DeliveryChannel: "direct_apply", ManifestYAML: "apiVersion: v1\nkind: Service\nmetadata: {name: web}"}
	for _, tc := range []string{"readonly", "prod", "gitops", "uid", "rv", "namespace", "pending"} {
		b, d := a, c
		switch tc {
		case "readonly":
			d.ReadOnly = true
		case "prod":
			d.Environment = domain.EnvProd
		case "gitops":
			d.DeliveryMode = "gitops_pr"
		case "uid":
			b.TargetUID = "replaced"
		case "rv":
			b.TargetResourceVersion = "16"
		case "namespace":
			b.Namespace = "other"
		case "pending":
			b.Status = domain.ApprovalPending
		}
		if _, err := m.ApplyApproved(context.Background(), &d, &b); err == nil || writes != 0 {
			t.Fatalf("%s not blocked", tc)
		}
	}
	if _, err := m.ApplyApproved(context.Background(), &c, &a); err != nil || writes != 1 {
		t.Fatalf("writes=%d err=%v", writes, err)
	}
}

func TestServiceChecksEndpointPodIdentity(t *testing.T) {
	yes := true
	svc := &core.Service{ObjectMeta: v1.ObjectMeta{Name: "web", Namespace: "n", UID: "svc"}, Spec: core.ServiceSpec{Selector: map[string]string{"app": "web"}}}
	p := &core.Pod{ObjectMeta: v1.ObjectMeta{Name: "pod", Namespace: "n", UID: "pod", Labels: svc.Spec.Selector}, Status: core.PodStatus{Conditions: []core.PodCondition{{Type: core.PodReady, Status: core.ConditionTrue}}}}
	sl := &disc.EndpointSlice{ObjectMeta: v1.ObjectMeta{Name: "web-a", Namespace: "n", Labels: map[string]string{disc.LabelServiceName: "web"}, OwnerReferences: []v1.OwnerReference{{UID: "svc", Controller: &yes}}}, Endpoints: []disc.Endpoint{{Addresses: []string{"10.0.0.1"}, Conditions: disc.EndpointConditions{Ready: &yes}, TargetRef: &core.ObjectReference{Namespace: "n", Name: "pod", Kind: "Pod", UID: "pod"}}}}
	for _, want := range []bool{true, false} {
		if !want {
			sl.Endpoints[0].TargetRef.UID = "stale"
		}
		opts := SteadyStateOptions{Client: fake.NewSimpleClientset(svc, p, sl), ObservationWindow: time.Millisecond, Timeout: 50 * time.Millisecond, PollInterval: time.Millisecond}
		r, err := NewManager(nil, false).VerifyWorkloadSteadyState(context.Background(), nil, "Service", "n", "web", opts)
		if err != nil || r.Passed != want {
			t.Fatalf("want %t got %+v err=%v", want, r, err)
		}
	}
}
