package application

import (
	"context"
	"fmt"
	"github.com/google/uuid"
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
					if r.Status != domain.RunAwaitingMerge && r.Status != domain.RunAwaitingSync {
						continue
					}
					c, cancel := context.WithTimeout(ctx, 2*time.Minute)
					err := s.ReconcileGitOps(c, d, r.ID)
					cancel()
					if err != nil {
						slog.Warn("reconcile GitOps", "run", r.ID, "error", err)
					}
				}
			}
		}
	}()
}

// ReconcileGitOps reloads durable state so retries never reopen a finished run.
func (s *Service) ReconcileGitOps(ctx context.Context, d *gitops.Deliverer, id string) error {
	r, err := s.runs.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if r.Status != domain.RunAwaitingMerge && r.Status != domain.RunAwaitingSync {
		return nil
	}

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
		if a.ClusterID != r.ClusterID || a.DeliveryChannel != "gitops_pr" || a.TargetUID == "" {
			return domain.ErrConflict
		}
		c, err := s.clusters.GetByID(ctx, a.ClusterID)
		if err != nil {
			return err
		}
		if r.Status == domain.RunAwaitingSync && time.Since(r.UpdatedAt) > 15*time.Minute {
			return s.finishGitOps(ctx, r, a, domain.RunFailed, "GitOps sync or verification timed out")
		}
		state, err := d.PullState(ctx, c, a)
		if err != nil {
			return err
		}
		switch state {
		case "open":
			return nil
		case "closed":
			return s.finishGitOps(ctx, r, a, domain.RunFailed, "pull request closed without merge")
		case "merged":
			if r.Status == domain.RunAwaitingMerge {
				r, err = s.runs.UpdateStatusCAS(ctx, r.ID, r.Version, r.Status, domain.RunAwaitingSync, domain.RunStatusPatch{})
				if err != nil {
					return err
				}
				if err = s.emitRunEvent(ctx, r.ID, "status", map[string]any{"status": r.Status, "pr_url": a.PRURL}); err != nil {
					return err
				}
			}
		default:
			return domain.ErrConflict
		}
		synced := func() (bool, error) {
			live, err := s.k8sMgr.GetResourceYAML(ctx, c, a.TargetKind, a.TargetName, a.Namespace)
			if err != nil {
				return false, err
			}
			var identity struct{ Metadata struct{ UID string } }
			if yaml.Unmarshal([]byte(live), &identity) != nil || identity.Metadata.UID != a.TargetUID {
				return false, domain.ErrConflict
			}
			return syncedSpec(a.ProjectedYAML, live), nil
		}
		if ok, e := synced(); !ok {
			return e
		}
		v, err := s.k8sMgr.VerifyWorkloadSteadyState(ctx, c, a.TargetKind, a.Namespace, a.TargetName, k8sclient.SteadyStateOptions{})
		if err != nil {
			return err
		}
		if !v.Passed {
			return s.finishGitOps(ctx, r, a, domain.RunFailed, v.Summary)
		}
		if ok, e := synced(); !ok {
			return e
		}
		return s.finishGitOps(ctx, r, a, domain.RunSucceeded, "")
	}
	return domain.ErrNotFound
}

func (s *Service) finishGitOps(ctx context.Context, r *domain.AgentRun, a *domain.ApprovalRequest, status domain.RunStatus, reason string) error {
	_, err := s.runs.UpdateStatusCAS(ctx, r.ID, r.Version, r.Status, status, domain.RunStatusPatch{ErrorMessage: &reason, FinishedAt: timePtr(time.Now().UTC())})
	if err != nil {
		return err
	}
	if s.audits != nil {
		if err = s.audits.Create(ctx, &domain.AuditLog{ID: uuid.NewString(), SessionID: r.SessionID, ClusterID: r.ClusterID, Actor: "system", Action: "gitops_verify", Status: string(status), Detail: fmt.Sprintf("run=%s approval=%s pr=%s %s", r.ID, a.ID, a.PRURL, reason), CreatedAt: time.Now().UTC()}); err != nil {
			slog.Error("GitOps audit failed", "run", r.ID, "error", err)
		}
	}
	return s.emitRunEvent(ctx, r.ID, "done", map[string]any{"run_id": r.ID, "approval_id": a.ID, "status": status, "pr_url": a.PRURL, "error": reason})
}
