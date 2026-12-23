package evals_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/sandbox"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/operator"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func TestPhase3EvalSuiteAllPass(t *testing.T) {
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	store := persistence.NewStore(db)
	ctx := context.Background()

	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	retriever := rag.NewRetriever(knowledgeRepo)
	if err := retriever.SeedDefaults(ctx); err != nil {
		t.Fatalf("seed knowledge: %v", err)
	}
	if err := manifest.SeedDefaultPolicies(ctx, policyRepo); err != nil {
		t.Fatalf("seed policies: %v", err)
	}

	wsDir := t.TempDir()
	k8sMgr := k8sclient.NewManager(crypto.NewCipher("eval-key"), false)
	sandboxCfg := config.SandboxConfig{Driver: "local", TimeoutSeconds: 45}
	runner := sandbox.NewRunner(wsDir, sandboxCfg)

	reg := tools.NewRegistry()
	tools.RegisterBuiltinsWithGovernance(
		reg,
		k8sMgr,
		persistence.ApprovalRepo{Store: store},
		persistence.AuditRepo{Store: store},
		policyRepo,
		retriever,
		wsDir,
	)
	operator.RegisterTools(reg, wsDir, runner)

	// 1. Run deterministic 5-case System Smoke Suite
	suite := evals.NewSuite(retriever, reg, sandboxCfg)
	rep := suite.RunAll(ctx)
	if rep.PassedCases != rep.TotalCases {
		for _, c := range rep.Cases {
			t.Logf("[%v] %s: %s", c.Passed, c.ID, c.Detail)
		}
		t.Fatalf("expected 100%% smoke eval pass rate, got %d/%d (%.1f%%)", rep.PassedCases, rep.TotalCases, rep.PassRate)
	}

	// 1b. Run 4-case Live Agent Engine Benchmark Suite
	agentRep := suite.RunByMode(ctx, "agent")
	if agentRep.Mode != "agent" || agentRep.PassedCases != agentRep.TotalCases {
		for _, c := range agentRep.Cases {
			t.Logf("[%v] %s: %s", c.Passed, c.ID, c.Detail)
		}
		t.Fatalf("expected 100%% agent eval pass rate, got %d/%d (%.1f%%)", agentRep.PassedCases, agentRep.TotalCases, agentRep.PassRate)
	}

	// 2. Verify MCP Stdio transport end-to-end
	mcpSrv := mcp.NewServer(reg, "0.3.0")
	in := bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	var out bytes.Buffer
	if err := mcpSrv.ServeStdio(ctx, in, &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if !strings.Contains(out.String(), `"protocolVersion":"2024-11-05"`) || !strings.Contains(out.String(), `"operator_scaffold"`) {
		t.Fatalf("unexpected MCP stdio output: %s", out.String())
	}
}
