package httpiface

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
)

type Handler struct {
	svc               *application.Service
	providerName      string
	dbDriver          string
	authRequired      bool
	ragEmbeddingModel string
	ragRerankModel    string
}

type RouterOptions struct {
	ProviderName       string
	DBDriver           string
	Env                string
	APIToken           string
	CORSAllowedOrigins []string
	RAGEmbeddingModel  string
	RAGRerankModel     string
}

func NewRouter(svc *application.Service, providerName, dbDriver, env string) *gin.Engine {
	return NewRouterWithOptions(svc, RouterOptions{
		ProviderName: providerName,
		DBDriver:     dbDriver,
		Env:          env,
	})
}

func NewRouterWithOptions(svc *application.Service, opts RouterOptions) *gin.Engine {
	if opts.Env == "production" {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(corsMiddleware(opts.CORSAllowedOrigins))

	token := strings.TrimSpace(opts.APIToken)
	h := &Handler{
		svc:               svc,
		providerName:      opts.ProviderName,
		dbDriver:          opts.DBDriver,
		authRequired:      token != "",
		ragEmbeddingModel: opts.RAGEmbeddingModel,
		ragRerankModel:    opts.RAGRerankModel,
	}

	r.GET("/api/v1/health", h.health)

	authMW := apiAuthMiddleware(token)
	api := r.Group("/api/v1", authMW)
	{
		// Clusters
		api.GET("/clusters", h.listClusters)
		api.GET("/clusters/local-contexts", h.listLocalContexts)
		api.POST("/clusters", h.createCluster)
		api.DELETE("/clusters/:id", h.deleteCluster)
		api.POST("/clusters/:id/test", h.testCluster)
		api.GET("/clusters/:id/overview", h.clusterOverview)

		// Sessions & Streaming Chat
		api.GET("/sessions", h.listSessions)
		api.POST("/sessions", h.createSession)
		api.GET("/sessions/:id", h.getSession)
		api.PATCH("/sessions/:id", h.updateSession)
		api.DELETE("/sessions/:id", h.deleteSession)
		api.POST("/sessions/:id/chat/stream", h.chatStream)

		// Direct Manifest Validation
		api.POST("/manifests/validate", h.validateManifest)

		// L2 Approvals
		api.GET("/approvals/pending", h.listPendingApprovals)
		api.POST("/approvals/:id/approve", h.approveRequest)
		api.POST("/approvals/:id/reject", h.rejectRequest)
		api.POST("/approvals/:id/rollback", h.rollbackApproval)

		// Phase 2B Incident Runs & Last-Event-ID SSE
		api.POST("/runs", h.startRun)
		api.GET("/runs", h.listRuns)
		api.GET("/runs/:id", h.getRun)
		api.GET("/runs/:id/stream", h.streamRunEvents)
		api.GET("/runs/:id/trace", h.getRunTrace)

		// Audit Logs
		api.GET("/audit-logs", h.listAuditLogs)

		// Phase 3: Knowledge Base (RAG)
		api.GET("/knowledge", h.listKnowledge)
		api.POST("/knowledge", h.createKnowledge)
		api.DELETE("/knowledge/:id", h.deleteKnowledge)
		api.POST("/knowledge/search", h.searchKnowledge)

		// Phase 3: Custom Compliance Policy Engine
		api.GET("/policies", h.listPolicies)
		api.POST("/policies", h.createPolicy)
		api.PATCH("/policies/:id/toggle", h.togglePolicy)
		api.DELETE("/policies/:id", h.deletePolicy)

		// Phase 3: Agent Eval Benchmark Suite
		api.POST("/evals/run", h.runEvals)
	}

	// Phase 3: Standard MCP JSON-RPC 2.0 HTTP Endpoint
	r.POST("/mcp", authMW, h.handleMCP)

	// Serve built SPA if web/dist exists
	distDir := "web/dist"
	if info, err := os.Stat(distDir); err == nil && info.IsDir() {
		r.Static("/assets", filepath.Join(distDir, "assets"))
		r.NoRoute(func(c *gin.Context) {
			c.File(filepath.Join(distDir, "index.html"))
		})
	}

	return r
}

func corsMiddleware(allowedOrigins []string) gin.HandlerFunc {
	allowAll := false
	allowedSet := make(map[string]bool, len(allowedOrigins))
	if len(allowedOrigins) == 0 {
		// Safe local-dev default when unset
		allowedOrigins = []string{
			"http://localhost:5173",
			"http://127.0.0.1:5173",
			"http://localhost:8080",
			"http://127.0.0.1:8080",
		}
	}
	for _, o := range allowedOrigins {
		o = strings.TrimSpace(o)
		if o == "*" {
			allowAll = true
		} else if o != "" {
			allowedSet[o] = true
		}
	}

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if allowAll {
			c.Header("Access-Control-Allow-Origin", "*")
		} else if origin != "" && allowedSet[origin] {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
		}
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization, X-API-Key, Accept")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func apiAuthMiddleware(expectedToken string) gin.HandlerFunc {
	expectedBytes := []byte(expectedToken)
	return func(c *gin.Context) {
		if len(expectedBytes) == 0 {
			c.Next()
			return
		}
		provided := strings.TrimSpace(c.GetHeader("X-API-Key"))
		if provided == "" {
			authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
			if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
				provided = strings.TrimSpace(authHeader[7:])
			}
		}
		if len(provided) != len(expectedBytes) || subtle.ConstantTimeCompare([]byte(provided), expectedBytes) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "unauthorized: valid Bearer token or X-API-Key is required",
			})
			return
		}
		c.Next()
	}
}

