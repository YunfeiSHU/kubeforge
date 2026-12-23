package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

var _ model.ToolCallingChatModel = (*EinoChatModelAdapter)(nil)

// EinoChatModelAdapter bridges the existing llm.Provider abstraction to Eino's
// standard model.ToolCallingChatModel interface.
type EinoChatModelAdapter struct {
	provider Provider
	tools    []*schema.ToolInfo
}

// NewEinoChatModelAdapter wraps any llm.Provider as an Eino ToolCallingChatModel.
func NewEinoChatModelAdapter(provider Provider) *EinoChatModelAdapter {
	return &EinoChatModelAdapter{provider: provider}
}

// WithTools returns a new immutable adapter with the supplied tools bound.
func (a *EinoChatModelAdapter) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound := make([]*schema.ToolInfo, len(tools))
	copy(bound, tools)
	return &EinoChatModelAdapter{
		provider: a.provider,
		tools:    bound,
	}, nil
}

// Generate performs a non-streaming chat completion via the wrapped provider.
func (a *EinoChatModelAdapter) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	resp, err := a.callProvider(ctx, input, opts, nil)
	if err != nil {
		return nil, err
	}
	return schemaMessageFromResponse(resp), nil
}

// Stream streams text deltas through an Eino StreamReader and emits a final
// assistant message containing tool calls and response metadata.
func (a *EinoChatModelAdapter) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	sr, sw := schema.Pipe[*schema.Message](16)
	go func() {
		defer sw.Close()
		var emitted strings.Builder
		resp, err := a.callProvider(ctx, input, opts, func(delta string) {
			emitted.WriteString(delta)
			sw.Send(&schema.Message{Role: schema.Assistant, Content: delta}, nil)
		})
		if err != nil {
			sw.Send(nil, err)
			return
		}
		finalMsg := schemaMessageFromResponse(resp)
		if emitted.Len() > 0 {
			// Text deltas were already streamed; avoid duplicating content in the final metadata chunk.
			finalMsg.Content = ""
		}
		sw.Send(finalMsg, nil)
	}()
	return sr, nil
}

func (a *EinoChatModelAdapter) callProvider(
	ctx context.Context,
	input []*schema.Message,
	opts []model.Option,
	onToken func(delta string),
) (*ChatResponse, error) {
	if a == nil || a.provider == nil {
		return nil, fmt.Errorf("eino adapter: llm provider is required")
	}
	common := model.GetCommonOptions(nil, opts...)

	toolInfos := a.tools
	if len(common.Tools) > 0 {
		toolInfos = common.Tools
	}
	if common.ToolChoice != nil && *common.ToolChoice == schema.ToolChoiceForbidden {
		toolInfos = nil
	}
	if len(common.AllowedToolNames) > 0 && len(toolInfos) > 0 {
		allowed := make(map[string]bool, len(common.AllowedToolNames))
		for _, name := range common.AllowedToolNames {
			allowed[name] = true
		}
		filtered := make([]*schema.ToolInfo, 0, len(toolInfos))
		for _, ti := range toolInfos {
			if ti != nil && allowed[ti.Name] {
				filtered = append(filtered, ti)
			}
		}
		toolInfos = filtered
	}

	toolSpecs := make([]tools.Spec, 0, len(toolInfos))
	for _, ti := range toolInfos {
		if ti == nil {
			continue
		}
		spec, err := ToolSpecFromToolInfo(ti)
		if err != nil {
			return nil, err
		}
		toolSpecs = append(toolSpecs, spec)
	}

	req := ChatRequest{
		Messages: messagesToProvider(input),
		Tools:    toolSpecs,
	}
	if common.Temperature != nil {
		req.Temperature = float64(*common.Temperature)
	}
	return a.provider.ChatStream(ctx, req, onToken)
}

func messagesToProvider(input []*schema.Message) []Message {
	out := make([]Message, 0, len(input))
	for _, m := range input {
		if m == nil {
			continue
		}
		msg := Message{
			Role:       string(m.Role),
			Content:    m.Content,
			ToolCallID: m.ToolCallID,
		}
		if len(m.ToolCalls) > 0 {
			msg.ToolCalls = make([]ToolCall, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				msg.ToolCalls = append(msg.ToolCalls, toolCallToProvider(tc))
			}
		}
		out = append(out, msg)
	}
	return out
}

