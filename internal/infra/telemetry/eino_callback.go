package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	einomodel "github.com/cloudwego/eino/components/model"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

const (
	maxAttrStringLength = 2048
	previewStringLength = 512
)

type callbackContextKey int

const (
	runHandleContextKey callbackContextKey = iota
	spanStateContextKey
)

type attrsMap map[string]any

// RunSpanHandle tracks the root k8s_agent.run span and aggregated run metrics.
type RunSpanHandle struct {
	mu           sync.Mutex
	spanRepo     domain.TraceSpanRepository
	span         trace.Span
	runID        string
	start        time.Time
	traceID      string
	spanID       string
	inputTokens  int
	outputTokens int
	cachedTokens int
	costUSD      float64
	status       string
	ended        bool
}

// StartRunSpan starts the root k8s_agent.run span and attaches it to the context.
// It returns ctx unchanged and a nil handle when tracer is nil.
func StartRunSpan(ctx context.Context, tracer trace.Tracer, runID string, attrs ...attribute.KeyValue) (context.Context, *RunSpanHandle) {
	if tracer == nil {
		return ctx, nil
	}
	allAttrs := make([]attribute.KeyValue, 0, len(attrs)+1)
	allAttrs = append(allAttrs, attribute.String(AttrRunID, runID))
	allAttrs = append(allAttrs, attrs...)
	ctx, span := tracer.Start(ctx, SpanNameRun,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(allAttrs...),
	)
	sc := span.SpanContext()
	h := &RunSpanHandle{
		span:    span,
		runID:   runID,
		start:   time.Now().UTC(),
		traceID: sc.TraceID().String(),
		spanID:  sc.SpanID().String(),
		status:  "ok",
	}
	ctx = context.WithValue(ctx, runHandleContextKey, h)
	return ctx, h
}

// AttachRepository connects the root run span to the local trace repository so
// Finish dual-writes the root span even if no graph callback is observed.
func (h *RunSpanHandle) AttachRepository(repo domain.TraceSpanRepository) {
	if h == nil || repo == nil {
		return
	}
	h.mu.Lock()
	if h.spanRepo == nil {
		h.spanRepo = repo
	}
	h.mu.Unlock()
}

// TraceID returns the OTel trace ID of the root run span.
func (h *RunSpanHandle) TraceID() string {
	if h == nil {
		return ""
	}
	return h.traceID
}

// SpanID returns the OTel span ID of the root run span.
func (h *RunSpanHandle) SpanID() string {
	if h == nil {
		return ""
	}
	return h.spanID
}

// EstimatedCostUSD returns the aggregated estimated cost of LLM calls in this run.
func (h *RunSpanHandle) EstimatedCostUSD() float64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.costUSD
}

