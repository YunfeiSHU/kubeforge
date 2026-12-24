package mcpclient_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/mcpclient"
)

func newMockPromServer(t *testing.T) (*httptest.Server, *sync.Mutex, *string) {
	t.Helper()
	s := mcpserver.NewMCPServer("mockprom", "1.0.0")

	queryTool := mcpgo.NewTool("query_instant",
		mcpgo.WithDescription("Run an instant PromQL query"),
		mcpgo.WithString("query", mcpgo.Required()),
	)
	s.AddTool(queryTool, func(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		return mcpgo.NewToolResultText("prom_result:" + req.GetString("query", "")), nil
	})

	listAlerts := mcpgo.NewTool("list_alerts",
		mcpgo.WithDescription("List active alerts"),
	)
	s.AddTool(listAlerts, func(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		return mcpgo.NewToolResultText("alerts:none"), nil
	})

	deletePod := mcpgo.NewTool("delete_pod",
		mcpgo.WithDescription("Delete a pod (mutating, must be blocked)"),
		mcpgo.WithString("pod"),
	)
	s.AddTool(deletePod, func(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		t.Errorf("delete_pod must never be invoked on the MCP server")
		return mcpgo.NewToolResultError("should be blocked"), nil
	})

	streamable := mcpserver.NewStreamableHTTPServer(s)

	var (
		mu   sync.Mutex
		auth string
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			mu.Lock()
			auth = got
			mu.Unlock()
		}
		streamable.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts, &mu, &auth
}

func writeMCPConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mcp.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write mcp.yaml: %v", err)
	}
	return path
}

func TestManagerLoadsHTTPMockServerAndInvokesTool(t *testing.T) {
	ts, mu, auth := newMockPromServer(t)
	t.Setenv("MOCK_PROM_TOKEN", "test-token-123")

	cfgPath := writeMCPConfig(t, `
servers:
  - name: mockprom
    transport: http
    url: "`+ts.URL+`/mcp"
    headers:
      Authorization: "Bearer ${MOCK_PROM_TOKEN}"
    read_only_only: true
    allowed_tools: ["query_instant", "delete_pod"]
    timeout_seconds: 5
`)

	parsed, err := mcpclient.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(parsed.Servers) != 1 {
		t.Fatalf("expected 1 server, got %d", len(parsed.Servers))
	}
	if got := parsed.Servers[0].Headers["Authorization"]; got != "Bearer test-token-123" {
		t.Fatalf("expected expanded Authorization header, got %q", got)
	}

	reg := tools.NewRegistry()
	mgr, err := mcpclient.NewManager(context.Background(), cfgPath, reg, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	tool, ok := reg.Get("mcp__mockprom__query_instant")
	if !ok {
		t.Fatalf("expected mcp__mockprom__query_instant to be registered; specs=%+v", reg.Specs())
	}
	if tool.RiskLevel() != "L0" {
		t.Fatalf("expected L0 risk level, got %s", tool.RiskLevel())
	}
	if _, exists := reg.Get("mcp__mockprom__delete_pod"); exists {
		t.Fatalf("delete_pod must be blocked by read_only_only policy")
	}

	out, err := tool.Execute(context.Background(), nil, `{"query":"up"}`)
	if err != nil {
		t.Fatalf("execute query_instant: %v", err)
	}
	if !strings.Contains(out, "prom_result:up") {
		t.Fatalf("unexpected tool output: %q", out)
	}

	mu.Lock()
	gotAuth := *auth
	mu.Unlock()
	if gotAuth != "Bearer test-token-123" {
		t.Fatalf("expected Authorization header on MCP HTTP requests, got %q", gotAuth)
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestManagerDefaultsReadOnlyAndAppliesAllowedWhitelist(t *testing.T) {
	ts, _, _ := newMockPromServer(t)
	cfgPath := writeMCPConfig(t, `
servers:
  - name: mockprom
    transport: http
    url: "`+ts.URL+`/mcp"
    allowed_tools: ["query_instant", "delete_pod"]
`)

	reg := tools.NewRegistry()
	mgr, err := mcpclient.NewManager(context.Background(), cfgPath, reg, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	if _, ok := reg.Get("mcp__mockprom__query_instant"); !ok {
		t.Fatalf("expected allowed query_instant tool")
	}
	if _, ok := reg.Get("mcp__mockprom__delete_pod"); ok {
		t.Fatalf("read_only_only must default to true and block delete_pod")
	}
	if _, ok := reg.Get("mcp__mockprom__list_alerts"); ok {
		t.Fatalf("allowed_tools whitelist must exclude list_alerts")
	}
}

func TestMCPRequiresReadOnlyAndExplicitAllowlist(t *testing.T) {
	ts, _, _ := newMockPromServer(t)
	for _, settings := range []string{"", "    read_only_only: false\n    allowed_tools: [query_instant]"} {
		cfg := writeMCPConfig(t, "servers:\n  - name: test\n    transport: http\n    url: "+ts.URL+"/mcp\n"+settings+"\n")
		reg := tools.NewRegistry()
		m, err := mcpclient.NewManager(context.Background(), cfg, reg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(reg.Specs()) != 0 {
			t.Fatal("unexpected tools without explicit read-only permission")
		}
		_ = m.Close()
	}
}

func TestManagerMissingConfigIsSilentlySkipped(t *testing.T) {
	reg := tools.NewRegistry()
	mgr, err := mcpclient.NewManager(context.Background(), filepath.Join(t.TempDir(), "missing.yaml"), reg, nil)
	if err != nil {
		t.Fatalf("expected missing mcp.yaml to be skipped, got error: %v", err)
	}
	if mgr == nil {
		t.Fatalf("expected non-nil empty manager")
	}
	if len(mgr.Tools()) != 0 || len(reg.Specs()) != 0 {
		t.Fatalf("expected no tools for missing config")
	}
	if err := mgr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestIsWriteToolName(t *testing.T) {
	blocked := []string{
		"delete_pod", "apply_manifest", "patch_deployment", "create_secret",
		"updateConfigMap", "exec_command", "scale_replicas", "drain_node",
		"cordon_node", "write_file", "put_object", "post_event", "drop_metric",
	}
	for _, name := range blocked {
		if !mcpclient.IsWriteToolName(name) {
			t.Errorf("expected %q to be classified as write tool", name)
		}
	}
	allowed := []string{
		"query_instant", "query_range", "list_alerts", "get_pod_logs",
		"postgres_metrics", "execution_history",
	}
	for _, name := range allowed {
		if mcpclient.IsWriteToolName(name) {
			t.Errorf("expected %q to be classified as read-only tool", name)
		}
	}
}