func toolCallToProvider(tc schema.ToolCall) ToolCall {
	typ := tc.Type
	if typ == "" {
		typ = "function"
	}
	return ToolCall{
		ID:   tc.ID,
		Type: typ,
		Function: FunctionCall{
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		},
	}
}

func schemaMessageFromResponse(resp *ChatResponse) *schema.Message {
	if resp == nil {
		return &schema.Message{Role: schema.Assistant}
	}
	msg := &schema.Message{
		Role:             schema.Assistant,
		Content:          resp.Content,
		ReasoningContent: resp.Reasoning,
	}
	if len(resp.ToolCalls) > 0 {
		msg.ToolCalls = make([]schema.ToolCall, 0, len(resp.ToolCalls))
		for _, tc := range resp.ToolCalls {
			typ := tc.Type
			if typ == "" {
				typ = "function"
			}
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
				ID:   tc.ID,
				Type: typ,
				Function: schema.FunctionCall{
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				},
			})
		}
	}
	msg.ResponseMeta = &schema.ResponseMeta{
		FinishReason: resp.FinishReason,
		Usage: &schema.TokenUsage{
			PromptTokens:     resp.Usage.PromptTokens,
			CompletionTokens: resp.Usage.CompletionTokens,
			TotalTokens:      resp.Usage.TotalTokens,
			PromptTokenDetails: schema.PromptTokenDetails{
				CachedTokens: resp.Usage.CachedTokens,
			},
		},
	}
	return msg
}

// ToolSpecFromToolInfo converts an Eino ToolInfo into the internal OpenAI-style tool spec.
func ToolSpecFromToolInfo(ti *schema.ToolInfo) (tools.Spec, error) {
	if ti == nil {
		return tools.Spec{}, fmt.Errorf("nil tool info")
	}
	params := map[string]any{}
	if ti.ParamsOneOf != nil {
		js, err := ti.ParamsOneOf.ToJSONSchema()
		if err != nil {
			return tools.Spec{}, fmt.Errorf("tool %q: convert params schema: %w", ti.Name, err)
		}
		if js != nil {
			raw, err := json.Marshal(js)
			if err != nil {
				return tools.Spec{}, fmt.Errorf("tool %q: marshal params schema: %w", ti.Name, err)
			}
			if err := json.Unmarshal(raw, &params); err != nil {
				return tools.Spec{}, fmt.Errorf("tool %q: unmarshal params schema: %w", ti.Name, err)
			}
		}
	}
	if len(params) == 0 {
		params = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return tools.Spec{
		Name:        ti.Name,
		Description: ti.Desc,
		Parameters:  params,
	}, nil
}

// ToolInfoFromToolSpec converts an internal tool spec into an Eino ToolInfo.
func ToolInfoFromToolSpec(spec tools.Spec) (*schema.ToolInfo, error) {
	payload := map[string]any{
		"name": spec.Name,
		"desc": spec.Description,
	}
	if len(spec.Parameters) > 0 {
		payload["has_params_one_of"] = true
		payload["json_schema"] = spec.Parameters
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("tool %q: marshal tool info: %w", spec.Name, err)
	}
	var ti schema.ToolInfo
	if err := json.Unmarshal(raw, &ti); err != nil {
		return nil, fmt.Errorf("tool %q: unmarshal tool info: %w", spec.Name, err)
	}
	return &ti, nil
}

// ToolInfosFromToolSpecs converts and sorts internal specs by name for stable KV-cache prefixes.
func ToolInfosFromToolSpecs(specs []tools.Spec) ([]*schema.ToolInfo, error) {
	sorted := make([]tools.Spec, len(specs))
	copy(sorted, specs)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	out := make([]*schema.ToolInfo, 0, len(sorted))
	for _, s := range sorted {
		ti, err := ToolInfoFromToolSpec(s)
		if err != nil {
			return nil, err
		}
		out = append(out, ti)
	}
	return out, nil
}