// TokenUsage returns aggregated input, output and cached token counts.
func (h *RunSpanHandle) TokenUsage() (int, int, int) {
	if h == nil {
		return 0, 0, 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.inputTokens, h.outputTokens, h.cachedTokens
}

func (h *RunSpanHandle) addUsage(inputTokens, outputTokens, cachedTokens int, costUSD float64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.inputTokens += inputTokens
	h.outputTokens += outputTokens
	h.cachedTokens += cachedTokens
	h.costUSD += costUSD
	h.mu.Unlock()
}

func (h *RunSpanHandle) setStatus(status string) {
	if h == nil || status == "" {
		return
	}
	h.mu.Lock()
	if !h.ended {
		h.status = status
	}
	h.mu.Unlock()
}

// Finish closes the root span and persists it to the local trace repository once.
func (h *RunSpanHandle) Finish(ctx context.Context, status string) {
	h.finish(ctx, status)
}

func (h *RunSpanHandle) finish(ctx context.Context, status string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.ended {
		h.mu.Unlock()
		return
	}
	h.ended = true
	if strings.TrimSpace(status) == "" {
		status = h.status
	}
	if strings.TrimSpace(status) == "" {
		status = "ok"
	}
	h.status = status
	input := h.inputTokens
	output := h.outputTokens
	cached := h.cachedTokens
	cost := h.costUSD
	span := h.span
	start := h.start
	spanRepo := h.spanRepo
	traceID := h.traceID
	spanID := h.spanID
	runID := h.runID
	h.mu.Unlock()

	if span != nil {
		ratio := ComputeKVCacheHitRatio(input, cached)
		span.SetAttributes(
			attribute.Int(AttrGenAIInputTokens, input),
			attribute.Int(AttrGenAIOutputTokens, output),
			attribute.Int(AttrGenAICacheRead, cached),
			attribute.Float64(AttrKVCacheHitRatio, ratio),
			attribute.Float64(AttrEstimatedCostUSD, cost),
			attribute.String(AttrRunStatus, status),
		)
		switch status {
		case "ok":
			span.SetStatus(codes.Ok, "")
		case "interrupted":
			span.SetStatus(codes.Unset, "interrupted")
		default:
			span.SetStatus(codes.Error, status)
		}
		span.End()
	}
	if spanRepo != nil && spanID != "" {
		attrs := attrsMap{
			AttrRunID:             runID,
			AttrRunStatus:         status,
			AttrGenAIInputTokens:  input,
			AttrGenAIOutputTokens: output,
			AttrGenAICacheRead:    cached,
			AttrKVCacheHitRatio:   ComputeKVCacheHitRatio(input, cached),
			AttrEstimatedCostUSD:  cost,
		}
		_ = spanRepo.Create(ctx, &domain.TraceSpan{
			SpanID:       spanID,
			TraceID:      traceID,
			RunID:        runID,
			Kind:         "run",
			Name:         SpanNameRun,
			Status:       status,
			LatencyMs:    durationMillis(start),
			InputTokens:  input,
			OutputTokens: output,
			CachedTokens: cached,
			CostUSD:      cost,
			AttrsJSON:    marshalAttrsJSON(attrs),
			StartedAt:    start,
		})
	}
}

type spanState struct {
	run          *RunSpanHandle
	span         trace.Span
	start        time.Time
	traceID      string
	spanID       string
	parentSpanID string
	kind         string
	name         string
	spanName     string
	attrs        attrsMap
	model        string
	inputTokens  int
	outputTokens int
	cachedTokens int
	costUSD      float64
	status       string
	ended        bool
	mu           sync.Mutex
}

type einoOTelCallback struct {
	tracer   trace.Tracer
	spanRepo domain.TraceSpanRepository
	runID    string
	mu       sync.Mutex
	latest   *RunSpanHandle
}

var (
	_ callbacks.Handler       = (*einoOTelCallback)(nil)
	_ callbacks.TimingChecker = (*einoOTelCallback)(nil)
)

// NewEinoOTelCallback creates a callback handler that builds the
// k8s_agent.run -> k8s_agent.node.<name> -> gen_ai.chat / gen_ai.execute_tool
// span tree and dual-writes spans to OTel + the local trace_spans repository.
func NewEinoOTelCallback(tracer trace.Tracer, spanRepo domain.TraceSpanRepository, runID string) callbacks.Handler {
	if tracer == nil {
		tracer = trace.NewNoopTracerProvider().Tracer(InstrumentationScopeName)
	}
	return &einoOTelCallback{
		tracer:   tracer,
		spanRepo: spanRepo,
		runID:    runID,
	}
}

// Needed implements callbacks.TimingChecker; all five lifecycle timings are handled.
func (c *einoOTelCallback) Needed(_ context.Context, _ *callbacks.RunInfo, _ callbacks.CallbackTiming) bool {
	return true
}

func (c *einoOTelCallback) setLatest(handle *RunSpanHandle) {
	if handle == nil {
		return
	}
	c.mu.Lock()
	c.latest = handle
	c.mu.Unlock()
	handle.AttachRepository(c.spanRepo)
}

func (c *einoOTelCallback) latestRunHandle() *RunSpanHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

// TraceID returns the latest root trace ID recorded by this handler (if any).
func (c *einoOTelCallback) TraceID() string {
	if h := c.latestRunHandle(); h != nil {
		return h.TraceID()
	}
	return ""
}

// EstimatedCostUSD returns the latest aggregated cost recorded by this handler (if any).
func (c *einoOTelCallback) EstimatedCostUSD() float64 {
	if h := c.latestRunHandle(); h != nil {
		return h.EstimatedCostUSD()
	}
	return 0
}

func isGraphInfo(info *callbacks.RunInfo) bool {
	if info == nil {
		return false
	}
	return info.Component == components.Component("Graph") ||
		info.Component == components.Component("Chain") ||
		info.Component == components.Component("Workflow")
}

func (c *einoOTelCallback) OnStart(ctx context.Context, info *callbacks.RunInfo, input callbacks.CallbackInput) context.Context {
	if info == nil {
		info = &callbacks.RunInfo{}
	}
	if isGraphInfo(info) {
		handle := runHandleFromContext(ctx)
		if handle == nil {
			ctx, handle = StartRunSpan(ctx, c.tracer, c.runID)
		}
		if handle != nil {
			handle.setStatus("ok")
			c.setLatest(handle)
		}
		return ctx
	}

	run := runHandleFromContext(ctx)
	parentSC := trace.SpanContextFromContext(ctx)
	parentSpanID := ""
	if parentSC.IsValid() {
		parentSpanID = parentSC.SpanID().String()
	}

	state := &spanState{
		run:          run,
		start:        time.Now().UTC(),
		parentSpanID: parentSpanID,
		attrs:        attrsMap{AttrRunID: c.runID},
		status:       "ok",
	}

	var otelOpts []trace.SpanStartOption
	otelOpts = append(otelOpts, trace.WithSpanKind(trace.SpanKindInternal))
	attrs := []attribute.KeyValue{attribute.String(AttrRunID, c.runID)}

	switch {
	case info.Component == components.ComponentOfChatModel:
		modelInput := einomodel.ConvCallbackInput(input)
		model := ""
		if modelInput != nil {
			if modelInput.Config != nil {
				model = strings.TrimSpace(modelInput.Config.Model)
			}
			if model == "" {
				if v, ok := modelInput.Extra[AttrGenAIRequestModel].(string); ok {
					model = strings.TrimSpace(v)
				}
			}
			if modelInput != nil && len(modelInput.Messages) > 0 {
				state.attrs["gen_ai.input.message_count"] = len(modelInput.Messages)
				state.attrs["gen_ai.input.messages_preview"] = previewMessages(modelInput.Messages)
			}
		}
		if model == "" {
			model = "unknown"
		}
		state.kind = "llm"
		state.name = model
		state.spanName = SpanNameChat
		state.model = model
		system := genAISystemForModel(model)
		state.attrs[AttrGenAISystem] = system
		state.attrs[AttrGenAIRequestModel] = model
		attrs = append(attrs,
			attribute.String(AttrGenAISystem, system),
			attribute.String(AttrGenAIRequestModel, model),
		)
	case info.Component == components.ComponentOfTool:
		toolInput := einotool.ConvCallbackInput(input)
		toolName := strings.TrimSpace(info.Name)
		argsJSON := ""
		dedupBlocked := false
		riskLevel := string(domain.RiskL0ReadOnly)
		if toolInput != nil {
			argsJSON = toolInput.ArgumentsInJSON
			if toolInput.Extra != nil {
				if v, ok := toolInput.Extra[AttrGenAIToolName].(string); ok && strings.TrimSpace(v) != "" {
					toolName = strings.TrimSpace(v)
				}
				if v, ok := toolInput.Extra[AttrToolRiskLevel].(string); ok && strings.TrimSpace(v) != "" {
					riskLevel = v
				}
				if v, ok := toolInput.Extra[AttrToolDedupBlocked].(bool); ok {
					dedupBlocked = v
				}
			}
		}
		if toolName == "" {
			toolName = "unknown"
		}
		state.kind = "tool"
		state.name = toolName
		state.spanName = SpanNameExecuteTool
		state.attrs[AttrGenAIToolName] = toolName
		state.attrs[AttrToolRiskLevel] = riskLevel
		state.attrs[AttrToolDedupBlocked] = dedupBlocked
		if strings.TrimSpace(argsJSON) != "" {
			state.attrs["k8s_agent.tool.arguments_preview"] = sanitizeArgsJSON(argsJSON)
		}
		attrs = append(attrs,
			attribute.String(AttrGenAIToolName, toolName),
			attribute.String(AttrToolRiskLevel, riskLevel),
			attribute.Bool(AttrToolDedupBlocked, dedupBlocked),
		)
	default:
		nodeName := strings.TrimSpace(info.Name)
		if nodeName == "" {
			nodeName = "unknown"
		}
		state.kind = "node"
		state.name = nodeName
		state.spanName = SpanNameNodePrefix + nodeName
		attrs = append(attrs, attribute.String("k8s_agent.node.name", nodeName))
	}

	ctx, span := c.tracer.Start(ctx, state.spanName, append(otelOpts, trace.WithAttributes(attrs...))...)
	sc := span.SpanContext()
	state.span = span
	state.traceID = sc.TraceID().String()
	state.spanID = sc.SpanID().String()
	ctx = context.WithValue(ctx, spanStateContextKey, state)
	return ctx
}

func (c *einoOTelCallback) OnEnd(ctx context.Context, info *callbacks.RunInfo, output callbacks.CallbackOutput) context.Context {
	if info == nil {
		info = &callbacks.RunInfo{}
	}
	if isGraphInfo(info) {
		handle := runHandleFromContext(ctx)
		if handle == nil {
			handle = c.latestRunHandle()
		}
		status := statusFromCallbackOutput(output)
		if handle != nil {
			handle.finish(ctx, status)
		}
		return ctx
	}

	state := spanStateFromContext(ctx)
	if state == nil {
		return ctx
	}
	switch state.kind {
	case "llm":
		c.finishLLMSpan(ctx, state, output)
	case "tool":
		c.finishToolSpan(ctx, state, output)
	default:
		status := statusFromCallbackOutput(output)
		finishSpan(ctx, c.spanRepo, state, status, nil)
	}
	return ctx
}

func (c *einoOTelCallback) OnError(ctx context.Context, info *callbacks.RunInfo, err error) context.Context {
	if info == nil {
		info = &callbacks.RunInfo{}
	}
	if isGraphInfo(info) {
		handle := runHandleFromContext(ctx)
		if handle == nil {
			handle = c.latestRunHandle()
		}
		status := "error"
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "interrupt") {
			status = "interrupted"
		}
		if handle != nil {
			handle.finish(ctx, status)
		}
		return ctx
	}
	state := spanStateFromContext(ctx)
	if state == nil {
		return ctx
	}
	if state.kind == "llm" && state.run != nil {
		// No usage is billed on a failed model call, but keep the run span usable.
		state.run.setStatus("error")
	}
	finishSpan(ctx, c.spanRepo, state, "error", err)
	return ctx
}

