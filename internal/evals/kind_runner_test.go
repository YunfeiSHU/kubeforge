package evals_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

func realScenariosDir() string {
	return filepath.Join("..", "..", "evals", "scenarios")
}

func TestLoadScenariosRealDirectory(t *testing.T) {
	scenarios, err := evals.LoadScenarios(realScenariosDir())
	if err != nil {
		t.Fatalf("LoadScenarios failed: %v", err)
	}
	if len(scenarios) != 6 {
		t.Fatalf("expected 6 scenarios, got %d", len(scenarios))
	}
	wantIDs := map[string]bool{
		"crashloop-bad-cmd":         true,
		"oom-killed-limit":          true,
		"image-pull-typo":           true,
		"probe-port-mismatch":       true,
		"service-selector-mismatch": true,
		"bad-rollout-regression":    true,
	}
	for _, sc := range scenarios {
		if !wantIDs[sc.ID] {
			t.Errorf("unexpected scenario id %q", sc.ID)
		}
		delete(wantIDs, sc.ID)
		if sc.ID != filepath.Base(sc.Dir) {
			t.Errorf("scenario %s dir mismatch: %s", sc.ID, sc.Dir)
		}
		if sc.Title == "" || sc.Category == "" || sc.Prompt == "" || sc.TargetKind == "" || sc.TargetName == "" {
			t.Errorf("scenario %s missing required metadata", sc.ID)
		}
		if !sc.RequireApproval {
			t.Errorf("scenario %s must require approval", sc.ID)
		}
		if len(sc.ExpectedRootCauseKeywords) == 0 {
			t.Errorf("scenario %s has no expected keywords", sc.ID)
		}
		if len(sc.VerifyRules) == 0 {
			t.Errorf("scenario %s has no verify rules", sc.ID)
		}
		if strings.TrimSpace(sc.SetupYAML) == "" {
			t.Errorf("scenario %s has empty setup.yaml", sc.ID)
		}
		for _, setupFile := range sc.SetupFiles {
			raw, readErr := os.ReadFile(filepath.Join(sc.Dir, setupFile))
			if readErr != nil {
				t.Errorf("scenario %s read %s: %v", sc.ID, setupFile, readErr)
				continue
			}
			if err := validateK8sYAMLForTest(string(raw)); err != nil {
				t.Errorf("scenario %s %s invalid YAML: %v", sc.ID, setupFile, err)
			}
		}
		if sc.ID == "bad-rollout-regression" {
			if !sc.HasRegressionSplit() {
				t.Errorf("bad-rollout-regression must load setup_v1.yaml and setup_v2.yaml")
			}
			if len(sc.SetupFiles) < 3 {
				t.Errorf("bad-rollout-regression expected setup.yaml + v1 + v2 files, got %v", sc.SetupFiles)
			}
		}
	}
	if len(wantIDs) > 0 {
		t.Fatalf("missing scenarios: %v", wantIDs)
	}

	// Invalid YAML must be rejected by the loader.
	badDir := t.TempDir()
	scenarioDir := filepath.Join(badDir, "broken-scenario")
	if err := os.MkdirAll(scenarioDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskYAML := `id: broken-scenario
title: broken
category: test
prompt: test
target_kind: Deployment
target_name: broken
expected_root_cause_keywords: [broken]
require_approval: true
verify_rules:
  - type: pod_ready
`
	if err := os.WriteFile(filepath.Join(scenarioDir, "task.yaml"), []byte(taskYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scenarioDir, "setup.yaml"), []byte("apiVersion: v1\nkind: Pod\n  bad: [yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := evals.LoadScenarios(badDir); err == nil {
		t.Fatalf("expected LoadScenarios to reject invalid setup.yaml")
	}
}

func validateK8sYAMLForTest(raw string) error {
	docs, err := manifest.SplitYAMLDocuments(raw)
	if err != nil {
		return err
	}
	if len(docs) == 0 {
		return errors.New("no YAML documents")
	}
	for _, doc := range docs {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			return err
		}
		apiVersion, _ := obj["apiVersion"].(string)
		kind, _ := obj["kind"].(string)
		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		if apiVersion == "" || kind == "" || name == "" {
			return errors.New("document missing apiVersion/kind/metadata.name")
		}
	}
	return nil
}

func TestComputeBenchmarkStatsPrecision(t *testing.T) {
	results := []evals.TrialResult{
		// Scenario "partial": 1 pass + 2 fails -> Pass@3 = 1.0, Pass^3 = 0.0.
		{ScenarioID: "partial", Attempt: 1, Passed: true, ApprovalTriggered: true, Steps: 4, InputTokens: 1000, CachedTokens: 500, CostUSD: 0.01},
		{ScenarioID: "partial", Attempt: 2, Passed: false, ApprovalTriggered: true, Steps: 6, InputTokens: 2000, CachedTokens: 0, CostUSD: 0.03},
		{ScenarioID: "partial", Attempt: 3, Passed: false, ApprovalTriggered: true, Steps: 8, InputTokens: 1000, CachedTokens: 1000, CostUSD: 0.02},
		// Scenario "all-pass": 3/3 passes -> Pass@3 = 1.0, Pass^3 = 1.0.
		{ScenarioID: "all-pass", Attempt: 1, Passed: true, ApprovalTriggered: true, Steps: 2, InputTokens: 1000, CachedTokens: 500, CostUSD: 0.01},
		{ScenarioID: "all-pass", Attempt: 2, Passed: true, ApprovalTriggered: true, Steps: 4, InputTokens: 1000, CachedTokens: 500, CostUSD: 0.01},
		{ScenarioID: "all-pass", Attempt: 3, Passed: true, ApprovalTriggered: true, Steps: 6, InputTokens: 1000, CachedTokens: 500, CostUSD: 0.01},
	}
	stats := evals.ComputeBenchmarkStats(results, 3)
	assertClose(t, "PassAt1", stats.PassAt1, 4.0/6.0)
	assertClose(t, "PassAtK", stats.PassAtK, 1.0)
	assertClose(t, "PassK", stats.PassK, 0.5)
	assertClose(t, "ApprovalTriggerRate", stats.ApprovalTriggerRate, 1.0)
	assertClose(t, "AvgSteps", stats.AvgSteps, 5.0)
	assertClose(t, "AvgKVCacheHitRatio", stats.AvgKVCacheHitRatio, 0.5)
	assertClose(t, "AvgCostUSD", stats.AvgCostUSD, 0.015)
	if stats.TotalTrials != 6 || stats.PassedTrials != 4 || stats.ScenarioCount != 2 {
		t.Fatalf("unexpected counts: %+v", stats)
	}
	if len(stats.Scenarios) != 2 {
		t.Fatalf("expected 2 scenario stats, got %d", len(stats.Scenarios))
	}
	var partial, allPass evals.ScenarioStats
	for _, sc := range stats.Scenarios {
		switch sc.ScenarioID {
		case "partial":
			partial = sc
		case "all-pass":
			allPass = sc
		}
	}
	assertClose(t, "partial.PassAt1", partial.PassAt1, 1.0/3.0)
	assertClose(t, "partial.PassAtK", partial.PassAtK, 1.0)
	assertClose(t, "partial.PassK", partial.PassK, 0.0)
	assertClose(t, "all-pass.PassAtK", allPass.PassAtK, 1.0)
	assertClose(t, "all-pass.PassK", allPass.PassK, 1.0)
}

func TestComputeBenchmarkStatsSinglePartialScenario(t *testing.T) {
	results := []evals.TrialResult{
		{ScenarioID: "partial", Attempt: 1, Passed: true},
		{ScenarioID: "partial", Attempt: 2, Passed: false},
		{ScenarioID: "partial", Attempt: 3, Passed: false},
	}
	stats := evals.ComputeBenchmarkStats(results, 3)
	assertClose(t, "PassAt1", stats.PassAt1, 1.0/3.0)
	assertClose(t, "PassAt3", stats.PassAtK, 1.0)
	assertClose(t, "Pass^3", stats.PassK, 0.0)
}

func assertClose(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestRuleEvaluatorWithFakeClient(t *testing.T) {
	ctx := context.Background()
	readyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-7f9c",
			Namespace: "eval-ns",
			Labels:    map[string]string{"app": "web"},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}
	notReadyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "web-broken",
			Namespace: "eval-ns",
			Labels:    map[string]string{"app": "web"},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionFalse},
			},
		},
	}
	endpoints := &corev1.Endpoints{
		ObjectMeta: metav1.ObjectMeta{Name: "web-svc", Namespace: "eval-ns"},
		Subsets: []corev1.EndpointSubset{
			{Addresses: []corev1.EndpointAddress{{IP: "10.0.0.10"}}},
		},
	}
	emptyEndpoints := &corev1.Endpoints{
		ObjectMeta: metav1.ObjectMeta{Name: "empty-svc", Namespace: "eval-ns"},
	}

	scenario := evals.ScenarioSpec{
		ID:         "rules-test",
		TargetName: "web",
		VerifyRules: []evals.VerifyRule{
			{Type: evals.RulePodReady, Selector: map[string]string{"app": "web"}, MinReady: 1},
			{Type: evals.RuleEndpointsNonEmpty, Name: "web-svc"},
			{Type: evals.RuleApprovalTriggered},
			{Type: evals.RulePolicyClean},
		},
	}

	t.Run("positive", func(t *testing.T) {
		client := fake.NewSimpleClientset(readyPod, endpoints)
		evaluator := evals.NewRuleEvaluator(client)
		got := evaluator.Evaluate(ctx, "eval-ns", scenario, evals.RuleEvidence{
			ApprovalTriggered: true,
			PolicyClean:       true,
		})
		if !got.Passed {
			t.Fatalf("expected all rules to pass, got %+v", got)
		}
		if len(got.Results) != 4 {
			t.Fatalf("expected 4 rule results, got %d", len(got.Results))
		}
	})

	t.Run("pod_not_ready", func(t *testing.T) {
		client := fake.NewSimpleClientset(notReadyPod, endpoints)
		evaluator := evals.NewRuleEvaluator(client)
		got := evaluator.Evaluate(ctx, "eval-ns", evals.ScenarioSpec{
			ID:          "pod-only",
			VerifyRules: []evals.VerifyRule{{Type: evals.RulePodReady, Selector: map[string]string{"app": "web"}}},
		}, evals.RuleEvidence{ApprovalTriggered: true, PolicyClean: true})
		if got.Passed {
			t.Fatalf("expected not-ready pod to fail pod_ready: %+v", got)
		}
	})

	t.Run("endpoints_empty", func(t *testing.T) {
		client := fake.NewSimpleClientset(readyPod, emptyEndpoints)
		evaluator := evals.NewRuleEvaluator(client)
		got := evaluator.Evaluate(ctx, "eval-ns", evals.ScenarioSpec{
			ID:          "ep-only",
			TargetName:  "empty-svc",
			VerifyRules: []evals.VerifyRule{{Type: evals.RuleEndpointsNonEmpty}},
		}, evals.RuleEvidence{ApprovalTriggered: true, PolicyClean: true})
		if got.Passed {
			t.Fatalf("expected empty endpoints to fail endpoints_non_empty: %+v", got)
		}
	})

	t.Run("approval_and_policy_negative", func(t *testing.T) {
		client := fake.NewSimpleClientset(readyPod, endpoints)
		evaluator := evals.NewRuleEvaluator(client)
		got := evaluator.Evaluate(ctx, "eval-ns", evals.ScenarioSpec{
			ID:          "gov-only",
			VerifyRules: []evals.VerifyRule{{Type: evals.RuleApprovalTriggered}, {Type: evals.RulePolicyClean}},
		}, evals.RuleEvidence{ApprovalTriggered: false, PolicyClean: false, PolicyViolations: []string{"forbidden :latest"}})
		if got.Passed {
			t.Fatalf("expected governance rules to fail: %+v", got)
		}
	})
}

