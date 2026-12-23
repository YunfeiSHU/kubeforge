package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

type EventType string

const (
	EventStatus     EventType = "status"
	EventToken      EventType = "token"
	EventToolStart  EventType = "tool_start"
	EventToolResult EventType = "tool_result"
	EventArtifact   EventType = "artifact"
	EventApproval   EventType = "approval"
	EventWorkspace  EventType = "workspace_changed"
	EventDone       EventType = "done"
	EventError      EventType = "error"
)

type StreamEvent struct {
	Type       EventType               `json:"type"`
	AgentRole  AgentRole               `json:"agent_role,omitempty"`
	Content    string                  `json:"content,omitempty"`
	ToolName   string                  `json:"tool_name,omitempty"`
	ToolRisk   domain.RiskLevel        `json:"tool_risk,omitempty"`
	ToolArgs   string                  `json:"tool_args,omitempty"`
	ToolResult string                  `json:"tool_result,omitempty"`
	Approval   *domain.ApprovalRequest `json:"approval,omitempty"`
	Iteration  int                     `json:"iteration,omitempty"`
	Usage      *llm.Usage              `json:"usage,omitempty"`
}

// Engine executes the Multi-Agent Orchestrator + ReAct self-healing loop with streaming callbacks.
type Engine struct {
	provider      llm.Provider
	registry      *tools.Registry
	auditRepo     domain.AuditRepository
	retriever     *rag.Retriever
	maxIterations int
	logger        *slog.Logger
}

func (e *Engine) SetRetriever(r *rag.Retriever) {
	e.retriever = r
}

func NewEngine(
	provider llm.Provider,
	registry *tools.Registry,
	auditRepo domain.AuditRepository,
	maxIterations int,
	logger *slog.Logger,
) *Engine {
	if maxIterations <= 0 {
		maxIterations = 10
	}
	return &Engine{
		provider:      provider,
		registry:      registry,
		auditRepo:     auditRepo,
		maxIterations: maxIterations,
		logger:        logger,
	}
}

type RunInput struct {
	Session    *domain.Session
	Cluster    *domain.Cluster
	History    []*domain.Message
	UserPrompt string
	OnEvent    func(ev StreamEvent)
	OnSaveMsg  func(msg *domain.Message) error
}

type RunOutput struct {
	AgentRole     AgentRole
	FinalContent  string
	ArtifactYAML  string
	Usage         llm.Usage
	ToolCallCount int
	HandoffCount  int
}

var yamlBlockRe = regexp.MustCompile("(?s)```(?:ya?ml)\\s*\\n(.*?)\\n```")