func (c *einoOTelCallback) OnStartWithStreamInput(ctx context.Context, info *callbacks.RunInfo, input *schema.StreamReader[callbacks.CallbackInput]) context.Context {
	out := c.OnStart(ctx, info, nil)
	if input == nil {
		return out
	}
	go func() {
		defer input.Close()
		for {
			if _, err := input.Recv(); err != nil {
				return
			}
		}
	}()
	return out
}

func (c *einoOTelCallback) OnEndWithStreamOutput(ctx context.Context, info *callbacks.RunInfo, output *schema.StreamReader[callbacks.CallbackOutput]) context.Context {
	if output == nil {
		return c.OnEnd(ctx, info, nil)
	}
	// Drain the private copy asynchronously so the producer is never blocked.
	go func() {
		defer output.Close()
		var last callbacks.CallbackOutput
		for {
			chunk, err := output.Recv()
			if err != nil {
				if errors.Is(err, io.EOF) {
					c.OnEnd(ctx, info, last)
					return
				}
				c.OnError(ctx, info, err)
				return
			}
			if chunk != nil {
				last = chunk
			}
		}
	}()
	return ctx
}

func (c *einoOTelCallback) finishLLMSpan(ctx context.Context, state *spanState, output callbacks.CallbackOutput) {
	modelOutput := einomodel.ConvCallbackOutput(output)
	model := state.model
	inputTokens, outputTokens, cachedTokens := state.inputTokens, state.outputTokens, state.cachedTokens
	if modelOutput != nil {
		if modelOutput.Config != nil && strings.TrimSpace(modelOutput.Config.Model) != "" {
			model = strings.TrimSpace(modelOutput.Config.Model)
		}
		if modelOutput.TokenUsage != nil {
			inputTokens = modelOutput.TokenUsage.PromptTokens
			outputTokens = modelOutput.TokenUsage.CompletionTokens
			cachedTokens = modelOutput.TokenUsage.PromptTokenDetails.CachedTokens
		} else if modelOutput.Message != nil && modelOutput.Message.ResponseMeta != nil && modelOutput.Message.ResponseMeta.Usage != nil {
			u := modelOutput.Message.ResponseMeta.Usage
			inputTokens = u.PromptTokens
			outputTokens = u.CompletionTokens
			cachedTokens = u.PromptTokenDetails.CachedTokens
		}
		if modelOutput.Message != nil && modelOutput.Message.Content != "" {
			state.attrs["gen_ai.response.content_preview"] = truncateString(modelOutput.Message.Content, previewStringLength)
		}
		if modelOutput.Message != nil && len(modelOutput.Message.ToolCalls) > 0 {
			toolNames := make([]string, 0, len(modelOutput.Message.ToolCalls))
			for _, tc := range modelOutput.Message.ToolCalls {
				if strings.TrimSpace(tc.Function.Name) != "" {
					toolNames = append(toolNames, tc.Function.Name)
				}
			}
			if len(toolNames) > 0 {
				state.attrs["gen_ai.response.tool_calls"] = toolNames
			}
		}
	} else if msg, ok := output.(*schema.Message); ok && msg != nil && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
		u := msg.ResponseMeta.Usage
		inputTokens = u.PromptTokens
		outputTokens = u.CompletionTokens
		cachedTokens = u.PromptTokenDetails.CachedTokens
	}
	if model == "" {
		model = "unknown"
	}
	state.model = model
	state.name = model
	state.inputTokens = inputTokens
	state.outputTokens = outputTokens
	state.cachedTokens = cachedTokens
	cost := EstimateCostUSD(model, inputTokens, outputTokens, cachedTokens)
	state.costUSD = cost
	ratio := ComputeKVCacheHitRatio(inputTokens, cachedTokens)
	state.attrs[AttrGenAISystem] = genAISystemForModel(model)
	state.attrs[AttrGenAIRequestModel] = model
	state.attrs[AttrGenAIInputTokens] = inputTokens
	state.attrs[AttrGenAIOutputTokens] = outputTokens
	state.attrs[AttrGenAICacheRead] = cachedTokens
	state.attrs[AttrKVCacheHitRatio] = ratio
	state.attrs[AttrEstimatedCostUSD] = cost
	if state.run != nil {
		state.run.addUsage(inputTokens, outputTokens, cachedTokens, cost)
	}
	finishSpan(ctx, c.spanRepo, state, "ok", nil)
}