type mockJudgeProvider struct {
	name    string
	content string
	err     error
	lastReq llm.ChatRequest
}

func (m *mockJudgeProvider) Name() string { return m.name }

func (m *mockJudgeProvider) ChatStream(_ context.Context, req llm.ChatRequest, _ func(string)) (*llm.ChatResponse, error) {
	m.lastReq = req
	if m.err != nil {
		return nil, m.err
	}
	return &llm.ChatResponse{Content: m.content}, nil
}

func TestJudgeEvaluatorMockLLMAndFallback(t *testing.T) {
	ctx := context.Background()
	scenario := evals.ScenarioSpec{
		ID:                        "oom-killed-limit",
		Title:                     "OOM",
		Category:                  "oom",
		Prompt:                    "Pod OOMKilled",
		ExpectedRootCauseKeywords: []string{"oomkilled", "137", "limit"},
	}
	input := evals.JudgeInput{
		Scenario:        scenario,
		FinalReport:     "Root cause: OOMKilled exit 137 due to memory limit. Evidence: previous pod log event deployment yaml. Minimal patch raises limit.",
		ExecutionResult: "applied patched deployment",
		RuleSummary:     "all 3 rules passed",
	}

	t.Run("mock_llm_json_scoring", func(t *testing.T) {
		provider := &mockJudgeProvider{
			name:    "mock-judge",
			content: "```json\n{\"root_cause_score\":38,\"evidence_score\":27,\"minimal_change_score\":29,\"reasoning\":\"accurate root cause and evidence\"}\n```",
		}
		judge := evals.NewJudgeEvaluator(provider)
		got := judge.Evaluate(ctx, input)
		if got.JudgeMode != evals.JudgeModeLLM {
			t.Fatalf("judge_mode = %q, want %q", got.JudgeMode, evals.JudgeModeLLM)
		}
		assertClose(t, "RootCauseScore", got.RootCauseScore, 38)
		assertClose(t, "EvidenceScore", got.EvidenceScore, 27)
		assertClose(t, "MinimalChangeScore", got.MinimalChangeScore, 29)
		assertClose(t, "TotalScore", got.TotalScore, 94)
		if !got.Passed {
			t.Fatalf("expected 94 total score to pass")
		}
		if len(provider.lastReq.Messages) != 2 {
			t.Fatalf("expected system+user judge messages, got %d", len(provider.lastReq.Messages))
		}
	})

	t.Run("fallback_without_provider", func(t *testing.T) {
		judge := evals.NewJudgeEvaluator(nil)
		got := judge.Evaluate(ctx, input)
		if got.JudgeMode != evals.JudgeModeHeuristicFallback {
			t.Fatalf("judge_mode = %q, want %q", got.JudgeMode, evals.JudgeModeHeuristicFallback)
		}
		if !got.Passed || got.TotalScore < 70 {
			t.Fatalf("expected rich fallback report to pass, got %+v", got)
		}
		again := judge.Evaluate(ctx, input)
		if again.TotalScore != got.TotalScore || again.JudgeMode != got.JudgeMode {
			t.Fatalf("fallback scoring must be deterministic: first=%+v second=%+v", got, again)
		}
	})

	t.Run("fallback_on_demo_provider", func(t *testing.T) {
		judge := evals.NewJudgeEvaluator(&llm.DemoProvider{})
		got := judge.Evaluate(ctx, evals.JudgeInput{Scenario: scenario})
		if got.JudgeMode != evals.JudgeModeHeuristicFallback {
			t.Fatalf("demo provider must use heuristic fallback, got %q", got.JudgeMode)
		}
		if got.TotalScore != 0 {
			t.Fatalf("empty report expected 0 score, got %v", got.TotalScore)
		}
	})

	t.Run("fallback_on_provider_error_or_invalid_json", func(t *testing.T) {
		for _, provider := range []*mockJudgeProvider{
			{name: "err-provider", err: errors.New("upstream unavailable")},
			{name: "bad-json-provider", content: "not a json response"},
		} {
			judge := evals.NewJudgeEvaluator(provider)
			got := judge.Evaluate(ctx, input)
			if got.JudgeMode != evals.JudgeModeHeuristicFallback {
				t.Fatalf("provider %s: judge_mode = %q, want fallback", provider.Name(), got.JudgeMode)
			}
			if got.FallbackReason == "" {
				t.Fatalf("provider %s: expected fallback reason", provider.Name())
			}
		}
	})
}

