package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

// --- test harness ---

type testEnv struct {
	db        *gorm.DB
	store     *persistence.Store
	cp        *persistence.SQLCheckPointStore
	approvals persistence.ApprovalRepo
	path      string
}

func openTestEnv(t *testing.T, path string) *testEnv {
	t.Helper()
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: path})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	store := persistence.NewStore(db)
	return &testEnv{
		db:        db,
		store:     store,
		cp:        persistence.NewSQLCheckPointStore(store),
		approvals: persistence.ApprovalRepo{Store: store},
		path:      path,
	}
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	return openTestEnv(t, filepath.Join(t.TempDir(), "incident-test.db"))
}

func (e *testEnv) close(t *testing.T) {
	t.Helper()
	sqlDB, err := e.db.DB()
	if err == nil {
		_ = sqlDB.Close()
	}
}

type scriptedProvider struct {
	mu        sync.Mutex
	responses []*llm.ChatResponse
	requests  []llm.ChatRequest
	calls     int
}

func (p *scriptedProvider) Name() string { return "scripted-provider" }

func (p *scriptedProvider) ChatStream(ctx context.Context, req llm.ChatRequest, onToken func(delta string)) (*llm.ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	msgCopy := make([]llm.Message, len(req.Messages))
	copy(msgCopy, req.Messages)
	toolsCopy := make([]tools.Spec, len(req.Tools))
	copy(toolsCopy, req.Tools)
	p.requests = append(p.requests, llm.ChatRequest{Messages: msgCopy, Tools: toolsCopy, Temperature: req.Temperature})
	idx := p.calls
	p.calls++
	if idx >= len(p.responses) {
		return finalResponse("scripted fallback final answer"), nil
	}
	resp := p.responses[idx]
	if onToken != nil && resp.Content != "" {
		onToken(resp.Content)
	}
	return resp, nil
}

func (p *scriptedProvider) snapshotRequests() []llm.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]llm.ChatRequest, len(p.requests))
	copy(out, p.requests)
	return out
}

func toolCallResponse(id, name, args string) *llm.ChatResponse {
	return &llm.ChatResponse{
		FinishReason: "tool_calls",
		ToolCalls: []llm.ToolCall{{
			ID:   id,
			Type: "function",
			Function: llm.FunctionCall{
				Name:      name,
				Arguments: args,
			},
		}},
		Usage: llm.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedTokens: 30},
	}
}

func finalResponse(content string) *llm.ChatResponse {
	return &llm.ChatResponse{
		Content:      content,
		FinishReason: "stop",
		Usage:        llm.Usage{PromptTokens: 50, CompletionTokens: 10, TotalTokens: 60, CachedTokens: 15},
	}
}

type fakePreflight struct {
	mu     sync.Mutex
	result *agent.PreflightResult
	calls  int
}

func (f *fakePreflight) Fetch(ctx context.Context, in agent.IncidentRunInput) (*agent.PreflightResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.result == nil {
		return &agent.PreflightResult{Summary: "preflight snapshot"}, nil
	}
	cp := *f.result
	cp.Runbooks = append([]agent.RunbookSnippet(nil), f.result.Runbooks...)
	return &cp, nil
}

type fakeTools struct {
	mu             sync.Mutex
	specs          []tools.Spec
	delays         map[string]time.Duration
	waitForContext map[string]bool
	execCounts     map[string]int
	argsSeen       []string
}

func newFakeTools(specs ...tools.Spec) *fakeTools {
	return &fakeTools{
		specs:          specs,
		delays:         map[string]time.Duration{},
		waitForContext: map[string]bool{},
		execCounts:     map[string]int{},
	}
}

func (f *fakeTools) ListTools() []tools.Spec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]tools.Spec(nil), f.specs...)
}

func (f *fakeTools) Execute(ctx context.Context, in agent.IncidentRunInput, toolName, argsJSON string) (string, error) {
	f.mu.Lock()
	f.execCounts[toolName]++
	f.argsSeen = append(f.argsSeen, argsJSON)
	delay := f.delays[toolName]
	wait := f.waitForContext[toolName]
	f.mu.Unlock()
	if wait {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if delay > 0 {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(delay):
		}
	}
	return fmt.Sprintf(`{"tool":%q,"args":%s}`, toolName, argsJSON), nil
}

func (f *fakeTools) execCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.execCounts[name]
}

type fakePolicy struct {
	mu            sync.Mutex
	report        *manifest.ValidationReport
	dry           *agent.DryRunResult
	validateCalls int
	dryCalls      int
}