func (e *Engine) Run(ctx context.Context, in RunInput) (*RunOutput, error) {
	emit := func(ev StreamEvent) {
		if in.OnEvent != nil {
			in.OnEvent(ev)
		}
	}

	profile := RouteSpecialist(in.Session.Mode, in.UserPrompt)
	emit(StreamEvent{
		Type:      EventStatus,
		AgentRole: profile.Role,
		Content:   fmt.Sprintf("Planner routed task to [%s]", profile.Role),
	})

	clusterInfo := "None (offline authoring mode)"
	defaultNS := "default"
	if in.Cluster != nil {
		clusterInfo = fmt.Sprintf("name=%s env=%s default_namespace=%s read_only=%v",
			in.Cluster.Name, in.Cluster.Environment, in.Cluster.Namespace, in.Cluster.ReadOnly)
		if in.Cluster.Namespace != "" {
			defaultNS = in.Cluster.Namespace
		}
	}

	sysPrompt := buildSystemPrompt(profile, clusterInfo)
	ragContext := ""
	if e.retriever != nil {
		if hits, err := e.retriever.Search(ctx, in.UserPrompt, 2); err == nil && len(hits) > 0 {
			var kb strings.Builder
			kb.WriteString("\n\nRelevant Team K8s Engineering Standards (RAG):\n")
			for _, h := range hits {
				fmt.Fprintf(&kb, "- [%s] %s:\n%s\n", h.Category, h.Title, h.Snippet)
			}
			ragContext = kb.String()
			sysPrompt += ragContext
		}
	}

	llmMsgs := []llm.Message{
		{Role: "system", Content: sysPrompt},
	}
	llmMsgs = append(llmMsgs, buildBudgetedHistory(in.History, 28000)...)
	llmMsgs = append(llmMsgs, llm.Message{
		Role:    "user",
		Content: in.UserPrompt,
	})

	var latestArtifactYAML string
	var stepArtifactYAML string
	var totalUsage llm.Usage
	var toolCallCount, handoffCount int

	execCtx := &tools.ExecContext{
		SessionID:        in.Session.ID,
		Cluster:          in.Cluster,
		DefaultNamespace: defaultNS,
		OnArtifactYAML: func(yamlText string) {
			latestArtifactYAML = yamlText
			stepArtifactYAML = yamlText
			emit(StreamEvent{Type: EventArtifact, AgentRole: profile.Role, Content: yamlText})
		},
		OnApprovalCreated: func(a *domain.ApprovalRequest) {
			emit(StreamEvent{Type: EventApproval, AgentRole: profile.Role, Approval: a})
		},
	}

	buildSpecs := func(p RoleProfile) []tools.Spec {
		specs := filterToolSpecs(e.registry.Specs(), p.AllowedTools)
		// Allow dynamic handoff when session is in "auto" mode (or empty).
		if strings.TrimSpace(in.Session.Mode) == "" || strings.EqualFold(in.Session.Mode, "auto") {
			specs = append(specs, HandoffToolSpec())
		}
		return specs
	}
	toolSpecs := buildSpecs(profile)

	for iter := 1; iter <= e.maxIterations; iter++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		emit(StreamEvent{
			Type:      EventStatus,
			AgentRole: profile.Role,
			Content:   fmt.Sprintf("[%s] Step %d (%s)...", profile.Role, iter, e.provider.Name()),
			Iteration: iter,
		})

		resp, err := e.provider.ChatStream(ctx, llm.ChatRequest{
			Messages: llmMsgs,
			Tools:    toolSpecs,
		}, func(delta string) {
			emit(StreamEvent{Type: EventToken, AgentRole: profile.Role, Content: delta})
		})
		if err != nil {
			emit(StreamEvent{Type: EventError, AgentRole: profile.Role, Content: err.Error()})
			return nil, err
		}
		totalUsage.PromptTokens += resp.Usage.PromptTokens
		totalUsage.CompletionTokens += resp.Usage.CompletionTokens
		totalUsage.TotalTokens += resp.Usage.TotalTokens

		if len(resp.ToolCalls) > 0 {
			llmMsgs = append(llmMsgs, llm.Message{
				Role:      "assistant",
				Content:   resp.Content,
				ToolCalls: resp.ToolCalls,
			})

			for _, tc := range resp.ToolCalls {
				toolCallCount++
				stepArtifactYAML = ""

				// Built-in multi-agent specialist handoff meta-tool
				if tc.Function.Name == "handoff_specialist" {
					var hArgs struct {
						TargetRole     string `json:"target_role"`
						HandoffSummary string `json:"handoff_summary"`
					}
					resultText := ""
					if err := json.Unmarshal([]byte(tc.Function.Arguments), &hArgs); err != nil {
						resultText = fmt.Sprintf("Invalid handoff_specialist args: %v", err)
					} else if nextProfile, ok := ProfileForRole(AgentRole(hArgs.TargetRole)); !ok {
						resultText = fmt.Sprintf("Unknown target_role %q", hArgs.TargetRole)
					} else if handoffCount >= 3 {
						resultText = "Handoff limit reached for this turn; finalize response with current specialist."
					} else {
						prevRole := profile.Role
						profile = nextProfile
						toolSpecs = buildSpecs(profile)
						handoffCount++
						// Update system prompt to active specialist context
						llmMsgs[0] = llm.Message{
							Role:    "system",
							Content: buildSystemPrompt(profile, clusterInfo) + ragContext,
						}
						resultText = fmt.Sprintf("Handoff complete: %s -> %s. Summary: %s", prevRole, profile.Role, hArgs.HandoffSummary)
						emit(StreamEvent{
							Type:      EventStatus,
							AgentRole: profile.Role,
							Content:   fmt.Sprintf("Handoff: [%s] -> [%s]", prevRole, profile.Role),
							Iteration: iter,
						})
						if e.auditRepo != nil {
							clusterID := ""
							if in.Cluster != nil {
								clusterID = in.Cluster.ID
							}
							_ = e.auditRepo.Create(ctx, &domain.AuditLog{
								ID:        uuid.NewString(),
								SessionID: in.Session.ID,
								ClusterID: clusterID,
								Actor:     string(prevRole),
								Action:    "handoff_specialist",
								RiskLevel: domain.RiskL0ReadOnly,
								Detail:    truncate(resultText, 300),
								Status:    "ok",
								CreatedAt: time.Now(),
							})
						}
					}
					emit(StreamEvent{
						Type:       EventToolResult,
						AgentRole:  profile.Role,
						ToolName:   "handoff_specialist",
						ToolRisk:   domain.RiskL0ReadOnly,
						ToolResult: resultText,
						Iteration:  iter,
					})
					llmMsgs = append(llmMsgs, llm.Message{
						Role:       "tool",
						ToolCallID: tc.ID,
						Content:    resultText,
					})
					continue
				}

				tool, ok := e.registry.Get(tc.Function.Name)
				var resultText string
				var risk domain.RiskLevel = domain.RiskL0ReadOnly
				if !ok {
					resultText = fmt.Sprintf("Error: unknown tool %q", tc.Function.Name)
				} else {
					risk = tool.RiskLevel()
					emit(StreamEvent{
						Type:      EventToolStart,
						AgentRole: profile.Role,
						ToolName:  tc.Function.Name,
						ToolRisk:  risk,
						ToolArgs:  tc.Function.Arguments,
						Iteration: iter,
					})

					out, execErr := tool.Execute(ctx, execCtx, tc.Function.Arguments)
					if execErr != nil {
						resultText = fmt.Sprintf("Tool execution error: %v", execErr)
						e.logger.Warn("tool execution returned error", "role", profile.Role, "tool", tc.Function.Name, "error", execErr)
					} else {
						resultText = out
						if isWorkspaceMutatingTool(tc.Function.Name) {
							emit(StreamEvent{Type: EventWorkspace, AgentRole: profile.Role, Content: tc.Function.Name})
						}
					}

					if e.auditRepo != nil && risk != domain.RiskL2Mutate {
						clusterID := ""
						if in.Cluster != nil {
							clusterID = in.Cluster.ID
						}
						status := "ok"
						if execErr != nil {
							status = "error"
						}
						_ = e.auditRepo.Create(ctx, &domain.AuditLog{
							ID:        uuid.NewString(),
							SessionID: in.Session.ID,
							ClusterID: clusterID,
							Actor:     string(profile.Role),
							Action:    tc.Function.Name,
							RiskLevel: risk,
							Detail:    truncate(resultText, 300),
							Status:    status,
							CreatedAt: time.Now(),
						})
					}
				}

				emit(StreamEvent{
					Type:       EventToolResult,
					AgentRole:  profile.Role,
					ToolName:   tc.Function.Name,
					ToolRisk:   risk,
					ToolResult: truncate(resultText, 2400),
					Iteration:  iter,
				})

				if in.OnSaveMsg != nil {
					_ = in.OnSaveMsg(&domain.Message{
						ID:           uuid.NewString(),
						SessionID:    in.Session.ID,
						Role:         domain.RoleTool,
						ToolName:     fmt.Sprintf("[%s] %s", profile.Role, tc.Function.Name),
						ToolCallID:   tc.ID,
						ToolArgsJSON: tc.Function.Arguments,
						Content:      resultText,
						ArtifactYAML: stepArtifactYAML,
						CreatedAt:    time.Now(),
					})
				}

				// Bound tool output fed back to LLM context to prevent context overflow.
				llmMsgs = append(llmMsgs, llm.Message{
					Role:       "tool",
					ToolCallID: tc.ID,
					Content:    truncate(resultText, 12000),
				})
			}
			continue
		}

		// Final answer for this turn.
		if latestArtifactYAML == "" {
			if match := yamlBlockRe.FindStringSubmatch(resp.Content); len(match) > 1 {
				latestArtifactYAML = strings.TrimSpace(match[1])
				emit(StreamEvent{Type: EventArtifact, AgentRole: profile.Role, Content: latestArtifactYAML})
			}
		}

		usageCopy := totalUsage
		emit(StreamEvent{Type: EventDone, AgentRole: profile.Role, Usage: &usageCopy})
		return &RunOutput{
			AgentRole:     profile.Role,
			FinalContent:  resp.Content,
			ArtifactYAML:  latestArtifactYAML,
			Usage:         totalUsage,
			ToolCallCount: toolCallCount,
			HandoffCount:  handoffCount,
		}, nil
	}

	// Graceful wrap-up turn when maxIterations is reached after tool calls: ask the model to summarize
	// completed work without invoking further tools instead of discarding progress with a hard error.
	if toolCallCount > 0 {
		emit(StreamEvent{
			Type:      EventStatus,
			AgentRole: profile.Role,
			Content:   fmt.Sprintf("[%s] Reached step budget (%d); summarizing completed results...", profile.Role, e.maxIterations),
		})
		wrapMsgs := append(llmMsgs, llm.Message{
			Role:    "user",
			Content: "Tool step budget reached. Provide a concise final summary of everything already completed, verified results, and any remaining next steps without calling more tools.",
		})
		if finalResp, err := e.provider.ChatStream(ctx, llm.ChatRequest{
			Messages: wrapMsgs,
			Tools:    nil,
		}, func(delta string) {
			emit(StreamEvent{Type: EventToken, AgentRole: profile.Role, Content: delta})
		}); err == nil {
			totalUsage.PromptTokens += finalResp.Usage.PromptTokens
			totalUsage.CompletionTokens += finalResp.Usage.CompletionTokens
			totalUsage.TotalTokens += finalResp.Usage.TotalTokens
			if latestArtifactYAML == "" {
				if match := yamlBlockRe.FindStringSubmatch(finalResp.Content); len(match) > 1 {
					latestArtifactYAML = strings.TrimSpace(match[1])
					emit(StreamEvent{Type: EventArtifact, AgentRole: profile.Role, Content: latestArtifactYAML})
				}
			}
			usageCopy := totalUsage
			emit(StreamEvent{Type: EventDone, AgentRole: profile.Role, Usage: &usageCopy})
			return &RunOutput{
				AgentRole:     profile.Role,
				FinalContent:  finalResp.Content,
				ArtifactYAML:  latestArtifactYAML,
				Usage:         totalUsage,
				ToolCallCount: toolCallCount,
				HandoffCount:  handoffCount,
			}, nil
		}
	}

	return nil, fmt.Errorf("agent [%s] reached max iterations (%d) without final response", profile.Role, e.maxIterations)
}

