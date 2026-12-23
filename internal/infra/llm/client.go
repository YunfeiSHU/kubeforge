package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ChatRequest struct {
	Messages    []Message
	Tools       []tools.Spec
	Temperature float64
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type ChatResponse struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

// Provider abstracts LLM completions so any OpenAI-compatible provider or mock can be plugged in.
type Provider interface {
	Name() string
	ChatStream(ctx context.Context, req ChatRequest, onToken func(delta string)) (*ChatResponse, error)
}

func NewProvider(cfg config.LLMConfig) Provider {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return &DemoProvider{}
	}
	return NewOpenAICompatClient(cfg)
}

// OpenAICompatClient talks to any OpenAI-compatible /chat/completions endpoint with SSE streaming.
type OpenAICompatClient struct {
	baseURL     string
	apiKey      string
	model       string
	temperature float64
	httpClient  *http.Client
}

func NewOpenAICompatClient(cfg config.LLMConfig) *OpenAICompatClient {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	return &OpenAICompatClient{
		baseURL:     baseURL,
		apiKey:      cfg.APIKey,
		model:       cfg.Model,
		temperature: cfg.Temperature,
		httpClient:  &http.Client{Timeout: timeout},
	}
}

func (c *OpenAICompatClient) Name() string {
	return fmt.Sprintf("openai-compat(%s)", c.model)
}

type openAIRequest struct {
	Model       string       `json:"model"`
	Messages    []Message    `json:"messages"`
	Tools       []openAITool `json:"tools,omitempty"`
	Temperature float64      `json:"temperature"`
	Stream      bool         `json:"stream"`
}

type openAITool struct {
	Type     string     `json:"type"`
	Function tools.Spec `json:"function"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage,omitempty"`
}

