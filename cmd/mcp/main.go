package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/k8sclient"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/llm"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/mcp"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/sandbox"
	"github.com/kubeforge/k8s-dev-agent/internal/tools"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/helm"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/manifest"
	"github.com/kubeforge/k8s-dev-agent/internal/tools/operator"
	"github.com/kubeforge/k8s-dev-agent/pkg/crypto"
)

func main() {
	configPath := flag.String("config", "", "path to config.yaml")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		os.Exit(1)
	}

	db, err := persistence.OpenDB(cfg.Database)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open db failed: %v\n", err)
		os.Exit(1)
	}
	store := persistence.NewStore(db)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	clusterRepo := persistence.ClusterRepo{Store: store}
	approvalRepo := persistence.ApprovalRepo{Store: store}
	auditRepo := persistence.AuditRepo{Store: store}
	knowledgeRepo := persistence.KnowledgeRepo{Store: store}
	policyRepo := persistence.PolicyRepo{Store: store}
	retriever := rag.NewRetriever(knowledgeRepo)
	if embedder := llm.NewEmbedderFromRAG(cfg.RAG, cfg.LLM); embedder != nil {
		retriever.SetEmbedder(embedder)
	}
	if reranker := llm.NewRerankerFromRAG(cfg.RAG, cfg.LLM); reranker != nil {
		retriever.SetReranker(reranker)
	}
	_ = retriever.SeedDefaults(ctx)
	_ = retriever.BackfillMissingEmbeddings(ctx)
	_ = manifest.SeedDefaultPolicies(ctx, policyRepo)

	cipher := crypto.NewCipher(cfg.Security.EncryptionKey)
	k8sMgr := k8sclient.NewManager(cipher, cfg.Security.AllowProdWrite)
	sandboxRunner := sandbox.NewRunner(cfg.Workspace.Dir, cfg.Sandbox)

	reg := tools.NewRegistry()
	tools.RegisterBuiltinsWithAllDeps(
		reg,
		k8sMgr,
		clusterRepo,
		approvalRepo,
		auditRepo,
		policyRepo,
		retriever,
		cfg.Workspace.Dir,
	)
	operator.RegisterTools(reg, cfg.Workspace.Dir, sandboxRunner)
	helm.RegisterTools(reg, cfg.Workspace.Dir, policyRepo)

	srv := mcp.NewServer(reg, "0.4.0")
	srv.ConfigureContext(clusterRepo, auditRepo, knowledgeRepo, cfg.Workspace.Dir)
	if err := srv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mcp stdio server error: %v\n", err)
		os.Exit(1)
	}
}
