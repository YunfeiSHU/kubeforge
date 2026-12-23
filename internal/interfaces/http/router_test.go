package httpiface_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/sandbox"
	httpiface "github.com/kubeforge/k8s-dev-agent/internal/interfaces/http"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/operator"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func setupTestRouter(t *testing.T) http.Handler {
	t.Helper()
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	wsDir := t.TempDir()
	store := persistence.NewStore(db)
	cipher := crypto.NewCipher("test-secret-key")
	k8sMgr := k8sclient.NewManager(cipher, false)
	sandboxRunner := sandbox.NewRunner(wsDir, config.SandboxConfig{Driver: "local", TimeoutSeconds: 45})

	reg := tools.NewRegistry()
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	tools.RegisterBuiltins(reg, k8sMgr, approvalRepo, auditRepo, wsDir)
	operator.RegisterTools(reg, wsDir, sandboxRunner)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := agent.NewEngine(&llm.DemoProvider{}, reg, auditRepo, 8, logger)
	svc := application.NewService(
		persistence.ClusterRepo{Store: store},
		persistence.SessionRepo{Store: store},
		persistence.MessageRepo{Store: store},
		approvalRepo,
		auditRepo,
		k8sMgr,
		engine,
		cipher,
		wsDir,
		sandboxRunner,
	)
	return httpiface.NewRouter(svc, "demo-offline-provider", "sqlite", "test")
}

func TestHealthAndSessionSSEFlow(t *testing.T) {
	router := setupTestRouter(t)

	// 1. Health check
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", rec.Code)
	}

	// 2. Create Manifest session & stream SSE
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sessions", bytes.NewBufferString(`{"title":"E2E Test","mode":"manifest"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create session status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var sess struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil || sess.ID == "" {
		t.Fatalf("decode session id: %v, body=%s", err, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat/stream",
		bytes.NewBufferString(`{"message":"生成 Redis 生产编排并申请审批"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat stream status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, expected := range []string{"event: tool_start", "event: approval", "event: token", "event: done"} {
		if !strings.Contains(body, expected) {
			t.Fatalf("expected SSE stream to contain %q, got:\n%s", expected, body)
		}
	}

	// 3. Verify pending approval is queryable
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/approvals/pending", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "redis-cache") {
		t.Fatalf("expected pending approval for redis-cache, status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestOperatorMultiAgentEndToEndWorkspaceFlow(t *testing.T) {
	router := setupTestRouter(t)

	// 1. Create Operator session
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", bytes.NewBufferString(`{"title":"Operator E2E","mode":"operator"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create operator session status = %d", rec.Code)
	}
	var sess struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sess)

	// 2. Run OperatorCoder turn (scaffolds project, inspects AST, runs go vet + go test)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat/stream",
		bytes.NewBufferString(`{"message":"开发 RedisCluster Operator 并在沙箱跑通测试"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator stream status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, expected := range []string{"OperatorCoder", "operator_scaffold", "sandbox_run_go_check", "event: workspace_changed", "event: done"} {
		if !strings.Contains(body, expected) {
			t.Fatalf("expected Operator SSE stream to contain %q, got:\n%s", expected, body)
		}
	}

	// 3. Verify workspace API lists the generated Go project
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/workspace/files", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "redis-operator") {
		t.Fatalf("expected workspace to list redis-operator, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Verify sandbox-check HTTP endpoint passes
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/workspace/sandbox-check",
		bytes.NewBufferString(`{"project_dir":"redis-operator","action":"all"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"passed":true`) {
		t.Fatalf("expected sandbox check passed=true, status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthMiddlewareAndApprovalPolicyRecheckAndCAS(t *testing.T) {
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	wsDir := t.TempDir()
	store := persistence.NewStore(db)
	cipher := crypto.NewCipher("test-secret-key")
	k8sMgr := k8sclient.NewManager(cipher, false)
	sandboxRunner := sandbox.NewRunner(wsDir, config.SandboxConfig{Driver: "local", TimeoutSeconds: 30})
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	retriever := rag.NewRetriever(knowledgeRepo)

	reg := tools.NewRegistry()
	tools.RegisterBuiltinsWithGovernance(reg, k8sMgr, approvalRepo, auditRepo, policyRepo, retriever, wsDir)
	operator.RegisterTools(reg, wsDir, sandboxRunner)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := agent.NewEngine(&llm.DemoProvider{}, reg, auditRepo, 6, logger)

	svc := application.NewService(
		persistence.ClusterRepo{Store: store},
		persistence.SessionRepo{Store: store},
		persistence.MessageRepo{Store: store},
		approvalRepo,
		auditRepo,
		k8sMgr,
		engine,
		cipher,
		wsDir,
		sandboxRunner,
	)
	svc.ConfigurePhase3(knowledgeRepo, policyRepo, retriever, mcp.NewServer(reg, "0.3.0"), nil)

	router := httpiface.NewRouterWithOptions(svc, httpiface.RouterOptions{
		ProviderName:       "demo",
		DBDriver:           "sqlite",
		Env:                "test",
		APIToken:           "secret-api-token",
		CORSAllowedOrigins: []string{"http://localhost:5173"},
	})

	// 1. Health endpoint remains public and reports auth_required=true
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"auth_required":true`) {
		t.Fatalf("expected public health with auth_required=true, got %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("expected allowed CORS origin, got %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}

	// 2. Protected endpoints reject missing/wrong token and untrusted CORS origin
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /api/v1/sessions, got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected CORS header for disallowed origin: %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}

	// 3. MCP endpoint requires token and accepts Bearer token
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /mcp, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret-api-token")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated /mcp, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Policy re-check blocks approval if policy tightens after creation
	ctx := context.Background()
	now := time.Now()
	approval := &domain.ApprovalRequest{
		ID:        "apr-recheck-1",
		SessionID: "sess-1",
		ClusterID: "cluster-1",
		Action:    "k8s_apply_manifest",
		Namespace: "default",
		Summary:   "Deploy NodePort service",
		RiskLevel: domain.RiskL2Mutate,
		ManifestYAML: `apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: NodePort
  ports:
    - port: 80`,
		Status:    domain.ApprovalPending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := approvalRepo.Create(ctx, approval); err != nil {
		t.Fatal(err)
	}
	if err := policyRepo.Create(ctx, &domain.PolicyRule{
		ID:          "pol-no-nodeport",
		Name:        "strict-no-nodeport",
		RuleType:    "forbid_service_type",
		Severity:    "ERROR",
		ConfigValue: "NodePort",
		Enabled:     true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatal(err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/approvals/apr-recheck-1/approve", bytes.NewBufferString(`{"comment":"go"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", "secret-api-token")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when tightened policy blocks approval re-check, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Atomic CAS prevents double claim on reject
	claimed1, err := approvalRepo.ClaimPending(ctx, "apr-recheck-1", domain.ApprovalRejected, "first")
	if err != nil || !claimed1 {
		t.Fatalf("expected first CAS claim to succeed, claimed=%v err=%v", claimed1, err)
	}
	claimed2, err := approvalRepo.ClaimPending(ctx, "apr-recheck-1", domain.ApprovalApproved, "second")
	if err != nil || claimed2 {
		t.Fatalf("expected second CAS claim to fail, claimed=%v err=%v", claimed2, err)
	}
}
