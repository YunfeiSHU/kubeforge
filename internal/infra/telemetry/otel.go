package telemetry

import (
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
)

// InstrumentationScopeName is the OTel tracer scope used by the incident agent.
const InstrumentationScopeName = "kubeforge-incident-agent/telemetry"

// Root span / node span naming follows the V2 OTel GenAI design.
const (
	SpanNameRun         = "k8s_agent.run"
	SpanNameNodePrefix  = "k8s_agent.node."
	SpanNameChat        = "gen_ai.chat"
	SpanNameExecuteTool = "gen_ai.execute_tool"
)

// Standard GenAI and KubeForge semantic attribute keys.
const (
	AttrGenAISystem       = "gen_ai.system"
	AttrGenAIRequestModel = "gen_ai.request.model"
	AttrGenAIInputTokens  = "gen_ai.usage.input_tokens"
	AttrGenAIOutputTokens = "gen_ai.usage.output_tokens"
	AttrGenAICacheRead    = "gen_ai.usage.cache_read_input_tokens"
	AttrKVCacheHitRatio   = "k8s_agent.kv_cache_hit_ratio"
	AttrEstimatedCostUSD  = "k8s_agent.estimated_cost_usd"
	AttrGenAIToolName     = "gen_ai.tool.name"
	AttrToolRiskLevel     = "k8s_agent.tool.risk_level"
	AttrToolDedupBlocked  = "k8s_agent.tool.dedup_blocked"
	AttrRunID             = "k8s_agent.run_id"
	AttrRunStatus         = "k8s_agent.status"
)

// ModelPricing is the per-million-token USD price for one model family.
type ModelPricing struct {
	InputPerMillion       float64
	OutputPerMillion      float64
	CachedInputPerMillion float64
}

// defaultPricing is used for unknown models; it is intentionally conservative.
var defaultPricing = ModelPricing{
	InputPerMillion:       0.50,
	OutputPerMillion:      1.50,
	CachedInputPerMillion: 0.10,
}

// modelPricing keeps common OpenAI / DeepSeek / Qwen families plus the default fallback.
// Cached prompt tokens are billed at a discount compared with uncached input tokens.
var modelPricing = []struct {
	prefix  string
	pricing ModelPricing
}{
	{"gpt-4o-mini", ModelPricing{InputPerMillion: 0.15, OutputPerMillion: 0.60, CachedInputPerMillion: 0.075}},
	{"gpt-4o", ModelPricing{InputPerMillion: 2.50, OutputPerMillion: 10.00, CachedInputPerMillion: 1.25}},
	{"gpt-4.1", ModelPricing{InputPerMillion: 2.00, OutputPerMillion: 8.00, CachedInputPerMillion: 0.50}},
	{"deepseek-reasoner", ModelPricing{InputPerMillion: 0.55, OutputPerMillion: 2.19, CachedInputPerMillion: 0.14}},
	{"deepseek-chat", ModelPricing{InputPerMillion: 0.27, OutputPerMillion: 1.10, CachedInputPerMillion: 0.07}},
	{"deepseek", ModelPricing{InputPerMillion: 0.27, OutputPerMillion: 1.10, CachedInputPerMillion: 0.07}},
	{"qwen-max", ModelPricing{InputPerMillion: 1.20, OutputPerMillion: 6.00, CachedInputPerMillion: 0.24}},
	{"qwen-plus", ModelPricing{InputPerMillion: 0.40, OutputPerMillion: 1.20, CachedInputPerMillion: 0.08}},
	{"qwen-turbo", ModelPricing{InputPerMillion: 0.15, OutputPerMillion: 0.60, CachedInputPerMillion: 0.03}},
	{"qwen", ModelPricing{InputPerMillion: 0.40, OutputPerMillion: 1.20, CachedInputPerMillion: 0.08}},
}

// PricingForModel returns the pricing table entry matching model, falling back to defaults.
func PricingForModel(model string) ModelPricing {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(normalized, "/"); idx >= 0 && idx+1 < len(normalized) {
		normalized = normalized[idx+1:]
	}
	for _, entry := range modelPricing {
		if strings.HasPrefix(normalized, entry.prefix) {
			return entry.pricing
		}
	}
	return defaultPricing
}

// EstimateCostUSD estimates the USD cost of one LLM call.
// cachedTokens is a subset of inputTokens and is billed at the cached-input discount rate.
func EstimateCostUSD(model string, inputTokens, outputTokens, cachedTokens int) float64 {
	if inputTokens < 0 {
		inputTokens = 0
	}
	if outputTokens < 0 {
		outputTokens = 0
	}
	if cachedTokens < 0 {
		cachedTokens = 0
	}
	if cachedTokens > inputTokens {
		cachedTokens = inputTokens
	}
	uncached := inputTokens - cachedTokens
	pricing := PricingForModel(model)
	cost := (float64(uncached)*pricing.InputPerMillion +
		float64(cachedTokens)*pricing.CachedInputPerMillion +
		float64(outputTokens)*pricing.OutputPerMillion) / 1_000_000
	if cost < 0 {
		return 0
	}
	return cost
}

// ComputeKVCacheHitRatio returns cachedTokens / inputTokens clamped to [0, 1].
func ComputeKVCacheHitRatio(inputTokens, cachedTokens int) float64 {
	if inputTokens <= 0 || cachedTokens <= 0 {
		return 0
	}
	if cachedTokens > inputTokens {
		cachedTokens = inputTokens
	}
	ratio := float64(cachedTokens) / float64(inputTokens)
	if ratio > 1 {
		return 1
	}
	if ratio < 0 {
		return 0
	}
	return ratio
}

// InitTracerProvider initializes the OTel SDK tracer provider.
// When cfg.OTLPEndpoint is configured (and telemetry is enabled) spans are
// exported via OTLP HTTP; otherwise the provider is local-only and spans are
// persisted solely into the local trace_spans table by the Eino callback.
func InitTracerProvider(ctx context.Context, cfg config.TelemetryConfig) (*sdktrace.TracerProvider, func(context.Context) error, error) {
	serviceName := strings.TrimSpace(cfg.ServiceName)
	if serviceName == "" {
		serviceName = config.DefaultTelemetryServiceName
	}
	res := resource.NewSchemaless(
		attribute.String("service.name", serviceName),
		attribute.String("telemetry.sdk.name", "kubeforge-incident-agent"),
		attribute.String("telemetry.sdk.language", "go"),
	)

	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res)}
	endpoint := strings.TrimSpace(cfg.OTLPEndpoint)
	if cfg.Enabled && endpoint != "" {
		exporterOpts := []otlptracehttp.Option{
			otlptracehttp.WithTimeout(5 * time.Second),
		}
		if strings.Contains(endpoint, "://") {
			exporterOpts = append(exporterOpts, otlptracehttp.WithEndpointURL(endpoint))
		} else {
			exporterOpts = append(exporterOpts, otlptracehttp.WithEndpoint(endpoint))
		}
		if cfg.Insecure || strings.HasPrefix(strings.ToLower(endpoint), "http://") {
			exporterOpts = append(exporterOpts, otlptracehttp.WithInsecure())
		}
		exporter, err := otlptracehttp.New(ctx, exporterOpts...)
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(exporter))
	}

	tp := sdktrace.NewTracerProvider(opts...)
	shutdown := func(shutdownCtx context.Context) error {
		if shutdownCtx == nil {
			shutdownCtx = context.Background()
		}
		return tp.Shutdown(shutdownCtx)
	}
	return tp, shutdown, nil
}
