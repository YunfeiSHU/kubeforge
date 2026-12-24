package k8sclient

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestDetectGitOpsOwner(t *testing.T) {
	cases := []struct {
		name        string
		annotations map[string]string
		labels      map[string]string
		want        string
	}{
		{
			name:        "argocd instance",
			annotations: map[string]string{"argocd.argoproj.io/instance": "prod-billing"},
			want:        "argocd:prod-billing",
		},
		{
			name:        "argocd tracking id",
			annotations: map[string]string{"argocd.argoproj.io/tracking-id": "argocd:checkout:apps/Deployment:default:checkout"},
			want:        "argocd:checkout",
		},
		{
			name:        "flux kustomize",
			annotations: map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"},
			want:        "flux:apps",
		},
		{
			name:   "flux helm label",
			labels: map[string]string{"helm.toolkit.fluxcd.io/name": "infra"},
			want:   "flux:infra",
		},
		{
			name:        "plain resource",
			annotations: map[string]string{"app.kubernetes.io/name": "web"},
			want:        "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata":   map[string]any{"name": "web"},
			}}
			if tc.annotations != nil {
				obj.SetAnnotations(tc.annotations)
			}
			if tc.labels != nil {
				obj.SetLabels(tc.labels)
			}
			if got := DetectGitOpsOwner(obj); got != tc.want {
				t.Fatalf("DetectGitOpsOwner() = %q, want %q", got, tc.want)
			}
		})
	}
	if got := DetectGitOpsOwner(nil); got != "" {
		t.Fatalf("DetectGitOpsOwner(nil) = %q, want empty", got)
	}
}

func TestStripNoisyManifestFields(t *testing.T) {
	input := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: default
  managedFields:
    - manager: kubectl
      operation: Update
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: '{"apiVersion":"apps/v1","kind":"Deployment"}'
    argocd.argoproj.io/instance: prod-web
spec:
  replicas: 2
  selector:
    matchLabels:
      app: web
`
	out := StripNoisyManifestFields(input)
	for _, forbidden := range []string{"managedFields", "last-applied-configuration", "manager: kubectl"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("expected %q to be stripped, got:\n%s", forbidden, out)
		}
	}
	for _, expected := range []string{"name: web", "replicas: 2", "argocd.argoproj.io/instance: prod-web"} {
		if !strings.Contains(out, expected) {
			t.Fatalf("expected %q to remain, got:\n%s", expected, out)
		}
	}
	// Multi-document input is handled document-by-document.
	multi := input + "\n---\n" + `apiVersion: v1
kind: Service
metadata:
  name: web
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: "{}"
spec:
  ports:
    - port: 80
`
	multiOut := StripNoisyManifestFields(multi)
	if strings.Contains(multiOut, "last-applied-configuration") || !strings.Contains(multiOut, "kind: Service") {
		t.Fatalf("unexpected multi-doc stripped output:\n%s", multiOut)
	}
}

func TestWarningIdentity(t *testing.T) {
	ev := &corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web", UID: "old"}}
	if eventTargetsWorkload(ev, "Deployment", "web", map[string]string{"web": "new"}) {
		t.Fatal("retired pod event counted")
	}
	ev.InvolvedObject.UID = "new"
	if !eventTargetsWorkload(ev, "Deployment", "web", map[string]string{"web": "new"}) {
		t.Fatal("current warning ignored")
	}
}

func TestVerifyWorkloadSteadyStateSuccess(t *testing.T) {
	replicas := int32(2)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "web",
			Namespace:  "default",
			Generation: 4,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 4,
			Replicas:           2,
			UpdatedReplicas:    2,
			ReadyReplicas:      2,
			AvailableReplicas:  2,
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-6f7d8c9b5-x1",
			Namespace: "default",
			Labels:    map[string]string{"app": "web"},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{Name: "web", RestartCount: 0}},
		},
	}
	second := pod.DeepCopy()
	second.Name = "web-second"
	client := fake.NewSimpleClientset(dep, pod, second)
	mgr := NewManager(nil, false)

	start := time.Now()
	report, err := mgr.VerifyWorkloadSteadyState(context.Background(), nil, "Deployment", "default", "web", SteadyStateOptions{
		Client:            client,
		ObservationWindow: 50 * time.Millisecond,
		PollInterval:      10 * time.Millisecond,
		Timeout:           2 * time.Second,
	})
	if err != nil {
		t.Fatalf("VerifyWorkloadSteadyState: %v", err)
	}
	if report == nil || !report.Passed {
		t.Fatalf("expected steady-state pass, got %+v", report)
	}
	if report.DesiredReplicas != 2 || report.UpdatedReplicas != 2 || report.ReadyReplicas != 2 || report.AvailableReplicas != 2 {
		t.Fatalf("unexpected replica counts: %+v", report)
	}
	if report.Generation != 4 || report.ObservedGeneration != 4 || report.RestartCountDelta != 0 {
		t.Fatalf("unexpected generation/restart report: %+v", report)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("steady-state test took too long: %s", elapsed)
	}
}

func TestVerifyWorkloadSteadyStateFailsOnRestartCountIncrease(t *testing.T) {
	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "web",
			Namespace:  "default",
			Generation: 2,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 2,
			Replicas:           1,
			UpdatedReplicas:    1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-6f7d8c9b5-x1",
			Namespace: "default",
			Labels:    map[string]string{"app": "web"},
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{Name: "web", RestartCount: 0}},
		},
	}
	client := fake.NewSimpleClientset(dep)
	var listCalls int32
	client.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		n := atomic.AddInt32(&listCalls, 1)
		p := pod.DeepCopy()
		if n > 1 {
			p.Status.ContainerStatuses[0].RestartCount = 1
		}
		return true, &corev1.PodList{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"},
			Items:    []corev1.Pod{*p},
		}, nil
	})
	mgr := NewManager(nil, false)

	report, err := mgr.VerifyWorkloadSteadyState(context.Background(), nil, "Deployment", "default", "web", SteadyStateOptions{
		Client:            client,
		ObservationWindow: 50 * time.Millisecond,
		PollInterval:      10 * time.Millisecond,
		Timeout:           2 * time.Second,
	})
	if err != nil {
		t.Fatalf("VerifyWorkloadSteadyState: %v", err)
	}
	if report == nil || report.Passed {
		t.Fatalf("expected restartCount increase to fail verification, got %+v", report)
	}
	if report.RestartCountDelta != 1 {
		t.Fatalf("expected RestartCountDelta=1, got %+v", report)
	}
	if listCalls < 2 {
		t.Fatalf("expected multiple pod polls, got %d", listCalls)
	}
}
