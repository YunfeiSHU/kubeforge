package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/pkg/safepath"
)

const ProtocolVersion = "2024-11-05"

type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *RPCError `json:"error,omitempty"`
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server exposes KubeForge's governed Tool Registry, Knowledge/Workspace Resources,
// and K8s Workflow Prompts over the standard MCP JSON-RPC 2.0 protocol.
type Server struct {
	registry      *tools.Registry
	version       string
	clusterRepo   domain.ClusterRepository
	auditRepo     domain.AuditRepository
	knowledgeRepo domain.KnowledgeRepository
	workspaceDir  string
}

func NewServer(registry *tools.Registry, version string) *Server {
	if version == "" {
		version = "0.4.0"
	}
	return &Server{
		registry: registry,
		version:  version,
	}
}

// ConfigureContext wires cluster lookup, audit logging, knowledge docs, and workspace root into MCP.
func (s *Server) ConfigureContext(
	clusterRepo domain.ClusterRepository,
	auditRepo domain.AuditRepository,
	knowledgeRepo domain.KnowledgeRepository,
	workspaceDir string,
) {
	s.clusterRepo = clusterRepo
	s.auditRepo = auditRepo
	s.knowledgeRepo = knowledgeRepo
	s.workspaceDir = workspaceDir
}

// Handle processes a single MCP JSON-RPC 2.0 request. Returns nil for notifications (no response required).
func (s *Server) Handle(ctx context.Context, req Request) *Response {
	if req.Method == "notifications/initialized" || req.Method == "notifications/cancelled" {
		return nil
	}

	switch req.Method {
	case "initialize":
		return &Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
					"prompts":   map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "kubeforge-agent",
					"version": s.version,
				},
			},
		}

	case "ping":
		return &Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}

	case "tools/list":
		specs := s.registry.Specs()
		mcpTools := make([]map[string]any, 0, len(specs))
		for _, sp := range specs {
			mcpTools = append(mcpTools, map[string]any{
				"name":        sp.Name,
				"description": sp.Description,
				"inputSchema": sp.Parameters,
			})
		}
		return &Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": mcpTools,
			},
		}

	case "tools/call":
		return s.handleToolCall(ctx, req)

	case "resources/list":
		return s.handleResourcesList(ctx, req)

	case "resources/read":
		return s.handleResourcesRead(ctx, req)

	case "prompts/list":
		return s.handlePromptsList(req)

	case "prompts/get":
		return s.handlePromptsGet(req)

	default:
		return errResp(req.ID, -32601, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func (s *Server) handleToolCall(ctx context.Context, req Request) *Response {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, -32602, fmt.Sprintf("invalid params: %v", err))
	}
	tool, ok := s.registry.Get(params.Name)
	if !ok {
		return errResp(req.ID, -32601, fmt.Sprintf("unknown tool: %s", params.Name))
	}

	cluster, clusterErr := s.resolveClusterForMCP(ctx, params.Arguments)
	if clusterErr != nil {
		return &Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": clusterErr.Error()},
				},
				"isError": true,
			},
		}
	}

	defaultNS := "default"
	clusterID := ""
	if cluster != nil {
		clusterID = cluster.ID
		if cluster.Namespace != "" {
			defaultNS = cluster.Namespace
		}
	}

	argsBytes, _ := json.Marshal(params.Arguments)
	out, err := tool.Execute(ctx, &tools.ExecContext{
		SessionID:        "mcp-external",
		Cluster:          cluster,
		DefaultNamespace: defaultNS,
	}, string(argsBytes))

	isErr := false
	status := "ok"
	if err != nil {
		isErr = true
		status = "error"
		out = err.Error()
	}

	// Write audit log for external MCP calls (L2 propose tool writes its own pending_approval audit on success).
	if s.auditRepo != nil && (tool.RiskLevel() != domain.RiskL2Mutate || err != nil) {
		detail := out
		if len(detail) > 300 {
			detail = detail[:300] + "...(truncated)"
		}
		_ = s.auditRepo.Create(ctx, &domain.AuditLog{
			ID:        uuid.NewString(),
			SessionID: "mcp-external",
			ClusterID: clusterID,
			Actor:     "mcp-client",
			Action:    params.Name,
			RiskLevel: tool.RiskLevel(),
			Detail:    detail,
			Status:    status,
			CreatedAt: time.Now(),
		})
	}

	return &Response{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": out},
			},
			"isError": isErr,
		},
	}
}