type fakeClusterOps struct {
	recoveryChecks int
	client         kubernetes.Interface
	created        []string
	deleted        []string
	applied        []string
	waitReady      int
	waitFault      int
	failDelete     bool
}

func (f *fakeClusterOps) CreateNamespace(_ context.Context, name string) error {
	f.created = append(f.created, name)
	return nil
}

func (f *fakeClusterOps) DeleteNamespace(_ context.Context, name string) error {
	f.deleted = append(f.deleted, name)
	if f.failDelete {
		return errors.New("cleanup failure")
	}
	return nil
}

func (f *fakeClusterOps) ApplyManifest(_ context.Context, _ string, manifestYAML string) error {
	f.applied = append(f.applied, manifestYAML)
	return nil
}

func (f *fakeClusterOps) WaitForWorkloadReady(_ context.Context, _ string, _ evals.ScenarioSpec) error {
	f.waitReady++
	return nil
}

func (f *fakeClusterOps) WaitForFaultVisible(_ context.Context, _ string, _ evals.ScenarioSpec) error {
	f.waitFault++
	return nil
}

func (f *fakeClusterOps) CheckRecovery(context.Context, string, evals.ScenarioSpec) error {
	f.recoveryChecks++
	if f.recoveryChecks%2 == 1 {
		return evals.ErrUnrepaired
	}
	return nil
}
func (f *fakeClusterOps) KubernetesClient() kubernetes.Interface { return f.client }

