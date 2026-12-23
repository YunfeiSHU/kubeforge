package k8sclient

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func int32Ptr(v int32) *int32 { return &v }
func mustQuantity(v string) resource.Quantity {
	return resource.MustParse(v)
}

func makeRevisionedDeployment() (*appsv1.Deployment, *appsv1.ReplicaSet, *appsv1.ReplicaSet) {
	createdV1 := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	createdV2 := metav1.NewTime(time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC))

	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "checkout",
			Namespace:   "default",
			UID:         "deploy-uid-1",
			Annotations: map[string]string{deploymentRevisionAnnot: "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: int32Ptr(2),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "checkout",
					Image: "ghcr.io/example/checkout:1.2.3",
					Env:   []corev1.EnvVar{{Name: "APP_ENV", Value: "NEW_ENV_VALUE"}},
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceMemory: mustQuantity("512Mi")},
					},
				}}},
			},
		},
	}

	rsV1 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "checkout-rs-v1",
			Namespace:         "default",
			Annotations:       map[string]string{deploymentRevisionAnnot: "1"},
			CreationTimestamp: createdV1,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "checkout",
				UID:        "deploy-uid-1",
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: int32Ptr(0),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "checkout",
					Image: "ghcr.io/example/checkout:1.2.2",
					Env:   []corev1.EnvVar{{Name: "APP_ENV", Value: "OLD_ENV_VALUE"}},
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceMemory: mustQuantity("128Mi")},
					},
				}}},
			},
		},
		Status: appsv1.ReplicaSetStatus{Replicas: 0, ReadyReplicas: 0},
	}
	rsV2 := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "checkout-rs-v2",
			Namespace:         "default",
			Annotations:       map[string]string{deploymentRevisionAnnot: "2"},
			CreationTimestamp: createdV2,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "checkout",
				UID:        "deploy-uid-1",
			}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: int32Ptr(2),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "checkout",
					Image: "ghcr.io/example/checkout:1.2.3",
					Env:   []corev1.EnvVar{{Name: "APP_ENV", Value: "NEW_ENV_VALUE"}},
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceMemory: mustQuantity("512Mi")},
					},
				}}},
			},
		},
		Status: appsv1.ReplicaSetStatus{Replicas: 2, ReadyReplicas: 2},
	}
	return deploy, rsV1, rsV2
}

func TestRolloutHistoryWithDiffProducesRevisionDiff(t *testing.T) {
	deploy, rsV1, rsV2 := makeRevisionedDeployment()
	unrelated := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "other-rs",
			Namespace:   "default",
			Annotations: map[string]string{deploymentRevisionAnnot: "9"},
		},
	}
	client := fake.NewSimpleClientset(deploy, rsV1, rsV2, unrelated)

	res, err := rolloutHistoryWithDiffForClient(context.Background(), client, "default", "checkout")
	if err != nil {
		t.Fatalf("rolloutHistoryWithDiffForClient: %v", err)
	}
	if len(res.Revisions) != 2 {
		t.Fatalf("expected 2 revisioned ReplicaSets, got %d: %+v", len(res.Revisions), res.Revisions)
	}
	if res.LatestRevision != 2 || res.PreviousRevision != 1 || res.CurrentRevision != 2 {
		t.Fatalf("unexpected revision ordering: latest=%d previous=%d current=%d",
			res.LatestRevision, res.PreviousRevision, res.CurrentRevision)
	}
	if res.Revisions[0].Revision != 1 || res.Revisions[1].Revision != 2 {
		t.Fatalf("revisions should be sorted ascending by integer revision: %+v", res.Revisions)
	}
	if res.Revisions[0].Image != "ghcr.io/example/checkout:1.2.2" || res.Revisions[1].Image != "ghcr.io/example/checkout:1.2.3" {
		t.Fatalf("unexpected revision images: %+v", res.Revisions)
	}
	if res.Revisions[0].Replicas != 0 || res.Revisions[1].Replicas != 2 || res.Revisions[1].ReadyReplicas != 2 {
		t.Fatalf("unexpected revision replica counts: %+v", res.Revisions)
	}
	if res.Revisions[0].CreatedAt == "" || res.Revisions[1].CreatedAt == "" {
		t.Fatalf("expected createdAt metadata populated: %+v", res.Revisions)
	}
	if !res.Revisions[1].Current || res.Revisions[0].Current {
		t.Fatalf("expected only latest revision marked current: %+v", res.Revisions)
	}

	diff := res.UnifiedDiff
	if !strings.Contains(diff, "revision/1") || !strings.Contains(diff, "revision/2") {
		t.Fatalf("expected unified diff headers for both revisions, got:\n%s", diff)
	}
	for _, expected := range []string{
		"ghcr.io/example/checkout:1.2.2",
		"ghcr.io/example/checkout:1.2.3",
		"OLD_ENV_VALUE",
		"NEW_ENV_VALUE",
		"128Mi",
		"512Mi",
	} {
		if !strings.Contains(diff, expected) {
			t.Fatalf("expected PodTemplateSpec diff to contain %q, got:\n%s", expected, diff)
		}
	}
	formatted := res.Format()
	if !strings.Contains(formatted, "revision=1") || !strings.Contains(formatted, "revision=2") ||
		!strings.Contains(formatted, "PodTemplateSpec Unified Diff") {
		t.Fatalf("unexpected formatted rollout history:\n%s", formatted)
	}
}

func TestCheckNodeHealthDetectsMemoryPressureNode(t *testing.T) {
	healthyNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-healthy"},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse},
				{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse},
				{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse},
			},
		},
	}
	pressureNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-memory-pressure"},
		Spec: corev1.NodeSpec{
			Taints: []corev1.Taint{{Key: "node.kubernetes.io/memory-pressure", Effect: corev1.TaintEffectNoSchedule}},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue},
				{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse},
				{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse},
			},
		},
	}
	client := fake.NewSimpleClientset(healthyNode, pressureNode)

	report, err := checkNodeHealthForClient(context.Background(), client)
	if err != nil {
		t.Fatalf("checkNodeHealthForClient: %v", err)
	}
	if report.Total != 2 || report.Healthy != 1 || report.Unhealthy != 1 {
		t.Fatalf("unexpected node health counts: %+v", report)
	}
	if len(report.UnhealthyNodes) != 1 || report.UnhealthyNodes[0].Name != "node-memory-pressure" {
		t.Fatalf("expected MemoryPressure node flagged unhealthy, got %+v", report.UnhealthyNodes)
	}
	entry := report.UnhealthyNodes[0]
	if entry.Healthy || !entry.Ready || entry.Conditions[string(corev1.NodeMemoryPressure)] != string(corev1.ConditionTrue) {
		t.Fatalf("unexpected unhealthy node entry: %+v", entry)
	}
	if len(entry.AbnormalConditions) == 0 || !strings.Contains(strings.Join(entry.AbnormalConditions, ","), "MemoryPressure") {
		t.Fatalf("expected MemoryPressure abnormal condition, got %+v", entry.AbnormalConditions)
	}
	if len(entry.Taints) != 1 || !strings.Contains(entry.Taints[0], "memory-pressure") {
		t.Fatalf("expected node taint collected, got %+v", entry.Taints)
	}
	formatted := report.Format()
	if !strings.Contains(formatted, "node-memory-pressure") || !strings.Contains(formatted, "MemoryPressure=True") {
		t.Fatalf("unexpected formatted node health summary:\n%s", formatted)
	}
}
