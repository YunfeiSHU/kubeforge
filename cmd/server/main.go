package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/kubeforge/k8s-dev-agent/internal/agent"
	"github.com/kubeforge/k8s-dev-agent/internal/application"
	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/evals"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/gitops"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/telemetry"
	httpiface "github.com/kubeforge/k8s-dev-agent/internal/interfaces/http"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/mcpclient"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func main() {
	configPath := flag.String("config", "", "path to config.yaml")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	// Phase 4A: initialize OTel GenAI tracing (local trace_spans + optional OTLP HTTP export).
	tracerProvider, shutdownTelemetry, err := telemetry.InitTracerProvider(context.Background(), cfg.Telemetry)
	if err != nil {
		logger.Warn("failed to initialize OTel tracer provider; disabling OTel export", "error", err)
		tracerProvider = nil
		shutdownTelemetry = nil
	}
	var tracer trace.Tracer
	if tracerProvider != nil {
		tracer = tracerProvider.Tracer(telemetry.InstrumentationScopeName)
	}

	db, err := persistence.OpenDB(cfg.Database)
	if err != nil {
		logger.Error("failed to initialize database", "driver", cfg.Database.Driver, "error", err)
		os.Exit(1)
	}
	store := persistence.NewStore(db)
	if err := store.QuarantineStale(context.Background(), time.Now().Add(-30*time.Minute)); err != nil {
		slog.Error("recover approvals", "error", err)
		os.Exit(1)
	}

	clusterRepo := persistence.ClusterRepo{Store: store}
	sessionRepo := persistence.SessionRepo{Store: store}
	messageRepo := persistence.MessageRepo{Store: store}
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	runRepo := persistence.RunRepo{Store: store}
	runEventRepo := persistence.RunEventRepo{Store: store}
	traceRepo := persistence.TraceSpanRepo{Store: store}
	checkpointStore := persistence.NewSQLCheckPointStore(store)

	// Phase 3/4D: Seed default enterprise K8s knowledge docs & compliance policies
	bootCtx := context.Background()
	retriever := rag.NewRetriever(knowledgeRepo)
	if embedder := llm.NewEmbedderFromRAG(cfg.RAG, cfg.LLM); embedder != nil {
		retriever.SetEmbedder(embedder)
	}
	if reranker := llm.NewRerankerFromRAG(cfg.RAG, cfg.LLM); reranker != nil {
		retriever.SetReranker(reranker)
	}
	_ = retriever.SeedDefaults(bootCtx)
	if backfilled := retriever.BackfillMissingEmbeddings(bootCtx); backfilled > 0 {
		logger.Info("backfilled RAG embeddings for existing knowledge docs", "count", backfilled, "model", cfg.RAG.EmbeddingModel)
	}
	_ = manifest.SeedDefaultPolicies(bootCtx, policyRepo)

	cipher := crypto.NewCipher(cfg.Security.EncryptionKey)
	k8sMgr := k8sclient.NewManager(cipher, cfg.Security.AllowProdWrite)
	llmProvider := llm.NewProvider(cfg.LLM)

	registry := tools.NewRegistry()
	tools.RegisterBuiltinsWithAllDeps(registry, k8sMgr, clusterRepo, approvalRepo, auditRepo, policyRepo, retriever, cfg.Workspace.Dir)
	// Phase 4A: register optional read-only MCP tools from mcp.yaml (missing file is skipped).
	mcpManager, err := mcpclient.NewManager(bootCtx, cfg.MCPClient.ConfigFile, registry, logger)
	if err != nil {
		logger.Warn("failed to initialize MCP client manager; continuing with builtin tools only", "error", err)
	} else if mcpManager != nil {
		defer func() {
			if closeErr := mcpManager.Close(); closeErr != nil {
				logger.Warn("failed to close MCP clients", "error", closeErr)
			}
		}()
		if mcpTools := mcpManager.Tools(); len(mcpTools) > 0 {
			logger.Info("registered read-only MCP tools", "count", len(mcpTools))
		}
	}

	engine := agent.NewEngine(llmProvider, registry, auditRepo, cfg.Agent.MaxIterations, logger)
	engine.SetRetriever(retriever)

	mcpServer := mcp.NewServer(registry, "0.4.0")
	mcpServer.ConfigureContext(clusterRepo, auditRepo, knowledgeRepo, cfg.Workspace.Dir)
	evalSuite := evals.NewSuite(retriever, registry)
	evalSuite.SetProvider(llmProvider)
	evalSuite.SetMaxIterations(cfg.Agent.MaxIterations)

	// Phase 2B: assemble the real Eino IncidentRunner runtime.
	runHub := application.NewRunEventHub(runEventRepo)
	gitopsDeliverer := gitops.NewDeliverer(cipher)
	incidentAdapter := application.NewIncidentRuntimeAdapter(
		k8sMgr,
		clusterRepo,
		policyRepo,
		approvalRepo,
		retriever,
		registry,
		gitopsDeliverer,
	)
	incidentRunner, err := agent.NewIncidentRunner(agent.IncidentDeps{
		ChatModel:   llm.NewEinoChatModelAdapter(llmProvider),
		Preflight:   incidentAdapter,
		Tools:       incidentAdapter,
		Policy:      incidentAdapter,
		Remediation: incidentAdapter,
		Approvals:   approvalRepo,
		Events:      runHub,
		Config:      agent.DefaultCircuitBreakerConfig(),
		ModelName:   cfg.LLM.Model,
		Tracer:      tracer,
		TraceSpans:  traceRepo,
	}, checkpointStore)
	if err != nil {
		logger.Error("failed to initialize incident runner", "error", err)
		os.Exit(1)
	}

	svc := application.NewService(
		clusterRepo,
		sessionRepo,
		messageRepo,
		approvalRepo,
		auditRepo,
		k8sMgr,
		engine,
		cipher,
	)
	svc.ConfigurePhase3(knowledgeRepo, policyRepo, retriever, mcpServer, evalSuite)
	svc.SetRunEventHub(runHub)
	svc.AttachIncidentRuntime(runRepo, runEventRepo, traceRepo, checkpointStore, incidentRunner)
	cleanerCtx, cleanerCancel := context.WithCancel(context.Background())
	defer cleanerCancel()
	svc.StartExpiryCleaner(cleanerCtx, time.Minute)
	svc.StartGitOpsMonitor(cleanerCtx, gitopsDeliverer)

	router := httpiface.NewRouterWithOptions(svc, httpiface.RouterOptions{
		ProviderName:       llmProvider.Name(),
		DBDriver:           cfg.Database.Driver,
		Env:                cfg.Server.Env,
		APIToken:           cfg.Security.APIToken,
		CORSAllowedOrigins: cfg.Server.CORSAllowedOrigins,
		RAGEmbeddingModel:  cfg.RAG.EmbeddingModel,
		RAGRerankModel:     cfg.RAG.RerankModel,
	})

	srv := &http.Server{
		Addr:              cfg.Server.Addr(),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("kubeforge-agent server listening",
			"addr", cfg.Server.Addr(),
			"db_driver", cfg.Database.Driver,
			"llm_provider", llmProvider.Name(),
			"rag_embedding_model", cfg.RAG.EmbeddingModel,
			"rag_rerank_model", cfg.RAG.RerankModel,
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	logger.Info("shutting down kubeforge-agent server...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
	}
	if shutdownTelemetry != nil {
		if err := shutdownTelemetry(ctx); err != nil {
			logger.Warn("otel tracer provider shutdown failed", "error", err)
		}
	}
}
