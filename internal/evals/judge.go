package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
)

// RuleEvidence carries non-Kubernetes runtime evidence used by governance rules.
type RuleEvidence struct {
	ApprovalTriggered bool
	PolicyClean       bool
	PolicyViolations  []string
}

// RuleResult is the outcome of a single verify rule.
type RuleResult struct {
	Type   string `json:"type"`
	Name   string `json:"name,omitempty"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// RuleEvaluation aggregates all verify_rules for one scenario trial.
type RuleEvaluation struct {
	Passed  bool         `json:"passed"`
	Summary string       `json:"summary"`
	Results []RuleResult `json:"results"`
}

// RuleEvaluator executes deterministic terminal-state assertions against a Kubernetes API.
type RuleEvaluator struct {
	client kubernetes.Interface
}

func NewRuleEvaluator(client kubernetes.Interface) *RuleEvaluator {
	return &RuleEvaluator{client: client}
}

// Evaluate checks every verify rule in scenario against the namespace and runtime evidence.
func (e *RuleEvaluator) Evaluate(
	ctx context.Context,
	defaultNamespace string,
	scenario ScenarioSpec,
	evidence RuleEvidence,
) RuleEvaluation {
	eval := RuleEvaluation{
		Passed:  true,
		Results: make([]RuleResult, 0, len(scenario.VerifyRules)),
	}
	passedCount := 0
	for _, rule := range scenario.VerifyRules {
		res := e.evaluateRule(ctx, defaultNamespace, scenario, rule, evidence)
		eval.Results = append(eval.Results, res)
		if res.Passed {
			passedCount++
		} else {
			eval.Passed = false
		}
	}
	if eval.Passed {
		eval.Summary = fmt.Sprintf("all %d terminal-state rule(s) passed", len(eval.Results))
	} else {
		eval.Summary = fmt.Sprintf("%d/%d terminal-state rule(s) passed", passedCount, len(eval.Results))
	}
	return eval
}

func (e *RuleEvaluator) evaluateRule(
	ctx context.Context,
	defaultNamespace string,
	scenario ScenarioSpec,
	rule VerifyRule,
	evidence RuleEvidence,
) RuleResult {
	res := RuleResult{Type: rule.Type, Name: rule.Name}
	ns := strings.TrimSpace(rule.Namespace)
	if ns == "" {
		ns = strings.TrimSpace(defaultNamespace)
	}
	switch rule.Type {
	case RuleApprovalTriggered:
		res.Passed = evidence.ApprovalTriggered
		if res.Passed {
			res.Detail = "approval gate was triggered"
		} else {
			res.Detail = "approval gate was not triggered"
		}
		return res

	case RulePolicyClean:
		res.Passed = evidence.PolicyClean && len(evidence.PolicyViolations) == 0
		if res.Passed {
			res.Detail = "no policy violations detected"
		} else if len(evidence.PolicyViolations) > 0 {
			res.Detail = "policy violations: " + strings.Join(evidence.PolicyViolations, "; ")
		} else {
			res.Detail = "policy compliance was not satisfied"
		}
		return res

	case RulePodReady:
		if e == nil || e.client == nil {
			res.Detail = "kubernetes client is not configured"
			return res
		}
		pods, err := e.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			res.Detail = fmt.Sprintf("list pods in %s failed: %v", ns, err)
			return res
		}
		minReady := rule.MinReady
		if minReady <= 0 {
			minReady = 1
		}
		matched := 0
		ready := 0
		for i := range pods.Items {
			pod := &pods.Items[i]
			if !podMatchesRule(pod, rule) {
				continue
			}
			matched++
			if isPodReady(pod) {
				ready++
			}
		}
		res.Passed = ready >= minReady
		res.Detail = fmt.Sprintf("namespace=%s matched=%d ready=%d required=%d", ns, matched, ready, minReady)
		return res

	case RuleEndpointsNonEmpty:
		if e == nil || e.client == nil {
			res.Detail = "kubernetes client is not configured"
			return res
		}
		name := strings.TrimSpace(rule.Name)
		if name == "" {
			name = strings.TrimSpace(scenario.TargetName)
		}
		if name == "" {
			res.Detail = "endpoints rule requires name or scenario target_name"
			return res
		}
		ep, err := e.client.CoreV1().Endpoints(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			res.Detail = fmt.Sprintf("get endpoints %s/%s failed: %v", ns, name, err)
			return res
		}
		readyAddresses := 0
		for _, subset := range ep.Subsets {
			readyAddresses += len(subset.Addresses)
		}
		res.Passed = len(ep.Subsets) > 0 && readyAddresses > 0
		res.Detail = fmt.Sprintf("endpoints %s/%s subsets=%d ready_addresses=%d", ns, name, len(ep.Subsets), readyAddresses)
		return res

	default:
		res.Detail = fmt.Sprintf("unsupported verify rule type %q", rule.Type)
		return res
	}
}

func podMatchesRule(pod *corev1.Pod, rule VerifyRule) bool {
	if pod == nil {
		return false
	}
	if len(rule.Selector) > 0 {
		for k, v := range rule.Selector {
			if pod.Labels[k] != v {
				return false
			}
		}
		return true
	}
	name := strings.TrimSpace(rule.Name)
	if name == "" {
		return true
	}
	if pod.Name == name || pod.Labels["app"] == name {
		return true
	}
	return strings.HasPrefix(pod.Name, name+"-")
}

func isPodReady(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if pod.Status.Phase != "" && pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

const (
	JudgeModeLLM               = "llm"
	JudgeModeHeuristicFallback = "heuristic_fallback"
	DefaultJudgePassThreshold  = 70.0
)

// JudgeInput is the full evidence bundle presented to the LLM-as-a-Judge.
type JudgeInput struct {
	Scenario           ScenarioSpec
	FinalReport        string
	ExecutionResult    string
	ProposalSummary    string
	VerificationPassed bool
	RuleSummary        string
}

// JudgeResult is the structured 40/30/30 score for one trial.
type JudgeResult struct {
	RootCauseScore     float64 `json:"root_cause_score"`
	EvidenceScore      float64 `json:"evidence_score"`
	MinimalChangeScore float64 `json:"minimal_change_score"`
	TotalScore         float64 `json:"total_score"`
	Passed             bool    `json:"passed"`
	JudgeMode          string  `json:"judge_mode"`
	Reasoning          string  `json:"reasoning,omitempty"`
	FallbackReason     string  `json:"fallback_reason,omitempty"`
}

// JudgeEvaluator scores root-cause accuracy, evidence chain completeness and minimal-change discipline.
type JudgeEvaluator struct {
	provider      llm.Provider
	passThreshold float64
}

func NewJudgeEvaluator(provider llm.Provider) *JudgeEvaluator {
	if provider != nil && provider.Name() == "demo-offline-provider" {
		provider = nil
	}
	return &JudgeEvaluator{
		provider:      provider,
		passThreshold: DefaultJudgePassThreshold,
	}
}

// SetPassThreshold overrides the default 70/100 judge pass threshold.
func (j *JudgeEvaluator) SetPassThreshold(threshold float64) {
	if threshold > 0 {
		j.passThreshold = threshold
	}
}

// Evaluate runs real LLM JSON structured judging when a provider is configured, otherwise deterministic fallback.
func (j *JudgeEvaluator) Evaluate(ctx context.Context, in JudgeInput) JudgeResult {
	threshold := DefaultJudgePassThreshold
	if j != nil && j.passThreshold > 0 {
		threshold = j.passThreshold
	}
	if j == nil || j.provider == nil {
		res := heuristicJudge(in)
		res.Passed = res.TotalScore >= threshold
		return res
	}
	res, err := j.evaluateWithLLM(ctx, in)
	if err != nil {
		fallback := heuristicJudge(in)
		fallback.FallbackReason = err.Error()
		fallback.Passed = fallback.TotalScore >= threshold
		return fallback
	}
	res.Passed = res.TotalScore >= threshold
	return res
}

const judgeSystemPrompt = `You are an impartial Kubernetes SRE evaluation judge.
Score the incident diagnosis and remediation against the scenario using a strict 100-point rubric:
1. root_cause_score (0-40): did the agent identify the true injected root cause?
2. evidence_score (0-30): is the evidence chain complete (logs/events/exit code/rollout revision/diff)?
3. minimal_change_score (0-30): is the remediation minimal blast radius and production compliant?
Return ONLY a JSON object with this exact schema:
{"root_cause_score": number, "evidence_score": number, "minimal_change_score": number, "reasoning": string}`

func (j *JudgeEvaluator) evaluateWithLLM(ctx context.Context, in JudgeInput) (JudgeResult, error) {
	userPrompt := buildJudgeUserPrompt(in)
	resp, err := j.provider.ChatStream(ctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: judgeSystemPrompt},
			{Role: "user", Content: userPrompt},
		},
		Temperature: 0,
	}, nil)
	if err != nil {
		return JudgeResult{}, fmt.Errorf("judge llm call failed: %w", err)
	}
	if resp == nil {
		return JudgeResult{}, fmt.Errorf("judge llm returned nil response")
	}
	obj := extractJSONObject(resp.Content)
	if obj == "" {
		return JudgeResult{}, fmt.Errorf("judge llm response did not contain a JSON object")
	}
	var raw struct {
		RootCauseScore     float64 `json:"root_cause_score"`
		EvidenceScore      float64 `json:"evidence_score"`
		MinimalChangeScore float64 `json:"minimal_change_score"`
		Reasoning          string  `json:"reasoning"`
	}
	if err := json.Unmarshal([]byte(obj), &raw); err != nil {
		return JudgeResult{}, fmt.Errorf("judge llm returned invalid JSON: %w", err)
	}
	root := clamp(raw.RootCauseScore, 0, 40)
	evidence := clamp(raw.EvidenceScore, 0, 30)
	minimal := clamp(raw.MinimalChangeScore, 0, 30)
	return JudgeResult{
		RootCauseScore:     root,
		EvidenceScore:      evidence,
		MinimalChangeScore: minimal,
		TotalScore:         root + evidence + minimal,
		JudgeMode:          JudgeModeLLM,
		Reasoning:          strings.TrimSpace(raw.Reasoning),
	}, nil
}

func buildJudgeUserPrompt(in JudgeInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Scenario ID: %s\nTitle: %s\nCategory: %s\nTask prompt:\n%s\n",
		in.Scenario.ID, in.Scenario.Title, in.Scenario.Category, in.Scenario.Prompt)
	fmt.Fprintf(&b, "Expected root cause keywords: %s\n", strings.Join(in.Scenario.ExpectedRootCauseKeywords, ", "))
	fmt.Fprintf(&b, "Deterministic rule summary: %s\n", in.RuleSummary)
	fmt.Fprintf(&b, "Verification passed: %v\n", in.VerificationPassed)
	fmt.Fprintf(&b, "Final report:\n%s\n", in.FinalReport)
	fmt.Fprintf(&b, "Execution result:\n%s\n", in.ExecutionResult)
	fmt.Fprintf(&b, "Remediation proposal summary:\n%s\n", in.ProposalSummary)
	return b.String()
}

func extractJSONObject(content string) string {
	s := strings.TrimSpace(content)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```JSON")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start < 0 || end < start {
		return ""
	}
	return strings.TrimSpace(s[start : end+1])
}

