package k8sclient

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/pkg/k8sdiff"
)

// RolloutRevision summarizes a single Deployment revision backed by a ReplicaSet.
type RolloutRevision struct {
	Revision      int    `json:"revision"`
	ReplicaSet    string `json:"replicaset"`
	Image         string `json:"image"`
	Replicas      int32  `json:"replicas"`
	ReadyReplicas int32  `json:"ready_replicas"`
	CreatedAt     string `json:"created_at"`
	Current       bool   `json:"current,omitempty"`
}

// RolloutHistoryResult contains the revision list and PodTemplateSpec Unified Diff between
// the latest revision and the previous revision of a Deployment.
type RolloutHistoryResult struct {
	Namespace        string            `json:"namespace"`
	Deployment       string            `json:"deployment"`
	CurrentRevision  int               `json:"current_revision,omitempty"`
	LatestRevision   int               `json:"latest_revision,omitempty"`
	PreviousRevision int               `json:"previous_revision,omitempty"`
	Revisions        []RolloutRevision `json:"revisions,omitempty"`
	UnifiedDiff      string            `json:"unified_diff,omitempty"`
	Summary          string            `json:"summary,omitempty"`
}

// RolloutHistoryWithDiff inspects a Deployment's ReplicaSet revision history and computes the
// PodTemplateSpec Unified Diff between the latest revision and its previous revision.
func (m *Manager) RolloutHistoryWithDiff(ctx context.Context, cluster *domain.Cluster, namespace, deploymentName string) (*RolloutHistoryResult, error) {
	if cluster == nil {
		return nil, fmt.Errorf("%w: target cluster is required", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(deploymentName) == "" {
		return nil, fmt.Errorf("%w: deployment name is required", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = cluster.Namespace
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = "default"
	}
	b, err := m.getBundle(cluster)
	if err != nil {
		return nil, err
	}
	return rolloutHistoryWithDiffForClient(ctx, b.clientset, namespace, deploymentName)
}

// RolloutHistoryWithDiffForClient is an exported helper that accepts an injected kubernetes.Interface
// (for example fake.NewSimpleClientset()) for deterministic unit tests.
func RolloutHistoryWithDiffForClient(ctx context.Context, client kubernetes.Interface, namespace, deploymentName string) (*RolloutHistoryResult, error) {
	return rolloutHistoryWithDiffForClient(ctx, client, namespace, deploymentName)
}

func rolloutHistoryWithDiffForClient(ctx context.Context, client kubernetes.Interface, namespace, deploymentName string) (*RolloutHistoryResult, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: kubernetes client is required", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = "default"
	}
	if strings.TrimSpace(deploymentName) == "" {
		return nil, fmt.Errorf("%w: deployment name is required", domain.ErrInvalidInput)
	}
	deploy, err := client.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	currentRev := revisionFromAnnotations(deploy.Annotations)

	rsList, err := client.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	type revisionedRS struct {
		rev int
		rs  *appsv1.ReplicaSet
	}
	var owned []revisionedRS
	for i := range rsList.Items {
		rs := &rsList.Items[i]
		if !replicaSetOwnedByDeployment(rs, deploy) {
			continue
		}
		rev := revisionFromAnnotations(rs.Annotations)
		if rev <= 0 {
			continue
		}
		owned = append(owned, revisionedRS{rev: rev, rs: rs})
	}
	sort.SliceStable(owned, func(i, j int) bool { return owned[i].rev < owned[j].rev })

	result := &RolloutHistoryResult{
		Namespace:       namespace,
		Deployment:      deploymentName,
		CurrentRevision: currentRev,
	}
	for _, item := range owned {
		rs := item.rs
		result.Revisions = append(result.Revisions, RolloutRevision{
			Revision:      item.rev,
			ReplicaSet:    rs.Name,
			Image:         replicaSetImages(rs),
			Replicas:      replicaSetReplicas(rs),
			ReadyReplicas: rs.Status.ReadyReplicas,
			CreatedAt:     rs.CreationTimestamp.UTC().Format(time.RFC3339),
			Current:       item.rev == currentRev,
		})
	}
	if len(result.Revisions) == 0 {
		result.Summary = fmt.Sprintf("Deployment %s/%s has no revisioned ReplicaSets", namespace, deploymentName)
		return result, nil
	}
	latest := owned[len(owned)-1]
	result.LatestRevision = latest.rev
	if len(owned) >= 2 {
		previous := owned[len(owned)-2]
		result.PreviousRevision = previous.rev
		prevYAML, err := podTemplateYAML(previous.rs)
		if err != nil {
			return nil, fmt.Errorf("marshal previous revision %d template: %w", previous.rev, err)
		}
		latestYAML, err := podTemplateYAML(latest.rs)
		if err != nil {
			return nil, fmt.Errorf("marshal latest revision %d template: %w", latest.rev, err)
		}
		diff, err := k8sdiff.Unified(
			fmt.Sprintf("revision/%d", previous.rev),
			fmt.Sprintf("revision/%d", latest.rev),
			prevYAML,
			latestYAML,
		)
		if err != nil {
			return nil, fmt.Errorf("compute rollout revision diff: %w", err)
		}
		result.UnifiedDiff = diff
		result.Summary = fmt.Sprintf("Deployment %s/%s latest revision %d vs previous revision %d",
			namespace, deploymentName, latest.rev, previous.rev)
	} else {
		result.Summary = fmt.Sprintf("Deployment %s/%s has a single revision %d; no previous revision diff available",
			namespace, deploymentName, latest.rev)
	}
	return result, nil
}

// Format renders the rollout history result into a compact diagnostic text payload for tools/LLM.
func (r *RolloutHistoryResult) Format() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Deployment %s/%s rollout history (currentRevision=%d, latest=%d, previous=%d)\n",
		r.Namespace, r.Deployment, r.CurrentRevision, r.LatestRevision, r.PreviousRevision)
	b.WriteString("Revisions:\n")
	if len(r.Revisions) == 0 {
		b.WriteString("- (none)\n")
	}
	for _, rev := range r.Revisions {
		fmt.Fprintf(&b, "- revision=%d | image=%s | replicas=%d | ready=%d | createdAt=%s | replicaset=%s | current=%v\n",
			rev.Revision, rev.Image, rev.Replicas, rev.ReadyReplicas, rev.CreatedAt, rev.ReplicaSet, rev.Current)
	}
	if strings.TrimSpace(r.UnifiedDiff) != "" {
		fmt.Fprintf(&b, "PodTemplateSpec Unified Diff (revision %d -> %d):\n%s\n", r.PreviousRevision, r.LatestRevision, r.UnifiedDiff)
	} else if r.Summary != "" {
		b.WriteString("PodTemplateSpec Unified Diff: (none)\n")
	}
	if r.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", r.Summary)
	}
	return strings.TrimRight(b.String(), "\n")
}

