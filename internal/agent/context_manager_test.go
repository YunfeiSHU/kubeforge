package agent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

func testToolSpecs() []tools.Spec {
	return []tools.Spec{
		{
			Name:        "k8s_get_pod_logs",
			Description: "Fetch pod logs",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pod_name": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "k8s_get_resource",
			Description: "Fetch resource YAML",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind": map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        "k8s_rollout_history",
			Description: "List rollout revisions and diff",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"deployment_name": map[string]any{"type": "string"},
				},
			},
		},
	}
}

func TestStaticPrefixHashConstantAcrossFiveRounds(t *testing.T) {
	infos, err := llm.ToolInfosFromToolSpecs(testToolSpecs())
	if err != nil {
		t.Fatalf("ToolInfosFromToolSpecs: %v", err)
	}
	mgr := NewContextManagerWithPrompt(ContextBudgetConfig{}, incidentStaticSystemPrompt)
	initialHash := mgr.SetStaticPrefix(incidentStaticSystemPrompt, infos)
	if initialHash == "" {
		t.Fatalf("expected non-empty static prefix hash")
	}

	// Tool order must not affect the deterministic prefix hash.
	reversed := make([]*schema.ToolInfo, len(infos))
	for i := range infos {
		reversed[i] = infos[len(infos)-1-i]
	}
	if got := ComputeStaticPrefixHash(incidentStaticSystemPrompt, reversed); got != initialHash {
		t.Fatalf("prefix hash not order-independent: got %s want %s", got, initialHash)
	}

	state := &IncidentState{Messages: []*schema.Message{{Role: schema.User, Content: "diagnose checkout"}}}
	for i := 0; i < 5; i++ {
		state.Messages = append(state.Messages,
			&schema.Message{
				Role:    schema.Assistant,
				Content: fmt.Sprintf("round %d reasoning", i+1),
				ToolCalls: []schema.ToolCall{{
					ID:   fmt.Sprintf("call_%d", i+1),
					Type: "function",
					Function: schema.FunctionCall{
						Name:      "k8s_get_pod_logs",
						Arguments: `{"pod_name":"checkout-0"}`,
					},
				}},
			},
			&schema.Message{
				Role:       schema.Tool,
				ToolCallID: fmt.Sprintf("call_%d", i+1),
				ToolName:   "k8s_get_pod_logs",
				Content:    "short log line",
			},
		)
		mgr.PrepareContext(state)
		got, err := mgr.VerifyStaticPrefix(incidentStaticSystemPrompt, infos, false)
		if err != nil {
			t.Fatalf("round %d prefix verification failed: %v", i+1, err)
		}
		if got != initialHash {
			t.Fatalf("round %d static prefix hash drifted: got %s want %s", i+1, got, initialHash)
		}
	}

	// Removing tools without L1 wrap-up allowance must be rejected as prefix drift.
	if _, err := mgr.VerifyStaticPrefix(incidentStaticSystemPrompt, nil, false); err == nil {
		t.Fatalf("expected error when tool schema is removed outside L1 wrap-up")
	}
	// L1 wrap-up explicitly allows removing all tool bindings.
	if _, err := mgr.VerifyStaticPrefix(incidentStaticSystemPrompt, nil, true); err != nil {
		t.Fatalf("expected L1 wrap-up tool removal to be allowed, got %v", err)
	}
}

