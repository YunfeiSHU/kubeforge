package agent_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func TestReActEngineDemoLoopCreatesApproval(t *testing.T) {
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	store := persistence.NewStore(db)
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}

	k8sMgr := k8sclient.NewManager(crypto.NewCipher("test-key"), false)
	reg := tools.NewRegistry()
	tools.RegisterBuiltins(reg, k8sMgr, approvalRepo, auditRepo, t.TempDir())

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := agent.NewEngine(&llm.DemoProvider{}, reg, auditRepo, 6, logger)

	var gotApproval *domain.ApprovalRequest
	var sawToolStart, sawArtifact, sawDone bool

	out, err := engine.Run(context.Background(), agent.RunInput{
		Session: &domain.Session{
			ID:        "sess-test-1",
			Title:     "Test Session",
			Mode:      "manifest",
			CreatedAt: time.Now(),
		},
		UserPrompt: "帮我生成一个生产级 Redis Deployment 和 Service",
		OnEvent: func(ev agent.StreamEvent) {
			switch ev.Type {
			case agent.EventToolStart:
				sawToolStart = true
			case agent.EventArtifact:
				sawArtifact = true
			case agent.EventApproval:
				gotApproval = ev.Approval
			case agent.EventDone:
				sawDone = true
			}
		},
	})
	if err != nil {
		t.Fatalf("engine.Run failed: %v", err)
	}
	if !sawToolStart || !sawArtifact || !sawDone {
		t.Fatalf("missing expected stream events: tool=%v artifact=%v done=%v", sawToolStart, sawArtifact, sawDone)
	}
	if gotApproval == nil || gotApproval.Status != domain.ApprovalPending {
		t.Fatalf("expected pending L2 approval to be created, got: %+v", gotApproval)
	}
	if out.ArtifactYAML == "" {
		t.Fatalf("expected non-empty ArtifactYAML")
	}
}

func TestReActEngineDemoSupportsDiagnosisAndManifestProposal(t *testing.T) {
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	store := persistence.NewStore(db)
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}

	k8sMgr := k8sclient.NewManager(crypto.NewCipher("test-key"), false)
	reg := tools.NewRegistry()
	tools.RegisterBuiltins(reg, k8sMgr, approvalRepo, auditRepo, t.TempDir())

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := agent.NewEngine(&llm.DemoProvider{}, reg, auditRepo, 6, logger)

	var gotApproval *domain.ApprovalRequest
	var sawToolStart, sawDone bool
	var emitted strings.Builder

	out, err := engine.Run(context.Background(), agent.RunInput{
		Session: &domain.Session{
			ID:        "sess-test-diagnosis",
			Title:     "Diagnosis Session",
			Mode:      "auto",
			CreatedAt: time.Now(),
		},
		UserPrompt: "排查 Redis CrashLoopBackOff 告警根因，并生成合规修复 Manifest 申请审批",
		OnEvent: func(ev agent.StreamEvent) {
			emitted.WriteString(string(ev.Type) + ":" + string(ev.AgentRole) + ":" + ev.ToolName + "\n")
			switch ev.Type {
			case agent.EventToolStart:
				sawToolStart = true
			case agent.EventApproval:
				gotApproval = ev.Approval
			case agent.EventDone:
				sawDone = true
			}
		},
	})
	if err != nil {
		t.Fatalf("engine.Run failed: %v", err)
	}
	if out.AgentRole != agent.RoleClusterInspector {
		t.Fatalf("expected diagnosis intent to route to ClusterInspector, got %s", out.AgentRole)
	}
	if !sawToolStart || !sawDone {
		t.Fatalf("missing expected stream events: tool=%v done=%v", sawToolStart, sawDone)
	}
	if gotApproval == nil || gotApproval.Status != domain.ApprovalPending {
		t.Fatalf("expected demo diagnosis flow to create pending L2 approval, got: %+v", gotApproval)
	}
	if out.ArtifactYAML == "" {
		t.Fatalf("expected non-empty remediation ArtifactYAML")
	}
	eventTrace := emitted.String()
	for _, removed := range []string{"OperatorCoder", "operator_scaffold", "sandbox_run_go_check", "workspace_changed"} {
		if strings.Contains(eventTrace, removed) {
			t.Fatalf("demo diagnosis trace should not contain removed marker %q:\n%s", removed, eventTrace)
		}
	}
}
