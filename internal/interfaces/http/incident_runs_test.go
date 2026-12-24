package httpiface_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	httpiface "github.com/kubeforge/k8s-dev-agent/internal/interfaces/http"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

type mockIncidentRunner struct {
	mu              sync.Mutex
	startFn         func(ctx context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error)
	resumeFn        func(ctx context.Context, runID, interruptID string, decision agent.ApprovalDecision) (*agent.IncidentRunOutput, error)
	startCalls      int
	resumeCalls     int
	lastInterruptID string
	lastDecision    agent.ApprovalDecision
}

func (m *mockIncidentRunner) Start(ctx context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error) {
	m.mu.Lock()
	m.startCalls++
	fn := m.startFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, in)
	}
	return &agent.IncidentRunOutput{
		RunID:       in.RunID,
		Status:      "succeeded",
		FinalReport: "diagnosis complete",
	}, nil
}

func (m *mockIncidentRunner) Resume(ctx context.Context, runID, interruptID string, decision agent.ApprovalDecision) (*agent.IncidentRunOutput, error) {
	m.mu.Lock()
	m.resumeCalls++
	m.lastInterruptID = interruptID
	m.lastDecision = decision
	fn := m.resumeFn
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, runID, interruptID, decision)
	}
	return &agent.IncidentRunOutput{RunID: runID, Status: "succeeded", FinalReport: "closed loop"}, nil
}

func (m *mockIncidentRunner) snapshotCounts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startCalls, m.resumeCalls
}

func (m *mockIncidentRunner) snapshotResume() (string, agent.ApprovalDecision) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastInterruptID, m.lastDecision
}

type rollbackFunc func(ctx context.Context, approval *domain.ApprovalRequest) (string, error)

func (f rollbackFunc) Rollback(ctx context.Context, approval *domain.ApprovalRequest) (string, error) {
	return f(ctx, approval)
}

type incidentTestEnv struct {
	router       *gin.Engine
	svc          *application.Service
	runRepo      persistence.RunRepo
	eventRepo    persistence.RunEventRepo
	traceRepo    persistence.TraceSpanRepo
	approvalRepo persistence.ApprovalRepo
	auditRepo    persistence.AuditRepo
	cp           *persistence.SQLCheckPointStore
}