func (f *fakePolicy) Validate(ctx context.Context, req agent.RemediationCheckInput) (*manifest.ValidationReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validateCalls++
	if f.report == nil {
		return &manifest.ValidationReport{
			Valid: true,
			Resources: []manifest.ResourceSummary{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "checkout",
				Namespace:  "checkout",
			}},
		}, nil
	}
	cp := *f.report
	cp.Findings = append([]manifest.Finding(nil), f.report.Findings...)
	cp.Resources = append([]manifest.ResourceSummary(nil), f.report.Resources...)
	cp.RiskNotes = append([]string(nil), f.report.RiskNotes...)
	return &cp, nil
}

func (f *fakePolicy) DryRunDiff(ctx context.Context, req agent.RemediationCheckInput) (*agent.DryRunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dryCalls++
	if f.dry == nil {
		return &agent.DryRunResult{
			PreviousYAML:          "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\n  resourceVersion: \"100\"\n",
			ProjectedYAML:         "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\n",
			UnifiedDiff:           "--- previous\n+++ projected\n@@ -1 +1 @@\n-  memory: 128Mi\n+  memory: 512Mi\n",
			TargetKind:            "Deployment",
			TargetName:            "checkout",
			TargetResourceVersion: "100",
		}, nil
	}
	cp := *f.dry
	cp.RiskNotes = append([]string(nil), f.dry.RiskNotes...)
	return &cp, nil
}

type fakeRemediation struct {
	mu               sync.Mutex
	currentRV        string
	prURL            string
	verifyReport     *agent.VerifyReport
	directApplyCalls int
	rolloutUndoCalls int
	createPRCalls    int
	verifyCalls      int
	checkRVCalls     int
	lastApplied      *agent.RemediationProposal
}

func (f *fakeRemediation) CheckResourceVersion(ctx context.Context, in agent.IncidentRunInput, targetKind, targetName string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkRVCalls++
	if f.currentRV == "" {
		return "100", nil
	}
	return f.currentRV, nil
}

func (f *fakeRemediation) DirectApply(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.directApplyCalls++
	p := *proposal
	f.lastApplied = &p
	return "server-side apply applied", nil
}

func (f *fakeRemediation) RolloutUndo(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rolloutUndoCalls++
	p := *proposal
	f.lastApplied = &p
	return "rollout undo completed", nil
}

func (f *fakeRemediation) CreateGitOpsPR(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createPRCalls++
	if f.prURL != "" {
		return f.prURL, nil
	}
	return "https://github.com/example/gitops/pull/42", nil
}

func (f *fakeRemediation) VerifyRollout(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (*agent.VerifyReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls++
	if f.verifyReport != nil {
		cp := *f.verifyReport
		cp.WarningEvents = append([]string(nil), f.verifyReport.WarningEvents...)
		return &cp, nil
	}
	return &agent.VerifyReport{
		Passed:             true,
		Summary:            "observedGeneration matched, all replicas ready and restartCount stable for 20s",
		TargetKind:         "Deployment",
		TargetName:         "checkout",
		DesiredReplicas:    2,
		UpdatedReplicas:    2,
		ReadyReplicas:      2,
		AvailableReplicas:  2,
		Generation:         2,
		ObservedGeneration: 2,
	}, nil
}

type recordedEvent struct {
	runID     string
	eventType string
	payload   any
}

type recordingEvents struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (r *recordingEvents) Emit(ctx context.Context, runID, eventType string, payload any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recordedEvent{runID: runID, eventType: eventType, payload: payload})
}

func (r *recordingEvents) snapshot() []recordedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedEvent(nil), r.events...)
}

func remediationManifest() string {
	return `apiVersion: apps/v1
kind: Deployment
metadata:
  name: checkout
  namespace: checkout
spec:
  replicas: 2
  selector:
    matchLabels:
      app: checkout
  template:
    metadata:
      labels:
        app: checkout
    spec:
      containers:
        - name: checkout
          image: ghcr.io/example/checkout:1.2.3
          resources:
            limits:
              memory: 512Mi
`
}

func proposeArgs(t *testing.T, summary string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"action":        "apply_manifest",
		"summary":       summary,
		"namespace":     "checkout",
		"manifest_yaml": remediationManifest(),
	})
	if err != nil {
		t.Fatalf("marshal propose args: %v", err)
	}
	return string(b)
}

func standardSpecs() []tools.Spec {
	return []tools.Spec{
		{
			Name:        "propose_remediation",
			Description: "Propose an L2 remediation manifest for human approval",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":        map[string]any{"type": "string"},
					"summary":       map[string]any{"type": "string"},
					"manifest_yaml": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "k8s_get_pod_logs",
			Description: "Fetch pod logs",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pod_name":   map[string]any{"type": "string"},
					"tail_lines": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "k8s_cluster_overview",
			Description: "Inspect cluster overview",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"namespace": map[string]any{"type": "string"}},
			},
		},
	}
}