func (c *einoOTelCallback) finishToolSpan(ctx context.Context, state *spanState, output callbacks.CallbackOutput) {
	toolOutput := einotool.ConvCallbackOutput(output)
	status := "ok"
	if toolOutput != nil {
		if toolOutput.Response != "" {
			state.attrs["k8s_agent.tool.result_preview"] = truncateString(toolOutput.Response, previewStringLength)
		}
		if toolOutput.Extra != nil {
			if v, ok := toolOutput.Extra[AttrToolDedupBlocked].(bool); ok {
				state.attrs[AttrToolDedupBlocked] = v
			}
			if v, ok := toolOutput.Extra["k8s_agent.tool.timed_out"].(bool); ok && v {
				status = "error"
			}
		}
	}
	finishSpan(ctx, c.spanRepo, state, status, nil)
}

func finishSpan(ctx context.Context, spanRepo domain.TraceSpanRepository, state *spanState, status string, err error) {
	if state == nil {
		return
	}
	state.mu.Lock()
	if state.ended {
		state.mu.Unlock()
		return
	}
	state.ended = true
	if strings.TrimSpace(status) == "" {
		status = "ok"
	}
	state.status = status
	span := state.span
	start := state.start
	traceID := state.traceID
	spanID := state.spanID
	parentID := state.parentSpanID
	kind := state.kind
	name := state.name
	inputTokens := state.inputTokens
	outputTokens := state.outputTokens
	cachedTokens := state.cachedTokens
	cost := state.costUSD
	attrsCopy := make(attrsMap, len(state.attrs))
	for k, v := range state.attrs {
		attrsCopy[k] = v
	}
	state.mu.Unlock()

	if span != nil {
		if kind == "llm" {
			span.SetAttributes(
				attribute.Int(AttrGenAIInputTokens, inputTokens),
				attribute.Int(AttrGenAIOutputTokens, outputTokens),
				attribute.Int(AttrGenAICacheRead, cachedTokens),
				attribute.Float64(AttrKVCacheHitRatio, ComputeKVCacheHitRatio(inputTokens, cachedTokens)),
				attribute.Float64(AttrEstimatedCostUSD, cost),
			)
		}
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, truncateString(err.Error(), previewStringLength))
		} else if status == "ok" {
			span.SetStatus(codes.Ok, "")
		} else {
			span.SetStatus(codes.Error, status)
		}
		span.End()
	}
	if spanRepo != nil && spanID != "" {
		_ = spanRepo.Create(ctx, &domain.TraceSpan{
			SpanID:       spanID,
			TraceID:      traceID,
			ParentSpanID: parentID,
			RunID:        state.runIDSafe(),
			Kind:         kind,
			Name:         name,
			Status:       status,
			LatencyMs:    durationMillis(start),
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
			CachedTokens: cachedTokens,
			CostUSD:      cost,
			AttrsJSON:    marshalAttrsJSON(attrsCopy),
			StartedAt:    start,
		})
	}
}

