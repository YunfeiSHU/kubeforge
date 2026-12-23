package llm_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/schema"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

func TestEinoChatModelAdapterOpenAICachedTokensAndToolCalls(t *testing.T) {
	var (
		mu       sync.Mutex
		reqBody  map[string]any
		sseLines = []string{
			`data: {"choices":[{"delta":{"content":"hello "}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"k8s_get_resource","arguments":"{\"kind\":\"Pod\","}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"name\":\"app-0\"}"}}]}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":120,"completion_tokens":15,"total_tokens":135,"prompt_tokens_details":{"cached_tokens":80}}}`,
			`data: [DONE]`,
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		mu.Lock()
		reqBody = decoded
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, line := range sseLines {
			fmt.Fprintln(w, line)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	provider := llm.NewOpenAICompatClient(config.LLMConfig{
		BaseURL:        srv.URL,
		APIKey:         "test-key",
		Model:          "gpt-test",
		TimeoutSeconds: 5,
	})
	adapter := llm.NewEinoChatModelAdapter(provider)
	toolInfo, err := llm.ToolInfoFromToolSpec(tools.Spec{
		Name:        "k8s_get_resource",
		Description: "get a resource",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind": map[string]any{"type": "string"},
				"name": map[string]any{"type": "string"},
			},
			"required": []string{"kind", "name"},
		},
	})
	if err != nil {
		t.Fatalf("ToolInfoFromToolSpec: %v", err)
	}
	withTools, err := adapter.WithTools([]*schema.ToolInfo{toolInfo})
	if err != nil {
		t.Fatalf("WithTools: %v", err)
	}

	msg, err := withTools.Generate(context.Background(), []*schema.Message{
		{Role: schema.System, Content: "static system"},
		{Role: schema.User, Content: "diagnose crashloop"},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}

	if msg.Role != schema.Assistant || msg.Content != "hello " {
		t.Fatalf("unexpected message: %+v", msg)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool call, got %d", len(msg.ToolCalls))
	}
	tc := msg.ToolCalls[0]
	if tc.ID != "call_1" || tc.Type != "function" || tc.Function.Name != "k8s_get_resource" {
		t.Fatalf("unexpected tool call: %+v", tc)
	}
	if tc.Function.Arguments != `{"kind":"Pod","name":"app-0"}` {
		t.Fatalf("unexpected tool args: %q", tc.Function.Arguments)
	}
	if msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		t.Fatalf("missing response meta usage")
	}
	if msg.ResponseMeta.FinishReason != "tool_calls" {
		t.Fatalf("unexpected finish reason %q", msg.ResponseMeta.FinishReason)
	}
	usage := msg.ResponseMeta.Usage
	if usage.PromptTokens != 120 || usage.CompletionTokens != 15 || usage.TotalTokens != 135 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if usage.PromptTokenDetails.CachedTokens != 80 {
		t.Fatalf("expected OpenAI cached_tokens=80, got %d", usage.PromptTokenDetails.CachedTokens)
	}

	mu.Lock()
	body := reqBody
	mu.Unlock()
	if body == nil {
		t.Fatalf("server did not capture request body")
	}
	toolsPayload, ok := body["tools"].([]any)
	if !ok || len(toolsPayload) != 1 {
		t.Fatalf("expected 1 tool in provider request, got %#v", body["tools"])
	}
	firstTool := toolsPayload[0].(map[string]any)
	fn := firstTool["function"].(map[string]any)
	if fn["name"] != "k8s_get_resource" {
		t.Fatalf("unexpected serialized tool name: %#v", fn["name"])
	}
	params := fn["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("parameters schema was not transported: %#v", params)
	}
	messages := body["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(messages))
	}
}

func TestEinoChatModelAdapterDeepSeekPromptCacheHitTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"deepseek ok"}}]}`)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":200,"completion_tokens":20,"total_tokens":220,"prompt_cache_hit_tokens":150,"prompt_cache_miss_tokens":50}}`)
		fmt.Fprintln(w, `data: [DONE]`)
	}))
	defer srv.Close()

	provider := llm.NewOpenAICompatClient(config.LLMConfig{
		BaseURL:        srv.URL,
		APIKey:         "test-key",
		Model:          "deepseek-chat",
		TimeoutSeconds: 5,
	})
	adapter := llm.NewEinoChatModelAdapter(provider)
	msg, err := adapter.Generate(context.Background(), []*schema.Message{{Role: schema.User, Content: "ping"}})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if msg.Content != "deepseek ok" {
		t.Fatalf("unexpected content: %q", msg.Content)
	}
	if msg.ResponseMeta == nil || msg.ResponseMeta.Usage == nil {
		t.Fatalf("missing response meta usage")
	}
	if msg.ResponseMeta.Usage.PromptTokenDetails.CachedTokens != 150 {
		t.Fatalf("expected DeepSeek prompt_cache_hit_tokens=150, got %d", msg.ResponseMeta.Usage.PromptTokenDetails.CachedTokens)
	}
}

type fakeStreamingProvider struct {
	mu         sync.Mutex
	lastReq    llm.ChatRequest
	callCount  int
	resp       *llm.ChatResponse
	deltas     []string
	toolTokens int
}

func (f *fakeStreamingProvider) Name() string { return "fake-stream-provider" }

