package application

import (
	"context"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGitOpsTerminalFailures(t *testing.T) {
	for _, tc := range []struct {
		state  domain.RunStatus
		reason string
	}{{domain.RunAwaitingMerge, "closed"}, {domain.RunAwaitingSync, "timed out"}} {
		t.Run(tc.reason, func(t *testing.T) {
			ctx := context.Background()
			check := func(e error) {
				t.Helper()
				if e != nil {
					t.Fatal(e)
				}
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || tc.state == domain.RunAwaitingSync {
					t.Error("unexpected Git request")
				}
				w.Write([]byte(`{"state":"closed","head":{"ref":"kubeforge/approval-approval"},"base":{"ref":"main"}}`))
			}))
			defer api.Close()
			db, e := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
			check(e)
			sql, e := db.DB()
			check(e)
			defer sql.Close()
			store := persistence.NewStore(db)
			cipher := crypto.NewCipher("testing")
			token, e := cipher.Encrypt("fixture")
			check(e)
			s := &Service{runs: persistence.RunRepo{Store: store}, approvals: persistence.ApprovalRepo{Store: store}, clusters: persistence.ClusterRepo{Store: store}, audits: persistence.AuditRepo{Store: store}, runHub: NewRunEventHub(persistence.RunEventRepo{Store: store})}
			check(s.clusters.Create(ctx, &domain.Cluster{ID: "c", Name: "test", GitTokenEnc: token, GitAPIBaseURL: api.URL, GitRepo: "test/fixture"}))
			_, _, e = s.runs.CreateOrFindActive(ctx, &domain.AgentRun{ID: "r", ClusterID: "c", SessionID: "s", Status: tc.state, UpdatedAt: time.Now().Add(-time.Hour)})
			check(e)
			check(s.approvals.Create(ctx, &domain.ApprovalRequest{ID: "approval", SessionID: "s", ClusterID: "c", RunID: "r", Status: domain.ApprovalExecuted, PRURL: api.URL + "/pull/1", TargetUID: "uid", DeliveryChannel: "gitops_pr"}))
			for i := 0; i < 2; i++ {
				check(s.ReconcileGitOps(ctx, gitops.NewDeliverer(cipher), "r"))
			}
			r, e := s.runs.GetByID(ctx, "r")
			check(e)
			logs, e := store.ListRecentAuditLogs(ctx, 5)
			check(e)
			if len(logs) != 1 || r.Status != domain.RunFailed || r.FinishedAt == nil || !strings.Contains(r.ErrorMessage, tc.reason) {
				t.Fatalf("run=%+v logs=%d", r, len(logs))
			}
		})
	}
}
