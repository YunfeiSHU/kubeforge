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

	"github.com/gin-gonic/gin"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	httpiface "github.com/kubeforge/k8s-dev-agent/internal/interfaces/http"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func setupTestRouter(t *testing.T) *gin.Engine {
	t.Helper()
	ctx := context.Background()
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	wsDir := t.TempDir()
	store := persistence.NewStore(db)
	cipher := crypto.NewCipher("test-secret-key")
	k8sMgr := k8sclient.NewManager(cipher, false)

	clusterRepo := persistence.ClusterRepo{Store: store}
	sessionRepo := persistence.SessionRepo{Store: store}
	messageRepo := persistence.MessageRepo{Store: store}
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	retriever := rag.NewRetriever(knowledgeRepo)
	if err := retriever.SeedDefaults(ctx); err != nil {
		t.Fatalf("seed knowledge: %v", err)
	}

	reg := tools.NewRegistry()
	tools.RegisterBuiltinsWithAllDeps(reg, k8sMgr, clusterRepo, approvalRepo, auditRepo, policyRepo, retriever, wsDir)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := agent.NewEngine(&llm.DemoProvider{}, reg, auditRepo, 8, logger)
	engine.SetRetriever(retriever)

	svc := application.NewService(
		clusterRepo,
		sessionRepo,
		messageRepo,
		approvalRepo,
		auditRepo,
		k8sMgr,
		engine,
		cipher,
	)
	mcpServer := mcp.NewServer(reg, "0.4.0")
	mcpServer.ConfigureContext(clusterRepo, auditRepo, knowledgeRepo, wsDir)
	evalSuite := evals.NewSuite(retriever, reg)
	svc.ConfigurePhase3(knowledgeRepo, policyRepo, retriever, mcpServer, evalSuite)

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

	// 2. Create Manifest session & stream SSE diagnosis/remediation flow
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
	for _, removed := range []string{"OperatorCoder", "operator_scaffold", "workspace_changed"} {
		if strings.Contains(body, removed) {
			t.Fatalf("SSE stream should not contain removed operator/workspace marker %q, got:\n%s", removed, body)
		}
	}

	// 3. Verify pending approval is queryable
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/approvals/pending", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "redis-cache") {
		t.Fatalf("expected pending approval for redis-cache, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Verify session detail includes stored messages/approvals
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+sess.ID, nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"messages"`) || !strings.Contains(rec.Body.String(), `"approvals"`) {
		t.Fatalf("expected session detail payload, status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCoreClusterPolicyRAGApprovalEvalMCPFlow(t *testing.T) {
	router := setupTestRouter(t)

	// 0. Verify removed Operator/Workspace/Sandbox routes are not registered.
	for _, route := range router.Routes() {
		if strings.HasPrefix(route.Path, "/api/v1/workspace") {
			t.Fatalf("removed workspace route is still registered: %s %s", route.Method, route.Path)
		}
	}

	// 1. Cluster lifecycle (in_cluster avoids any dependency on local kubeconfig/network).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/clusters",
		bytes.NewBufferString(`{"name":"kind-dev","source":"in_cluster","namespace":"dev"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create cluster status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/clusters", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kind-dev") {
		t.Fatalf("expected created cluster in list, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Session update rejects removed "operator" mode, accepts core modes.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sessions", bytes.NewBufferString(`{"title":"排障会话","mode":"auto"}`))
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
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/"+sess.ID, bytes.NewBufferString(`{"mode":"operator"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected removed operator mode to be rejected, status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/sessions/"+sess.ID, bytes.NewBufferString(`{"mode":"debug"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected debug mode update to succeed, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Streaming diagnosis + remediation manifest approval flow.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat/stream",
		bytes.NewBufferString(`{"message":"排查 Redis CrashLoopBackOff 告警根因并提交合规修复 Manifest"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("diagnosis stream status = %d", rec.Code)
	}
	streamBody := rec.Body.String()
	for _, expected := range []string{"event: tool_start", "event: approval", "event: token", "event: done"} {
		if !strings.Contains(streamBody, expected) {
			t.Fatalf("expected diagnosis SSE stream to contain %q, got:\n%s", expected, streamBody)
		}
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/approvals/pending", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "redis-cache") {
		t.Fatalf("expected pending remediation approval, status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pending struct {
		Approvals []*domain.ApprovalRequest `json:"approvals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil || len(pending.Approvals) == 0 {
		t.Fatalf("decode pending approvals: %v body=%s", err, rec.Body.String())
	}
	approvalID := pending.Approvals[0].ID

	// Reject approval and verify CAS blocks duplicate decision.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+approvalID+"/reject", bytes.NewBufferString(`{"comment":"need smaller patch"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"rejected"`) {
		t.Fatalf("expected rejection success, status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+approvalID+"/reject", bytes.NewBufferString(`{"comment":"duplicate"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected duplicate reject to be refused, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Policy engine + manifest validation link.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/policies", bytes.NewBufferString(
		`{"name":"strict-no-nodeport","rule_type":"forbid_service_type","severity":"ERROR","config_value":"NodePort"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create policy status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var policy struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &policy); err != nil || policy.ID == "" {
		t.Fatalf("decode policy id: %v body=%s", err, rec.Body.String())
	}

	nodePortService := `{"manifest_yaml":"apiVersion: v1\nkind: Service\nmetadata:\n  name: legacy-web\nspec:\n  type: NodePort\n  ports:\n    - port: 80\n"}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/manifests/validate", bytes.NewBufferString(nodePortService))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"valid":false`) || !strings.Contains(rec.Body.String(), "policy/strict-no-nodeport") {
		t.Fatalf("expected policy validation failure, status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/policies/"+policy.ID+"/toggle", bytes.NewBufferString(`{"enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle policy status = %d, body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/manifests/validate", bytes.NewBufferString(nodePortService))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "policy/strict-no-nodeport") {
		t.Fatalf("expected disabled policy to stop blocking, status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. RAG knowledge list + search link.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/knowledge", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "企业 K8s") {
		t.Fatalf("expected seeded knowledge docs, status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/knowledge/search",
		bytes.NewBufferString(`{"query":"Kubernetes 故障诊断 CrashLoopBackOff readinessProbe 安全基线","top_k":2}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("knowledge search status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var searchResp struct {
		Hits []domain.KnowledgeHit `json:"hits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &searchResp); err != nil || len(searchResp.Hits) == 0 {
		t.Fatalf("expected RAG hits, err=%v body=%s", err, rec.Body.String())
	}

	// 6. Eval suite trigger link (deterministic smoke mode).
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/evals/run?mode=smoke", nil)
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("eval run status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var evalReport evals.EvalReport
	if err := json.Unmarshal(rec.Body.Bytes(), &evalReport); err != nil {
		t.Fatalf("decode eval report: %v body=%s", err, rec.Body.String())
	}
	if evalReport.TotalCases == 0 || evalReport.PassedCases != evalReport.TotalCases {
		t.Fatalf("expected all smoke evals to pass, got %d/%d: %+v", evalReport.PassedCases, evalReport.TotalCases, evalReport.Cases)
	}

	// 7. MCP HTTP JSON-RPC link.
	mcpCall := func(payload string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		q := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
		q.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(r, q)
		return r
	}
	rec = mcpCall(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("MCP initialize failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = mcpCall(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "k8s_propose_apply") || !strings.Contains(rec.Body.String(), "manifest_validate") {
		t.Fatalf("MCP tools/list missing core tools: status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, removedTool := range []string{"operator_scaffold", "helm_scaffold", "sandbox_run_go_check", "workspace_save_manifest"} {
		if strings.Contains(rec.Body.String(), removedTool) {
			t.Fatalf("MCP tools/list should not expose removed tool %q: %s", removedTool, rec.Body.String())
		}
	}
	rec = mcpCall(`{"jsonrpc":"2.0","id":3,"method":"prompts/list"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "production-manifest") || !strings.Contains(rec.Body.String(), "cluster-diagnostics") {
		t.Fatalf("MCP prompts/list missing core prompts: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "operator-development") {
		t.Fatalf("MCP prompts/list should not expose removed operator-development prompt: %s", rec.Body.String())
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
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	retriever := rag.NewRetriever(knowledgeRepo)

	reg := tools.NewRegistry()
	tools.RegisterBuiltinsWithGovernance(reg, k8sMgr, approvalRepo, auditRepo, policyRepo, retriever, wsDir)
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