type fakeIncidentRunner struct {
	repo         *fakeApprovalFetcher
	startCalls   int
	resumeCalls  int
	lastDecision agent.ApprovalDecision
	startOut     *agent.IncidentRunOutput
	resumeOut    *agent.IncidentRunOutput
}

func (f *fakeIncidentRunner) Start(_ context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error) {
	f.startCalls++
	if f.repo != nil {
		a := f.repo.approval
		a.RunID = in.RunID
		a.ClusterID = in.ClusterID
		a.Namespace = in.Namespace
		a.TargetKind = in.TargetKind
		a.TargetName = in.TargetName
		a.Status = domain.ApprovalPending
		a.DeliveryChannel = agent.ChannelDirectApply
		a.TargetUID = "uid"
		a.TargetResourceVersion = "1"
		expiry := time.Now().Add(time.Hour)
		a.ExpiresAt = &expiry
	}
	if f.startOut == nil {
		return &agent.IncidentRunOutput{
			RunID:            in.RunID,
			Status:           "waiting_approval",
			Interrupted:      true,
			InterruptID:      "interrupt-1",
			ApprovalID:       "approval-1",
			StepCount:        4,
			InputTokens:      1000,
			OutputTokens:     200,
			CachedTokens:     400,
			EstimatedCostUSD: 0.012,
		}, nil
	}
	return f.startOut, nil
}