func newRunner(
	t *testing.T,
	env *testEnv,
	provider llm.Provider,
	preflight *fakePreflight,
	exec *fakeTools,
	policy *fakePolicy,
	remediation *fakeRemediation,
	cfg agent.CircuitBreakerConfig,
	events *recordingEvents,
) *agent.IncidentRunner {
	t.Helper()
	deps := agent.IncidentDeps{
		ChatModel:   llm.NewEinoChatModelAdapter(provider),
		Preflight:   preflight,
		Tools:       exec,
		Policy:      policy,
		Remediation: remediation,
		Approvals:   env.approvals,
		Events:      events,
		Config:      cfg,
	}
	runner, err := agent.NewIncidentRunner(deps, env.cp)
	if err != nil {
		t.Fatalf("NewIncidentRunner: %v", err)
	}
	return runner
}

func defaultInput(runID string) agent.IncidentRunInput {
	return agent.IncidentRunInput{
		RunID:      runID,
		SessionID:  "sess-incident",
		ClusterID:  "cluster-prod",
		Namespace:  "checkout",
		TargetKind: "Deployment",
		TargetName: "checkout",
		UserPrompt: "checkout Deployment 正在 CrashLoopBackOff，请诊断根因并给出修复方案",
	}
}

func defaultPreflight() *fakePreflight {
	return &fakePreflight{result: &agent.PreflightResult{
		Summary:         "Deployment checkout has CrashLoopBackOff; previous container exited with code 137",
		GitOpsManagedBy: "",
		DeliveryMode:    agent.ChannelDirectApply,
		Runbooks: []agent.RunbookSnippet{{
			ID:       "crashloop",
			Title:    "CrashLoopBackOff runbook",
			Category: "workload",
			Snippet:  "inspect previous=true logs and memory limits",
		}},
	}}
}

// --- scenario 1: end-to-end interrupt and cross-instance resume ---