func TestTier1SmartTrimLogAndOffloadBlob(t *testing.T) {
	mgr := NewContextManager(ContextBudgetConfig{MaxToolOutputBytes: 4096})
	state := &IncidentState{}

	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, fmt.Sprintf("HEAD-%03d startup line with some padding text", i))
	}
	for i := 40; i < 120; i++ {
		lines = append(lines, fmt.Sprintf("MIDDLE-%03d filler line with some padding text", i))
	}
	lines = append(lines, "ERROR dial tcp 10.96.0.10:5432: connection refused")
	for i := 121; i < 180; i++ {
		lines = append(lines, fmt.Sprintf("MIDDLE-%03d filler line with some padding text", i))
	}
	lines = append(lines, "panic: runtime error: out of memory (OOM)")
	for i := 181; i < 230; i++ {
		lines = append(lines, fmt.Sprintf("TAIL-%03d shutdown line with some padding text", i))
	}
	raw := strings.Join(lines, "\n")
	if len(raw) <= 4096 {
		t.Fatalf("test log must exceed 4KB, got %d bytes", len(raw))
	}

	sanitized, blobID := mgr.SanitizeToolResult(state, "k8s_get_pod_logs", raw)
	if blobID == "" || !strings.HasPrefix(blobID, "blob_") {
		t.Fatalf("expected blob id for oversized log, got %q", blobID)
	}
	if len(sanitized) >= len(raw) {
		t.Fatalf("expected Tier 1 to shrink log: sanitized=%d raw=%d", len(sanitized), len(raw))
	}
	if !strings.Contains(sanitized, "HEAD-000") || !strings.Contains(sanitized, "HEAD-029") {
		t.Fatalf("expected first 30 head lines retained")
	}
	if !strings.Contains(sanitized, "ERROR dial tcp 10.96.0.10:5432: connection refused") {
		t.Fatalf("expected critical ERROR line retained")
	}
	if !strings.Contains(sanitized, "panic: runtime error: out of memory (OOM)") {
		t.Fatalf("expected critical panic/OOM line retained")
	}
	if !strings.Contains(sanitized, "TAIL-229") {
		t.Fatalf("expected tail 60 lines retained")
	}
	if strings.Contains(sanitized, "MIDDLE-070") {
		t.Fatalf("expected middle non-critical filler line to be dropped")
	}
	if strings.Contains(sanitized, "HEAD-039") {
		t.Fatalf("expected lines after head window to be dropped unless critical")
	}
	meta, ok := state.OffloadedBlobs[blobID]
	if !ok || !strings.Contains(meta, "original_bytes") || !strings.Contains(meta, "sha256") {
		t.Fatalf("expected offloaded blob metadata indexed in state, got %q", meta)
	}

	// YAML tool results should strip managedFields / last-applied-configuration noise.
	rawYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\n  managedFields:\n  - manager: kubectl\n  annotations:\n    kubectl.kubernetes.io/last-applied-configuration: '{}'\ndata:\n  k: v\n"
	cleaned, _ := mgr.SanitizeToolResult(state, "k8s_get_resource", rawYAML)
	if strings.Contains(cleaned, "managedFields") || strings.Contains(cleaned, "last-applied-configuration") {
		t.Fatalf("expected noisy manifest fields stripped, got: %s", cleaned)
	}
}

func TestTier2ToolResultClearingKeepsRecentTwoRounds(t *testing.T) {
	mgr := NewContextManager(ContextBudgetConfig{})
	state := &IncidentState{Messages: []*schema.Message{{Role: schema.User, Content: "initial incident report"}}}

	toolContents := make([]string, 5)
	for i := 0; i < 5; i++ {
		raw := fmt.Sprintf("ROUND-%d ERROR dial tcp refused\n%s", i+1, strings.Repeat("verbose-log-line ", 60))
		toolContents[i] = raw
		state.Messages = append(state.Messages,
			&schema.Message{
				Role:    schema.Assistant,
				Content: fmt.Sprintf("reasoning round %d", i+1),
				ToolCalls: []schema.ToolCall{{
					ID:       fmt.Sprintf("call_%d", i+1),
					Type:     "function",
					Function: schema.FunctionCall{Name: "k8s_get_pod_logs", Arguments: "{}"},
				}},
			},
			&schema.Message{
				Role:       schema.Tool,
				ToolCallID: fmt.Sprintf("call_%d", i+1),
				ToolName:   "k8s_get_pod_logs",
				Content:    raw,
			},
		)
	}

	cleared := mgr.ClearOldToolResults(state)
	if cleared != 3 {
		t.Fatalf("expected 3 earlier large tool messages cleared, got %d", cleared)
	}

	var toolMsgs []*schema.Message
	for _, m := range state.Messages {
		if m.Role == schema.Tool {
			toolMsgs = append(toolMsgs, m)
		}
	}
	if len(toolMsgs) != 5 {
		t.Fatalf("expected 5 tool messages preserved in skeleton, got %d", len(toolMsgs))
	}
	for i := 0; i < 3; i++ {
		c := toolMsgs[i].Content
		if !strings.HasPrefix(c, "[Cleared tool output:") {
			t.Fatalf("round %d tool output should be cleared, got %q", i+1, c)
		}
		if !strings.Contains(c, "k8s_get_pod_logs") || !strings.Contains(c, "key_finding=") || !strings.Contains(c, "blob_id=blob_") {
			t.Fatalf("cleared placeholder missing metadata: %q", c)
		}
		if !strings.Contains(c, "ERROR dial tcp refused") {
			t.Fatalf("cleared placeholder should retain key finding: %q", c)
		}
	}
	for i := 3; i < 5; i++ {
		if toolMsgs[i].Content != toolContents[i] {
			t.Fatalf("recent round %d tool output must remain intact", i+1)
		}
	}
	// Assistant reasoning skeleton must be preserved.
	assistantCount := 0
	for _, m := range state.Messages {
		if m.Role == schema.Assistant {
			assistantCount++
		}
	}
	if assistantCount != 5 {
		t.Fatalf("expected all 5 assistant reasoning skeletons preserved, got %d", assistantCount)
	}
	if len(state.OffloadedBlobs) < 3 {
		t.Fatalf("expected cleared payloads indexed in OffloadedBlobs, got %d", len(state.OffloadedBlobs))
	}
}