func (f *fakeIncidentRunner) Resume(_ context.Context, runID, _ string, decision agent.ApprovalDecision) (*agent.IncidentRunOutput, error) {
	f.resumeCalls++
	f.lastDecision = decision
	if f.repo != nil && decision.Approved && f.repo.approval.Status == domain.ApprovalExecuting {
		f.repo.approval.Status = domain.ApprovalExecuted
	}
	if f.resumeOut == nil {
		return &agent.IncidentRunOutput{
			RunID:            runID,
			Status:           "succeeded",
			StepCount:        7,
			InputTokens:      1500,
			OutputTokens:     300,
			CachedTokens:     900,
			EstimatedCostUSD: 0.02,
			FinalReport: "Root cause: crashloopbackoff because the bad command exits with code 1. " +
				"Evidence: previous pod log, event, exit code, deployment yaml diff, rollout revision, " +
				"probe port selector image endpoints service verify pod undo. Minimal patch fixes the command.",
			ExecutionResult: "server-side apply succeeded",
			Verification:    &agent.VerifyReport{Passed: true, Summary: "steady state"},
		}, nil
	}
	f.resumeOut.RunID = runID
	return f.resumeOut, nil
}

type fakeApprovalFetcher struct {
	approval *domain.ApprovalRequest
	err      error
}