func (s *Server) resolveClusterForMCP(ctx context.Context, args map[string]any) (*domain.Cluster, error) {
	if s.clusterRepo == nil {
		return nil, nil
	}
	if rawID, ok := args["cluster_id"]; ok {
		if idStr := strings.TrimSpace(fmt.Sprint(rawID)); idStr != "" && idStr != "<nil>" {
			if c, err := s.clusterRepo.GetByID(ctx, idStr); err == nil {
				return c, nil
			}
			if all, err := s.clusterRepo.List(ctx); err == nil {
				for _, c := range all {
					if strings.EqualFold(c.Name, idStr) || strings.EqualFold(c.ContextName, idStr) {
						return c, nil
					}
				}
			}
			return nil, fmt.Errorf("cluster %q not found (call k8s_list_clusters to view registered clusters)", idStr)
		}
	}
	// Convenience default: when exactly 1 cluster is registered, bind it automatically for MCP clients.
	if all, err := s.clusterRepo.List(ctx); err == nil && len(all) == 1 {
		return all[0], nil
	}
	return nil, nil
}

func (s *Server) handleResourcesList(ctx context.Context, req Request) *Response {
	resources := make([]map[string]any, 0)

	if s.knowledgeRepo != nil {
		if docs, err := s.knowledgeRepo.List(ctx); err == nil {
			for _, d := range docs {
				resources = append(resources, map[string]any{
					"uri":         "kubeforge://knowledge/" + d.ID,
					"name":        fmt.Sprintf("[%s] %s", d.Category, d.Title),
					"description": fmt.Sprintf("Team K8s standard (tags: %s)", d.Tags),
					"mimeType":    "text/markdown",
				})
			}
		}
	}

	if strings.TrimSpace(s.workspaceDir) != "" {
		if rootAbs, err := filepath.Abs(s.workspaceDir); err == nil {
			count := 0
			_ = filepath.WalkDir(rootAbs, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil || count >= 100 {
					return nil
				}
				if d.IsDir() {
					if d.Name() == ".git" || d.Name() == "node_modules" {
						return filepath.SkipDir
					}
					return nil
				}
				rel, err := filepath.Rel(rootAbs, p)
				if err != nil {
					return nil
				}
				slashRel := filepath.ToSlash(rel)
				resources = append(resources, map[string]any{
					"uri":      "kubeforge://workspace/" + slashRel,
					"name":     "workspace/" + slashRel,
					"mimeType": mimeTypeForPath(slashRel),
				})
				count++
				return nil
			})
		}
	}

	return &Response{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"resources": resources,
		},
	}
}

func (s *Server) handleResourcesRead(ctx context.Context, req Request) *Response {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.URI) == "" {
		return errResp(req.ID, -32602, "invalid params: uri is required")
	}

	switch {
	case strings.HasPrefix(params.URI, "kubeforge://knowledge/"):
		if s.knowledgeRepo == nil {
			return errResp(req.ID, -32603, "knowledge repository not configured")
		}
		id := strings.TrimPrefix(params.URI, "kubeforge://knowledge/")
		docs, err := s.knowledgeRepo.List(ctx)
		if err != nil {
			return errResp(req.ID, -32603, err.Error())
		}
		for _, d := range docs {
			if d.ID == id {
				text := fmt.Sprintf("# %s\nCategory: %s\nTags: %s\n\n%s", d.Title, d.Category, d.Tags, d.Content)
				return &Response{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result: map[string]any{
						"contents": []map[string]any{
							{"uri": params.URI, "mimeType": "text/markdown", "text": text},
						},
					},
				}
			}
		}
		return errResp(req.ID, -32602, fmt.Sprintf("knowledge doc %q not found", id))

	case strings.HasPrefix(params.URI, "kubeforge://workspace/"):
		if strings.TrimSpace(s.workspaceDir) == "" {
			return errResp(req.ID, -32603, "workspace directory not configured")
		}
		rel := strings.TrimPrefix(params.URI, "kubeforge://workspace/")
		target, cleanRel, err := safepath.Resolve(s.workspaceDir, rel, false)
		if err != nil {
			return errResp(req.ID, -32602, err.Error())
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return errResp(req.ID, -32602, fmt.Sprintf("read workspace file: %v", err))
		}
		return &Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{
					{"uri": params.URI, "mimeType": mimeTypeForPath(cleanRel), "text": string(data)},
				},
			},
		}

	default:
		return errResp(req.ID, -32602, fmt.Sprintf("unsupported resource URI: %s", params.URI))
	}
}

