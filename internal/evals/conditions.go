package evals

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"

	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
)

// Capture only structured workload fields. Never persist env, args, or logs.
func (k *KubectlClusterOps) podEvidence(ctx context.Context, ns string) []string {
	pods, err := k.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{})
	if err != nil {
		return []string{"pod status unavailable"}
	}
	var out []string
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			ro := false
			if sc := c.SecurityContext; sc != nil && sc.ReadOnlyRootFilesystem != nil {
				ro = *sc.ReadOnlyRootFilesystem
			}
			msg := fmt.Sprintf("%s uid=%s terminating=%t container=%s image=%s memory=%s readOnlyRootFilesystem=%t", p.Name, p.UID, p.DeletionTimestamp != nil, c.Name, c.Image, c.Resources.Limits.Memory().String(), ro)
			for _, st := range p.Status.ContainerStatuses {
				if st.Name != c.Name {
					continue
				}
				msg += fmt.Sprintf(" ready=%t restarts=%d", st.Ready, st.RestartCount)
				if w := st.State.Waiting; w != nil {
					msg += " waiting=" + w.Reason
				}
				if last := st.LastTerminationState.Terminated; last != nil {
					msg += fmt.Sprintf(" last=%s exit=%d", last.Reason, last.ExitCode)
				}
			}
			out = append(out, msg)
		}
	}
	return out
}

var ErrUnrepaired = errors.New("unrepaired fixture")

func (k *KubectlClusterOps) faultVisible(ctx context.Context, ns string, s ScenarioSpec) (bool, error) {
	pods, err := k.client.CoreV1().Pods(ns).List(ctx, meta.ListOptions{LabelSelector: labels.Set{"app": s.TargetName}.String()})
	if err != nil {
		return false, err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || len(p.Spec.Containers) == 0 {
			continue
		}
		if s.ID == "service-selector-mismatch" && isPodReady(p) {
			sel, n, err := k8sclient.ReadyServiceBackends(ctx, k.client, ns, s.TargetName)
			return n == 0 && len(sel) > 0 && !labels.SelectorFromSet(sel).Matches(labels.Set(p.Labels)), err
		}
		if isPodReady(p) {
			continue
		}
		c := p.Spec.Containers[0]
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name != c.Name {
				continue
			}
			w, last := cs.State.Waiting, cs.LastTerminationState.Terminated
			if cs.State.Terminated != nil {
				last = cs.State.Terminated
			}
			switch s.ID {
			case "crashloop-bad-cmd", "bad-rollout-regression":
				if s.HasRegressionSplit() && p.Labels["version"] != "v2" {
					continue
				}
				if last != nil && last.ExitCode == 1 && cs.RestartCount > 0 {
					return true, nil
				}
			case "oom-killed-limit":
				if last != nil && last.Reason == "OOMKilled" && c.Resources.Limits.Memory().Value() == 16<<20 {
					return true, nil
				}
			case "image-pull-typo":
				if c.Image == "nginx:1.27-alpne" && w != nil && (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull") {
					return true, nil
				}
			case "probe-port-mismatch":
				if c.ReadinessProbe == nil || c.ReadinessProbe.HTTPGet == nil || c.ReadinessProbe.HTTPGet.Port.IntVal != 8080 {
					continue
				}
				events, e := k.client.CoreV1().Events(ns).List(ctx, meta.ListOptions{})
				if e != nil {
					return false, e
				}
				for _, ev := range events.Items {
					if ev.InvolvedObject.UID == p.UID && ev.Reason == "Unhealthy" && strings.Contains(strings.ToLower(ev.Message), "readiness") {
						return true, nil
					}
				}
			}
		}
	}
	return false, nil
}

// Check the live workload independently of the agent's final report.
func (k *KubectlClusterOps) CheckRecovery(ctx context.Context, ns string, s ScenarioSpec) error {
	d, err := k.client.AppsV1().Deployments(ns).Get(ctx, s.TargetName, meta.GetOptions{})
	if err != nil {
		return err
	}
	if d.Spec.Replicas == nil ||
		*d.Spec.Replicas != 1 ||
		d.Status.ObservedGeneration < d.Generation ||
		d.Status.UpdatedReplicas != 1 ||
		d.Status.ReadyReplicas != 1 ||
		d.Status.AvailableReplicas != 1 ||
		d.Status.Replicas != 1 ||
		len(d.Spec.Template.Spec.Containers) != 1 {
		return fmt.Errorf("%w: target rollout incomplete", ErrUnrepaired)
	}
	c := d.Spec.Template.Spec.Containers[0]
	if s.ID == "service-selector-mismatch" || s.ID == "probe-port-mismatch" {
		sel, n, err := k8sclient.ReadyServiceBackends(ctx, k.client, ns, s.TargetName)
		if err != nil {
			return err
		}
		if n == 0 || sel["app"] != s.TargetName {
			return fmt.Errorf("%w: expected ready service backend missing", ErrUnrepaired)
		}
	}
	return recoveredSpec(s, c)
}

func recoveredSpec(s ScenarioSpec, c core.Container) error {
	var initial appsv1.Deployment
	raw := s.SetupYAML
	if s.HasRegressionSplit() {
		raw = s.SetupV1YAML
	}
	if err := yaml.Unmarshal([]byte(raw), &initial); err != nil {
		return err
	}
	if len(initial.Spec.Template.Spec.Containers) == 0 {
		return fmt.Errorf("invalid baseline")
	}
	base := initial.Spec.Template.Spec.Containers[0]
	ok := false
	switch s.ID {
	case "service-selector-mismatch":
		ok = c.Image == base.Image
	case "probe-port-mismatch":
		ok = c.Image == base.Image && c.ReadinessProbe != nil && c.ReadinessProbe.HTTPGet != nil && c.ReadinessProbe.HTTPGet.Port.IntVal == 80
	case "crashloop-bad-cmd":
		ok = c.Image == base.Image && !slices.Equal(c.Command, base.Command)
	case "image-pull-typo":
		ok = c.Image == "nginx:1.27-alpine"
	case "oom-killed-limit":
		limit := c.Resources.Limits.Memory().Value()
		ok = c.Image == base.Image && slices.Equal(c.Command, base.Command) && slices.Equal(c.Args, base.Args) && limit > 16<<20 && limit <= 512<<20
	case "bad-rollout-regression":
		ok = c.Image == base.Image && slices.Equal(c.Command, base.Command) && slices.Equal(c.Args, base.Args) && slices.Equal(c.Env, base.Env)
	}
	if !ok {
		return fmt.Errorf("%w: recovery condition failed for %s", ErrUnrepaired, s.ID)
	}
	return nil
}