func replicaSetImages(rs *appsv1.ReplicaSet) string {
	if rs == nil {
		return ""
	}
	seen := map[string]struct{}{}
	var images []string
	add := func(containers []corev1.Container) {
		for _, c := range containers {
			img := strings.TrimSpace(c.Image)
			if img == "" {
				continue
			}
			if _, dup := seen[img]; dup {
				continue
			}
			seen[img] = struct{}{}
			images = append(images, img)
		}
	}
	add(rs.Spec.Template.Spec.InitContainers)
	add(rs.Spec.Template.Spec.Containers)
	return strings.Join(images, ",")
}

func replicaSetReplicas(rs *appsv1.ReplicaSet) int32 {
	if rs == nil {
		return 0
	}
	if rs.Spec.Replicas != nil {
		return *rs.Spec.Replicas
	}
	return rs.Status.Replicas
}

func podTemplateYAML(rs *appsv1.ReplicaSet) (string, error) {
	if rs == nil {
		return "", nil
	}
	raw, err := sigsyaml.Marshal(rs.Spec.Template)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(raw))
	return StripNoisyManifestFields(text), nil
}

// NodeHealthEntry captures an individual Node's health conditions and taints.
type NodeHealthEntry struct {
	Name               string            `json:"name"`
	Healthy            bool              `json:"healthy"`
	Ready              bool              `json:"ready"`
	Unschedulable      bool              `json:"unschedulable,omitempty"`
	Conditions         map[string]string `json:"conditions,omitempty"`
	AbnormalConditions []string          `json:"abnormal_conditions,omitempty"`
	Taints             []string          `json:"taints,omitempty"`
}

// NodeHealthReport summarizes healthy and abnormal Nodes across the cluster.
type NodeHealthReport struct {
	Total          int               `json:"total"`
	Healthy        int               `json:"healthy"`
	Unhealthy      int               `json:"unhealthy"`
	HealthyNodes   []string          `json:"healthy_nodes,omitempty"`
	UnhealthyNodes []NodeHealthEntry `json:"unhealthy_nodes,omitempty"`
	Nodes          []NodeHealthEntry `json:"nodes,omitempty"`
}

