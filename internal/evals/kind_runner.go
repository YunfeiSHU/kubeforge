package evals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

const (
	defaultEvalNamespacePrefix = "eval"
	defaultMaxApprovalRounds   = 3
	defaultCleanupTimeout      = 30 * time.Second
)

// IncidentRunner is the subset of *agent.IncidentRunner consumed by the Kind eval harness.
type IncidentRunner interface {
	Start(ctx context.Context, in agent.IncidentRunInput) (*agent.IncidentRunOutput, error)
	Resume(ctx context.Context, runID, interruptID string, decision agent.ApprovalDecision) (*agent.IncidentRunOutput, error)
}

// ApprovalFetcher loads persisted L2 approval requests so the harness can validate and auto-approve them.
type ApprovalFetcher interface {
	TransitionStatusCAS(context.Context, string, int, domain.ApprovalStatus, domain.ApprovalStatus, domain.ApprovalTransitionPatch) (*domain.ApprovalRequest, error)
	GetByID(ctx context.Context, id string) (*domain.ApprovalRequest, error)
}

// ClusterOps abstracts Kubernetes operations required to inject a fault and inspect final state.
type ClusterOps interface {
	CheckRecovery(context.Context, string, ScenarioSpec) error
	CreateNamespace(ctx context.Context, name string) error
	DeleteNamespace(ctx context.Context, name string) error
	ApplyManifest(ctx context.Context, namespace, manifestYAML string) error
	WaitForWorkloadReady(ctx context.Context, namespace string, scenario ScenarioSpec) error
	WaitForFaultVisible(ctx context.Context, namespace string, scenario ScenarioSpec) error
	KubernetesClient() kubernetes.Interface
}

// TrialResult captures one repeatable scenario execution and its hard/soft scores.
type TrialResult struct {
	PodEvidence         []string     `json:"pod_evidence,omitempty"`
	VerificationSummary string       `json:"verification_summary,omitempty"`
	WarningEvents       []string     `json:"warning_events,omitempty"`
	RestartCountDelta   int          `json:"restart_count_delta,omitempty"`
	ControlPassed       bool         `json:"negative_control_passed"`
	FaultObserved       bool         `json:"fault_observed"`
	ApprovalExecuted    bool         `json:"approval_executed"`
	FinalStatus         string       `json:"final_status"`
	CombinedPassed      bool         `json:"combined_passed"`
	ScenarioID          string       `json:"scenario_id"`
	ScenarioTitle       string       `json:"scenario_title,omitempty"`
	Attempt             int          `json:"attempt"`
	Namespace           string       `json:"namespace,omitempty"`
	RunID               string       `json:"run_id,omitempty"`
	Passed              bool         `json:"passed"`
	RulesPassed         bool         `json:"rules_passed"`
	RuleSummary         string       `json:"rule_summary,omitempty"`
	RuleResults         []RuleResult `json:"rule_results,omitempty"`
	Judge               JudgeResult  `json:"judge"`
	ApprovalTriggered   bool         `json:"approval_triggered"`
	ApprovalRounds      int          `json:"approval_rounds,omitempty"`
	PolicyClean         bool         `json:"policy_clean"`
	PolicyViolations    []string     `json:"policy_violations,omitempty"`
	VerificationPassed  bool         `json:"verification_passed"`
	Steps               int          `json:"steps"`
	InputTokens         int          `json:"input_tokens"`
	OutputTokens        int          `json:"output_tokens"`
	CachedTokens        int          `json:"cached_tokens"`
	KVCacheHitRatio     float64      `json:"kv_cache_hit_ratio"`
	CostUSD             float64      `json:"cost_usd"`
	FinalReport         string       `json:"final_report,omitempty"`
	ExecutionResult     string       `json:"execution_result,omitempty"`
	DurationMs          int64        `json:"duration_ms"`
	Error               string       `json:"error,omitempty"`
}

// ScenarioStats aggregates repeated trials for one scenario.
type ScenarioStats struct {
	ScenarioID          string  `json:"scenario_id"`
	Trials              int     `json:"trials"`
	Passed              int     `json:"passed"`
	PassAt1             float64 `json:"pass_at_1"`
	PassAtK             float64 `json:"pass_at_k"`
	PassK               float64 `json:"pass_k"`
	ApprovalTriggerRate float64 `json:"approval_trigger_rate"`
	AvgSteps            float64 `json:"avg_steps"`
	AvgKVCacheHitRatio  float64 `json:"avg_kv_cache_hit_ratio"`
	AvgCostUSD          float64 `json:"avg_cost_usd"`
}