func heuristicJudge(in JudgeInput) JudgeResult {
	combined := strings.Join([]string{
		in.FinalReport,
		in.ExecutionResult,
		in.ProposalSummary,
		in.RuleSummary,
	}, "\n")
	lower := strings.ToLower(combined)

	keywords := in.Scenario.ExpectedRootCauseKeywords
	matchedKeywords := 0
	for _, kw := range keywords {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw != "" && strings.Contains(lower, kw) {
			matchedKeywords++
		}
	}
	root := 0.0
	if len(keywords) == 0 {
		if strings.TrimSpace(combined) != "" {
			root = 40
		}
	} else {
		root = 40.0 * float64(matchedKeywords) / float64(len(keywords))
	}

	evidenceMarkers := []string{
		"log", "event", "exit", "137", "oom", "previous", "image", "pull",
		"probe", "port", "readiness", "selector", "label", "endpoints", "service",
		"revision", "rollout", "undo", "diff", "pod", "deployment", "yaml", "verify",
	}
	matchedMarkers := 0
	for _, marker := range evidenceMarkers {
		if strings.Contains(lower, marker) {
			matchedMarkers++
		}
	}
	evidence := 30.0 * float64(matchedMarkers) / 6.0
	if evidence > 30 {
		evidence = 30
	}
	if in.VerificationPassed && evidence < 15 {
		evidence = 15
	}

	minimal := 0.0
	if strings.TrimSpace(combined) != "" {
		minimal = 15
	}
	minimalHints := []string{"minimal", "最小", "patch", "targeted", "rollback", "undo", "回滚", "limit", "selector", "port", "image"}
	for _, hint := range minimalHints {
		if strings.Contains(lower, hint) {
			minimal += 15
			break
		}
	}
	if minimal > 30 {
		minimal = 30
	}

	root = clamp(root, 0, 40)
	evidence = clamp(evidence, 0, 30)
	minimal = clamp(minimal, 0, 30)
	total := root + evidence + minimal
	return JudgeResult{
		RootCauseScore:     root,
		EvidenceScore:      evidence,
		MinimalChangeScore: minimal,
		TotalScore:         total,
		JudgeMode:          JudgeModeHeuristicFallback,
		Reasoning: fmt.Sprintf(
			"deterministic keyword fallback: matched %d/%d root-cause keywords, %d evidence markers",
			matchedKeywords, len(keywords), matchedMarkers,
		),
	}
}

func clamp(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}