func (s *spanState) runIDSafe() string {
	if s.run != nil {
		return s.run.runID
	}
	return ""
}

func runHandleFromContext(ctx context.Context) *RunSpanHandle {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(runHandleContextKey).(*RunSpanHandle)
	return h
}

func spanStateFromContext(ctx context.Context) *spanState {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(spanStateContextKey).(*spanState)
	return s
}

func statusFromCallbackOutput(output callbacks.CallbackOutput) string {
	if output == nil {
		return "ok"
	}
	v := reflect.ValueOf(output)
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return "ok"
		}
		v = v.Elem()
	}
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return "ok"
	}
	if f := v.FieldByName("Status"); f.IsValid() && f.Kind() == reflect.String {
		switch strings.ToLower(strings.TrimSpace(f.String())) {
		case "waiting_approval", "waiting", "interrupted":
			return "interrupted"
		case "failed", "error", "verification_failed":
			return "error"
		}
	}
	if f := v.FieldByName("Error"); f.IsValid() && f.Kind() == reflect.String && strings.TrimSpace(f.String()) != "" {
		return "error"
	}
	return "ok"
}

func genAISystemForModel(model string) string {
	normalized := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(normalized, "deepseek"):
		return "deepseek"
	case strings.Contains(normalized, "qwen"):
		return "qwen"
	case strings.Contains(normalized, "claude"):
		return "anthropic"
	case strings.Contains(normalized, "gemini"):
		return "google"
	default:
		return "openai"
	}
}

