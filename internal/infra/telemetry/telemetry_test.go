package telemetry_test

import (
	"context"
	"math"
	"path/filepath"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/telemetry"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
)

type scriptedProvider struct {
	responses []*llm.ChatResponse
	idx       int
}

func (p *scriptedProvider) Name() string { return "scripted-provider" }

func (p *scriptedProvider) ChatStream(ctx context.Context, req llm.ChatRequest, onToken func(delta string)) (*llm.ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.idx >= len(p.responses) {
		return &llm.ChatResponse{
			Content:      "fallback final answer",
			FinishReason: "stop",
			Usage:        llm.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		}, nil
	}
	resp := p.responses[p.idx]
	p.idx++
	if onToken != nil && resp.Content != "" {
		onToken(resp.Content)
	}
	cp := *resp
	return &cp, nil
}

type fakePreflight struct{}

func (f *fakePreflight) Fetch(ctx context.Context, in agent.IncidentRunInput) (*agent.PreflightResult, error) {
	return &agent.PreflightResult{
		Summary:         "Pod checkout-1 is in CrashLoopBackOff",
		DeliveryMode:    agent.ChannelDirectApply,
		GitOpsManagedBy: "",
	}, nil
}

type fakeReadOnlyTools struct {
	specs []tools.Spec
}

func (f *fakeReadOnlyTools) ListTools() []tools.Spec { return f.specs }

func (f *fakeReadOnlyTools) Execute(ctx context.Context, in agent.IncidentRunInput, toolName, argsJSON string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return `{"pods":[{"name":"checkout-1","status":"CrashLoopBackOff"}]}`, nil
}

type fakePolicy struct{}

func (f *fakePolicy) Validate(ctx context.Context, req agent.RemediationCheckInput) (*manifest.ValidationReport, error) {
	return &manifest.ValidationReport{Valid: true}, nil
}

func (f *fakePolicy) DryRunDiff(ctx context.Context, req agent.RemediationCheckInput) (*agent.DryRunResult, error) {
	return &agent.DryRunResult{}, nil
}

type fakeRemediation struct{}

