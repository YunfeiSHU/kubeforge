package k8sclient

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

const (
	annotationArgoCDInstance  = "argocd.argoproj.io/instance"
	annotationArgoCDTracking  = "argocd.argoproj.io/tracking-id"
	annotationFluxKustomize   = "kustomize.toolkit.fluxcd.io/name"
	annotationFluxHelm        = "helm.toolkit.fluxcd.io/name"
	annotationLastApplied     = "kubectl.kubernetes.io/last-applied-configuration"
	deploymentRevisionAnnot   = "deployment.kubernetes.io/revision"
	defaultSteadyWindow       = 20 * time.Second
	defaultSteadyPollInterval = 250 * time.Millisecond
)

// DetectGitOpsOwner inspects Kubernetes metadata for Argo CD / Flux ownership markers.
// It returns a normalized identifier such as "argocd:prod-billing" or "flux:apps".
func DetectGitOpsOwner(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	metadataKeys := []func() map[string]string{
		func() map[string]string { return obj.GetAnnotations() },
		func() map[string]string { return obj.GetLabels() },
	}
	for _, getKV := range metadataKeys {
		kv := getKV()
		if len(kv) == 0 {
			continue
		}
		if v := strings.TrimSpace(kv[annotationArgoCDInstance]); v != "" {
			return "argocd:" + v
		}
		if v := strings.TrimSpace(kv[annotationArgoCDTracking]); v != "" {
			return "argocd:" + argoAppFromTrackingID(v)
		}
		if v := strings.TrimSpace(kv[annotationFluxKustomize]); v != "" {
			return "flux:" + v
		}
		if v := strings.TrimSpace(kv[annotationFluxHelm]); v != "" {
			return "flux:" + v
		}
	}
	return ""
}

func argoAppFromTrackingID(raw string) string {
	parts := strings.Split(raw, ":")
	if len(parts) >= 2 && strings.EqualFold(strings.TrimSpace(parts[0]), "argocd") {
		if app := strings.TrimSpace(parts[1]); app != "" {
			return app
		}
	}
	if len(parts) > 0 {
		return strings.TrimSpace(parts[0])
	}
	return raw
}

// StripNoisyManifestFields removes server-managed metadata noise from a YAML manifest:
// metadata.managedFields and the kubectl last-applied-configuration annotation.
func StripNoisyManifestFields(yamlText string) string {
	if strings.TrimSpace(yamlText) == "" {
		return yamlText
	}
	docs, err := manifest.SplitYAMLDocuments(yamlText)
	if err != nil || len(docs) == 0 {
		return yamlText
	}
	cleaned := make([]string, 0, len(docs))
	for _, doc := range docs {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil || obj == nil {
			cleaned = append(cleaned, strings.TrimSpace(doc))
			continue
		}
		if meta, ok := obj["metadata"].(map[string]any); ok {
			delete(meta, "managedFields")
			if ann, ok := meta["annotations"].(map[string]any); ok {
				delete(ann, annotationLastApplied)
				if len(ann) == 0 {
					delete(meta, "annotations")
				}
			}
		}
		out, err := yaml.Marshal(obj)
		if err != nil {
			cleaned = append(cleaned, strings.TrimSpace(doc))
			continue
		}
		trimmed := strings.TrimSpace(string(out))
		if trimmed != "" && trimmed != "{}" && trimmed != "null" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return ""
	}
	return strings.Join(cleaned, "\n---\n")
}

// DryRunDiff is kept as a friendly alias for callers migrating from the pre-incident API.
func (m *Manager) DryRunDiff(ctx context.Context, c *domain.Cluster, defaultNamespace, manifestYAML string) (*DryRunResult, error) {
	return m.DryRunAndDiff(ctx, c, defaultNamespace, manifestYAML)
}

// DryRunDiffWithMetadata runs the SSA dry-run diff and returns target identity, resourceVersion
// anchor and GitOps ownership metadata alongside the YAML/diff payloads.
func (m *Manager) DryRunDiffWithMetadata(ctx context.Context, c *domain.Cluster, defaultNamespace, manifestYAML string) (*DryRunResult, error) {
	res, err := m.DryRunAndDiff(ctx, c, defaultNamespace, manifestYAML)
	if err != nil {
		return nil, err
	}
	if res != nil && res.GitOpsManagedBy == "" {
		if docs, splitErr := manifest.SplitYAMLDocuments(manifestYAML); splitErr == nil && len(docs) > 0 {
			var obj unstructured.Unstructured
			if err := yaml.Unmarshal([]byte(docs[0]), &obj.Object); err == nil {
				res.GitOpsManagedBy = DetectGitOpsOwner(&obj)
			}
		}
	}
	return res, nil
}