func (h *Handler) health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":              "ok",
		"service":             "kubeforge-agent",
		"llm_provider":        h.providerName,
		"db_driver":           h.dbDriver,
		"auth_required":       h.authRequired,
		"rag_embedding_model": h.ragEmbeddingModel,
		"rag_rerank_model":    h.ragRerankModel,
	})
}

func (h *Handler) listClusters(c *gin.Context) {
	items, err := h.svc.ListClusters(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"clusters": items})
}

func (h *Handler) listLocalContexts(c *gin.Context) {
	contexts, err := h.svc.ListLocalContexts()
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"contexts": []any{}, "warning": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"contexts": contexts})
}

func (h *Handler) createCluster(c *gin.Context) {
	var in application.CreateClusterInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	cluster, err := h.svc.CreateCluster(c.Request.Context(), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, cluster)
}

func (h *Handler) deleteCluster(c *gin.Context) {
	if err := h.svc.DeleteCluster(c.Request.Context(), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) testCluster(c *gin.Context) {
	status, err := h.svc.TestCluster(c.Request.Context(), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, status)
}

func (h *Handler) clusterOverview(c *gin.Context) {
	ov, err := h.svc.GetClusterOverview(c.Request.Context(), c.Param("id"), c.Query("namespace"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, ov)
}

func (h *Handler) listSessions(c *gin.Context) {
	items, err := h.svc.ListSessions(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"sessions": items})
}

func (h *Handler) createSession(c *gin.Context) {
	var in application.CreateSessionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	sess, err := h.svc.CreateSession(c.Request.Context(), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, sess)
}

func (h *Handler) getSession(c *gin.Context) {
	sess, msgs, approvals, err := h.svc.GetSessionDetail(c.Request.Context(), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"session":   sess,
		"messages":  msgs,
		"approvals": approvals,
	})
}

func (h *Handler) deleteSession(c *gin.Context) {
	if err := h.svc.DeleteSession(c.Request.Context(), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) updateSession(c *gin.Context) {
	var in application.UpdateSessionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	sess, err := h.svc.UpdateSession(c.Request.Context(), c.Param("id"), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, sess)
}

func (h *Handler) chatStream(c *gin.Context) {
	var req struct {
		Message string `json:"message" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "streaming unsupported"})
		return
	}

	sendEvent := func(ev agent.StreamEvent) {
		data, err := json.Marshal(ev)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", ev.Type, string(data))
		flusher.Flush()
	}

	if err := h.svc.RunChatTurn(c.Request.Context(), c.Param("id"), req.Message, sendEvent); err != nil {
		sendEvent(agent.StreamEvent{Type: agent.EventError, Content: err.Error()})
	}
}

func (h *Handler) validateManifest(c *gin.Context) {
	var req struct {
		ManifestYAML string `json:"manifest_yaml" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, h.svc.ValidateManifestWithPolicies(c.Request.Context(), req.ManifestYAML))
}

func (h *Handler) listPendingApprovals(c *gin.Context) {
	items, err := h.svc.ListPendingApprovals(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"approvals": items})
}

func (h *Handler) approveRequest(c *gin.Context) {
	var req struct {
		Comment string `json:"comment"`
		Force   bool   `json:"force"`
	}
	_ = c.ShouldBindJSON(&req)

	approval, err := h.svc.ApproveAndExecuteWithOptions(c.Request.Context(), c.Param("id"), req.Comment, req.Force)
	if err != nil {
		if approval != nil {
			c.JSON(http.StatusBadGateway, gin.H{"approval": approval, "error": err.Error()})
			return
		}
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, approval)
}