func TestIncidentGraphEndToEndInterruptAndCrossInstanceResume(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_logs", "k8s_get_pod_logs", `{"pod_name":"checkout-0","tail_lines":50}`),
		toolCallResponse("call_proposal", "propose_remediation", proposeArgs(t, "Increase checkout memory limit to 512Mi")),
	}}
	preflight := defaultPreflight()
	exec := newFakeTools(standardSpecs()...)
	policy := &fakePolicy{}
	remediation := &fakeRemediation{}
	events := &recordingEvents{}
	cfg := agent.DefaultCircuitBreakerConfig()

	runner1 := newRunner(t, env, provider, preflight, exec, policy, remediation, cfg, events)
	runID := "run-e2e-1"
	out1, err := runner1.Start(ctx, defaultInput(runID))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !out1.Interrupted {
		t.Fatalf("expected Interrupted=true, got %+v", out1)
	}
	if out1.InterruptID == "" {
		t.Fatalf("expected non-empty InterruptID")
	}
	if out1.ApprovalID == "" {
		t.Fatalf("expected non-empty ApprovalID")
	}
	if out1.Status != "waiting_approval" {
		t.Fatalf("expected waiting_approval status, got %q", out1.Status)
	}
	if out1.Proposal == nil {
		t.Fatalf("expected proposal in interrupt output")
	}
	if out1.Proposal.TargetResourceVersion != "100" || out1.Proposal.PreviousYAML == "" {
		t.Fatalf("proposal anchors missing: %+v", out1.Proposal)
	}
	if out1.InputTokens != 200 || out1.OutputTokens != 40 || out1.CachedTokens != 60 {
		t.Fatalf("unexpected token aggregation: in=%d out=%d cached=%d", out1.InputTokens, out1.OutputTokens, out1.CachedTokens)
	}
	if exec.execCount("k8s_get_pod_logs") != 1 {
		t.Fatalf("expected read-only tool to execute once, got %d", exec.execCount("k8s_get_pod_logs"))
	}

	// Verify checkpoint and approval are durably persisted in SQLite.
	payload, existed, err := env.cp.Get(ctx, runID)
	if err != nil || !existed || len(payload) == 0 {
		t.Fatalf("expected checkpoint persisted for %s: existed=%v len=%d err=%v", runID, existed, len(payload), err)
	}
	approval, err := env.approvals.GetByID(ctx, out1.ApprovalID)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.Status != domain.ApprovalPending || approval.TargetResourceVersion != "100" ||
		approval.PreviousYAML == "" || approval.DeliveryChannel != agent.ChannelDirectApply {
		t.Fatalf("unexpected persisted approval: %+v", approval)
	}
	if approval.RunID != runID || approval.StepSeq != 2 {
		t.Fatalf("expected approval anchored to run/step (%s,2), got (%s,%d)", runID, approval.RunID, approval.StepSeq)
	}

	// Verify KV-cache static prefix stability and dynamic user turn isolation.
	reqs := provider.snapshotRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 LLM calls before interrupt, got %d", len(reqs))
	}
	sys0 := reqs[0].Messages[0].Content
	sys1 := reqs[1].Messages[0].Content
	if reqs[0].Messages[0].Role != "system" || sys0 != sys1 {
		t.Fatalf("static system prompt changed between steps")
	}
	for _, forbidden := range []string{runID, "CrashLoopBackOff", "CrashLoopBackOff runbook", "checkout", "argocd"} {
		if strings.Contains(sys0, forbidden) {
			t.Fatalf("static system prompt was contaminated with dynamic value %q", forbidden)
		}
	}
	userTurn1 := reqs[0].Messages[1]
	if userTurn1.Role != "user" || !strings.Contains(userTurn1.Content, "CrashLoopBackOff") ||
		!strings.Contains(userTurn1.Content, "CrashLoopBackOff runbook") ||
		!strings.Contains(userTurn1.Content, "请诊断根因") {
		t.Fatalf("user turn #1 missing dynamic preflight context: %q", userTurn1.Content)
	}
	if len(reqs[0].Tools) != 3 || len(reqs[1].Tools) != 3 {
		t.Fatalf("expected frozen tool list of 3 tools, got %d/%d", len(reqs[0].Tools), len(reqs[1].Tools))
	}
	toolNames0 := []string{reqs[0].Tools[0].Name, reqs[0].Tools[1].Name, reqs[0].Tools[2].Name}
	toolNames1 := []string{reqs[1].Tools[0].Name, reqs[1].Tools[1].Name, reqs[1].Tools[2].Name}
	wantOrder := []string{"k8s_cluster_overview", "k8s_get_pod_logs", "propose_remediation"}
	for i := range wantOrder {
		if toolNames0[i] != wantOrder[i] || toolNames1[i] != wantOrder[i] {
			t.Fatalf("tool schema not frozen in sorted order: got %v / %v, want %v", toolNames0, toolNames1, wantOrder)
		}
	}

	// Simulate process restart: close the DB and build a brand-new runner over the same SQLite file.
	env.close(t)
	env2 := openTestEnv(t, env.path)
	defer env2.close(t)
	events2 := &recordingEvents{}
	runner2 := newRunner(t, env2, provider, preflight, exec, policy, remediation, cfg, events2)

	out2, err := runner2.Resume(ctx, runID, out1.InterruptID, agent.ApprovalDecision{
		Approved: true,
		Comment:  "LGTM",
		Reviewer: "oncall",
	})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if out2.Interrupted {
		t.Fatalf("expected resumed run to finish, got interrupt %+v", out2)
	}
	if out2.Status != "succeeded" {
		t.Fatalf("expected succeeded status, got %q", out2.Status)
	}
	if out2.Verification == nil || !out2.Verification.Passed {
		t.Fatalf("expected passing verification report, got %+v", out2.Verification)
	}
	if !strings.Contains(out2.FinalReport, "Closed-Loop Report") || !strings.Contains(out2.FinalReport, "PASSED") {
		t.Fatalf("unexpected final report: %q", out2.FinalReport)
	}
	if remediation.directApplyCalls != 1 || remediation.verifyCalls != 1 || remediation.checkRVCalls != 1 {
		t.Fatalf("unexpected remediation calls: apply=%d verify=%d checkRV=%d",
			remediation.directApplyCalls, remediation.verifyCalls, remediation.checkRVCalls)
	}
	if remediation.createPRCalls != 0 || remediation.rolloutUndoCalls != 0 {
		t.Fatalf("unexpected alternative delivery calls: pr=%d undo=%d", remediation.createPRCalls, remediation.rolloutUndoCalls)
	}
	approval2, err := env2.approvals.GetByID(ctx, out1.ApprovalID)
	if err != nil {
		t.Fatalf("reload approval after resume: %v", err)
	}
	if approval2.Status != domain.ApprovalExecuted {
		t.Fatalf("expected approval executed, got %s", approval2.Status)
	}
	if approval2.ExecutionOutput != "server-side apply applied" {
		t.Fatalf("unexpected approval execution output: %q", approval2.ExecutionOutput)
	}
	sawPending, sawVerify := false, false
	for _, ev := range events.snapshot() {
		if ev.eventType == "approval_pending" {
			sawPending = true
		}
	}
	for _, ev := range events2.snapshot() {
		if ev.eventType == "verify_progress" {
			sawVerify = true
		}
	}
	if !sawPending || !sawVerify {
		t.Fatalf("expected approval_pending and verify_progress events, got pending=%v verify=%v", sawPending, sawVerify)
	}
}

// --- scenario 2: rejection flows back to LLM planner without mutation ---