func durationMillis(start time.Time) int64 {
	if start.IsZero() {
		return 0
	}
	ms := time.Since(start).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func truncateString(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "...(truncated)"
}

func previewMessages(messages []*schema.Message) []string {
	out := make([]string, 0, len(messages))
	for _, m := range messages {
		if m == nil {
			continue
		}
		content := sanitizeString(m.Content)
		out = append(out, string(m.Role)+": "+truncateString(content, previewStringLength))
		if len(out) >= 12 {
			break
		}
	}
	return out
}

var sensitiveKeyFragments = []string{
	"password", "passwd", "secret", "token", "authorization", "api_key", "apikey", "credential", "private_key",
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, frag := range sensitiveKeyFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

func sanitizeArgsJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var decoded any
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return truncateString(sanitizeString(trimmed), maxAttrStringLength)
	}
	decoded = redactValue(decoded)
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return truncateString(sanitizeString(trimmed), maxAttrStringLength)
	}
	return truncateString(string(encoded), maxAttrStringLength)
}

func redactValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveKey(k) {
				out[k] = "***"
				continue
			}
			out[k] = redactValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactValue(item)
		}
		return out
	case string:
		return truncateString(val, maxAttrStringLength)
	default:
		return v
	}
}

func sanitizeString(s string) string {
	lower := strings.ToLower(s)
	for _, frag := range sensitiveKeyFragments {
		idx := 0
		for {
			pos := strings.Index(lower[idx:], frag)
			if pos < 0 {
				break
			}
			abs := idx + pos
			// Mask a short window following the sensitive keyword (best-effort log redaction).
			end := abs + len(frag)
			windowEnd := end + 48
			if windowEnd > len(s) {
				windowEnd = len(s)
			}
			s = s[:end] + "=***" + s[windowEnd:]
			lower = strings.ToLower(s)
			idx = end + 4
			if idx >= len(lower) {
				break
			}
		}
	}
	return truncateString(s, maxAttrStringLength)
}

func marshalAttrsJSON(attrs attrsMap) string {
	if len(attrs) == 0 {
		return "{}"
	}
	cleaned := attrsMap{}
	for k, v := range attrs {
		if isSensitiveKey(k) {
			cleaned[k] = "***"
			continue
		}
		cleaned[k] = redactValue(v)
	}
	raw, err := json.Marshal(cleaned)
	if err != nil {
		return "{}"
	}
	return truncateString(string(raw), maxAttrStringLength*2)
}