func (f *fakeRemediation) CheckResourceVersion(ctx context.Context, in agent.IncidentRunInput, targetKind, targetName string) (string, error) {
	return "1", nil
}
func (f *fakeRemediation) DirectApply(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	return "applied", nil
}
func (f *fakeRemediation) RolloutUndo(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	return "undone", nil
}
func (f *fakeRemediation) CreateGitOpsPR(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (string, error) {
	return "https://example.invalid/pr/1", nil
}
func (f *fakeRemediation) VerifyRollout(ctx context.Context, in agent.IncidentRunInput, proposal *agent.RemediationProposal) (*agent.VerifyReport, error) {
	return &agent.VerifyReport{Passed: true, Summary: "verified"}, nil
}

func attrValue(stub tracetest.SpanStub, key string) (attribute.Value, bool) {
	for _, kv := range stub.Attributes {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

func TestEinoOTelCallbackBuildsSpanTreeAndPersistsSpans(t *testing.T) {
	ctx := context.Background()
	db, err := persistence.OpenDB(config.DatabaseConfig{
		Driver: "sqlite",
		DSN:    filepath.Join(t.TempDir(), "telemetry-test.db"),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	store := persistence.NewStore(db)
	traceRepo := persistence.TraceSpanRepo{Store: store}
	checkpoints := persistence.NewSQLCheckPointStore(store)
	approvals := persistence.ApprovalRepo{Store: store}

	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tracer := tp.Tracer(telemetry.InstrumentationScopeName)

	provider := &scriptedProvider{responses: []*llm.ChatResponse{
		{
			FinishReason: "tool_calls",
			ToolCalls: []llm.ToolCall{{
				ID:   "call-1",
				Type: "function",
				Function: llm.FunctionCall{
					Name:      "k8s_list_resources",
					Arguments: `{"kind":"pods","namespace":"default"}`,
				},
			}},
			Usage: llm.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedTokens: 30},
		},
		{
			Content:      "Root cause: checkout container exited with code 137 due to a too-low memory limit.",
			FinishReason: "stop",
			Usage:        llm.Usage{PromptTokens: 50, CompletionTokens: 10, TotalTokens: 60, CachedTokens: 15},
		},
	}}

	runner, err := agent.NewIncidentRunner(agent.IncidentDeps{
		ChatModel: llm.NewEinoChatModelAdapter(provider),
		Preflight: &fakePreflight{},
		Tools: &fakeReadOnlyTools{specs: []tools.Spec{{
			Name:        "k8s_list_resources",
			Description: "[L0] List Kubernetes resources",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind":      map[string]any{"type": "string"},
					"namespace": map[string]any{"type": "string"},
				},
			},
		}}},
		Policy:      &fakePolicy{},
		Remediation: &fakeRemediation{},
		Approvals:   approvals,
		Config:      agent.DefaultCircuitBreakerConfig(),
		ModelName:   "gpt-4o-mini",
		Tracer:      tracer,
		TraceSpans:  traceRepo,
	}, checkpoints)
	if err != nil {
		t.Fatalf("NewIncidentRunner: %v", err)
	}

	const runID = "run-otel-1"
	out, err := runner.Start(ctx, agent.IncidentRunInput{
		RunID:      runID,
		SessionID:  "sess-otel",
		ClusterID:  "cluster-1",
		Namespace:  "default",
		TargetKind: "Pod",
		TargetName: "checkout-1",
		UserPrompt: "checkout-1 is CrashLoopBackOff, diagnose the root cause",
	})
	if err != nil {
		t.Fatalf("runner.Start: %v", err)
	}
	if out == nil || out.Status != "succeeded" {
		t.Fatalf("unexpected run output: %+v", out)
	}
	if out.TraceID == "" {
		t.Fatalf("expected non-empty root trace_id on run output")
	}
	if out.EstimatedCostUSD <= 0 {
		t.Fatalf("expected positive estimated_cost_usd, got %f", out.EstimatedCostUSD)
	}
	if out.InputTokens != 150 || out.CachedTokens != 45 {
		t.Fatalf("unexpected token totals: input=%d cached=%d", out.InputTokens, out.CachedTokens)
	}

	stubs := exporter.GetSpans()
	byName := make(map[string][]tracetest.SpanStub)
	for _, sp := range stubs {
		byName[sp.Name] = append(byName[sp.Name], sp)
	}
	runSpans := byName[telemetry.SpanNameRun]
	if len(runSpans) != 1 {
		t.Fatalf("expected exactly 1 root %s span, got %d (spans=%v)", telemetry.SpanNameRun, len(runSpans), spanNames(stubs))
	}
	runSpan := runSpans[0]
	rootSpanID := runSpan.SpanContext.SpanID()
	if got := runSpan.SpanContext.TraceID().String(); got != out.TraceID {
		t.Fatalf("run trace id mismatch: span=%s output=%s", got, out.TraceID)
	}
	if v, ok := attrValue(runSpan, telemetry.AttrGenAICacheRead); !ok || v.AsInt64() != 45 {
		t.Fatalf("root span cache_read_input_tokens = %v (ok=%v), want 45", v, ok)
	}
	if v, ok := attrValue(runSpan, telemetry.AttrGenAIInputTokens); !ok || v.AsInt64() != 150 {
		t.Fatalf("root span input_tokens = %v (ok=%v), want 150", v, ok)
	}
	if v, ok := attrValue(runSpan, telemetry.AttrKVCacheHitRatio); !ok || math.Abs(v.AsFloat64()-0.3) > 1e-9 {
		t.Fatalf("root span kv_cache_hit_ratio = %v (ok=%v), want 0.3", v, ok)
	}
	if v, ok := attrValue(runSpan, telemetry.AttrEstimatedCostUSD); !ok || v.AsFloat64() <= 0 {
		t.Fatalf("root span estimated_cost_usd = %v (ok=%v), want > 0", v, ok)
	}
	if v, ok := attrValue(runSpan, telemetry.AttrRunStatus); !ok || v.AsString() != "ok" {
		t.Fatalf("root span status = %v (ok=%v), want ok", v, ok)
	}

	nodeSpans := byName[telemetry.SpanNameNodePrefix+agent.NodeLLMPlanner]
	if len(nodeSpans) != 2 {
		t.Fatalf("missing llm_planner node span (spans=%v)", spanNames(stubs))
	}
	llmNodeIDs := map[string]bool{}
	for _, sp := range nodeSpans {
		if sp.Parent.SpanID() != rootSpanID {
			t.Fatalf("llm_planner node parent=%s, want root=%s", sp.Parent.SpanID(), rootSpanID)
		}
		llmNodeIDs[sp.SpanContext.SpanID().String()] = true
	}
	if len(byName[telemetry.SpanNameNodePrefix+agent.NodeReadOnlyTools]) == 0 {
		t.Fatalf("missing readonly_tools node span (spans=%v)", spanNames(stubs))
	}
	toolNode := byName[telemetry.SpanNameNodePrefix+agent.NodeReadOnlyTools][0]
	if toolNode.Parent.SpanID() != rootSpanID {
		t.Fatalf("readonly_tools node parent=%s, want root=%s", toolNode.Parent.SpanID(), rootSpanID)
	}

	chatSpans := byName[telemetry.SpanNameChat]
	if len(chatSpans) != 2 {
		t.Fatalf("expected 2 gen_ai.chat spans, got %d (spans=%v)", len(chatSpans), spanNames(stubs))
	}
	chatParents := map[string]int{}
	for _, sp := range chatSpans {
		parentID := sp.Parent.SpanID().String()
		if !llmNodeIDs[parentID] {
			t.Fatalf("gen_ai.chat parent=%s, want one of llm_planner nodes %v", parentID, llmNodeIDs)
		}
		chatParents[parentID]++
		if v, ok := attrValue(sp, telemetry.AttrGenAISystem); !ok || v.AsString() != "openai" {
			t.Fatalf("gen_ai.system = %v (ok=%v), want openai", v, ok)
		}
		if v, ok := attrValue(sp, telemetry.AttrGenAIRequestModel); !ok || v.AsString() != "gpt-4o-mini" {
			t.Fatalf("gen_ai.request.model = %v (ok=%v), want gpt-4o-mini", v, ok)
		}
		if v, ok := attrValue(sp, telemetry.AttrGenAICacheRead); !ok || v.AsInt64() <= 0 {
			t.Fatalf("gen_ai.usage.cache_read_input_tokens = %v (ok=%v), want > 0", v, ok)
		}
		if v, ok := attrValue(sp, telemetry.AttrKVCacheHitRatio); !ok || math.Abs(v.AsFloat64()-0.3) > 1e-9 {
			t.Fatalf("llm kv_cache_hit_ratio = %v (ok=%v), want 0.3", v, ok)
		}
		if v, ok := attrValue(sp, telemetry.AttrEstimatedCostUSD); !ok || v.AsFloat64() <= 0 {
			t.Fatalf("llm estimated_cost_usd = %v (ok=%v), want > 0", v, ok)
		}
	}
	for id := range llmNodeIDs {
		if chatParents[id] == 0 {
			t.Fatalf("llm_planner node %s has no gen_ai.chat child", id)
		}
	}

	toolSpans := byName[telemetry.SpanNameExecuteTool]
	if len(toolSpans) != 1 {
		t.Fatalf("expected 1 gen_ai.execute_tool span, got %d (spans=%v)", len(toolSpans), spanNames(stubs))
	}
	toolSpan := toolSpans[0]
	if toolSpan.Parent.SpanID() != toolNode.SpanContext.SpanID() {
		t.Fatalf("gen_ai.execute_tool parent=%s, want readonly_tools node=%s", toolSpan.Parent.SpanID(), toolNode.SpanContext.SpanID())
	}
	if v, ok := attrValue(toolSpan, telemetry.AttrGenAIToolName); !ok || v.AsString() != "k8s_list_resources" {
		t.Fatalf("gen_ai.tool.name = %v (ok=%v), want k8s_list_resources", v, ok)
	}
	if v, ok := attrValue(toolSpan, telemetry.AttrToolRiskLevel); !ok || v.AsString() != string(domain.RiskL0ReadOnly) {
		t.Fatalf("tool risk level = %v (ok=%v), want L0", v, ok)
	}
	if v, ok := attrValue(toolSpan, telemetry.AttrToolDedupBlocked); !ok || v.AsBool() {
		t.Fatalf("tool dedup_blocked = %v (ok=%v), want false", v, ok)
	}

	// Local trace_spans persistence assertions.
	persisted, err := traceRepo.ListByRun(ctx, runID)
	if err != nil {
		t.Fatalf("ListByRun: %v", err)
	}
	if len(persisted) == 0 {
		t.Fatalf("expected persisted spans in trace_spans")
	}
	bySpanID := make(map[string]*domain.TraceSpan, len(persisted))
	for _, sp := range persisted {
		bySpanID[sp.SpanID] = sp
	}
	rootPersisted, ok := bySpanID[rootSpanID.String()]
	if !ok {
		t.Fatalf("root span %s not persisted (persisted=%d)", rootSpanID, len(persisted))
	}
	if rootPersisted.Kind != "run" || rootPersisted.Name != telemetry.SpanNameRun {
		t.Fatalf("unexpected persisted root span: %+v", rootPersisted)
	}
	if rootPersisted.TraceID != out.TraceID {
		t.Fatalf("persisted root trace id=%s, want %s", rootPersisted.TraceID, out.TraceID)
	}
	if rootPersisted.CostUSD <= 0 || rootPersisted.CachedTokens != 45 || rootPersisted.InputTokens != 150 {
		t.Fatalf("persisted root metrics invalid: %+v", rootPersisted)
	}

	var (
		nodeCount    int
		llmCount     int
		toolCount    int
		llmParentOK  bool
		toolParentOK bool
	)
	nodeIDs := map[string]bool{}
	for _, sp := range persisted {
		if sp.Kind == "node" && sp.ParentSpanID == rootSpanID.String() {
			nodeCount++
			nodeIDs[sp.SpanID] = true
		}
	}
	for _, sp := range persisted {
		switch sp.Kind {
		case "llm":
			llmCount++
			if llmNodeIDs[sp.ParentSpanID] && sp.CostUSD > 0 && sp.CachedTokens > 0 {
				llmParentOK = true
			}
		case "tool":
			toolCount++
			if sp.ParentSpanID == toolNode.SpanContext.SpanID().String() && sp.Name == "k8s_list_resources" {
				toolParentOK = true
			}
		}
	}
	if nodeCount < 4 {
		t.Fatalf("expected at least 4 node spans persisted, got %d", nodeCount)
	}
	if llmCount != 2 || !llmParentOK {
		t.Fatalf("expected 2 persisted llm spans under llm_planner node, got count=%d parentOK=%v", llmCount, llmParentOK)
	}
	if toolCount != 1 || !toolParentOK {
		t.Fatalf("expected 1 persisted tool span under readonly_tools node, got count=%d parentOK=%v", toolCount, toolParentOK)
	}
	if !nodeIDs[toolNode.SpanContext.SpanID().String()] {
		t.Fatalf("llm/tool node spans were not persisted with root parent")
	}
	for id := range llmNodeIDs {
		if !nodeIDs[id] {
			t.Fatalf("llm_planner node span %s was not persisted with root parent", id)
		}
	}
}

func spanNames(stubs []tracetest.SpanStub) []string {
	out := make([]string, 0, len(stubs))
	for _, sp := range stubs {
		out = append(out, sp.Name)
	}
	return out
}

func TestEstimateCostAndKVCacheHelpers(t *testing.T) {
	if got := telemetry.ComputeKVCacheHitRatio(100, 30); math.Abs(got-0.3) > 1e-9 {
		t.Fatalf("ComputeKVCacheHitRatio(100,30)=%v, want 0.3", got)
	}
	if got := telemetry.ComputeKVCacheHitRatio(0, 30); got != 0 {
		t.Fatalf("ComputeKVCacheHitRatio(0,30)=%v, want 0", got)
	}
	if got := telemetry.ComputeKVCacheHitRatio(10, 20); got != 1 {
		t.Fatalf("ComputeKVCacheHitRatio(10,20)=%v, want 1", got)
	}
	if got := telemetry.EstimateCostUSD("gpt-4o-mini", 1000, 500, 400); got <= 0 {
		t.Fatalf("EstimateCostUSD returned non-positive cost: %v", got)
	}
}