func TestIncidentGraphApprovalRejectedSelfHealsBackToPlanner(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_proposal", "propose_remediation", proposeArgs(t, "Increase memory limit")),
		finalResponse("替代方案：先人工确认内存画像并输出收尾建议，未执行任何变更"),
	}}
	preflight := defaultPreflight()
	exec := newFakeTools(standardSpecs()...)
	policy := &fakePolicy{}
	remediation := &fakeRemediation{}
	runner := newRunner(t, env, provider, preflight, exec, policy, remediation,
		agent.DefaultCircuitBreakerConfig(), &recordingEvents{})

	runID := "run-reject-1"
	out1, err := runner.Start(ctx, defaultInput(runID))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !out1.Interrupted || out1.InterruptID == "" {
		t.Fatalf("expected interrupt, got %+v", out1)
	}
	out2, err := runner.Resume(ctx, runID, out1.InterruptID, agent.ApprovalDecision{
		Approved: false,
		Comment:  "Too risky for production",
		Reviewer: "sre-lead",
	})
	if err != nil {
		t.Fatalf("Resume reject: %v", err)
	}
	if out2.Interrupted {
		t.Fatalf("rejection should settle without another interrupt: %+v", out2)
	}
	if !strings.Contains(out2.FinalReport, "替代方案") {
		t.Fatalf("expected alternative closing plan, got %q", out2.FinalReport)
	}
	if remediation.directApplyCalls != 0 || remediation.rolloutUndoCalls != 0 || remediation.createPRCalls != 0 {
		t.Fatalf("rejection must not execute mutation: apply=%d undo=%d pr=%d",
			remediation.directApplyCalls, remediation.rolloutUndoCalls, remediation.createPRCalls)
	}
	reqs := provider.snapshotRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected planner to be re-invoked after rejection, got %d calls", len(reqs))
	}
	lastMsgs := reqs[1].Messages
	foundRejectFeedback := false
	for _, m := range lastMsgs {
		if m.Role == "tool" && strings.Contains(m.Content, "APPROVAL_REJECTED") &&
			strings.Contains(m.Content, "Too risky for production") {
			foundRejectFeedback = true
		}
	}
	if !foundRejectFeedback {
		t.Fatalf("rejection feedback was not injected as tool result: %+v", lastMsgs)
	}
	approval, err := env.approvals.GetByID(ctx, out1.ApprovalID)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.Status != domain.ApprovalRejected || approval.ReviewerComment != "Too risky for production" {
		t.Fatalf("unexpected approval after rejection: %+v", approval)
	}
}

// --- scenario 3: resourceVersion drift aborts execution ---

func TestIncidentGraphResourceVersionDriftAbortsAndReplans(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_proposal", "propose_remediation", proposeArgs(t, "Increase memory limit")),
		finalResponse("检测到集群资源已漂移，已重新计算 Diff 并收尾"),
	}}
	preflight := defaultPreflight()
	exec := newFakeTools(standardSpecs()...)
	policy := &fakePolicy{dry: &agent.DryRunResult{
		PreviousYAML:          "previous-yaml-rv-100",
		ProjectedYAML:         "projected-yaml",
		UnifiedDiff:           "- memory: 128Mi\n+ memory: 512Mi",
		TargetKind:            "Deployment",
		TargetName:            "checkout",
		TargetResourceVersion: "100",
	}}
	remediation := &fakeRemediation{currentRV: "100"}
	runner := newRunner(t, env, provider, preflight, exec, policy, remediation,
		agent.DefaultCircuitBreakerConfig(), &recordingEvents{})

	runID := "run-drift-1"
	out1, err := runner.Start(ctx, defaultInput(runID))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !out1.Interrupted || out1.Proposal == nil || out1.Proposal.TargetResourceVersion != "100" {
		t.Fatalf("expected interrupt anchored at RV=100, got %+v", out1)
	}

	// Cluster changes between approval creation and resume.
	remediation.mu.Lock()
	remediation.currentRV = "101"
	remediation.mu.Unlock()

	out2, err := runner.Resume(ctx, runID, out1.InterruptID, agent.ApprovalDecision{Approved: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if remediation.directApplyCalls != 0 {
		t.Fatalf("DirectApply must not be called on resourceVersion drift")
	}
	if remediation.rolloutUndoCalls != 0 || remediation.createPRCalls != 0 {
		t.Fatalf("unexpected mutation calls on drift: undo=%d pr=%d", remediation.rolloutUndoCalls, remediation.createPRCalls)
	}
	if out2.ExecutionResult != "drift_aborted" {
		t.Fatalf("expected drift_aborted execution result, got %q", out2.ExecutionResult)
	}
	reqs := provider.snapshotRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected drift feedback to re-invoke planner, got %d LLM calls", len(reqs))
	}
	foundDrift := false
	for _, m := range reqs[1].Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "DRIFT_ABORTED") &&
			strings.Contains(m.Content, "100") && strings.Contains(m.Content, "101") {
			foundDrift = true
		}
	}
	if !foundDrift {
		t.Fatalf("drift information was not injected as tool result: %+v", reqs[1].Messages)
	}
	approval, err := env.approvals.GetByID(ctx, out1.ApprovalID)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.Status != domain.ApprovalDriftAborted {
		t.Fatalf("expected approval drift_aborted, got %s", approval.Status)
	}
}