func setupIncidentTestEnv(t *testing.T, runner application.IncidentRunner) *incidentTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := persistence.OpenDB(config.DatabaseConfig{
		Driver: "sqlite",
		DSN:    filepath.Join(t.TempDir(), "incident-http.db"),
	})
	if err != nil {
		t.Fatalf("open incident test db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	store := persistence.NewStore(db)
	clusterRepo := persistence.ClusterRepo{Store: store}
	sessionRepo := persistence.SessionRepo{Store: store}
	messageRepo := persistence.MessageRepo{Store: store}
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	runRepo := persistence.RunRepo{Store: store}
	eventRepo := persistence.RunEventRepo{Store: store}
	traceRepo := persistence.TraceSpanRepo{Store: store}
	cp := persistence.NewSQLCheckPointStore(store)

	cipher := crypto.NewCipher("test-secret-key")
	k8sMgr := k8sclient.NewManager(cipher, false)
	svc := application.NewService(
		clusterRepo,
		sessionRepo,
		messageRepo,
		approvalRepo,
		auditRepo,
		k8sMgr,
		nil,
		cipher,
	)
	hub := application.NewRunEventHub(eventRepo)
	svc.SetRunEventHub(hub)
	svc.AttachIncidentRuntime(runRepo, eventRepo, traceRepo, cp, runner)
	router := httpiface.NewRouterWithOptions(svc, httpiface.RouterOptions{
		ProviderName: "mock-incident-runner",
		DBDriver:     "sqlite",
		Env:          "test",
	})
	return &incidentTestEnv{
		router:       router,
		svc:          svc,
		runRepo:      runRepo,
		eventRepo:    eventRepo,
		traceRepo:    traceRepo,
		approvalRepo: approvalRepo,
		auditRepo:    auditRepo,
		cp:           cp,
	}
}

func doJSONRequest(t *testing.T, router *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var reader *bytes.Buffer
	if body != "" {
		reader = bytes.NewBufferString(body)
	} else {
		reader = bytes.NewBuffer(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestIncidentRunInFlightDeduplication(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	runner := &mockIncidentRunner{
		startFn: func(ctx context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &agent.IncidentRunOutput{RunID: in.RunID, Status: "succeeded", FinalReport: "done"}, nil
		},
	}
	env := setupIncidentTestEnv(t, runner)
	payload := `{"session_id":"sess-1","cluster_id":"cluster-1","namespace":"default","target_kind":"Deployment","target_name":"web","user_prompt":"web pods CrashLoopBackOff"}`

	rec1 := doJSONRequest(t, env.router, http.MethodPost, "/api/v1/runs", payload)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("first run status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var first struct {
		RunID        string `json:"run_id"`
		Deduplicated bool   `json:"deduplicated"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &first); err != nil || first.RunID == "" {
		t.Fatalf("decode first run response: err=%v body=%s", err, rec1.Body.String())
	}
	if first.Deduplicated {
		t.Fatalf("first run must not be marked deduplicated: %s", rec1.Body.String())
	}

	rec2 := doJSONRequest(t, env.router, http.MethodPost, "/api/v1/runs", payload)
	if rec2.Code != http.StatusOK {
		t.Fatalf("deduplicated run status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var second struct {
		RunID        string `json:"run_id"`
		Deduplicated bool   `json:"deduplicated"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &second); err != nil {
		t.Fatalf("decode dedup response: %v body=%s", err, rec2.Body.String())
	}
	if !second.Deduplicated || second.RunID != first.RunID {
		t.Fatalf("expected deduplicated=true with run_id %s, got %+v", first.RunID, second)
	}
	waitUntil(t, 2*time.Second, "mock runner Start", func() bool {
		return len(started) > 0
	})
	startCalls, _ := runner.snapshotCounts()
	if startCalls != 1 {
		t.Fatalf("expected exactly 1 runner Start call, got %d", startCalls)
	}

	close(release)
	waitUntil(t, 3*time.Second, "run to finish", func() bool {
		run, err := env.runRepo.GetByID(ctx, first.RunID)
		return err == nil && run.Status == domain.RunSucceeded
	})

	// List and get endpoints reflect the durable run.
	recList := doJSONRequest(t, env.router, http.MethodGet, "/api/v1/runs", "")
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), first.RunID) {
		t.Fatalf("list runs status=%d body=%s", recList.Code, recList.Body.String())
	}
	recGet := doJSONRequest(t, env.router, http.MethodGet, "/api/v1/runs/"+first.RunID, "")
	if recGet.Code != http.StatusOK || !strings.Contains(recGet.Body.String(), `"succeeded"`) {
		t.Fatalf("get run status=%d body=%s", recGet.Code, recGet.Body.String())
	}
}

func TestIncidentTraceMetricsAndTree(t *testing.T) {
	env := setupIncidentTestEnv(t, &mockIncidentRunner{})
	ctx := context.Background()
	now := time.Now().UTC()
	run, _, err := env.runRepo.CreateOrFindActive(ctx, &domain.AgentRun{ID: "trace-test", TraceID: "trace", SessionID: "session", ClusterID: "cluster-1", Namespace: "default", TargetKind: "Deployment", TargetName: "web", Status: domain.RunWaitingApproval, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err = env.runRepo.UpdateMetrics(ctx, run.ID, 100, 20, 25, 0.001); err != nil {
		t.Fatal(err)
	}
	for _, span := range []*domain.TraceSpan{
		{SpanID: "root", Kind: "agent", Name: "root", LatencyMs: 30},
		{SpanID: "model", ParentSpanID: "root", Kind: "llm", Name: "chat", LatencyMs: 12, InputTokens: 100, CachedTokens: 25, OutputTokens: 20, CostUSD: 0.001},
	} {
		span.TraceID, span.RunID, span.StartedAt, span.Status = run.TraceID, run.ID, now, "ok"
		if err = env.traceRepo.Create(ctx, span); err != nil {
			t.Fatal(err)
		}
	}
	rec := doJSONRequest(t, env.router, http.MethodGet, "/api/v1/runs/"+run.ID+"/trace", "")
	var got application.RunTrace
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Tree) != 1 || got.Tree[0].Span.SpanID != "root" || len(got.Tree[0].Children) != 1 || got.Tree[0].Children[0].Span.SpanID != "model" || got.TotalLatencyMs != 30 || got.KVCacheHitRatio != 0.25 || got.EstimatedCostUSD != 0.001 || got.OutputTokens != 20 || got.InputTokens != 100 || got.CachedTokens != 25 {
		t.Fatal(rec.Body.String())
	}
}

func TestIncidentRunStreamLastEventIDReplay(t *testing.T) {
	ctx := context.Background()
	runner := &mockIncidentRunner{}
	env := setupIncidentTestEnv(t, runner)
	now := time.Now().UTC()
	run, _, err := env.runRepo.CreateOrFindActive(ctx, &domain.AgentRun{
		ID:         "run-sse-replay",
		SessionID:  "sess-sse",
		ClusterID:  "cluster-1",
		Namespace:  "default",
		TargetKind: "Deployment",
		TargetName: "web",
		UserPrompt: "replay stream",
		Status:     domain.RunWaitingApproval,
		TraceID:    "trace-sse-replay",
		CreatedAt:  now,
		UpdatedAt:  now,
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	eventInputs := []struct {
		eventType string
		payload   string
	}{
		{"status", `{"status":"queued"}`},
		{"preflight", `{"summary":"snapshot ready"}`},
		{"approval_pending", `{"approval_id":"apr-sse-1"}`},
		{"status", `{"status":"waiting_approval","approval_id":"apr-sse-1"}`},
	}
	seqs := make([]int64, 0, len(eventInputs))
	for _, ev := range eventInputs {
		seq, err := env.eventRepo.Append(ctx, &domain.RunEvent{
			RunID:       run.ID,
			EventType:   ev.eventType,
			PayloadJSON: ev.payload,
		})
		if err != nil {
			t.Fatalf("append event: %v", err)
		}
		seqs = append(seqs, seq)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+run.ID+"/stream", nil)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(seqs[0], 10))
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream content-type, got %q", ct)
	}
	body := rec.Body.String()
	if strings.Contains(body, fmt.Sprintf("id: %d\n", seqs[0])) {
		t.Fatalf("stream should not replay events <= Last-Event-ID %d:\n%s", seqs[0], body)
	}
	for i := 1; i < len(seqs); i++ {
		if !strings.Contains(body, fmt.Sprintf("id: %d\n", seqs[i])) {
			t.Fatalf("expected replayed event id %d in stream:\n%s", seqs[i], body)
		}
	}
	for _, marker := range []string{"event: preflight", "event: approval_pending", `"status":"waiting_approval"`} {
		if !strings.Contains(body, marker) {
			t.Fatalf("expected %q in stream body:\n%s", marker, body)
		}
	}
	// after_seq query parameter provides the same replay semantics.
	recQuery := httptest.NewRecorder()
	reqQuery := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+run.ID+"/stream?after_seq="+strconv.FormatInt(seqs[2], 10), nil)
	env.router.ServeHTTP(recQuery, reqQuery)
	if recQuery.Code != http.StatusOK {
		t.Fatalf("stream query status=%d body=%s", recQuery.Code, recQuery.Body.String())
	}
	queryBody := recQuery.Body.String()
	if !strings.Contains(queryBody, fmt.Sprintf("id: %d\n", seqs[3])) || strings.Contains(queryBody, fmt.Sprintf("id: %d\n", seqs[2])) {
		t.Fatalf("unexpected after_seq replay body:\n%s", queryBody)
	}
}

func TestIncidentInterruptConcurrentApproveOnlyOneWinsAndResumes(t *testing.T) {
	ctx := context.Background()
	var env *incidentTestEnv
	const (
		approvalID  = "apr-concurrent-1"
		interruptID = "interrupt-concurrent-1"
	)
	runner := &mockIncidentRunner{}
	runner.startFn = func(ctx context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error) {
		expires := time.Now().UTC().Add(30 * time.Minute)
		now := time.Now().UTC()
		apr := &domain.ApprovalRequest{
			ID:                    approvalID,
			SessionID:             in.SessionID,
			ClusterID:             in.ClusterID,
			RunID:                 in.RunID,
			StepSeq:               1,
			Action:                "apply_manifest",
			Namespace:             "default",
			Summary:               "Increase checkout memory limit",
			RiskLevel:             domain.RiskL2Mutate,
			ManifestYAML:          "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\n",
			PreviousYAML:          "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\nspec:\n  replicas: 1\n",
			ProjectedYAML:         "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\nspec:\n  replicas: 2\n",
			UnifiedDiff:           "- replicas: 1\n+ replicas: 2\n",
			Status:                domain.ApprovalPending,
			TargetKind:            "Deployment",
			TargetName:            "checkout",
			TargetResourceVersion: "100",
			DeliveryChannel:       agent.ChannelDirectApply,
			ExpiresAt:             &expires,
			CreatedAt:             now,
			UpdatedAt:             now,
		}
		if err := env.approvalRepo.Create(ctx, apr); err != nil {
			return nil, err
		}
		return &agent.IncidentRunOutput{
			RunID:        in.RunID,
			Status:       "waiting_approval",
			Interrupted:  true,
			InterruptID:  interruptID,
			ApprovalID:   approvalID,
			InputTokens:  100,
			OutputTokens: 20,
			CachedTokens: 10,
			StepCount:    1,
			Proposal: &agent.RemediationProposal{
				Action:                "apply_manifest",
				Summary:               "Increase checkout memory limit",
				Namespace:             "default",
				TargetKind:            "Deployment",
				TargetName:            "checkout",
				TargetResourceVersion: "100",
				ApprovalID:            approvalID,
				DeliveryChannel:       agent.ChannelDirectApply,
			},
		}, nil
	}
	runner.resumeFn = func(ctx context.Context, runID, interruptID string, decision agent.ApprovalDecision) (*agent.IncidentRunOutput, error) {
		time.Sleep(80 * time.Millisecond)
		return &agent.IncidentRunOutput{
			RunID:           runID,
			Status:          "succeeded",
			FinalReport:     "closed loop succeeded",
			ExecutionResult: "server-side apply applied",
			InputTokens:     300,
			OutputTokens:    50,
			CachedTokens:    120,
			StepCount:       3,
			Verification: &agent.VerifyReport{
				Passed:            true,
				Summary:           "steady state verified",
				DesiredReplicas:   2,
				UpdatedReplicas:   2,
				ReadyReplicas:     2,
				AvailableReplicas: 2,
			},
		}, nil
	}
	env = setupIncidentTestEnv(t, runner)

	rec := doJSONRequest(t, env.router, http.MethodPost, "/api/v1/runs",
		`{"session_id":"sess-concurrent","cluster_id":"cluster-prod","namespace":"default","target_kind":"Deployment","target_name":"checkout","user_prompt":"checkout OOMKilled"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start run status=%d body=%s", rec.Code, rec.Body.String())
	}
	var started struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.RunID == "" {
		t.Fatalf("decode run id: %v body=%s", err, rec.Body.String())
	}
	waitUntil(t, 3*time.Second, "run waiting_approval with persisted interrupt_id", func() bool {
		run, err := env.runRepo.GetByID(ctx, started.RunID)
		if err != nil || run.Status != domain.RunWaitingApproval {
			return false
		}
		apr, err := env.approvalRepo.GetByID(ctx, approvalID)
		return err == nil && apr.Status == domain.ApprovalPending && apr.InterruptID == interruptID
	})

	const workers = 5
	var wg sync.WaitGroup
	startBarrier := make(chan struct{})
	codes := make([]int, workers)
	bodies := make([]string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startBarrier
			r := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+approvalID+"/approve",
				bytes.NewBufferString(fmt.Sprintf(`{"comment":"approve-%d"}`, idx)))
			req.Header.Set("Content-Type", "application/json")
			env.router.ServeHTTP(r, req)
			codes[idx] = r.Code
			bodies[idx] = r.Body.String()
		}(i)
	}
	close(startBarrier)
	wg.Wait()

	success, conflict := 0, 0
	for i, code := range codes {
		switch code {
		case http.StatusOK:
			success++
		case http.StatusConflict:
			conflict++
		default:
			t.Fatalf("worker %d unexpected status %d body=%s", i, code, bodies[i])
		}
	}
	if success != 1 || conflict != workers-1 {
		t.Fatalf("expected 1 success and %d conflicts, got success=%d conflict=%d codes=%v bodies=%v",
			workers-1, success, conflict, codes, bodies)
	}
	_, resumeCalls := runner.snapshotCounts()
	if resumeCalls != 1 {
		t.Fatalf("expected Resume to be called exactly once, got %d", resumeCalls)
	}
	usedInterrupt, decision := runner.snapshotResume()
	if usedInterrupt != interruptID || !decision.Approved {
		t.Fatalf("unexpected Resume invocation: interrupt_id=%q decision=%+v", usedInterrupt, decision)
	}

	approval, err := env.approvalRepo.GetByID(ctx, approvalID)
	if err != nil {
		t.Fatalf("reload approval: %v", err)
	}
	if approval.Status != domain.ApprovalExecuted || approval.InterruptID != interruptID {
		t.Fatalf("expected executed approval retaining interrupt_id, got %+v", approval)
	}
	run, err := env.runRepo.GetByID(ctx, started.RunID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	if run.Status != domain.RunSucceeded || run.InputTokens != 300 || run.OutputTokens != 50 || run.CachedTokens != 120 {
		t.Fatalf("expected succeeded run with token metrics, got %+v", run)
	}
	logs, err := env.auditRepo.ListRecent(ctx, 20)
	if err != nil {
		t.Fatalf("list audit logs: %v", err)
	}
	foundAudit := false
	for _, l := range logs {
		if l.Action == "approve_and_resume" && strings.Contains(l.Detail, approvalID) {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("expected approve_and_resume audit log, got %+v", logs)
	}
	// Trace endpoint works for completed incident runs.
	traceRec := doJSONRequest(t, env.router, http.MethodGet, "/api/v1/runs/"+started.RunID+"/trace", "")
	if traceRec.Code != http.StatusOK || !strings.Contains(traceRec.Body.String(), `"spans"`) {
		t.Fatalf("trace endpoint status=%d body=%s", traceRec.Code, traceRec.Body.String())
	}
}

func TestRollbackClaimAndForbiddenStates(t *testing.T) {
	env := setupIncidentTestEnv(t, &mockIncidentRunner{})
	ctx := context.Background()
	var writes atomic.Int32
	env.svc.SetRollbackExecutor(rollbackFunc(func(context.Context, *domain.ApprovalRequest) (string, error) {
		writes.Add(1)
		return "ok", nil
	}))
	base := domain.ApprovalRequest{ID: "rollback-concurrent", SessionID: "test", Namespace: "default", Status: domain.ApprovalExecuted, DeliveryChannel: agent.ChannelDirectApply, TargetKind: "Service", TargetName: "web", PreviousYAML: "apiVersion: v1\nkind: Service\nmetadata: {name: web}"}
	for i, change := range []func(*domain.ApprovalRequest){
		func(a *domain.ApprovalRequest) { a.Status = domain.ApprovalPending },
		func(a *domain.ApprovalRequest) { a.Status = domain.ApprovalRejected },
		func(a *domain.ApprovalRequest) { a.Status = domain.ApprovalExpired },
		func(a *domain.ApprovalRequest) { a.DeliveryChannel = agent.ChannelGitOpsPR },
		func(a *domain.ApprovalRequest) { a.TargetName = "another" },
	} {
		a := base
		a.ID = fmt.Sprintf("blocked-%d", i)
		change(&a)
		if err := env.approvalRepo.Create(ctx, &a); err != nil {
			t.Fatal(err)
		}
		if _, err := env.svc.RollbackApproval(ctx, a.ID, "test"); err == nil {
			t.Fatal("forbidden rollback accepted")
		}
	}
	if writes.Load() != 0 {
		t.Fatal("blocked rollback caused write")
	}
	if err := env.approvalRepo.Create(ctx, &base); err != nil {
		t.Fatal(err)
	}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := env.svc.RollbackApproval(ctx, base.ID, "test"); err == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if writes.Load() != 1 || successes.Load() != 1 {
		t.Fatalf("writes=%d success=%d", writes.Load(), successes.Load())
	}
}

func TestIncidentApprovalRollbackWritesStatusAndAudit(t *testing.T) {
	ctx := context.Background()
	runner := &mockIncidentRunner{}
	env := setupIncidentTestEnv(t, runner)
	now := time.Now().UTC()
	approval := &domain.ApprovalRequest{
		ID:              "apr-rollback-1",
		SessionID:       "sess-rollback",
		ClusterID:       "cluster-prod",
		RunID:           "run-rollback-1",
		Action:          "apply_manifest",
		Namespace:       "default",
		Summary:         "checkout memory increase",
		RiskLevel:       domain.RiskL2Mutate,
		ManifestYAML:    "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\nspec:\n  replicas: 2\n",
		PreviousYAML:    "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\nspec:\n  replicas: 1\n",
		UnifiedDiff:     "- replicas: 1\n+ replicas: 2\n",
		Status:          domain.ApprovalExecuted,
		RollbackStatus:  "none",
		TargetKind:      "Deployment",
		TargetName:      "checkout",
		DeliveryChannel: agent.ChannelDirectApply,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := env.approvalRepo.Create(ctx, approval); err != nil {
		t.Fatalf("create approval: %v", err)
	}
	var calls int32
	env.svc.SetRollbackExecutor(rollbackFunc(func(ctx context.Context, req *domain.ApprovalRequest) (string, error) {
		atomic.AddInt32(&calls, 1)
		if req.ID != approval.ID || strings.TrimSpace(req.PreviousYAML) == "" {
			return "", fmt.Errorf("unexpected rollback request")
		}
		return "previous snapshot re-applied", nil
	}))

	rec := doJSONRequest(t, env.router, http.MethodPost, "/api/v1/approvals/"+approval.ID+"/rollback", `{"comment":"rollback bad rollout"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback status=%d body=%s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected rollback executor to be called once, got %d", calls)
	}
	reloaded, err := env.approvalRepo.GetByID(ctx, approval.ID)
	if err != nil {
		t.Fatalf("reload approval: %v", err)
	}
	if reloaded.RollbackStatus != "rolled_back" {
		t.Fatalf("expected rollback_status=rolled_back, got %q", reloaded.RollbackStatus)
	}
	logs, err := env.auditRepo.ListRecent(ctx, 20)
	if err != nil {
		t.Fatalf("list audit logs: %v", err)
	}
	found := false
	for _, l := range logs {
		if l.Action == "rollback_approval" && l.Status == "rolled_back" && strings.Contains(l.Detail, approval.ID) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected rolled_back audit log, got %+v", logs)
	}
}