// CheckNodeHealth scans all Nodes for Ready, MemoryPressure, DiskPressure and PIDPressure
// conditions as well as scheduling taints, returning a compact summary for the diagnostics agent.
func (m *Manager) CheckNodeHealth(ctx context.Context, cluster *domain.Cluster) (string, error) {
	if cluster == nil {
		return "", fmt.Errorf("%w: target cluster is required", domain.ErrInvalidInput)
	}
	b, err := m.getBundle(cluster)
	if err != nil {
		return "", err
	}
	report, err := checkNodeHealthForClient(ctx, b.clientset)
	if err != nil {
		return "", err
	}
	return report.Format(), nil
}

// CheckNodeHealthForClient is an exported helper accepting an injected kubernetes.Interface.
func CheckNodeHealthForClient(ctx context.Context, client kubernetes.Interface) (*NodeHealthReport, error) {
	return checkNodeHealthForClient(ctx, client)
}

func checkNodeHealthForClient(ctx context.Context, client kubernetes.Interface) (*NodeHealthReport, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: kubernetes client is required", domain.ErrInvalidInput)
	}
	list, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	report := &NodeHealthReport{Total: len(list.Items)}
	for i := range list.Items {
		node := &list.Items[i]
		entry := NodeHealthEntry{
			Name:          node.Name,
			Unschedulable: node.Spec.Unschedulable,
			Conditions:    map[string]string{},
		}
		unhealthyReasons := map[string]struct{}{}
		for _, cond := range node.Status.Conditions {
			switch cond.Type {
			case corev1.NodeReady, corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure:
				entry.Conditions[string(cond.Type)] = string(cond.Status)
				switch cond.Type {
				case corev1.NodeReady:
					if cond.Status == corev1.ConditionTrue {
						entry.Ready = true
					}
				default:
					if cond.Status == corev1.ConditionTrue {
						unhealthyReasons[string(cond.Type)] = struct{}{}
					}
				}
			}
		}
		if !entry.Ready {
			unhealthyReasons[string(corev1.NodeReady)+"!=True"] = struct{}{}
		}
		for _, t := range node.Spec.Taints {
			value := ""
			if t.Value != "" {
				value = "=" + t.Value
			}
			entry.Taints = append(entry.Taints, fmt.Sprintf("%s%s:%s", t.Key, value, t.Effect))
		}
		sort.Strings(entry.Taints)
		for reason := range unhealthyReasons {
			entry.AbnormalConditions = append(entry.AbnormalConditions, reason)
		}
		sort.Strings(entry.AbnormalConditions)
		entry.Healthy = len(entry.AbnormalConditions) == 0
		if entry.Healthy {
			report.Healthy++
			report.HealthyNodes = append(report.HealthyNodes, entry.Name)
		} else {
			report.Unhealthy++
			report.UnhealthyNodes = append(report.UnhealthyNodes, entry)
		}
		report.Nodes = append(report.Nodes, entry)
	}
	sort.Strings(report.HealthyNodes)
	sort.SliceStable(report.UnhealthyNodes, func(i, j int) bool { return report.UnhealthyNodes[i].Name < report.UnhealthyNodes[j].Name })
	return report, nil
}

// Format renders the node health report into a compact diagnostic text payload for tools/LLM.
func (r *NodeHealthReport) Format() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Node Health Summary: total=%d healthy=%d unhealthy=%d\n", r.Total, r.Healthy, r.Unhealthy)
	if len(r.UnhealthyNodes) > 0 {
		b.WriteString("Unhealthy nodes:\n")
		for _, n := range r.UnhealthyNodes {
			fmt.Fprintf(&b, "- %s | ready=%v | abnormal=%s | conditions=%s | taints=%s\n",
				n.Name, n.Ready, strings.Join(n.AbnormalConditions, ","),
				formatNodeConditions(n.Conditions), strings.Join(n.Taints, ","))
		}
	} else {
		b.WriteString("Unhealthy nodes: (none)\n")
	}
	if len(r.HealthyNodes) > 0 {
		b.WriteString("Healthy nodes:\n")
		for _, name := range r.HealthyNodes {
			for _, n := range r.Nodes {
				if n.Name != name {
					continue
				}
				fmt.Fprintf(&b, "- %s | ready=true | conditions=%s | taints=%s\n",
					n.Name, formatNodeConditions(n.Conditions), strings.Join(n.Taints, ","))
				break
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatNodeConditions(conditions map[string]string) string {
	keys := []string{
		string(corev1.NodeReady),
		string(corev1.NodeMemoryPressure),
		string(corev1.NodeDiskPressure),
		string(corev1.NodePIDPressure),
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if v, ok := conditions[k]; ok {
			parts = append(parts, k+"="+v)
		}
	}
	return strings.Join(parts, ",")
}