// --- scenario 4: ArgoCD GitOps dual-track delivery ---

func TestIncidentGraphGitOpsDeliveryCreatesPRWithoutDirectApply(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_proposal", "propose_remediation", proposeArgs(t, "Increase memory limit")),
	}}
	preflight := &fakePreflight{result: &agent.PreflightResult{
		Summary:         "ArgoCD manages deployment checkout",
		GitOpsManagedBy: "argocd:checkout",
		DeliveryMode:    agent.ChannelGitOpsPR,
	}}
	exec := newFakeTools(standardSpecs()...)
	policy := &fakePolicy{}
	remediation := &fakeRemediation{prURL: "https://github.com/example/gitops/pull/77"}
	runner := newRunner(t, env, provider, preflight, exec, policy, remediation,
		agent.DefaultCircuitBreakerConfig(), &recordingEvents{})

	runID := "run-gitops-1"
	out1, err := runner.Start(ctx, defaultInput(runID))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !out1.Interrupted || out1.Proposal == nil {
		t.Fatalf("expected interrupt with proposal, got %+v", out1)
	}
	if out1.Proposal.DeliveryChannel != agent.ChannelGitOpsPR || out1.Proposal.GitOpsManagedBy != "argocd:checkout" {
		t.Fatalf("expected gitops_pr channel, got %+v", out1.Proposal)
	}
	approval, err := env.approvals.GetByID(ctx, out1.ApprovalID)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	if approval.DeliveryChannel != agent.ChannelGitOpsPR || approval.GitOpsManagedBy != "argocd:checkout" {
		t.Fatalf("expected persisted gitops approval, got %+v", approval)
	}

	out2, err := runner.Resume(ctx, runID, out1.InterruptID, agent.ApprovalDecision{Approved: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if remediation.createPRCalls != 1 {
		t.Fatalf("expected CreateGitOpsPR once, got %d", remediation.createPRCalls)
	}
	if remediation.directApplyCalls != 0 {
		t.Fatalf("GitOps managed cluster must never be DirectApply'd, got %d calls", remediation.directApplyCalls)
	}
	if remediation.checkRVCalls != 0 || remediation.verifyCalls != 0 {
		t.Fatalf("unexpected direct-apply-only calls: checkRV=%d verify=%d", remediation.checkRVCalls, remediation.verifyCalls)
	}
	if out2.Status != "awaiting_merge" || !strings.Contains(out2.FinalReport, "pull/77") {
		t.Fatalf("expected GitOps PR report, got status=%q report=%q", out2.Status, out2.FinalReport)
	}
	approval2, err := env.approvals.GetByID(ctx, out1.ApprovalID)
	if err != nil {
		t.Fatalf("reload approval: %v", err)
	}
	if approval2.Status != domain.ApprovalExecuted || approval2.PRURL != "https://github.com/example/gitops/pull/77" {
		t.Fatalf("expected approval executed with PR URL, got %+v", approval2)
	}
}

// --- scenario 5a: L1 max steps graceful wrap-up ---

func TestIncidentGraphL1StepCircuitBreakerGracefulWrapUp(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_overview", "k8s_cluster_overview", `{"namespace":"checkout"}`),
		finalResponse("Graceful wrap-up summary: root cause likely OOMKilled; recommend manual limit review."),
	}}
	cfg := agent.DefaultCircuitBreakerConfig()
	cfg.MaxSteps = 1
	runner := newRunner(t, env, provider, defaultPreflight(), newFakeTools(standardSpecs()...), &fakePolicy{}, &fakeRemediation{}, cfg, &recordingEvents{})

	out, err := runner.Start(ctx, defaultInput("run-l1-1"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if out.Interrupted {
		t.Fatalf("L1 wrap-up should finish without interrupt: %+v", out)
	}
	if !strings.Contains(out.FinalReport, "Graceful wrap-up summary") {
		t.Fatalf("expected graceful wrap-up report, got %q", out.FinalReport)
	}
	reqs := provider.snapshotRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 planner invocations (step + wrap-up), got %d", len(reqs))
	}
	if len(reqs[0].Tools) == 0 {
		t.Fatalf("normal planner call should bind tools")
	}
	if len(reqs[1].Tools) != 0 {
		t.Fatalf("graceful wrap-up call must remove all tool bindings, got %d tools", len(reqs[1].Tools))
	}
	foundWrapPrompt := false
	for _, m := range reqs[1].Messages {
		if m.Role == "user" && strings.Contains(m.Content, "Do not call any more tools") {
			foundWrapPrompt = true
		}
	}
	if !foundWrapPrompt {
		t.Fatalf("graceful wrap-up convergence prompt was not injected: %+v", reqs[1].Messages)
	}
}

