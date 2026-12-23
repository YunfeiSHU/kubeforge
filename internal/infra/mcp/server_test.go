package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func TestMCPClusterContextAuditResourcesAndPrompts(t *testing.T) {
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	store := persistence.NewStore(db)
	clusterRepo := persistence.ClusterRepo{Store: store}
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	retriever := rag.NewRetriever(knowledgeRepo)
	ctx := context.Background()
	if err := retriever.SeedDefaults(ctx); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "demo.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Register one cluster so MCP auto-binds and k8s_list_clusters returns it
	now := time.Now()
	if err := clusterRepo.Create(ctx, &domain.Cluster{
		ID:          "cluster-dev-1",
		Name:        "local-kind",
		Environment: domain.EnvDev,
		Source:      "kubeconfig",
		ContextName: "kind-dev",
		ServerURL:   "https://127.0.0.1:6443",
		Namespace:   "dev",
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	cipher := crypto.NewCipher("test-key")
	k8sMgr := k8sclient.NewManager(cipher, false)
	reg := tools.NewRegistry()
	tools.RegisterBuiltinsWithAllDeps(reg, k8sMgr, clusterRepo, approvalRepo, auditRepo, policyRepo, retriever, wsDir)

	srv := mcp.NewServer(reg, "0.4.0")
	srv.ConfigureContext(clusterRepo, auditRepo, knowledgeRepo, wsDir)

	// 1. Initialize advertises tools, resources, and prompts
	initResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "initialize"})
	initBytes, _ := json.Marshal(initResp.Result)
	for _, capName := range []string{`"tools"`, `"resources"`, `"prompts"`} {
		if !strings.Contains(string(initBytes), capName) {
			t.Fatalf("initialize missing capability %s: %s", capName, string(initBytes))
		}
	}
	toolsListResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 11, Method: "tools/list"})
	toolsListBytes, _ := json.Marshal(toolsListResp.Result)
	for _, removedTool := range []string{"operator_scaffold", "operator_ast_inspect", "sandbox_run_go_check", "helm_scaffold", "workspace_save_manifest"} {
		if strings.Contains(string(toolsListBytes), removedTool) {
			t.Fatalf("tools/list should not expose removed tool %q: %s", removedTool, string(toolsListBytes))
		}
	}

	// 2. tools/call k8s_list_clusters returns local-kind and records AuditLog
	listParams, _ := json.Marshal(map[string]any{"name": "k8s_list_clusters", "arguments": map[string]any{}})
	listResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 2, Method: "tools/call", Params: listParams})
	listBytes, _ := json.Marshal(listResp.Result)
	if !strings.Contains(string(listBytes), "local-kind") {
		t.Fatalf("expected k8s_list_clusters to include local-kind, got: %s", string(listBytes))
	}

	// 3. tools/call k8s_propose_apply binds the registered cluster_id into the created ApprovalRequest
	proposeParams, _ := json.Marshal(map[string]any{
		"name": "k8s_propose_apply",
		"arguments": map[string]any{
			"summary":    "Create ConfigMap via MCP",
			"cluster_id": "cluster-dev-1",
			"manifest_yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: mcp-cfg
  namespace: dev
data:
  mode: governed`,
		},
	})
	propResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 3, Method: "tools/call", Params: proposeParams})
	if propResp.Error != nil {
		t.Fatalf("propose_apply rpc error: %+v", propResp.Error)
	}
	pending, err := approvalRepo.ListPending(ctx)
	if err != nil || len(pending) != 1 || pending[0].ClusterID != "cluster-dev-1" {
		t.Fatalf("expected pending approval bound to cluster-dev-1, got: %+v (err=%v)", pending, err)
	}

	// 4. Verify AuditLog captured mcp-client call
	logs, err := auditRepo.ListRecent(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	sawMCPAudit := false
	for _, l := range logs {
		if l.Actor == "mcp-client" && l.Action == "k8s_list_clusters" && l.ClusterID == "cluster-dev-1" {
			sawMCPAudit = true
			break
		}
	}
	if !sawMCPAudit {
		t.Fatalf("expected mcp-client audit log for k8s_list_clusters, got: %+v", logs)
	}

	// 5. resources/list & resources/read serve knowledge + workspace files
	resListResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 4, Method: "resources/list"})
	resListBytes, _ := json.Marshal(resListResp.Result)
	if !strings.Contains(string(resListBytes), "kubeforge://workspace/demo.yaml") || !strings.Contains(string(resListBytes), "kubeforge://knowledge/") {
		t.Fatalf("unexpected resources/list output: %s", string(resListBytes))
	}

	readParams, _ := json.Marshal(map[string]any{"uri": "kubeforge://workspace/demo.yaml"})
	readResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 5, Method: "resources/read", Params: readParams})
	readBytes, _ := json.Marshal(readResp.Result)
	if !strings.Contains(string(readBytes), "kind: ConfigMap") {
		t.Fatalf("expected workspace demo.yaml content, got: %s", string(readBytes))
	}

	// 6. prompts/list & prompts/get
	pListResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 6, Method: "prompts/list"})
	pListBytes, _ := json.Marshal(pListResp.Result)
	if !strings.Contains(string(pListBytes), "production-manifest") {
		t.Fatalf("expected production-manifest prompt, got: %s", string(pListBytes))
	}
	if strings.Contains(string(pListBytes), "operator-development") || strings.Contains(string(pListBytes), "operator_scaffold") {
		t.Fatalf("prompts/list should not expose removed operator-development prompt: %s", string(pListBytes))
	}
	pGetParams, _ := json.Marshal(map[string]any{
		"name":      "cluster-diagnostics",
		"arguments": map[string]string{"namespace": "payments", "symptom": "CrashLoopBackOff"},
	})
	pGetResp := srv.Handle(ctx, mcp.Request{JSONRPC: "2.0", ID: 7, Method: "prompts/get", Params: pGetParams})
	pGetBytes, _ := json.Marshal(pGetResp.Result)
	if !strings.Contains(string(pGetBytes), "payments") || !strings.Contains(string(pGetBytes), "previous=true") {
		t.Fatalf("unexpected prompts/get response: %s", string(pGetBytes))
	}
}