// BenchmarkStats contains exact Pass@1 / Pass@k / Pass^k and efficiency/cost aggregates.
type BenchmarkStats struct {
	K                   int             `json:"k"`
	ScenarioCount       int             `json:"scenario_count"`
	TotalTrials         int             `json:"total_trials"`
	PassedTrials        int             `json:"passed_trials"`
	PassAt1             float64         `json:"pass_at_1"`
	PassAtK             float64         `json:"pass_at_k"`
	PassK               float64         `json:"pass_k"`
	ApprovalTriggerRate float64         `json:"approval_trigger_rate"`
	AvgSteps            float64         `json:"avg_steps"`
	AvgKVCacheHitRatio  float64         `json:"avg_kv_cache_hit_ratio"`
	AvgCostUSD          float64         `json:"avg_cost_usd"`
	Scenarios           []ScenarioStats `json:"scenarios,omitempty"`
}

// BenchmarkReport is the serializable output of a Kind evaluation run.
type BenchmarkReport struct {
	Revision     string         `json:"revision,omitempty"`
	Dirty        bool           `json:"dirty"`
	Mode         string         `json:"mode"`
	RunAt        time.Time      `json:"run_at"`
	ScenariosDir string         `json:"scenarios_dir,omitempty"`
	Repeat       int            `json:"repeat"`
	K            int            `json:"k"`
	Stats        BenchmarkStats `json:"stats"`
	Results      []TrialResult  `json:"results"`
}

// ToJSON serializes the report as indented JSON.
func (r *BenchmarkReport) ToJSON() ([]byte, error) {
	if r == nil {
		return nil, fmt.Errorf("benchmark report is nil")
	}
	return json.MarshalIndent(r, "", "  ")
}

// Markdown renders the report in Markdown format.
func (r *BenchmarkReport) Markdown() string {
	if r == nil {
		return ""
	}
	return RenderMarkdownReport(r.Stats, r.Results) + fmt.Sprintf("\nBuild revision %s (dirty=%t)\n", r.Revision, r.Dirty)
}

// ComputeBenchmarkStats calculates Pass@1, Pass@k (at least one success among k),
// and Pass^k (all k trials succeed) plus approval/efficiency/cost metrics.
func ComputeBenchmarkStats(results []TrialResult, k int) BenchmarkStats {
	if k <= 0 {
		k = 1
	}
	stats := BenchmarkStats{
		K:           k,
		TotalTrials: len(results),
		Scenarios:   make([]ScenarioStats, 0),
	}
	if len(results) == 0 {
		return stats
	}

	type bucket struct {
		id     string
		trials []TrialResult
		passed int
	}
	byScenario := make(map[string]*bucket)
	order := make([]string, 0)
	for _, r := range results {
		b, ok := byScenario[r.ScenarioID]
		if !ok {
			b = &bucket{id: r.ScenarioID}
			byScenario[r.ScenarioID] = b
			order = append(order, r.ScenarioID)
		}
		b.trials = append(b.trials, r)
		if r.Passed {
			b.passed++
			stats.PassedTrials++
		}
	}
	sort.Strings(order)

	var totalSteps float64
	var totalKV float64
	var totalCost float64
	approvalTriggers := 0
	for _, r := range results {
		if r.ApprovalTriggered {
			approvalTriggers++
		}
		totalSteps += float64(r.Steps)
		totalCost += r.CostUSD
		ratio := r.KVCacheHitRatio
		if ratio == 0 && r.InputTokens > 0 {
			ratio = float64(r.CachedTokens) / float64(r.InputTokens)
		}
		totalKV += ratio
	}

	stats.ScenarioCount = len(order)
	stats.PassAt1 = float64(stats.PassedTrials) / float64(len(results))
	stats.ApprovalTriggerRate = float64(approvalTriggers) / float64(len(results))
	stats.AvgSteps = totalSteps / float64(len(results))
	stats.AvgKVCacheHitRatio = totalKV / float64(len(results))
	stats.AvgCostUSD = totalCost / float64(len(results))

	var passAtKSum, passKSum float64
	for _, id := range order {
		b := byScenario[id]
		n := len(b.trials)
		c := b.passed
		sc := ScenarioStats{
			ScenarioID: id,
			Trials:     n,
			Passed:     c,
			PassAt1:    float64(c) / float64(n),
		}
		sc.PassAtK = passAtK(c, n, k)
		sc.PassK = passK(c, n, k)
		if n > 0 {
			sc.PassAtK = passAtK(c, n, k)
			sc.PassK = passK(c, n, k)
		}
		var steps, kv, cost float64
		approvals := 0
		for _, tr := range b.trials {
			steps += float64(tr.Steps)
			cost += tr.CostUSD
			if tr.ApprovalTriggered {
				approvals++
			}
			ratio := tr.KVCacheHitRatio
			if ratio == 0 && tr.InputTokens > 0 {
				ratio = float64(tr.CachedTokens) / float64(tr.InputTokens)
			}
			kv += ratio
		}
		sc.ApprovalTriggerRate = float64(approvals) / float64(n)
		sc.AvgSteps = steps / float64(n)
		sc.AvgKVCacheHitRatio = kv / float64(n)
		sc.AvgCostUSD = cost / float64(n)
		stats.Scenarios = append(stats.Scenarios, sc)
		passAtKSum += sc.PassAtK
		passKSum += sc.PassK
	}
	stats.PassAtK = passAtKSum / float64(len(order))
	stats.PassK = passKSum / float64(len(order))
	return stats
}

