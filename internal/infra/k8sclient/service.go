package k8sclient

import (
	"context"
	"fmt"

	core "k8s.io/api/core/v1"
	discovery "k8s.io/api/discovery/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
)

// ReadyServiceBackends correlates live Service-owned slices with selected, ready Pods.
func ReadyServiceBackends(ctx context.Context, client kubernetes.Interface, ns, name string) (map[string]string, int, error) {
	svc, err := client.CoreV1().Services(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return nil, 0, err
	}
	sel := svc.Spec.Selector
	if len(sel) == 0 || svc.UID == "" {
		return sel, 0, nil
	}
	pods, err := listWorkloadPods(ctx, client, ns, sel)
	if err != nil {
		return nil, 0, err
	}
	ready := map[string]string{}
	for _, p := range pods {
		if p.DeletionTimestamp != nil || p.UID == "" {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == core.PodReady && c.Status == core.ConditionTrue {
				ready[string(p.UID)] = p.Name
			}
		}
	}
	slices, err := client.DiscoveryV1().EndpointSlices(ns).List(ctx, meta.ListOptions{LabelSelector: labels.Set{discovery.LabelServiceName: name}.String()})
	if err != nil {
		return nil, 0, err
	}
	seen := map[string]bool{}
	for i := range slices.Items {
		slice := &slices.Items[i]
		if !meta.IsControlledBy(slice, svc) {
			continue
		}
		for _, ep := range slice.Endpoints {
			ref := ep.TargetRef
			if ref == nil ||
				ref.Kind != "Pod" ||
				ref.Namespace != ns ||
				ref.Name == "" ||
				ready[string(ref.UID)] != ref.Name ||
				len(ep.Addresses) == 0 ||
				ep.Conditions.Ready == nil ||
				!*ep.Conditions.Ready ||
				ep.Conditions.Terminating != nil && *ep.Conditions.Terminating {
				continue
			}
			seen[string(ref.UID)] = true
		}
	}
	return sel, len(seen), nil
}

func serviceStatus(ctx context.Context, client kubernetes.Interface, ns, name string) (*SteadyStateReport, map[string]string, bool, string, error) {
	sel, n, err := ReadyServiceBackends(ctx, client, ns, name)
	return &SteadyStateReport{TargetKind: "Service", TargetName: name, ReadyReplicas: n, AvailableReplicas: n, DesiredReplicas: 1}, sel, n > 0, fmt.Sprintf("ready Service backends: %d", n), err
}
