package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
)

// Embedder computes dense vector embeddings for semantic RAG retrieval.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float64, error)
}

// Reranker re-scores retrieved candidate snippets using a Cross-Encoder model (e.g. Qwen3-Reranker-4B).
// Returns a map of candidate document index -> relevance score.
type Reranker interface {
	Rerank(ctx context.Context, query string, documents []string, topN int) (map[int]float64, error)
}

// OpenAIEmbedder calls any OpenAI-compatible /embeddings endpoint (OpenAI, SiliconFlow, etc.).
type OpenAIEmbedder struct {
	baseURL    string
	apiKey     string
	model      string
	httpClient *http.Client
}

// NewEmbedder returns an OpenAIEmbedder when both llm api_key and embedding_model are configured.
func NewEmbedder(cfg config.LLMConfig) Embedder {
	return NewEmbedderFromRAG(config.RAGConfig{}, cfg)
}

// NewEmbedderFromRAG resolves dedicated RAG credentials first, falling back to LLMConfig if unset.
func NewEmbedderFromRAG(ragCfg config.RAGConfig, llmCfg config.LLMConfig) Embedder {
	model := strings.TrimSpace(ragCfg.EmbeddingModel)
	if model == "" {
		model = strings.TrimSpace(llmCfg.EmbeddingModel)
	}
	apiKey := strings.TrimSpace(ragCfg.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(llmCfg.APIKey)
	}
	if model == "" || apiKey == "" {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(ragCfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(llmCfg.BaseURL), "/")
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	timeout := time.Duration(ragCfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &OpenAIEmbedder{
		baseURL:    baseURL,
		apiKey:     apiKey,
		model:      model,
		httpClient: &http.Client{Timeout: timeout},
	}
}

func (e *OpenAIEmbedder) Model() string { return e.model }

func (e *OpenAIEmbedder) Embed(ctx context.Context, text string) ([]float64, error) {
	payload, err := json.Marshal(map[string]any{
		"model": e.model,
		"input": text,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/embeddings", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.apiKey)

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("embedding api error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode embedding response: %w", err)
	}
	if len(parsed.Data) == 0 || len(parsed.Data[0].Embedding) == 0 {
		return nil, fmt.Errorf("empty embedding vector returned")
	}
	return parsed.Data[0].Embedding, nil
}

// OpenAIReranker calls any SiliconFlow/Jina-compatible /rerank endpoint.
type OpenAIReranker struct {
	baseURL    string
	apiKey     string
	model      string
	httpClient *http.Client
}

// NewRerankerFromRAG creates a Reranker when rag.rerank_model and API key are configured, else nil.
func NewRerankerFromRAG(ragCfg config.RAGConfig, llmCfg config.LLMConfig) Reranker {
	model := strings.TrimSpace(ragCfg.RerankModel)
	apiKey := strings.TrimSpace(ragCfg.APIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(llmCfg.APIKey)
	}
	if model == "" || apiKey == "" {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(ragCfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(llmCfg.BaseURL), "/")
	}
	if baseURL == "" {
		baseURL = "https://api.siliconflow.cn/v1"
	}
	timeout := time.Duration(ragCfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &OpenAIReranker{
		baseURL:    baseURL,
		apiKey:     apiKey,
		model:      model,
		httpClient: &http.Client{Timeout: timeout},
	}
}

func (r *OpenAIReranker) Model() string { return r.model }

func (r *OpenAIReranker) Rerank(ctx context.Context, query string, documents []string, topN int) (map[int]float64, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	if topN <= 0 || topN > len(documents) {
		topN = len(documents)
	}
	payload, err := json.Marshal(map[string]any{
		"model":            r.model,
		"query":            query,
		"documents":        documents,
		"top_n":            topN,
		"return_documents": false,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/rerank", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.apiKey)

	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("rerank api error (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode rerank response: %w", err)
	}

	scores := make(map[int]float64, len(parsed.Results))
	for _, item := range parsed.Results {
		scores[item.Index] = item.RelevanceScore
	}
	return scores, nil
}