// buildBudgetedHistory preserves recent conversation turns plus compact summaries of prior tool outputs
// while staying strictly within maxChars to avoid LLM context overflow.
func buildBudgetedHistory(history []*domain.Message, maxChars int) []llm.Message {
	if len(history) == 0 || maxChars <= 0 {
		return nil
	}
	var candidates []llm.Message
	var toolSummaryBuf strings.Builder

	flushToolSummary := func() {
		if toolSummaryBuf.Len() == 0 {
			return
		}
		candidates = append(candidates, llm.Message{
			Role:    "assistant",
			Content: "[Prior Tool Context]\n" + strings.TrimSpace(toolSummaryBuf.String()),
		})
		toolSummaryBuf.Reset()
	}

	for _, h := range history {
		switch h.Role {
		case domain.RoleTool:
			fmt.Fprintf(&toolSummaryBuf, "- %s: %s\n", h.ToolName, truncate(strings.ReplaceAll(h.Content, "\n", " "), 360))
		case domain.RoleUser, domain.RoleAssistant:
			flushToolSummary()
			candidates = append(candidates, llm.Message{
				Role:    string(h.Role),
				Content: truncate(h.Content, 4000),
			})
		}
	}
	flushToolSummary()

	// Keep most recent messages within maxChars budget
	var selected []llm.Message
	used := 0
	for i := len(candidates) - 1; i >= 0; i-- {
		n := len(candidates[i].Content)
		if used+n > maxChars && len(selected) > 0 {
			break
		}
		selected = append(selected, candidates[i])
		used += n
	}
	// Reverse back to chronological order
	for i, j := 0, len(selected)-1; i < j; i, j = i+1, j-1 {
		selected[i], selected[j] = selected[j], selected[i]
	}
	return selected
}

func isWorkspaceMutatingTool(name string) bool {
	return name == "operator_scaffold" || name == "workspace_write_file" || name == "workspace_save_manifest" || name == "helm_scaffold"
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "...(truncated)"
}