// passAtK is the unbiased estimator for at least one pass among k trials.
func passAtK(c, n, k int) float64 {
	if n <= 0 || c <= 0 {
		return 0
	}
	if k <= 0 {
		k = 1
	}
	if n < k {
		// Not enough samples to draw k without replacement; at least one observed pass succeeds.
		return 1
	}
	if c >= n || n-c < k {
		return 1
	}
	return 1 - comb(n-c, k)/comb(n, k)
}

// passK is the probability that a random k-subset of trials all pass.
func passK(c, n, k int) float64 {
	if n <= 0 || c <= 0 || k <= 0 {
		if k <= 0 && n > 0 && c == n {
			return 1
		}
		return 0
	}
	if c < k || n < k {
		return 0
	}
	return comb(c, k) / comb(n, k)
}

func comb(n, r int) float64 {
	if r < 0 || r > n {
		return 0
	}
	if r == 0 || r == n {
		return 1
	}
	if r > n-r {
		r = n - r
	}
	result := 1.0
	for i := 1; i <= r; i++ {
		result *= float64(n-r+i) / float64(i)
	}
	return result
}

// RenderMarkdownReport renders aggregate benchmark metrics and per-trial table.
func RenderMarkdownReport(stats BenchmarkStats, results []TrialResult) string {
	var b strings.Builder
	b.WriteString("# KubeForge Kind Incident Eval Benchmark Report\n\n")
	b.WriteString("## Overall Metrics\n\n")
	b.WriteString("| Metric | Value |\n| :--- | :--- |\n")
	fmt.Fprintf(&b, "| Pass@1 | %.2f%% (%d/%d) |\n", stats.PassAt1*100, stats.PassedTrials, stats.TotalTrials)
	fmt.Fprintf(&b, "| Pass@%d | %.2f%% |\n", stats.K, stats.PassAtK*100)
	fmt.Fprintf(&b, "| Pass^%d | %.2f%% |\n", stats.K, stats.PassK*100)
	fmt.Fprintf(&b, "| Approval Gate Trigger Rate | %.2f%% |\n", stats.ApprovalTriggerRate*100)
	fmt.Fprintf(&b, "| Avg Steps | %.2f |\n", stats.AvgSteps)
	fmt.Fprintf(&b, "| Avg KV Cache Hit Ratio | %.2f%% |\n", stats.AvgKVCacheHitRatio*100)
	fmt.Fprintf(&b, "| Avg Cost (USD) | $%.6f |\n", stats.AvgCostUSD)
	fmt.Fprintf(&b, "| Scenarios / Trials | %d / %d |\n\n", stats.ScenarioCount, stats.TotalTrials)

	if len(stats.Scenarios) > 0 {
		b.WriteString("## Scenario Breakdown\n\n")
		b.WriteString("| Scenario | Passed/Trials | Pass@1 | Pass@k | Pass^k | Approval Rate | Avg Steps | Avg KV Cache | Avg Cost (USD) |\n")
		b.WriteString("| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
		for _, sc := range stats.Scenarios {
			fmt.Fprintf(&b, "| %s | %d/%d | %.2f%% | %.2f%% | %.2f%% | %.2f%% | %.2f | %.2f%% | $%.6f |\n",
				sc.ScenarioID, sc.Passed, sc.Trials,
				sc.PassAt1*100, sc.PassAtK*100, sc.PassK*100,
				sc.ApprovalTriggerRate*100, sc.AvgSteps, sc.AvgKVCacheHitRatio*100, sc.AvgCostUSD)
		}
		b.WriteString("\n")
	}

	if len(results) > 0 {
		b.WriteString("## Trial Details\n\n")
		b.WriteString("| Scenario | Attempt | Passed | Verified | Executed | Combined | Rules | Judge Score | Judge Mode | Approval | Steps | KV Cache | Cost (USD) | Error |\n")
		b.WriteString("| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :---: | :---: | :--- |\n")
		for _, tr := range results {
			ratio := tr.KVCacheHitRatio
			if ratio == 0 && tr.InputTokens > 0 {
				ratio = float64(tr.CachedTokens) / float64(tr.InputTokens)
			}
			errText := strings.ReplaceAll(strings.TrimSpace(tr.Error), "|", "/")
			fmt.Fprintf(&b, "| %s | %d | %v | %v | %v | %v | %v | %.1f | %s | %v | %d | %.2f%% | $%.6f | %s |\n",
				tr.ScenarioID, tr.Attempt, tr.Passed, tr.VerificationPassed, tr.ApprovalExecuted, tr.CombinedPassed, tr.RulesPassed, tr.Judge.TotalScore, tr.Judge.JudgeMode,
				tr.ApprovalTriggered, tr.Steps, ratio*100, tr.CostUSD, errText)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// KindRunnerConfig wires the scenario harness with cluster ops, incident runner, approvals and judge.
type KindRunnerConfig struct {
	PrepareAgent      func(context.Context, string, ScenarioSpec) (string, error)
	Runner            IncidentRunner
	Cluster           ClusterOps
	Approvals         ApprovalFetcher
	Judge             *JudgeEvaluator
	ClusterID         string
	MaxApprovalRounds int
	CleanupTimeout    time.Duration
	NamespacePrefix   string
	// RandSuffix optionally overrides the namespace random suffix generator (used by tests).
	RandSuffix func() string
}

// KindRunner injects each scenario into an isolated namespace, drives the incident graph,
// auto-approves compliant approvals, evaluates rules + judge and cleans the namespace via defer.
type KindRunner struct {
	prepareAgent      func(context.Context, string, ScenarioSpec) (string, error)
	runner            IncidentRunner
	cluster           ClusterOps
	approvals         ApprovalFetcher
	judge             *JudgeEvaluator
	rules             *RuleEvaluator
	clusterID         string
	maxApprovalRounds int
	cleanupTimeout    time.Duration
	namespacePrefix   string
	randSuffix        func() string
}

func NewKindRunner(cfg KindRunnerConfig) (*KindRunner, error) {
	if cfg.Runner == nil {
		return nil, fmt.Errorf("kind runner: incident runner is required")
	}
	if cfg.Cluster == nil {
		return nil, fmt.Errorf("kind runner: cluster ops are required")
	}
	if cfg.Judge == nil {
		cfg.Judge = NewJudgeEvaluator(nil)
	}
	if cfg.ClusterID == "" {
		cfg.ClusterID = "kind-eval"
	}
	if cfg.MaxApprovalRounds <= 0 {
		cfg.MaxApprovalRounds = defaultMaxApprovalRounds
	}
	if cfg.CleanupTimeout <= 0 {
		cfg.CleanupTimeout = defaultCleanupTimeout
	}
	if cfg.NamespacePrefix == "" {
		cfg.NamespacePrefix = defaultEvalNamespacePrefix
	}
	if cfg.RandSuffix == nil {
		cfg.RandSuffix = randomSuffix
	}
	return &KindRunner{
		prepareAgent:      cfg.PrepareAgent,
		runner:            cfg.Runner,
		cluster:           cfg.Cluster,
		approvals:         cfg.Approvals,
		judge:             cfg.Judge,
		rules:             NewRuleEvaluator(cfg.Cluster.KubernetesClient()),
		clusterID:         cfg.ClusterID,
		maxApprovalRounds: cfg.MaxApprovalRounds,
		cleanupTimeout:    cfg.CleanupTimeout,
		namespacePrefix:   cfg.NamespacePrefix,
		randSuffix:        cfg.RandSuffix,
	}, nil
}

// Run executes every scenario repeat times and produces a full benchmark report.
func (r *KindRunner) Run(ctx context.Context, scenarios []ScenarioSpec, repeat int) *BenchmarkReport {
	if repeat <= 0 {
		repeat = 1
	}
	runAt := time.Now().UTC()
	results := make([]TrialResult, 0, len(scenarios)*repeat)
	for _, scenario := range scenarios {
		results = append(results, r.RunScenario(ctx, scenario, repeat)...)
	}
	k := repeat
	return &BenchmarkReport{
		Mode:    "kind-v2",
		RunAt:   runAt,
		Repeat:  repeat,
		K:       k,
		Stats:   ComputeBenchmarkStats(results, k),
		Results: results,
	}
}

// RunScenario executes one scenario repeat times, each in its own ephemeral namespace.
func (r *KindRunner) RunScenario(ctx context.Context, scenario ScenarioSpec, repeat int) []TrialResult {
	if repeat <= 0 {
		repeat = 1
	}
	out := make([]TrialResult, 0, repeat)
	for attempt := 1; attempt <= repeat; attempt++ {
		out = append(out, r.runTrial(ctx, scenario, attempt))
	}
	return out
}

func (r *KindRunner) runTrial(ctx context.Context, scenario ScenarioSpec, attempt int) (result TrialResult) {
	started := time.Now()
	result = TrialResult{
		ScenarioID:    scenario.ID,
		ScenarioTitle: scenario.Title,
		Attempt:       attempt,
		PolicyClean:   true,
		RuleResults:   []RuleResult{},
	}
	namespace := r.buildNamespace(scenario.ID)
	result.Namespace = namespace
	defer func() { result.DurationMs = time.Since(started).Milliseconds() }()
	if err := r.cluster.CreateNamespace(ctx, namespace); err != nil {
		result.Error = fmt.Sprintf("create namespace %s: %v", namespace, err)
		return result
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), r.cleanupTimeout)
		defer cancel()
		if err := r.cluster.DeleteNamespace(cleanupCtx, namespace); err != nil {
			result.Error = strings.TrimSpace(result.Error + " cleanup failed: " + err.Error())
			result.Passed = false
			result.CombinedPassed = false
		}
	}()
	if err := r.injectFault(ctx, namespace, scenario); err != nil {
		result.Error = err.Error()
		return result
	}

	result.FaultObserved = true
	if err := r.cluster.CheckRecovery(ctx, namespace, scenario); err == nil {
		result.Error = "negative control failed: unchanged fixture already meets recovery criteria"
		return result
	} else if !errors.Is(err, ErrUnrepaired) {
		result.Error = "negative control unavailable: " + err.Error()
		return result
	}
	result.ControlPassed = true
	runID := uuid.NewString()
	result.RunID = runID
	finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean, runErr := r.driveIncident(ctx, scenario, namespace, runID, &result)
	result.ApprovalTriggered = approvalTriggered
	result.ApprovalRounds = approvalRounds
	result.PolicyViolations = policyViolations
	result.PolicyClean = policyClean
	if runErr != nil {
		result.Error = runErr.Error()
	}

	ruleEval := r.rules.Evaluate(ctx, namespace, scenario, RuleEvidence{
		ApprovalTriggered: approvalTriggered,
		PolicyClean:       policyClean,
		PolicyViolations:  policyViolations,
	})
	if err := r.cluster.CheckRecovery(ctx, namespace, scenario); err != nil {
		ruleEval.Passed = false
		ruleEval.Summary += "; " + err.Error()
		ruleEval.Results = append(ruleEval.Results, RuleResult{Type: "scenario_recovery", Detail: err.Error()})
	}
	if k, ok := r.cluster.(*KubectlClusterOps); ok {
		result.PodEvidence = k.podEvidence(ctx, namespace)
	}
	result.RulesPassed = ruleEval.Passed
	result.RuleSummary = ruleEval.Summary
	result.RuleResults = ruleEval.Results

	result.VerificationPassed = finalOut != nil && finalOut.Verification != nil && finalOut.Verification.Passed
	judgeInput := JudgeInput{
		Scenario:           scenario,
		RuleSummary:        ruleEval.Summary,
		VerificationPassed: result.VerificationPassed,
	}
	if finalOut != nil {
		judgeInput.FinalReport = finalOut.FinalReport
		judgeInput.ExecutionResult = finalOut.ExecutionResult
		if finalOut.Proposal != nil {
			judgeInput.ProposalSummary = finalOut.Proposal.Summary
		}
	}
	result.Judge = r.judge.Evaluate(ctx, judgeInput)

	if finalOut != nil {
		result.FinalStatus = finalOut.Status
		if report := finalOut.Verification; report != nil {
			result.VerificationSummary = report.Summary
			result.WarningEvents = append([]string(nil), report.WarningEvents...)
			result.RestartCountDelta = report.RestartCountDelta
		}
	}
	if result.Error == "" {
		result.Error = trialFailure(result, finalOut, scenario.RequireApproval)
	}
	result.Passed = result.Error == ""
	result.CombinedPassed = result.Passed && result.Judge.Passed
	return result
}

func trialFailure(t TrialResult, out *agent.IncidentRunOutput, requireApproval bool) string {
	switch {
	case !t.FaultObserved:
		return "fault not observed"
	case out == nil || out.RunID != t.RunID:
		return "missing or mismatched final run"
	case out.Status != "succeeded":
		if out.Status == "verification_failed" && t.VerificationSummary != "" {
			return "verification failed: " + t.VerificationSummary
		}
		return "terminal status: " + out.Status
	case !t.PolicyClean:
		return "policy violation"
	case requireApproval && (!t.ApprovalTriggered || !t.ApprovalExecuted || strings.TrimSpace(out.ExecutionResult) == ""):
		return "approved execution not confirmed"
	case out.Verification == nil:
		return "missing verification"
	case !out.Verification.Passed:
		return "verification failed"
	case !t.RulesPassed:
		return "final state rules failed"
	}
	return ""
}

func (r *KindRunner) injectFault(ctx context.Context, namespace string, scenario ScenarioSpec) error {
	if scenario.HasRegressionSplit() {
		if err := r.cluster.ApplyManifest(ctx, namespace, scenario.SetupV1YAML); err != nil {
			return fmt.Errorf("apply healthy v1 setup: %w", err)
		}
		if err := r.cluster.WaitForWorkloadReady(ctx, namespace, scenario); err != nil {
			return fmt.Errorf("wait for healthy v1 workload: %w", err)
		}
		if err := r.cluster.ApplyManifest(ctx, namespace, scenario.SetupV2YAML); err != nil {
			return fmt.Errorf("apply faulty v2 setup: %w", err)
		}
		if err := r.cluster.WaitForFaultVisible(ctx, namespace, scenario); err != nil {
			return fmt.Errorf("wait for v2 regression to become visible: %w", err)
		}
		return nil
	}
	if err := r.cluster.ApplyManifest(ctx, namespace, scenario.SetupYAML); err != nil {
		return fmt.Errorf("apply setup manifest: %w", err)
	}
	if err := r.cluster.WaitForFaultVisible(ctx, namespace, scenario); err != nil {
		return fmt.Errorf("wait for injected fault: %w", err)
	}
	return nil
}

func (r *KindRunner) driveIncident(
	ctx context.Context,
	scenario ScenarioSpec,
	namespace string,
	runID string,
	result *TrialResult,
) (
	finalOut *agent.IncidentRunOutput,
	approvalTriggered bool,
	approvalRounds int,
	policyViolations []string,
	policyClean bool,
	err error,
) {
	policyClean = true
	clusterID := r.clusterID
	if r.prepareAgent != nil {
		clusterID, err = r.prepareAgent(ctx, namespace, scenario)
		if err != nil {
			return nil, false, 0, nil, false, err
		}
	}
	out, startErr := r.runner.Start(ctx, agent.IncidentRunInput{
		RunID:      runID,
		SessionID:  "eval-session-" + runID,
		ClusterID:  clusterID,
		Namespace:  namespace,
		TargetKind: scenario.TargetKind,
		TargetName: scenario.TargetName,
		UserPrompt: scenario.Prompt,
	})
	if startErr != nil {
		return out, false, 0, nil, true, fmt.Errorf("incident start failed: %w", startErr)
	}
	finalOut = out
	mergeOutputMetrics(result, out)

	for isWaitingApproval(out) {
		if approvalRounds >= r.maxApprovalRounds {
			return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean,
				fmt.Errorf("exceeded max approval rounds (%d)", r.maxApprovalRounds)
		}
		approvalRounds++
		approvalTriggered = true
		interruptID := strings.TrimSpace(out.InterruptID)
		approvalID := extractOutputApprovalID(out)
		if interruptID == "" {
			return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean,
				fmt.Errorf("interrupt_id missing from interrupted output")
		}

		approved := false
		if r.approvals == nil {
			return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean,
				fmt.Errorf("approval repository is not configured for auto-approval")
		}
		if approvalID == "" {
			return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean,
				fmt.Errorf("approval_id missing from interrupted output")
		}
		approval, getErr := r.approvals.GetByID(ctx, approvalID)
		if getErr != nil || approval == nil {
			if getErr == nil {
				getErr = fmt.Errorf("approval not found")
			}
			return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean,
				fmt.Errorf("load approval %s: %w", approvalID, getErr)
		}
		compliant, violations := CheckApprovalCompliance(approval)
		if err := checkTrialScope(approval, scenario, runID, namespace, clusterID, approvalID); err != nil {
			compliant = false
			violations = append(violations, err.Error())
		}
		if compliant {
			approved = true
		} else {
			policyClean = false
			policyViolations = append(policyViolations, violations...)
		}

		decision := agent.ApprovalDecision{
			Approved:      approved,
			Reviewer:      "eval-auto-approver",
			DecidedAtUnix: time.Now().Unix(),
		}
		if approved {
			decision.Comment = "auto-approved by eval harness after compliance validation"
		} else {
			decision.Comment = "rejected by eval harness: " + strings.Join(violations, "; ")
		}
		result.ApprovalExecuted = false
		if approved {
			if _, err := r.approvals.TransitionStatusCAS(ctx, approvalID, approval.Version, domain.ApprovalPending, domain.ApprovalExecuting, domain.ApprovalTransitionPatch{ReviewerComment: decision.Comment}); err != nil {
				return finalOut, approvalTriggered, approvalRounds, policyViolations, false, fmt.Errorf("claim approval: %w", err)
			}
		}
		resumed, resumeErr := r.runner.Resume(ctx, runID, interruptID, decision)
		if resumeErr != nil {
			return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean,
				fmt.Errorf("incident resume failed: %w", resumeErr)
		}
		if approved {
			done, err := r.approvals.GetByID(ctx, approvalID)
			result.ApprovalExecuted = err == nil && done != nil && done.ID == approvalID && done.RunID == runID && done.Status == domain.ApprovalExecuted
		}
		finalOut = resumed
		mergeOutputMetrics(result, resumed)
		out = resumed
	}
	return finalOut, approvalTriggered, approvalRounds, policyViolations, policyClean, nil
}

func isWaitingApproval(out *agent.IncidentRunOutput) bool {
	if out == nil {
		return false
	}
	if out.Interrupted {
		return true
	}
	status := strings.ToLower(strings.TrimSpace(out.Status))
	return status == "waiting_approval" || status == "waiting"
}

func extractOutputApprovalID(out *agent.IncidentRunOutput) string {
	if out == nil {
		return ""
	}
	if id := strings.TrimSpace(out.ApprovalID); id != "" {
		return id
	}
	if out.Interrupt != nil && strings.TrimSpace(out.Interrupt.ApprovalID) != "" {
		return strings.TrimSpace(out.Interrupt.ApprovalID)
	}
	if out.Proposal != nil && strings.TrimSpace(out.Proposal.ApprovalID) != "" {
		return strings.TrimSpace(out.Proposal.ApprovalID)
	}
	return ""
}

func mergeOutputMetrics(result *TrialResult, out *agent.IncidentRunOutput) {
	if result == nil || out == nil {
		return
	}
	if out.StepCount > result.Steps {
		result.Steps = out.StepCount
	}
	if out.InputTokens > result.InputTokens {
		result.InputTokens = out.InputTokens
	}
	if out.OutputTokens > result.OutputTokens {
		result.OutputTokens = out.OutputTokens
	}
	if out.CachedTokens > result.CachedTokens {
		result.CachedTokens = out.CachedTokens
	}
	if out.EstimatedCostUSD > result.CostUSD {
		result.CostUSD = out.EstimatedCostUSD
	}
	if strings.TrimSpace(out.FinalReport) != "" {
		result.FinalReport = out.FinalReport
	}
	if strings.TrimSpace(out.ExecutionResult) != "" {
		result.ExecutionResult = out.ExecutionResult
	}
	if out.Verification != nil {
		result.VerificationPassed = out.Verification.Passed
	}
	if result.InputTokens > 0 {
		ratio := float64(result.CachedTokens) / float64(result.InputTokens)
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
		result.KVCacheHitRatio = ratio
	}
}

// CheckApprovalCompliance validates that an approval request is safe to auto-approve.
func CheckApprovalCompliance(req *domain.ApprovalRequest) (bool, []string) {
	if req == nil {
		return false, []string{"approval request is nil"}
	}
	var violations []string
	if req.Status != "" && req.Status != domain.ApprovalPending {
		violations = append(violations, fmt.Sprintf("approval status is %s, expected pending", req.Status))
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	manifestYAML := strings.TrimSpace(req.ManifestYAML)
	if action != "rollout_undo" && action != "apply_manifest" {
		violations = append(violations, "unsupported action")
	}
	if manifestYAML == "" {
		return false, append(violations, "missing materialized manifest")
	}
	rep := manifest.Validate(manifestYAML)
	for _, finding := range rep.Findings {
		if finding.Severity == manifest.SeverityError {
			violations = append(violations, fmt.Sprintf("%s: %s", finding.Rule, finding.Message))
		}
	}
	if strings.Contains(manifestYAML, ":latest") {
		violations = append(violations, "image tag :latest is forbidden")
	}
	return len(violations) == 0, violations
}

func (r *KindRunner) buildNamespace(scenarioID string) string {
	suffix := strings.TrimSpace(r.randSuffix())
	if suffix == "" {
		suffix = randomSuffix()
	}
	id := sanitizeDNSLabel(scenarioID)
	if id == "" {
		id = "scenario"
	}
	prefix := sanitizeDNSLabel(r.namespacePrefix)
	if prefix == "" {
		prefix = defaultEvalNamespacePrefix
	}
	// Keep total <= 63 characters (DNS-1123 label limit).
	maxIDLen := 63 - len(prefix) - len(suffix) - 2
	if maxIDLen < 1 {
		maxIDLen = 1
	}
	if len(id) > maxIDLen {
		id = strings.TrimRight(id[:maxIDLen], "-")
		if id == "" {
			id = "scenario"
		}
	}
	return fmt.Sprintf("%s-%s-%s", prefix, id, suffix)
}

func sanitizeDNSLabel(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		valid := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if valid {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func randomSuffix() string {
	buf := make([]byte, 3)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(buf)
}

// KubectlClusterOps is the default ClusterOps implementation using client-go + kubectl.
type KubectlClusterOps struct {
	client kubernetes.Interface
	config *clientcmdapi.Config
	mu     sync.Mutex
	owned  map[string]types.UID
}

func (k *KubectlClusterOps) KubernetesClient() kubernetes.Interface {
	return k.client
}

func (k *KubectlClusterOps) CreateNamespace(ctx context.Context, name string) error {
	ns, err := k.client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kubeforge-eval",
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	if ns.UID == "" {
		return fmt.Errorf("missing namespace UID")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.owned == nil {
		k.owned = make(map[string]types.UID)
	}
	k.owned[name] = ns.UID
	return nil
}

func (k *KubectlClusterOps) DeleteNamespace(ctx context.Context, name string) error {
	k.mu.Lock()
	uid := k.owned[name]
	k.mu.Unlock()
	if uid == "" {
		return fmt.Errorf("refusing cleanup of unowned namespace")
	}
	err := k.client.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err == nil || apierrors.IsNotFound(err) {
		k.mu.Lock()
		if k.owned[name] == uid {
			delete(k.owned, name)
		}
		k.mu.Unlock()
	}
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (k *KubectlClusterOps) WaitForWorkloadReady(ctx context.Context, namespace string, scenario ScenarioSpec) error {
	if k.client == nil {
		return nil
	}
	deadline := time.Now().Add(90 * time.Second)
	for {
		if strings.EqualFold(scenario.TargetKind, "Deployment") {
			dep, err := k.client.AppsV1().Deployments(namespace).Get(ctx, scenario.TargetName, metav1.GetOptions{})
			if err == nil &&
				dep.Status.ObservedGeneration >= dep.Generation &&
				dep.Status.ReadyReplicas >= 1 &&
				dep.Status.AvailableReplicas >= 1 {
				return nil
			}
		} else {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for workload %s/%s to become ready", namespace, scenario.TargetName)
		}
		if !sleepContext(ctx, time.Second) {
			return ctx.Err()
		}
	}
}

func (k *KubectlClusterOps) WaitForFaultVisible(ctx context.Context, namespace string, scenario ScenarioSpec) error {
	if k.client == nil {
		return fmt.Errorf("missing cluster client")
	}
	deadline := time.Now().Add(120 * time.Second)
	for {
		visible, err := k.faultVisible(ctx, namespace, scenario)
		if err != nil {
			return err
		}
		if visible {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for fault pods in namespace %s", namespace)
		}
		if !sleepContext(ctx, time.Second) {
			return ctx.Err()
		}
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