// GetResourceVersion reads the live resourceVersion of a target object for drift protection.
func (m *Manager) GetResourceVersion(ctx context.Context, c *domain.Cluster, kind, namespace, name string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("%w: target cluster is required", domain.ErrInvalidInput)
	}
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("%w: resource name is required", domain.ErrInvalidInput)
	}
	b, err := m.getBundle(c)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = c.Namespace
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = "default"
	}
	mapping, err := m.resolveDynamicMapping(b, kind)
	if err != nil {
		return "", fmt.Errorf("resolve resource %q: %w", kind, err)
	}
	var dr interface {
		Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error)
	}
	if mapping.Scope.Name() == "namespace" {
		dr = b.dynamic.Resource(mapping.Resource).Namespace(namespace)
	} else {
		dr = b.dynamic.Resource(mapping.Resource)
	}
	obj, err := dr.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return obj.GetResourceVersion(), nil
}

// UndoManifest materializes the selected historical template without modifying the cluster.
func (m *Manager) UndoManifest(ctx context.Context, c *domain.Cluster, kind, namespace, name string, revision int) (string, error) {
	if c == nil {
		return "", fmt.Errorf("%w: target cluster is required", domain.ErrInvalidInput)
	}
	normalized := normalizeWorkloadKind(kind)
	if normalized != "Deployment" {
		return "", fmt.Errorf("%w: RolloutUndo only supports Deployment, got %q", domain.ErrInvalidInput, kind)
	}
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("%w: deployment name is required", domain.ErrInvalidInput)
	}
	b, err := m.getBundle(c)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = c.Namespace
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = "default"
	}
	depClient := b.clientset.AppsV1().Deployments(namespace)
	deploy, err := depClient.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	currentRev := revisionFromAnnotations(deploy.Annotations)

	rsList, err := b.clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", err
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
	if len(owned) == 0 {
		return "", fmt.Errorf("deployment %s/%s has no revisioned ReplicaSets", namespace, name)
	}
	sort.Slice(owned, func(i, j int) bool { return owned[i].rev > owned[j].rev })

	var target *revisionedRS
	if currentRev <= 0 || revision < 0 {
		return "", fmt.Errorf("invalid deployment revision")
	}
	for i := range owned {
		if owned[i].rev < currentRev && (revision == 0 || revision == owned[i].rev) && metav1.IsControlledBy(owned[i].rs, deploy) {
			target = &owned[i]
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("deployment %s/%s has no previous revision to roll back to (current=%d)", namespace, name, currentRev)
	}
	updated := deploy.DeepCopy()
	updated.Spec.Template = *target.rs.Spec.Template.DeepCopy()
	delete(updated.Spec.Template.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	updated.APIVersion = "apps/v1"
	updated.Kind = "Deployment"
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(updated)
	if err != nil {
		return "", err
	}
	return sanitizeForDiff(&unstructured.Unstructured{Object: obj}), nil
}

func revisionFromAnnotations(annotations map[string]string) int {
	if len(annotations) == 0 {
		return 0
	}
	raw := strings.TrimSpace(annotations[deploymentRevisionAnnot])
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func replicaSetOwnedByDeployment(rs *appsv1.ReplicaSet, deploy *appsv1.Deployment) bool {
	if rs == nil || deploy == nil {
		return false
	}
	if deploy.UID != "" {
		for _, ref := range rs.OwnerReferences {
			if ref.UID == deploy.UID {
				return true
			}
		}
	}
	for _, ref := range rs.OwnerReferences {
		if strings.EqualFold(ref.Kind, "Deployment") && ref.Name == deploy.Name {
			return true
		}
	}
	return false
}

// SteadyStateOptions configures post-fix workload verification. Client can be injected
// with fake.NewSimpleClientset() in unit tests.
type SteadyStateOptions struct {
	Client            kubernetes.Interface
	ObservationWindow time.Duration
	PollInterval      time.Duration
	Timeout           time.Duration
}

// SteadyStateReport is the structured outcome of VerifyWorkloadSteadyState.
type SteadyStateReport struct {
	Passed                 bool     `json:"passed"`
	Summary                string   `json:"summary"`
	TargetKind             string   `json:"target_kind,omitempty"`
	TargetName             string   `json:"target_name,omitempty"`
	DesiredReplicas        int      `json:"desired_replicas,omitempty"`
	UpdatedReplicas        int      `json:"updated_replicas,omitempty"`
	ReadyReplicas          int      `json:"ready_replicas,omitempty"`
	AvailableReplicas      int      `json:"available_replicas,omitempty"`
	Generation             int64    `json:"generation,omitempty"`
	ObservedGeneration     int64    `json:"observed_generation,omitempty"`
	RestartCountDelta      int      `json:"restart_count_delta,omitempty"`
	WarningEvents          []string `json:"warning_events,omitempty"`
	RollbackRecommendation string   `json:"rollback_recommendation,omitempty"`
	CheckedAtUnix          int64    `json:"checked_at_unix,omitempty"`
}

// VerifyWorkloadSteadyState checks rollout convergence, replica readiness, restartCount
// stability and absence of new Warning events during the observation window.
func (m *Manager) VerifyWorkloadSteadyState(ctx context.Context, cluster *domain.Cluster, kind, namespace, name string, opts SteadyStateOptions) (*SteadyStateReport, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("%w: workload name is required", domain.ErrInvalidInput)
	}
	normalizedKind := normalizeWorkloadKind(kind)
	if normalizedKind == "" {
		return nil, fmt.Errorf("%w: unsupported workload kind %q", domain.ErrInvalidInput, kind)
	}
	if strings.TrimSpace(namespace) == "" && cluster != nil {
		namespace = cluster.Namespace
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = "default"
	}

	var client kubernetes.Interface
	if opts.Client != nil {
		client = opts.Client
	} else {
		if cluster == nil {
			return nil, fmt.Errorf("%w: target cluster or injected kubernetes.Interface is required", domain.ErrInvalidInput)
		}
		b, err := m.getBundle(cluster)
		if err != nil {
			return nil, err
		}
		client = b.clientset
	}

	window := opts.ObservationWindow
	if window <= 0 {
		window = defaultSteadyWindow
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = window * 3
		if timeout < window+2*time.Second {
			timeout = window + 2*time.Second
		}
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = window / 5
		if poll > defaultSteadyPollInterval {
			poll = defaultSteadyPollInterval
		}
		if poll < 5*time.Millisecond {
			poll = 5 * time.Millisecond
		}
	}
	deadline := time.Now().Add(timeout)

	var (
		steadySince      time.Time
		baselineRestarts int
		baselinePods     string
		baselineWarnings map[string]struct{}
		lastErrSummary   string
	)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		report, selector, steady, unsteadyReason, err := workloadSteadyStatus(ctx, client, normalizedKind, namespace, name)
		if err != nil {
			return nil, err
		}
		if !steady {
			lastErrSummary = unsteadyReason
			steadySince = time.Time{}
			if time.Now().After(deadline) {
				report.Passed = false
				report.Summary = "rollout did not reach steady state: " + unsteadyReason
				report.CheckedAtUnix = time.Now().Unix()
				return report, nil
			}
			if !sleepContext(ctx, poll) {
				return nil, ctx.Err()
			}
			continue
		}

		pods, err := listWorkloadPods(ctx, client, namespace, selector)
		if err != nil {
			return nil, err
		}
		if len(pods) == 0 || normalizedKind == "Deployment" && len(pods) != report.DesiredReplicas {
			steadySince = time.Time{}
			if time.Now().After(deadline) {
				report.Summary = "active pod set did not converge"
				return report, nil
			}
			if !sleepContext(ctx, poll) {
				return nil, ctx.Err()
			}
			continue
		}
		ids := make([]string, 0, len(pods))
		for _, pod := range pods {
			ids = append(ids, pod.Name+"/"+string(pod.UID))
		}
		sort.Strings(ids)
		currentPods := strings.Join(ids, ",")
		if currentPods != baselinePods {
			steadySince = time.Time{}
			baselinePods = currentPods
		}
		restarts := totalRestartCount(pods)
		warningKeys, warningMessages, err := collectWarningEvents(ctx, client, namespace, normalizedKind, name, pods)
		if err != nil {
			return nil, err
		}
		if steadySince.IsZero() {
			steadySince = time.Now()
			baselineRestarts = restarts
			baselineWarnings = warningKeys
		} else {
			delta := restarts - baselineRestarts
			if delta > 0 {
				report.Passed = false
				report.RestartCountDelta = delta
				report.WarningEvents = warningMessageList(warningMessages)
				report.Summary = fmt.Sprintf("container restartCount increased by %d during steady-state window", delta)
				report.CheckedAtUnix = time.Now().Unix()
				return report, nil
			}
			var newWarnings []string
			for key, msg := range warningMessages {
				if _, existed := baselineWarnings[key]; !existed {
					newWarnings = append(newWarnings, msg)
				}
			}
			if len(newWarnings) > 0 {
				sort.Strings(newWarnings)
				report.Passed = false
				report.RestartCountDelta = delta
				report.WarningEvents = newWarnings
				report.Summary = fmt.Sprintf("observed %d new Warning event(s) during steady-state window", len(newWarnings))
				report.CheckedAtUnix = time.Now().Unix()
				return report, nil
			}
		}
		if time.Since(steadySince) >= window {
			report.Passed = true
			report.RestartCountDelta = restarts - baselineRestarts
			report.WarningEvents = nil
			report.Summary = fmt.Sprintf("observedGeneration %d matched generation %d; all %d replicas ready and restartCount stable for %s with no new Warning events",
				report.ObservedGeneration, report.Generation, report.DesiredReplicas, window.Round(time.Millisecond))
			report.CheckedAtUnix = time.Now().Unix()
			return report, nil
		}
		if time.Now().After(deadline) {
			report.Passed = false
			report.Summary = fmt.Sprintf("steady-state observation window did not complete before timeout: %s", lastErrSummary)
			report.CheckedAtUnix = time.Now().Unix()
			return report, nil
		}
		if !sleepContext(ctx, poll) {
			return nil, ctx.Err()
		}
	}
}

func normalizeWorkloadKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "service", "services", "svc":
		return "Service"
	case "", "deployment", "deployments", "deploy":
		return "Deployment"
	case "statefulset", "statefulsets", "sts":
		return "StatefulSet"
	case "daemonset", "daemonsets", "ds":
		return "DaemonSet"
	default:
		return ""
	}
}

func workloadSteadyStatus(
	ctx context.Context,
	client kubernetes.Interface,
	kind, namespace, name string,
) (*SteadyStateReport, map[string]string, bool, string, error) {
	report := &SteadyStateReport{TargetKind: kind, TargetName: name}
	switch kind {
	case "Service":
		return serviceStatus(ctx, client, namespace, name)
	case "Deployment":
		d, err := client.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, nil, false, "", err
		}
		report.Generation = d.Generation
		report.ObservedGeneration = d.Status.ObservedGeneration
		desired := int(d.Status.Replicas)
		if d.Spec.Replicas != nil {
			desired = int(*d.Spec.Replicas)
		}
		report.DesiredReplicas = desired
		report.UpdatedReplicas = int(d.Status.UpdatedReplicas)
		report.ReadyReplicas = int(d.Status.ReadyReplicas)
		report.AvailableReplicas = int(d.Status.AvailableReplicas)
		var selector map[string]string
		if d.Spec.Selector != nil {
			selector = copyStringMap(d.Spec.Selector.MatchLabels)
		}
		steady, reason := replicaCountsSteady(report)
		return report, selector, steady, reason, nil

	case "StatefulSet":
		s, err := client.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, nil, false, "", err
		}
		report.Generation = s.Generation
		report.ObservedGeneration = s.Status.ObservedGeneration
		desired := int(s.Status.Replicas)
		if s.Spec.Replicas != nil {
			desired = int(*s.Spec.Replicas)
		}
		report.DesiredReplicas = desired
		report.UpdatedReplicas = int(s.Status.UpdatedReplicas)
		report.ReadyReplicas = int(s.Status.ReadyReplicas)
		report.AvailableReplicas = int(s.Status.AvailableReplicas)
		var selector map[string]string
		if s.Spec.Selector != nil {
			selector = copyStringMap(s.Spec.Selector.MatchLabels)
		}
		steady, reason := replicaCountsSteady(report)
		return report, selector, steady, reason, nil

	case "DaemonSet":
		d, err := client.AppsV1().DaemonSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, nil, false, "", err
		}
		report.Generation = d.Generation
		report.ObservedGeneration = d.Status.ObservedGeneration
		report.DesiredReplicas = int(d.Status.DesiredNumberScheduled)
		report.UpdatedReplicas = int(d.Status.UpdatedNumberScheduled)
		report.ReadyReplicas = int(d.Status.NumberReady)
		report.AvailableReplicas = int(d.Status.NumberAvailable)
		var selector map[string]string
		if d.Spec.Selector != nil {
			selector = copyStringMap(d.Spec.Selector.MatchLabels)
		}
		steady, reason := replicaCountsSteady(report)
		return report, selector, steady, reason, nil
	default:
		return nil, nil, false, "", fmt.Errorf("%w: unsupported workload kind %q", domain.ErrInvalidInput, kind)
	}
}