func (s *Server) handlePromptsList(req Request) *Response {
	prompts := []map[string]any{
		{
			"name":        "production-manifest",
			"description": "Generate, validate, dry-run diff, and submit an L2 approval for a production-hardened K8s workload",
			"arguments": []map[string]any{
				{"name": "app_name", "description": "Application name", "required": true},
				{"name": "namespace", "description": "Target namespace", "required": false},
			},
		},
		{
			"name":        "operator-development",
			"description": "Scaffold a Kubebuilder Operator, run AST audit and sandbox go vet/go test self-healing loop",
			"arguments": []map[string]any{
				{"name": "kind", "description": "CRD Kind (PascalCase, e.g. RedisCluster)", "required": true},
				{"name": "group", "description": "CRD API group (e.g. cache.kubeforge.io)", "required": false},
			},
		},
		{
			"name":        "cluster-diagnostics",
			"description": "Read-only diagnostic runbook inspecting events, workloads, resource YAML, and previous pod logs",
			"arguments": []map[string]any{
				{"name": "namespace", "description": "Namespace to diagnose", "required": false},
				{"name": "symptom", "description": "Observed symptom (e.g. CrashLoopBackOff)", "required": false},
			},
		},
	}
	return &Response{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  map[string]any{"prompts": prompts},
	}
}

func (s *Server) handlePromptsGet(req Request) *Response {
	var params struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, -32602, fmt.Sprintf("invalid params: %v", err))
	}
	arg := func(k, fallback string) string {
		if v := strings.TrimSpace(params.Arguments[k]); v != "" {
			return v
		}
		return fallback
	}

	var desc, userText string
	switch params.Name {
	case "production-manifest":
		desc = "Production K8s Manifest workflow"
		userText = fmt.Sprintf(
			"1. Call k8s_list_clusters and k8s_cluster_overview for namespace %q.\n"+
				"2. Call knowledge_search for team security baselines.\n"+
				"3. Author production-hardened Deployment + ClusterIP Service + PDB for %q (non-root, pinned tag, probes, resources).\n"+
				"4. Validate with manifest_validate, preview with manifest_dry_run_diff, and submit L2 approval via k8s_propose_apply.",
			arg("namespace", "default"), arg("app_name", "web-api"),
		)
	case "operator-development":
		desc = "K8s Operator & CRD self-healing workflow"
		userText = fmt.Sprintf(
			"1. Call operator_scaffold for Kind=%q Group=%q.\n"+
				"2. Run operator_ast_inspect and sandbox_run_go_check (action=all).\n"+
				"3. Iteratively fix any compiler/test findings until passed=true, then validate CRD/RBAC YAML via manifest_validate.",
			arg("kind", "AppCluster"), arg("group", "apps.kubeforge.io"),
		)
	case "cluster-diagnostics":
		desc = "Read-only K8s diagnostics runbook"
		userText = fmt.Sprintf(
			"1. Call k8s_cluster_overview and k8s_list_resources(kind=events) in namespace %q.\n"+
				"2. Inspect failing workloads via k8s_get_resource and k8s_get_pod_logs(previous=true) focusing on: %s.\n"+
				"3. Summarize root cause and propose minimal validated YAML fix.",
			arg("namespace", "default"), arg("symptom", "unhealthy pods or CrashLoopBackOff"),
		)
	default:
		return errResp(req.ID, -32602, fmt.Sprintf("unknown prompt: %s", params.Name))
	}

	return &Response{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: map[string]any{
			"description": desc,
			"messages": []map[string]any{
				{
					"role":    "user",
					"content": map[string]any{"type": "text", "text": userText},
				},
			},
		},
	}
}

func mimeTypeForPath(p string) string {
	switch {
	case strings.HasSuffix(p, ".yaml"), strings.HasSuffix(p, ".yml"):
		return "text/yaml"
	case strings.HasSuffix(p, ".go"):
		return "text/x-go"
	case strings.HasSuffix(p, ".json"):
		return "application/json"
	case strings.HasSuffix(p, ".md"):
		return "text/markdown"
	default:
		return "text/plain"
	}
}

// ServeStdio runs the MCP server over line-delimited JSON-RPC on stdin/stdout (for IDE integration).
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(errResp(nil, -32700, "parse error"))
			continue
		}
		if resp := s.Handle(ctx, req); resp != nil {
			if err := enc.Encode(resp); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func errResp(id any, code int, msg string) *Response {
	return &Response{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: code, Message: msg},
	}
}