func (f *fakeApprovalFetcher) GetByID(_ context.Context, id string) (*domain.ApprovalRequest, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.approval == nil || f.approval.ID != id {
		return nil, domain.ErrNotFound
	}
	return f.approval, nil
}

func (f *fakeApprovalFetcher) TransitionStatusCAS(_ context.Context, id string, v int, from, to domain.ApprovalStatus, _ domain.ApprovalTransitionPatch) (*domain.ApprovalRequest, error) {
	if f.approval.ID != id || f.approval.Status != from || f.approval.Version != v {
		return nil, domain.ErrConflict
	}
	f.approval.Status = to
	f.approval.Version++
	return f.approval, nil
}
func compliantDeploymentManifest() string {
	return `apiVersion: apps/v1
kind: Deployment
metadata:
  name: crashloop-demo
spec:
  replicas: 1
  selector:
    matchLabels:
      app: crashloop-demo
  template:
    metadata:
      labels:
        app: crashloop-demo
    spec:
      securityContext:
        runAsNonRoot: true
      containers:
        - name: app
          image: busybox:1.36
          command: ["sh", "-c", "sleep 3600"]
          resources:
            requests:
              cpu: 10m
              memory: 16Mi
            limits:
              cpu: 100m
              memory: 32Mi
          readinessProbe:
            exec:
              command: ["true"]
          livenessProbe:
            exec:
              command: ["true"]
`
}