func replicaCountsSteady(report *SteadyStateReport) (bool, string) {
	if report.ObservedGeneration != report.Generation {
		return false, fmt.Sprintf("observedGeneration (%d) != generation (%d)", report.ObservedGeneration, report.Generation)
	}
	if report.UpdatedReplicas != report.DesiredReplicas {
		return false, fmt.Sprintf("updatedReplicas (%d) != replicas (%d)", report.UpdatedReplicas, report.DesiredReplicas)
	}
	if report.ReadyReplicas != report.DesiredReplicas {
		return false, fmt.Sprintf("readyReplicas (%d) != replicas (%d)", report.ReadyReplicas, report.DesiredReplicas)
	}
	if report.AvailableReplicas != report.DesiredReplicas {
		return false, fmt.Sprintf("availableReplicas (%d) != replicas (%d)", report.AvailableReplicas, report.DesiredReplicas)
	}
	return true, ""
}

func copyStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func listWorkloadPods(ctx context.Context, client kubernetes.Interface, namespace string, selector map[string]string) ([]corev1.Pod, error) {
	list, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	if len(selector) == 0 {
		return list.Items, nil
	}
	sel := labels.SelectorFromSet(selector)
	out := make([]corev1.Pod, 0, len(list.Items))
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp == nil && sel.Matches(labels.Set(list.Items[i].Labels)) {
			out = append(out, list.Items[i])
		}
	}
	return out, nil
}