func (h *Handler) rejectRequest(c *gin.Context) {
	var req struct {
		Comment string `json:"comment"`
	}
	_ = c.ShouldBindJSON(&req)

	approval, err := h.svc.RejectApproval(c.Request.Context(), c.Param("id"), req.Comment)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, approval)
}

func (h *Handler) rollbackApproval(c *gin.Context) {
	var req struct {
		Comment string `json:"comment"`
	}
	_ = c.ShouldBindJSON(&req)
	approval, err := h.svc.RollbackApproval(c.Request.Context(), c.Param("id"), req.Comment)
	if err != nil {
		if approval != nil {
			c.JSON(http.StatusBadGateway, gin.H{"approval": approval, "error": err.Error()})
			return
		}
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, approval)
}

func (h *Handler) startRun(c *gin.Context) {
	var in application.StartRunInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	run, deduplicated, err := h.svc.StartIncidentRun(c.Request.Context(), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	status := http.StatusCreated
	if deduplicated {
		status = http.StatusOK
	}
	c.JSON(status, gin.H{
		"run_id":       run.ID,
		"deduplicated": deduplicated,
		"run":          run,
	})
}

func (h *Handler) listRuns(c *gin.Context) {
	items, err := h.svc.ListRuns(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"runs": items})
}

func (h *Handler) getRun(c *gin.Context) {
	run, err := h.svc.GetRun(c.Request.Context(), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, run)
}

func (h *Handler) streamRunEvents(c *gin.Context) {
	afterSeq := int64(0)
	raw := strings.TrimSpace(c.GetHeader("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(c.Query("after_seq"))
	}
	if raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed >= 0 {
			afterSeq = parsed
		}
	}
	events, err := h.svc.SubscribeRunEvents(c.Request.Context(), c.Param("id"), afterSeq)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "streaming unsupported"})
		return
	}
	for {
		select {
		case <-c.Request.Context().Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if ev == nil {
				continue
			}
			data := strings.TrimSpace(ev.PayloadJSON)
			if data == "" {
				data = "{}"
			}
			if _, err := fmt.Fprintf(c.Writer, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.EventType, data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (h *Handler) getRunTrace(c *gin.Context) {
	trace, err := h.svc.GetRunTrace(c.Request.Context(), c.Param("id"))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, trace)
}

func (h *Handler) listAuditLogs(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	logs, err := h.svc.ListAuditLogs(c.Request.Context(), limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"audit_logs": logs})
}

func (h *Handler) listKnowledge(c *gin.Context) {
	docs, err := h.svc.ListKnowledge(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"docs": docs})
}

func (h *Handler) createKnowledge(c *gin.Context) {
	var in application.CreateKnowledgeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	doc, err := h.svc.CreateKnowledge(c.Request.Context(), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, doc)
}

func (h *Handler) deleteKnowledge(c *gin.Context) {
	if err := h.svc.DeleteKnowledge(c.Request.Context(), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) searchKnowledge(c *gin.Context) {
	var req struct {
		Query string `json:"query" binding:"required"`
		TopK  int    `json:"top_k"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	hits, err := h.svc.SearchKnowledge(c.Request.Context(), req.Query, req.TopK)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"hits": hits})
}

func (h *Handler) listPolicies(c *gin.Context) {
	rules, err := h.svc.ListPolicies(c.Request.Context())
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"policies": rules})
}

func (h *Handler) createPolicy(c *gin.Context) {
	var in application.CreatePolicyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	rule, err := h.svc.CreatePolicy(c.Request.Context(), in)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, rule)
}

func (h *Handler) togglePolicy(c *gin.Context) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := h.svc.TogglePolicy(c.Request.Context(), c.Param("id"), req.Enabled); err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": c.Param("id"), "enabled": req.Enabled})
}

func (h *Handler) deletePolicy(c *gin.Context) {
	if err := h.svc.DeletePolicy(c.Request.Context(), c.Param("id")); err != nil {
		writeErr(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *Handler) runEvals(c *gin.Context) {
	mode := c.Query("mode")
	report, err := h.svc.RunEvalSuite(c.Request.Context(), mode)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, report)
}

func (h *Handler) handleMCP(c *gin.Context) {
	var req mcp.Request
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, mcp.Response{
			JSONRPC: "2.0",
			Error:   &mcp.RPCError{Code: -32700, Message: "invalid json-rpc request"},
		})
		return
	}
	resp := h.svc.HandleMCP(c.Request.Context(), req)
	if resp == nil {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, resp)
}

func writeErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
	case errors.Is(err, domain.ErrForbidden):
		c.JSON(http.StatusForbidden, gin.H{"error": err.Error()})
	case errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrApprovalExpired):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, domain.ErrInvalidInput), errors.Is(err, domain.ErrApprovalNotReady):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
	}
}