func (c *OpenAICompatClient) ChatStream(ctx context.Context, req ChatRequest, onToken func(delta string)) (*ChatResponse, error) {
	oTools := make([]openAITool, 0, len(req.Tools))
	for _, spec := range req.Tools {
		oTools = append(oTools, openAITool{Type: "function", Function: spec})
	}
	temp := req.Temperature
	if temp == 0 {
		temp = c.temperature
	}

	payload := openAIRequest{
		Model:       c.model,
		Messages:    req.Messages,
		Tools:       oTools,
		Temperature: temp,
		Stream:      true,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	resp, err := c.doWithRetry(ctx, bodyBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	toolCallsMap := make(map[int]*ToolCall)
	maxIdx := -1
	finishReason := ""
	var usage Usage

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil && chunk.Usage.TotalTokens > 0 {
			usage = *chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.FinishReason != "" {
			finishReason = ch.FinishReason
		}
		if ch.Delta.ReasoningContent != "" {
			reasoningBuf.WriteString(ch.Delta.ReasoningContent)
		}
		if ch.Delta.Content != "" {
			contentBuf.WriteString(ch.Delta.Content)
			if onToken != nil {
				onToken(ch.Delta.Content)
			}
		}
		for _, tc := range ch.Delta.ToolCalls {
			if tc.Index > maxIdx {
				maxIdx = tc.Index
			}
			cur, ok := toolCallsMap[tc.Index]
			if !ok {
				cur = &ToolCall{Type: "function"}
				toolCallsMap[tc.Index] = cur
			}
			if tc.ID != "" {
				cur.ID = tc.ID
			}
			if tc.Type != "" {
				cur.Type = tc.Type
			}
			if tc.Function.Name != "" {
				cur.Function.Name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				cur.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read llm stream: %w", err)
	}

	var calls []ToolCall
	for i := 0; i <= maxIdx; i++ {
		if tc, ok := toolCallsMap[i]; ok {
			calls = append(calls, *tc)
		}
	}

	return &ChatResponse{
		Content:      contentBuf.String(),
		Reasoning:    reasoningBuf.String(),
		ToolCalls:    calls,
		FinishReason: finishReason,
		Usage:        usage,
	}, nil
}

// doWithRetry executes the LLM HTTP request with bounded exponential backoff for 429/5xx transient errors.
func (c *OpenAICompatClient) doWithRetry(ctx context.Context, bodyBytes []byte) (*http.Response, error) {
	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("llm request failed: %w", err)
			if attempt == maxAttempts || ctx.Err() != nil {
				return nil, lastErr
			}
			if err := sleepCtx(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
				return nil, err
			}
			continue
		}

		if resp.StatusCode < 400 {
			return resp, nil
		}

		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		lastErr = fmt.Errorf("llm api error (%d): %s", resp.StatusCode, strings.TrimSpace(string(errBody)))

		retryable := resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusServiceUnavailable ||
			resp.StatusCode == http.StatusGatewayTimeout
		if !retryable || attempt == maxAttempts {
			return nil, lastErr
		}

		delay := time.Duration(1<<(attempt-1)) * time.Second
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, convErr := strconv.Atoi(ra); convErr == nil && secs > 0 && secs <= 15 {
				delay = time.Duration(secs) * time.Second
			}
		}
		if err := sleepCtx(ctx, delay); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// DemoProvider runs a deterministic multi-step ReAct K8s dev loop when no API key is configured,
// allowing developers to test SSE streaming, static linting, Monaco Diff, and L2 approval immediately.
type DemoProvider struct{}

func (d *DemoProvider) Name() string { return "demo-offline-provider" }

func (d *DemoProvider) ChatStream(ctx context.Context, req ChatRequest, onToken func(delta string)) (*ChatResponse, error) {
	toolResultsCount := 0
	var lastUserPrompt string
	isOperatorMode := false
	for _, m := range req.Messages {
		if m.Role == "system" && strings.Contains(m.Content, "OperatorCoder") {
			isOperatorMode = true
		}
		if m.Role == "tool" {
			toolResultsCount++
		}
		if m.Role == "user" {
			lastUserPrompt = m.Content
		}
	}

	if isOperatorMode {
		return d.demoOperatorLoop(ctx, lastUserPrompt, toolResultsCount, onToken)
	}

	appName := inferAppName(lastUserPrompt)
	demoYAML := buildProductionDemoYAML(appName)

	switch toolResultsCount {
	case 0:
		// Step 1: Inspect cluster context (L0)
		return &ChatResponse{
			FinishReason: "tool_calls",
			ToolCalls: []ToolCall{
				{
					ID:   "demo_call_1",
					Type: "function",
					Function: FunctionCall{
						Name:      "k8s_cluster_overview",
						Arguments: `{"namespace":"default"}`,
					},
				},
			},
		}, nil
	case 1:
		// Step 2: Validate generated manifest (L0) and propose L2 Approval with Diff
		valArgs, _ := json.Marshal(map[string]string{"manifest_yaml": demoYAML})
		propArgs, _ := json.Marshal(map[string]string{
			"summary":       fmt.Sprintf("Deploy production-hardened %s (Deployment + Service + PDB)", appName),
			"namespace":     "default",
			"manifest_yaml": demoYAML,
		})
		return &ChatResponse{
			FinishReason: "tool_calls",
			ToolCalls: []ToolCall{
				{
					ID:   "demo_call_2",
					Type: "function",
					Function: FunctionCall{
						Name:      "manifest_validate",
						Arguments: string(valArgs),
					},
				},
				{
					ID:   "demo_call_3",
					Type: "function",
					Function: FunctionCall{
						Name:      "k8s_propose_apply",
						Arguments: string(propArgs),
					},
				},
			},
		}, nil
	default:
		// Step 3: Stream final explanation
		reply := fmt.Sprintf(
			"### 已完成 `%s` 生产级 Kubernetes 编排生成与安全校验（Demo 模式）\n\n"+
				"当前未配置 `KF_LLM_API_KEY`，系统运行在内置 **Demo/验证模式**（配置任意 OpenAI 兼容模型 Key 后自动切换真实推理）。\n\n"+
				"已自动完成以下研发闭环步骤：\n"+
				"1. **L0 集群上下文探测**：检查当前会话绑定的集群与命名空间。\n"+
				"2. **L0 静态合规校验**：内建非 Root `securityContext`、固定版本镜像标签、CPU/Memory `requests/limits`、`readinessProbe`/`livenessProbe` 与 `PodDisruptionBudget`。\n"+
				"3. **L2 变更审批单已生成**：请在右侧 **审批与 Diff 工作台** 检查完整 YAML 与差异后决定是否批准执行。\n\n"+
				"```yaml\n%s\n```",
			appName, demoYAML,
		)
		for _, chunk := range splitChunks(reply, 24) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(15 * time.Millisecond):
				if onToken != nil {
					onToken(chunk)
				}
			}
		}
		return &ChatResponse{Content: reply, FinishReason: "stop"}, nil
	}
}

func (d *DemoProvider) demoOperatorLoop(ctx context.Context, prompt string, toolResultsCount int, onToken func(delta string)) (*ChatResponse, error) {
	kind := "RedisCluster"
	proj := "redis-operator"
	group := "cache.kubeforge.io"
	if strings.Contains(strings.ToLower(prompt), "app") {
		kind = "AppRelease"
		proj = "apprelease-operator"
		group = "apps.kubeforge.io"
	}

	switch toolResultsCount {
	case 0:
		args, _ := json.Marshal(map[string]any{
			"project_name": proj,
			"group":        group,
			"version":      "v1alpha1",
			"kind":         kind,
		})
		return &ChatResponse{
			FinishReason: "tool_calls",
			ToolCalls: []ToolCall{
				{
					ID:       "demo_op_1",
					Type:     "function",
					Function: FunctionCall{Name: "operator_scaffold", Arguments: string(args)},
				},
			},
		}, nil
	case 1:
		astArgs, _ := json.Marshal(map[string]string{"project_dir": proj})
		testArgs, _ := json.Marshal(map[string]string{"project_dir": proj, "action": "all"})
		return &ChatResponse{
			FinishReason: "tool_calls",
			ToolCalls: []ToolCall{
				{
					ID:       "demo_op_2",
					Type:     "function",
					Function: FunctionCall{Name: "operator_ast_inspect", Arguments: string(astArgs)},
				},
				{
					ID:       "demo_op_3",
					Type:     "function",
					Function: FunctionCall{Name: "sandbox_run_go_check", Arguments: string(testArgs)},
				},
			},
		}, nil
	default:
		reply := fmt.Sprintf(
			"### 已完成 `%s` Operator 研发与沙箱测试闭环（OperatorCoder）\n\n"+
				"已在工作区 `workspace/%s/` 下生成完整 Kubebuilder 规范工程，并自动完成：\n"+
				"1. **CRD API & Markers**：`api/v1alpha1/` 含 `+kubebuilder:subresource:status`、`printcolumn` 与校验注解。\n"+
				"2. **幂等 Reconciler + Finalizer**：`internal/controller/` 含 Finalizer 清理、OwnerReference 级联与 `Status.Conditions` 更新。\n"+
				"3. **Admission Webhook**：`internal/webhook/v1alpha1/` 含 Defaulting 与 Validating 校验（拒绝 `:latest` 镜像与非法副本数）。\n"+
				"4. **AST 静态审计 + 沙箱 `go vet` / `go test`**：全部通过！请在右侧 **Workspace 代码工作台** 直接浏览与编辑源码。",
			kind, proj,
		)
		for _, chunk := range splitChunks(reply, 24) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Millisecond):
				if onToken != nil {
					onToken(chunk)
				}
			}
		}
		return &ChatResponse{Content: reply, FinishReason: "stop"}, nil
	}
}

