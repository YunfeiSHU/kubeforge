package evals_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

// Explicit opt-in. This test exercises known repairs and does not call a model.
func TestKindKnownRepairs(t *testing.T) {
	name := os.Getenv("KF_TEST_KIND_CONTEXT")
	if name == "" {
		t.Skip("requires dedicated Kind and kind get kubeconfig on stdin")
	}
	k, err := evals.KindClusterFromExport(os.Getenv("KF_TEST_KIND_CONFIG"), name, os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := evals.LoadScenarios("../../evals/scenarios")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cases {
		t.Run(s.ID, func(t *testing.T) {
			t.Parallel()
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			ns := "eval-control-" + uuid.NewString()[:8]
			check(k.CreateNamespace(ctx, ns))
			defer func() {
				if e := k.DeleteNamespace(context.Background(), ns); e != nil {
					t.Error(e)
				}
			}()
			if s.HasRegressionSplit() {
				check(k.ApplyManifest(ctx, ns, s.SetupV1YAML))
				check(k.WaitForWorkloadReady(ctx, ns, s))
				check(k.ApplyManifest(ctx, ns, s.SetupV2YAML))
			} else {
				check(k.ApplyManifest(ctx, ns, s.SetupYAML))
			}
			check(k.WaitForFaultVisible(ctx, ns, s))
			if !errors.Is(k.CheckRecovery(ctx, ns, s), evals.ErrUnrepaired) {
				t.Fatal("unrepaired fixture passed")
			}
			db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
			check(err)
			sql, err := db.DB()
			check(err)
			defer sql.Close()
			store := persistence.NewStore(db)
			policies := persistence.PolicyRepo{Store: store}
			check(manifest.SeedDefaultPolicies(ctx, policies))
			clusters := persistence.ClusterRepo{Store: store}
			approvals := persistence.ApprovalRepo{Store: store}
			raw, err := k.AgentConfig(ctx, ns, s)
			check(err)
			cipher := crypto.NewCipher(uuid.NewString())
			encrypted, err := cipher.Encrypt(string(raw))
			check(err)
			check(clusters.Create(ctx, &domain.Cluster{ID: ns, Name: ns, Source: "kubeconfig", ContextName: name, Namespace: ns, KubeconfigEnc: encrypted, Environment: domain.EnvDev, DeliveryMode: agent.ChannelDirectApply}))
			manager := k8sclient.NewManager(cipher, false)
			adapter := application.NewIncidentRuntimeAdapter(manager, clusters, policies, approvals, nil, nil, nil)
			in := agent.IncidentRunInput{ClusterID: ns, Namespace: ns, TargetKind: s.TargetKind, TargetName: s.TargetName, RunID: uuid.NewString()}
			p := agent.RemediationProposal{Action: "apply_manifest", Namespace: ns, TargetKind: s.TargetKind, TargetName: s.TargetName}
			docs, err := manifest.SplitYAMLDocuments(s.SetupYAML)
			check(err)
			switch s.ID {
			case "service-selector-mismatch":
				p.ManifestYAML = strings.ReplaceAll(docs[1], "svc-mismatch-wrong", s.TargetName)
			case "probe-port-mismatch":
				p.ManifestYAML = strings.ReplaceAll(docs[0], "8080", "80")
			case "image-pull-typo":
				p.ManifestYAML = strings.ReplaceAll(docs[0], "alpne", "alpine")
			case "crashloop-bad-cmd":
				p.ManifestYAML = strings.ReplaceAll(docs[0], "echo 'fatal: invalid startup command'; exit 1", "sleep 3600")
			case "oom-killed-limit":
				p.ManifestYAML = strings.ReplaceAll(docs[0], "16Mi", "192Mi")
			case "bad-rollout-regression":
				p.Action = "rollout_undo"
				p.RollbackToRevision = 1
			default:
				t.Fatal("missing known repair")
			}
			req := agent.RemediationCheckInput{Run: in, Proposal: p}
			report, err := adapter.Validate(ctx, req)
			check(err)
			if !report.Valid {
				t.Fatal(report.SummaryText())
			}
			dry, err := adapter.DryRunDiff(ctx, req)
			check(err)
			p.ManifestYAML = dry.PreparedManifest
			p.TargetUID = dry.TargetUID
			p.TargetResourceVersion = dry.TargetResourceVersion
			p.DeliveryChannel = dry.DeliveryChannel
			a, err := approvals.UpsertByRunStep(ctx, &domain.ApprovalRequest{PreviousYAML: dry.PreviousYAML, ProjectedYAML: dry.ProjectedYAML, Action: p.Action, RunID: in.RunID, ClusterID: ns, Namespace: ns, StepSeq: 1, TargetKind: p.TargetKind, TargetName: p.TargetName, ManifestYAML: p.ManifestYAML, TargetUID: p.TargetUID, TargetResourceVersion: p.TargetResourceVersion, DeliveryChannel: p.DeliveryChannel})
			check(err)
			p.ApprovalID = a.ID
			_, err = approvals.TransitionStatusCAS(ctx, a.ID, a.Version, domain.ApprovalPending, domain.ApprovalExecuting, domain.ApprovalTransitionPatch{})
			check(err)
			if p.Action == "rollout_undo" {
				_, err = adapter.RolloutUndo(ctx, in, &p)
			} else {
				_, err = adapter.DirectApply(ctx, in, &p)
			}
			check(err)
			verification, err := adapter.VerifyRollout(ctx, in, &p)
			check(err)
			if !verification.Passed {
				t.Fatalf("verification: %s", verification.Summary)
			}
			check(k.CheckRecovery(ctx, ns, s))
			if s.TargetKind == "Service" {
				_, err = approvals.TransitionStatusCAS(ctx, a.ID, a.Version+1, domain.ApprovalExecuting, domain.ApprovalExecuted, domain.ApprovalTransitionPatch{})
				check(err)
				svc := application.NewService(clusters, nil, nil, approvals, persistence.AuditRepo{Store: store}, manager, nil, cipher)
				svc.ConfigurePhase3(nil, policies, nil, nil, nil)
				child, err := svc.RollbackApproval(ctx, a.ID, "test")
				check(err)
				if child.ID == a.ID || child.Status != domain.ApprovalPending || child.UnifiedDiff == "" {
					t.Fatal("missing reverse approval")
				}
				check(k.CheckRecovery(ctx, ns, s))
				_, err = svc.ApproveAndExecute(ctx, child.ID, "confirmed")
				check(err)
				check(k.WaitForFaultVisible(ctx, ns, s))
			}
		})
	}
}