func (f *fakeStreamingProvider) ChatStream(ctx context.Context, req llm.ChatRequest, onToken func(delta string)) (*llm.ChatResponse, error) {
	f.mu.Lock()
	f.callCount++
	f.lastReq = req
	deltas := append([]string(nil), f.deltas...)
	resp := f.resp
	f.mu.Unlock()
	for _, d := range deltas {
		if onToken != nil {
			onToken(d)
		}
	}
	return resp, nil
}

func TestEinoChatModelAdapterStreamAndToolInfoConversion(t *testing.T) {
	provider := &fakeStreamingProvider{
		deltas: []string{"he", "llo"},
		resp: &llm.ChatResponse{
			Content:      "hello",
			FinishReason: "stop",
			ToolCalls: []llm.ToolCall{{
				ID:   "call_x",
				Type: "function",
				Function: llm.FunctionCall{
					Name:      "k8s_list_resources",
					Arguments: `{"kind":"pods"}`,
				},
			}},
			Usage: llm.Usage{PromptTokens: 11, CompletionTokens: 7, TotalTokens: 18, CachedTokens: 4},
		},
	}
	adapter := llm.NewEinoChatModelAdapter(provider)
	spec := tools.Spec{
		Name:        "k8s_list_resources",
		Description: "list resources",
		Parameters: map[string]any{
			"type":       "object",
			"properties": map[string]any{"kind": map[string]any{"type": "string"}},
		},
	}
	toolInfos, err := llm.ToolInfosFromToolSpecs([]tools.Spec{
		{Name: "z_tool", Description: "z"},
		spec,
	})
	if err != nil {
		t.Fatalf("ToolInfosFromToolSpecs: %v", err)
	}
	if len(toolInfos) != 2 || toolInfos[0].Name != "k8s_list_resources" || toolInfos[1].Name != "z_tool" {
		t.Fatalf("tool infos were not sorted by name: %+v", toolInfos)
	}
	withTools, err := adapter.WithTools(toolInfos)
	if err != nil {
		t.Fatalf("WithTools: %v", err)
	}

	stream, err := withTools.Stream(context.Background(), []*schema.Message{
		{Role: schema.User, Content: "check pods"},
		{Role: schema.Assistant, ToolCalls: []schema.ToolCall{{ID: "prev", Type: "function", Function: schema.FunctionCall{Name: "k8s_get_resource", Arguments: "{}"}}}},
		{Role: schema.Tool, ToolCallID: "prev", ToolName: "k8s_get_resource", Content: "result"},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer stream.Close()

	var (
		content strings.Builder
		final   *schema.Message
	)
	for {
		chunk, recvErr := stream.Recv()
		if recvErr == io.EOF {
			break
		}
		if recvErr != nil {
			t.Fatalf("Recv: %v", recvErr)
		}
		content.WriteString(chunk.Content)
		final = chunk
	}
	if content.String() != "hello" {
		t.Fatalf("unexpected streamed content: %q", content.String())
	}
	if final == nil || len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "call_x" {
		t.Fatalf("expected final chunk with tool calls, got %+v", final)
	}
	if final.ResponseMeta == nil || final.ResponseMeta.Usage == nil ||
		final.ResponseMeta.Usage.PromptTokenDetails.CachedTokens != 4 {
		t.Fatalf("expected usage cached tokens in final chunk: %+v", final.ResponseMeta)
	}

	provider.mu.Lock()
	req := provider.lastReq
	provider.mu.Unlock()
	if len(req.Tools) != 2 || req.Tools[0].Name != "k8s_list_resources" {
		t.Fatalf("bound tools were not sent in sorted order: %+v", req.Tools)
	}
	if req.Tools[0].Parameters["type"] != "object" {
		t.Fatalf("tool parameter schema lost during ToolInfo->Spec conversion: %+v", req.Tools[0].Parameters)
	}
	if len(req.Messages) != 3 {
		t.Fatalf("expected 3 provider messages, got %d", len(req.Messages))
	}
	if len(req.Messages[1].ToolCalls) != 1 || req.Messages[1].ToolCalls[0].Function.Name != "k8s_get_resource" {
		t.Fatalf("assistant tool calls were not converted to provider messages: %+v", req.Messages[1])
	}
	if req.Messages[2].Role != "tool" || req.Messages[2].ToolCallID != "prev" {
		t.Fatalf("tool message was not converted: %+v", req.Messages[2])
	}
}

func TestUsageUnmarshalSupportsBothCachedTokenFormats(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{
			name: "openai nested cached_tokens",
			raw:  `{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110,"prompt_tokens_details":{"cached_tokens":64}}`,
			want: 64,
		},
		{
			name: "deepseek prompt_cache_hit_tokens",
			raw:  `{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110,"prompt_cache_hit_tokens":48}`,
			want: 48,
		},
		{
			name: "direct cached_tokens",
			raw:  `{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110,"cached_tokens":32}`,
			want: 32,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var u llm.Usage
			if err := json.Unmarshal([]byte(tc.raw), &u); err != nil {
				t.Fatalf("unmarshal usage: %v", err)
			}
			if u.CachedTokens != tc.want {
				t.Fatalf("expected cached tokens %d, got %d", tc.want, u.CachedTokens)
			}
		})
	}
}