func inferAppName(prompt string) string {
	lower := strings.ToLower(prompt)
	switch {
	case strings.Contains(lower, "redis"):
		return "redis-cache"
	case strings.Contains(lower, "postgres") || strings.Contains(lower, "pg"):
		return "postgres-db"
	case strings.Contains(lower, "api") || strings.Contains(lower, "go"):
		return "go-api-service"
	default:
		return "nginx-gateway"
	}
}

func buildProductionDemoYAML(appName string) string {
	image := "nginx:1.27.3-alpine"
	port := 8080
	if appName == "redis-cache" {
		image = "redis:7.4.1-alpine"
		port = 6379
	}
	return fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: default
  labels:
    app.kubernetes.io/name: %s
    app.kubernetes.io/managed-by: kubeforge-agent
spec:
  replicas: 2
  selector:
    matchLabels:
      app.kubernetes.io/name: %s
  template:
    metadata:
      labels:
        app.kubernetes.io/name: %s
    spec:
      securityContext:
        runAsNonRoot: true
        runAsUser: 10001
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: %s
          image: %s
          ports:
            - name: app
              containerPort: %d
          resources:
            requests:
              cpu: "100m"
              memory: "128Mi"
            limits:
              cpu: "500m"
              memory: "512Mi"
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop:
                - ALL
          readinessProbe:
            tcpSocket:
              port: %d
            initialDelaySeconds: 5
            periodSeconds: 10
          livenessProbe:
            tcpSocket:
              port: %d
            initialDelaySeconds: 15
            periodSeconds: 20
---
apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: default
  labels:
    app.kubernetes.io/name: %s
spec:
  type: ClusterIP
  selector:
    app.kubernetes.io/name: %s
  ports:
    - name: app
      port: %d
      targetPort: app
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: %s-pdb
  namespace: default
spec:
  minAvailable: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: %s`,
		appName, appName, appName, appName, appName, image, port, port, port,
		appName, appName, appName, port, appName, appName,
	)
}

func splitChunks(s string, size int) []string {
	runes := []rune(s)
	var out []string
	for i := 0; i < len(runes); i += size {
		end := i + size
		if end > len(runes) {
			end = len(runes)
		}
		out = append(out, string(runes[i:end]))
	}
	return out
}
