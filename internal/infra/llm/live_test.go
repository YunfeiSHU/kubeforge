package llm_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

// TestLiveProviderToolCall verifies real OpenAI-compatible (e.g. DeepSeek) streaming & tool calling.
// Opt-in via: KF_RUN_LIVE_LLM=1 go test -v ./internal/infra/llm -run TestLiveProviderToolCall
func TestLiveProviderToolCall(t *testing.T) {
	if os.Getenv("KF_RUN_LIVE_LLM") != "1" {
		t.Skip("set KF_RUN_LIVE_LLM=1 to run live LLM connectivity test")
	}

	// Load from repo root .env when running inside internal/infra/llm
	_ = os.Chdir("../../..")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LLM.APIKey == "" {
		t.Fatal("KF_LLM_API_KEY is empty")
	}

	provider := llm.NewProvider(cfg.LLM)
	t.Logf("Testing live provider: %s (base_url=%s)", provider.Name(), cfg.LLM.BaseURL)

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 1. Test streaming chat completion
	var tokens int
	resp, err := provider.ChatStream(ctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: "You are a Kubernetes expert. Reply concisely."},
			{Role: "user", Content: "Say 'KubeForge DeepSeek OK' and call manifest_validate on a minimal Deployment YAML."},
		},
		Tools: []tools.Spec{
			{
				Name:        "manifest_validate",
				Description: "Validate a Kubernetes YAML manifest",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"manifest_yaml": map[string]any{"type": "string"},
					},
					"required": []string{"manifest_yaml"},
				},
			},
		},
	}, func(delta string) {
		tokens++
	})
	if err != nil {
		t.Fatalf("live ChatStream failed: %v", err)
	}

	t.Logf("Response tokens=%d tool_calls=%d finish=%s content=%q",
		tokens, len(resp.ToolCalls), resp.FinishReason, strings.TrimSpace(resp.Content))
	if len(resp.ToolCalls) > 0 {
		t.Logf("First tool call: %s(%s)", resp.ToolCalls[0].Function.Name, resp.ToolCalls[0].Function.Arguments)
	}
	if resp.Content == "" && len(resp.ToolCalls) == 0 {
		t.Fatal("received empty response and no tool calls from live LLM")
	}
}

// TestLiveRAGEmbeddingAndRerank verifies real SiliconFlow / OpenAI-compatible Embedding + Rerank endpoints.
// Opt-in via: KF_RUN_LIVE_RAG=1 go test -v ./internal/infra/llm -run TestLiveRAGEmbeddingAndRerank
func TestLiveRAGEmbeddingAndRerank(t *testing.T) {
	if os.Getenv("KF_RUN_LIVE_RAG") != "1" {
		t.Skip("set KF_RUN_LIVE_RAG=1 to run live RAG Embedding + Rerank test")
	}

	_ = os.Chdir("../../..")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	embedder := llm.NewEmbedderFromRAG(cfg.RAG, cfg.LLM)
	if embedder == nil {
		t.Fatalf("RAG embedder not configured (base_url=%q model=%q)", cfg.RAG.BaseURL, cfg.RAG.EmbeddingModel)
	}
	reranker := llm.NewRerankerFromRAG(cfg.RAG, cfg.LLM)
	if reranker == nil {
		t.Fatalf("RAG reranker not configured (base_url=%q model=%q)", cfg.RAG.BaseURL, cfg.RAG.RerankModel)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Live Embedding call (Qwen/Qwen3-Embedding-4B)
	vec, err := embedder.Embed(ctx, "Kubernetes Operator Finalizer 与 Reconcile 幂等规范")
	if err != nil {
		t.Fatalf("live Embed failed: %v", err)
	}
	if len(vec) < 128 {
		t.Fatalf("unexpectedly small embedding dimension: %d", len(vec))
	}
	t.Logf("Live Embedding OK: model=%s dim=%d first3=[%.4f, %.4f, %.4f]",
		cfg.RAG.EmbeddingModel, len(vec), vec[0], vec[1], vec[2])

	// 2. Live Rerank call (Qwen/Qwen3-Reranker-4B)
	docs := []string{
		"企业 Redis 部署规范：默认使用 ClusterIP，禁止公网 NodePort。",
		"Kubernetes Operator 规范：Reconcile 必须幂等，删除资源需通过 DeletionTimestamp 与 Finalizer 清理。",
		"前端 React 组件样式规范：使用 Tailwind CSS 暗色主题。",
	}
	scores, err := reranker.Rerank(ctx, "Operator 删除资源时如何用 Finalizer 清理", docs, 3)
	if err != nil {
		t.Fatalf("live Rerank failed: %v", err)
	}
	t.Logf("Live Rerank OK: model=%s scores=%v", cfg.RAG.RerankModel, scores)
	if scores[1] <= scores[0] || scores[1] <= scores[2] {
		t.Fatalf("expected Operator Finalizer doc (index 1) to rank #1, got scores=%v", scores)
	}
}