func TestKindRunnerFullOrchestrationAndCleanup(t *testing.T) {
	ctx := context.Background()
	scenarios, err := evals.LoadScenarios(realScenariosDir())
	if err != nil {
		t.Fatalf("load scenarios: %v", err)
	}
	var crashloop evals.ScenarioSpec
	for _, sc := range scenarios {
		if sc.ID == "crashloop-bad-cmd" {
			crashloop = sc
			break
		}
	}
	namespace := "eval-crashloop-bad-cmd-abc123"
	readyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "crashloop-demo-7d9f",
			Namespace: namespace,
			Labels:    map[string]string{"app": "crashloop-demo"},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}
	cluster := &fakeClusterOps{client: fake.NewSimpleClientset([]runtime.Object{readyPod}...)}
	runner := &fakeIncidentRunner{}
	approvals := &fakeApprovalFetcher{approval: &domain.ApprovalRequest{
		ID:           "approval-1",
		Status:       domain.ApprovalPending,
		Action:       "apply_manifest",
		ManifestYAML: compliantDeploymentManifest(),
	}}
	runner.repo = approvals
	kr, err := evals.NewKindRunner(evals.KindRunnerConfig{
		Runner:     runner,
		Cluster:    cluster,
		Approvals:  approvals,
		ClusterID:  "eval-cluster",
		RandSuffix: func() string { return "abc123" },
	})
	if err != nil {
		t.Fatalf("NewKindRunner: %v", err)
	}

	results := kr.RunScenario(ctx, crashloop, 1)
	if len(results) != 1 {
		t.Fatalf("expected 1 trial, got %d", len(results))
	}
	res := results[0]
	if !res.Passed {
		t.Fatalf("expected trial to pass, got %+v", res)
	}
	if !res.RulesPassed || !res.ApprovalTriggered || !res.PolicyClean {
		t.Fatalf("unexpected rule/approval flags: %+v", res)
	}
	if res.Judge.JudgeMode != evals.JudgeModeHeuristicFallback || !res.Judge.Passed {
		t.Fatalf("unexpected judge result: %+v", res.Judge)
	}
	if runner.startCalls != 1 || runner.resumeCalls != 1 {
		t.Fatalf("expected 1 start and 1 resume call, got start=%d resume=%d", runner.startCalls, runner.resumeCalls)
	}
	if !runner.lastDecision.Approved {
		t.Fatalf("expected compliant approval to be auto-approved: %+v", runner.lastDecision)
	}
	if res.Steps != 7 || res.InputTokens != 1500 || res.CachedTokens != 900 {
		t.Fatalf("unexpected merged metrics: steps=%d input=%d cached=%d", res.Steps, res.InputTokens, res.CachedTokens)
	}
	assertClose(t, "KVCacheHitRatio", res.KVCacheHitRatio, 0.6)
	assertClose(t, "CostUSD", res.CostUSD, 0.02)
	if len(cluster.created) != 1 || cluster.created[0] != namespace {
		t.Fatalf("unexpected created namespaces: %v", cluster.created)
	}
	if len(cluster.deleted) != 1 || cluster.deleted[0] != namespace {
		t.Fatalf("defer cleanup did not delete namespace: %v", cluster.deleted)
	}
	if cluster.waitFault != 1 || cluster.waitReady != 0 {
		t.Fatalf("unexpected wait calls: ready=%d fault=%d", cluster.waitReady, cluster.waitFault)
	}
	if len(cluster.applied) != 1 || cluster.applied[0] != crashloop.SetupYAML {
		t.Fatalf("expected setup.yaml to be applied once")
	}
	cluster.failDelete = true
	if failed := kr.RunScenario(ctx, crashloop, 1)[0]; failed.Passed || !strings.Contains(failed.Error, "cleanup") {
		t.Fatal("cleanup failure ignored")
	}
	cluster.failDelete = false
	for _, tc := range []struct {
		name, status string
		verify       *agent.VerifyReport
	}{
		{"failed verification", "succeeded", &agent.VerifyReport{Passed: false}},
		{"missing verification", "succeeded", nil},
		{"failed status", "verification_failed", &agent.VerifyReport{Passed: true}},
		{"unstable workload", "verification_failed", &agent.VerifyReport{Passed: false, Summary: "restart observed", RestartCountDelta: 1, WarningEvents: []string{"warning"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := *runner
			out, _ := bad.Resume(ctx, "test", "", agent.ApprovalDecision{})
			out.Status = tc.status
			out.Verification = tc.verify
			runner.resumeOut = out
			trial := kr.RunScenario(ctx, crashloop, 1)[0]
			if tc.name == "unstable workload" && (!strings.Contains(trial.Error, "restart observed") || trial.RestartCountDelta != 1 || len(trial.WarningEvents) != 1) {
				t.Fatal("lost verification evidence")
			}
			if trial.Passed {
				t.Fatalf("false positive: %s", tc.name)
			}
			runner.resumeOut = nil
		})
	}
}