func totalRestartCount(pods []corev1.Pod) int {
	total := 0
	for i := range pods {
		for _, cs := range pods[i].Status.ContainerStatuses {
			total += int(cs.RestartCount)
		}
		for _, cs := range pods[i].Status.InitContainerStatuses {
			total += int(cs.RestartCount)
		}
	}
	return total
}

func collectWarningEvents(
	ctx context.Context,
	client kubernetes.Interface,
	namespace, kind, name string,
	pods []corev1.Pod,
) (map[string]struct{}, map[string]string, error) {
	list, err := client.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return map[string]struct{}{}, map[string]string{}, nil
		}
		return nil, nil, err
	}
	podNames := make(map[string]string, len(pods))
	for i := range pods {
		podNames[pods[i].Name] = string(pods[i].UID)
	}
	keys := make(map[string]struct{})
	messages := make(map[string]string)
	for i := range list.Items {
		ev := &list.Items[i]
		if ev.Type != corev1.EventTypeWarning {
			continue
		}
		if !eventTargetsWorkload(ev, kind, name, podNames) {
			continue
		}
		key := fmt.Sprintf("%s/%s/%s/%s/%s/%d/%d",
			ev.Namespace, ev.Name, ev.Reason, ev.InvolvedObject.Kind, ev.InvolvedObject.Name,
			ev.Count, ev.LastTimestamp.Unix())
		keys[key] = struct{}{}
		messages[key] = fmt.Sprintf("[%s] %s/%s: %s", ev.Reason, ev.InvolvedObject.Kind, ev.InvolvedObject.Name, ev.Message)
	}
	return keys, messages, nil
}

func eventTargetsWorkload(ev *corev1.Event, kind, name string, podNames map[string]string) bool {
	inv := ev.InvolvedObject
	if strings.EqualFold(inv.Kind, kind) && inv.Name == name {
		return true
	}
	if strings.EqualFold(inv.Kind, "Pod") {
		uid, ok := podNames[inv.Name]
		return ok && (uid == "" || inv.UID == "" || uid == string(inv.UID))
	}
	return false
}

func warningMessageList(messages map[string]string) []string {
	if len(messages) == 0 {
		return nil
	}
	out := make([]string, 0, len(messages))
	for _, msg := range messages {
		out = append(out, msg)
	}
	sort.Strings(out)
	return out
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
