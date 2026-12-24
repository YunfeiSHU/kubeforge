package application

import (
	"context"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"log/slog"
	"reflect"
	"sigs.k8s.io/yaml"
	"time"
)

func syncedSpec(projected, live string) bool {
	var x, y struct{ Spec map[string]any }
	return yaml.Unmarshal([]byte(projected), &x) == nil && yaml.Unmarshal([]byte(live), &y) == nil && len(x.Spec) > 0 && reflect.DeepEqual(x.Spec, y.Spec)
}
func (s *Service) StartGitOpsMonitor(ctx context.Context, d *gitops.Deliverer) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runs, err := s.runs.List(ctx)
				if err != nil {
					slog.Warn("list GitOps runs", "error", err)
					continue
				}
				for _, r := range runs {
					if r.Status != domain.RunAwaitingMerge {
						continue
					}
					c, cancel := context.WithTimeout(ctx, 2*time.Minute)
					err := s.reconcilePR(c, d, r)
					cancel()
					if err != nil {
						slog.Warn("reconcile GitOps", "run", r.ID, "error", err)
					}
				}
			}
		}
	}()
}
func (s *Service) reconcilePR(ctx context.Context, d *gitops.Deliverer, r *domain.AgentRun) error {
	list, err := s.approvals.ListBySession(ctx, r.SessionID)
	if err != nil {
		return err
	}
	for _, entry := range list {
		if entry.RunID != r.ID || entry.PRURL == "" || entry.Status != domain.ApprovalExecuted {
			continue
		}
		a, err := s.approvals.GetByID(ctx, entry.ID)
		if err != nil {
			return err
		}
		c, err := s.clusters.GetByID(ctx, a.ClusterID)
		if err != nil {
			return err
		}
		state, err := d.PullState(ctx, c, a)
		if err != nil || state == "open" {
			return err
		}
		status := domain.RunFailed
		reason := "pull request closed without merge"
		if state == "merged" {
			live, err := s.k8sMgr.GetResourceYAML(ctx, c, a.TargetKind, a.TargetName, a.Namespace)
			if err != nil {
				return err
			}
			if !syncedSpec(a.ProjectedYAML, live) {
				return nil
			}
			v, err := s.k8sMgr.VerifyWorkloadSteadyState(ctx, c, a.TargetKind, a.Namespace, a.TargetName, k8sclient.SteadyStateOptions{})
			if err != nil {
				return err
			}
			reason = v.Summary
			if v.Passed {
				status = domain.RunSucceeded
				reason = ""
			}
		}
		_, err = s.runs.UpdateStatusCAS(ctx, r.ID, r.Version, r.Status, status, domain.RunStatusPatch{ErrorMessage: &reason, FinishedAt: timePtr(time.Now().UTC())})
		if err != nil {
			return err
		}
		return s.emitRunEvent(ctx, r.ID, "done", map[string]any{"status": status, "pr_url": a.PRURL, "error": reason})
	}
	return domain.ErrNotFound
}