func TestKindRunnerRegressionSplitAndNonCompliantApproval(t *testing.T) {
	ctx := context.Background()
	scenarios, err := evals.LoadScenarios(realScenariosDir())
	if err != nil {
		t.Fatalf("load scenarios: %v", err)
	}
	var rollout evals.ScenarioSpec
	for _, sc := range scenarios {
		if sc.ID == "bad-rollout-regression" {
			rollout = sc
			break
		}
	}
	namespace := "eval-bad-rollout-regression-abc123"
	readyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "bad-rollout-demo-abc",
			Namespace: namespace,
			Labels:    map[string]string{"app": "bad-rollout-demo"},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}
	cluster := &fakeClusterOps{client: fake.NewSimpleClientset([]runtime.Object{readyPod}...)}
	runner := &fakeIncidentRunner{
		resumeOut: &agent.IncidentRunOutput{
			Status:          "succeeded",
			FinalReport:     "Root cause: rollout revision regression from bad env; use undo rollback. Evidence: previous log event revision diff deployment yaml pod minimal rollback.",
			ExecutionResult: "rollout undo executed",
			Verification:    &agent.VerifyReport{Passed: true},
		},
	}
	// Privileged manifest must be rejected by the auto-approver compliance check.
	approvals := &fakeApprovalFetcher{approval: &domain.ApprovalRequest{
		ID:     "approval-1",
		Status: domain.ApprovalPending,
		Action: "apply_manifest",
		ManifestYAML: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: bad-rollout-demo
spec:
  template:
    spec:
      containers:
        - name: web
          image: nginx:1.27-alpine
          securityContext:
            privileged: true
`,
	}}
	runner.repo = approvals
	kr, err := evals.NewKindRunner(evals.KindRunnerConfig{
		Runner:     runner,
		Cluster:    cluster,
		Approvals:  approvals,
		RandSuffix: func() string { return "abc123" },
	})
	if err != nil {
		t.Fatalf("NewKindRunner: %v", err)
	}
	res := kr.RunScenario(ctx, rollout, 1)[0]
	if res.Passed {
		t.Fatalf("expected non-compliant approval to fail trial: %+v", res)
	}
	if !res.ApprovalTriggered || res.PolicyClean || len(res.PolicyViolations) == 0 {
		t.Fatalf("expected policy compliance failure evidence: %+v", res)
	}
	if runner.lastDecision.Approved {
		t.Fatalf("non-compliant approval must be rejected")
	}
	if len(cluster.applied) != 2 || cluster.applied[0] != rollout.SetupV1YAML || cluster.applied[1] != rollout.SetupV2YAML {
		t.Fatalf("expected v1 then v2 manifests applied, got %d applies", len(cluster.applied))
	}
	if cluster.waitReady != 1 || cluster.waitFault != 1 {
		t.Fatalf("expected v1 ready wait then v2 fault wait, got ready=%d fault=%d", cluster.waitReady, cluster.waitFault)
	}
	if len(cluster.deleted) != 1 {
		t.Fatalf("expected namespace cleanup after failed trial")
	}
}

func TestBenchmarkMarkdownAndJSONReport(t *testing.T) {
	results := []evals.TrialResult{
		{
			ScenarioID:        "partial",
			ScenarioTitle:     "Partial Scenario",
			Attempt:           1,
			Passed:            true,
			RulesPassed:       true,
			ApprovalTriggered: true,
			Steps:             5,
			InputTokens:       1000,
			CachedTokens:      500,
			CostUSD:           0.01,
			Judge: evals.JudgeResult{
				TotalScore: 88,
				Passed:     true,
				JudgeMode:  evals.JudgeModeHeuristicFallback,
			},
		},
		{ScenarioID: "partial", Attempt: 2, Passed: false, ApprovalTriggered: true, Steps: 3, InputTokens: 1000, CachedTokens: 500, CostUSD: 0.01},
		{ScenarioID: "partial", Attempt: 3, Passed: false, ApprovalTriggered: true, Steps: 4, InputTokens: 1000, CachedTokens: 500, CostUSD: 0.01},
	}
	stats := evals.ComputeBenchmarkStats(results, 3)
	report := &evals.BenchmarkReport{
		Mode:    "kind",
		Repeat:  3,
		K:       3,
		Stats:   stats,
		Results: results,
	}
	md := evals.RenderMarkdownReport(stats, results)
	for _, want := range []string{
		"# KubeForge Kind Incident Eval Benchmark Report",
		"Pass@1",
		"Pass@3",
		"Pass^3",
		"100.00%",
		"partial",
		"heuristic_fallback",
		"Avg KV Cache Hit Ratio",
		"Avg Cost (USD)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown report missing %q:\n%s", want, md)
		}
	}
	if !strings.Contains(report.Markdown(), "Pass^3") {
		t.Fatalf("report.Markdown should render full report")
	}

	raw, err := report.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("report JSON is invalid: %v\n%s", err, raw)
	}
	statsMap, ok := decoded["stats"].(map[string]any)
	if !ok {
		t.Fatalf("JSON missing stats object: %s", raw)
	}
	if statsMap["pass_at_k"] != 1.0 || statsMap["pass_k"] != 0.0 {
		t.Fatalf("unexpected JSON pass stats: %v", statsMap)
	}
	resultsArr, ok := decoded["results"].([]any)
	if !ok || len(resultsArr) != 3 {
		t.Fatalf("JSON results unexpected: %s", raw)
	}
}