// --- scenario 5b: L2 duplicate tool signature blocking ---

func TestIncidentGraphL2DuplicateToolSignatureBlocked(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	sameArgs := `{"pod_name":"checkout-0","tail_lines":50}`
	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_1", "k8s_get_pod_logs", sameArgs),
		toolCallResponse("call_2", "k8s_get_pod_logs", `{"tail_lines":50, "pod_name":"checkout-0"}`),
		finalResponse("收到 DUPLICATE_CALL_BLOCKED 后换用已有证据收敛结论"),
	}}
	exec := newFakeTools(standardSpecs()...)
	cfg := agent.DefaultCircuitBreakerConfig()
	cfg.MaxSameToolCalls = 2
	runner := newRunner(t, env, provider, defaultPreflight(), exec, &fakePolicy{}, &fakeRemediation{}, cfg, &recordingEvents{})

	out, err := runner.Start(ctx, defaultInput("run-l2-1"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if out.Interrupted {
		t.Fatalf("unexpected interrupt: %+v", out)
	}
	if exec.execCount("k8s_get_pod_logs") != 1 {
		t.Fatalf("duplicate call must be blocked; underlying tool should execute once, got %d", exec.execCount("k8s_get_pod_logs"))
	}
	reqs := provider.snapshotRequests()
	if len(reqs) != 3 {
		t.Fatalf("expected 3 planner calls, got %d", len(reqs))
	}
	foundBlocked := false
	for _, m := range reqs[2].Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "DUPLICATE_CALL_BLOCKED") {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("duplicate blocking hint was not returned to planner: %+v", reqs[2].Messages)
	}
}

// --- scenario 5c: L3 per-tool timeout returns structured hint ---

func TestIncidentGraphL3ToolTimeoutReturnsStructuredHint(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	specs := append(standardSpecs(), tools.Spec{
		Name:        "slow_tool",
		Description: "tool that blocks",
		Parameters:  map[string]any{"type": "object", "properties": map[string]any{}},
	})
	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_slow", "slow_tool", `{}`),
		finalResponse("慢工具超时后已缩小查询范围并收敛"),
	}}
	exec := newFakeTools(specs...)
	exec.waitForContext["slow_tool"] = true
	cfg := agent.DefaultCircuitBreakerConfig()
	cfg.ToolTimeout = 50 * time.Millisecond
	runner := newRunner(t, env, provider, defaultPreflight(), exec, &fakePolicy{}, &fakeRemediation{}, cfg, &recordingEvents{})

	start := time.Now()
	out, err := runner.Start(ctx, defaultInput("run-l3-1"))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("tool timeout did not bound execution; elapsed=%s", elapsed)
	}
	if out.Interrupted {
		t.Fatalf("tool timeout should return hint instead of interrupting: %+v", out)
	}
	reqs := provider.snapshotRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected planner to continue after timeout, got %d calls", len(reqs))
	}
	foundTimeout := false
	for _, m := range reqs[1].Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "TOOL_TIMEOUT") {
			foundTimeout = true
		}
	}
	if !foundTimeout {
		t.Fatalf("structured TOOL_TIMEOUT hint not returned to planner: %+v", reqs[1].Messages)
	}
}

// --- scenario 5d: policy ERROR violation self-heals without interrupt ---

func TestIncidentGraphPolicyErrorSelfHealsWithoutInterrupt(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_bad", "propose_remediation", proposeArgs(t, "Privileged debug pod")),
		finalResponse("已根据合规反馈修正方案并收敛"),
	}}
	policy := &fakePolicy{report: &manifest.ValidationReport{
		Valid: false,
		Findings: []manifest.Finding{{
			Severity: manifest.SeverityError,
			Rule:     "security-no-privileged",
			Resource: "Deployment/checkout",
			Message:  "Privileged containers are blocked by security guardrail",
		}},
	}}
	runner := newRunner(t, env, provider, defaultPreflight(), newFakeTools(standardSpecs()...), policy, &fakeRemediation{},
		agent.DefaultCircuitBreakerConfig(), &recordingEvents{})

	out, err := runner.Start(ctx, defaultInput("run-policy-1"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if out.Interrupted {
		t.Fatalf("policy ERROR must not trigger Interrupt, got %+v", out)
	}
	if out.InterruptID != "" {
		t.Fatalf("expected empty interrupt ID, got %q", out.InterruptID)
	}
	if policy.validateCalls != 1 || policy.dryCalls != 0 {
		t.Fatalf("expected validate once and dry-run zero times on ERROR, got validate=%d dry=%d", policy.validateCalls, policy.dryCalls)
	}
	var approvalCount int64
	if err := env.db.Table("approvals").Count(&approvalCount).Error; err != nil {
		t.Fatalf("count approvals: %v", err)
	}
	if approvalCount != 0 {
		t.Fatalf("policy ERROR must not create approval, got %d rows", approvalCount)
	}
	reqs := provider.snapshotRequests()
	if len(reqs) != 2 {
		t.Fatalf("expected planner self-heal re-invocation, got %d calls", len(reqs))
	}
	foundPolicyFeedback := false
	for _, m := range reqs[1].Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "POLICY_VALIDATION_FAILED") &&
			strings.Contains(m.Content, "Privileged containers are blocked") {
			foundPolicyFeedback = true
		}
	}
	if !foundPolicyFeedback {
		t.Fatalf("policy violation details not injected as tool result: %+v", reqs[1].Messages)
	}
}