func TestTier3EpochCompactionOverSixtyPercentBudget(t *testing.T) {
	mgr := NewContextManager(ContextBudgetConfig{
		MaxContextTokens:      100,
		CompactTriggerRatio:   0.60,
		CompactTokenThreshold: 60,
	})
	state := &IncidentState{Messages: []*schema.Message{{Role: schema.User, Content: "initial incident report"}}}

	fullAssistantContents := make([]string, 5)
	for i := 0; i < 5; i++ {
		full := fmt.Sprintf("ROUND-%d-ASSISTANT %s", i+1, strings.Repeat("detailed investigation reasoning ", 25))
		fullAssistantContents[i] = full
		state.Messages = append(state.Messages,
			&schema.Message{
				Role:    schema.Assistant,
				Content: full,
				ToolCalls: []schema.ToolCall{{
					ID:       fmt.Sprintf("call_%d", i+1),
					Type:     "function",
					Function: schema.FunctionCall{Name: "k8s_get_pod_logs", Arguments: "{}"},
				}},
			},
			&schema.Message{
				Role:       schema.Tool,
				ToolCallID: fmt.Sprintf("call_%d", i+1),
				ToolName:   "k8s_get_pod_logs",
				Content:    fmt.Sprintf("round %d ERROR OOMKilled ExitCode 137", i+1),
			},
		)
	}
	if mgr.EstimatedTokens(state) <= 60 {
		t.Fatalf("test state should exceed small token threshold, got %d", mgr.EstimatedTokens(state))
	}

	mgr.PrepareContext(state)
	if !strings.Contains(state.CompactedSummary, "[Compacted Evidence Summary]") ||
		!strings.Contains(state.CompactedSummary, "Epoch Evidence Summary") ||
		!strings.Contains(state.CompactedSummary, "Confirmed evidence") {
		t.Fatalf("expected structured epoch summary, got %q", state.CompactedSummary)
	}
	if !strings.Contains(state.CompactedSummary, "OOMKilled ExitCode 137") {
		t.Fatalf("expected compacted evidence key finding in summary, got %q", state.CompactedSummary)
	}
	if len(state.Messages) >= 11 {
		t.Fatalf("expected old rounds replaced and message count reduced, got %d", len(state.Messages))
	}
	// Initial preamble + summary message + 2 assistant rounds * 2 messages = 6 messages.
	if len(state.Messages) != 6 {
		t.Fatalf("expected prelude + summary + recent 2 rounds (6 messages), got %d", len(state.Messages))
	}
	if state.Messages[0].Role != schema.User || state.Messages[0].Content != "initial incident report" {
		t.Fatalf("expected initial user turn preserved, got %+v", state.Messages[0])
	}
	if !strings.Contains(state.Messages[1].Content, "[Compacted Evidence Summary]") {
		t.Fatalf("expected compacted summary message injected, got %q", state.Messages[1].Content)
	}
	// Latest 2 rounds preserved verbatim.
	if state.Messages[2].Content != fullAssistantContents[3] || state.Messages[4].Content != fullAssistantContents[4] {
		t.Fatalf("expected latest 2 rounds preserved verbatim")
	}
	for _, m := range state.Messages {
		if m.Role == schema.Assistant && (m.Content == fullAssistantContents[0] || m.Content == fullAssistantContents[1]) {
			t.Fatalf("old assistant round should have been folded into summary")
		}
	}
}