// --- scenario 6: PostFixVerifier failure attaches PreviousYAML rollback guidance ---

func TestIncidentGraphVerificationFailureIncludesPreviousYAMLRollback(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_proposal", "propose_remediation", proposeArgs(t, "Increase memory limit")),
	}}
	policy := &fakePolicy{dry: &agent.DryRunResult{
		PreviousYAML:          "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: checkout\nspec:\n  replicas: 1\n",
		ProjectedYAML:         "projected",
		UnifiedDiff:           "- replicas: 1\n+ replicas: 2",
		TargetKind:            "Deployment",
		TargetName:            "checkout",
		TargetResourceVersion: "100",
	}}
	remediation := &fakeRemediation{verifyReport: &agent.VerifyReport{
		Passed:            false,
		Summary:           "container restarted during steady-state window",
		RestartCountDelta: 2,
		WarningEvents:     []string{"BackOff"},
	}}
	runner := newRunner(t, env, provider, defaultPreflight(), newFakeTools(standardSpecs()...), policy, remediation,
		agent.DefaultCircuitBreakerConfig(), &recordingEvents{})

	runID := "run-verify-fail-1"
	out1, err := runner.Start(ctx, defaultInput(runID))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !out1.Interrupted {
		t.Fatalf("expected interrupt, got %+v", out1)
	}
	out2, err := runner.Resume(ctx, runID, out1.InterruptID, agent.ApprovalDecision{Approved: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if remediation.directApplyCalls != 1 {
		t.Fatalf("expected DirectApply once, got %d", remediation.directApplyCalls)
	}
	if out2.Status != "verification_failed" || out2.Verification == nil || out2.Verification.Passed {
		t.Fatalf("expected failed verification report, got status=%q report=%+v", out2.Status, out2.Verification)
	}
	if !strings.Contains(out2.FinalReport, "Rollback Recommendation") ||
		!strings.Contains(out2.FinalReport, "replicas: 1") ||
		!strings.Contains(out2.FinalReport, "rollback") {
		t.Fatalf("verification failure report must include PreviousYAML rollback guidance: %q", out2.FinalReport)
	}
	if out2.Verification.RollbackRecommendation == "" {
		t.Fatalf("expected rollback recommendation in VerifyReport")
	}
}

func TestIncidentGraphRolloutUndoUsesRolloutUndoExecutor(t *testing.T) {
	env := newTestEnv(t)
	defer env.close(t)
	ctx := context.Background()

	args, err := json.Marshal(map[string]any{
		"action":               "rollout_undo",
		"summary":              "Rollback checkout to previous healthy revision",
		"namespace":            "checkout",
		"rollback_to_revision": 3,
	})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		toolCallResponse("call_undo", "propose_remediation", string(args)),
	}}
	remediation := &fakeRemediation{}
	runner := newRunner(t, env, provider, defaultPreflight(), newFakeTools(standardSpecs()...), &fakePolicy{}, remediation,
		agent.DefaultCircuitBreakerConfig(), &recordingEvents{})

	runID := "run-undo-1"
	out1, err := runner.Start(ctx, defaultInput(runID))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !out1.Interrupted || out1.Proposal == nil || out1.Proposal.Action != "rollout_undo" {
		t.Fatalf("expected rollout_undo interrupt proposal, got %+v", out1)
	}
	out2, err := runner.Resume(ctx, runID, out1.InterruptID, agent.ApprovalDecision{Approved: true})
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if remediation.rolloutUndoCalls != 1 || remediation.directApplyCalls != 0 {
		t.Fatalf("expected RolloutUndo once and DirectApply zero, got undo=%d apply=%d",
			remediation.rolloutUndoCalls, remediation.directApplyCalls)
	}
	if remediation.lastApplied == nil || remediation.lastApplied.RollbackToRevision != 3 {
		t.Fatalf("rollback revision was not propagated to executor: %+v", remediation.lastApplied)
	}
	if out2.Status != "succeeded" || out2.Verification == nil || !out2.Verification.Passed {
		t.Fatalf("expected successful undo verification, got %+v", out2)
	}
}
