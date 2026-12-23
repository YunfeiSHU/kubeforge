package rag_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kubeforge/k8s-dev-agent/internal/config"
	"github.com/kubeforge/k8s-dev-agent/internal/domain"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/persistence"
	"github.com/kubeforge/k8s-dev-agent/internal/infra/rag"
)

type stubEmbedder struct{}

func (stubEmbedder) Embed(_ context.Context, text string) ([]float64, error) {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "gateway") || strings.Contains(lower, "tls") {
		return []float64{1.0, 0.0, 0.0}, nil
	}
	if strings.Contains(lower, "operator") || strings.Contains(lower, "finalizer") {
		return []float64{0.0, 1.0, 0.0}, nil
	}
	return []float64{0.0, 0.0, 1.0}, nil
}

type stubReranker struct{}

func (stubReranker) Rerank(_ context.Context, _ string, docs []string, _ int) (map[int]float64, error) {
	scores := make(map[int]float64, len(docs))
	for i, d := range docs {
		if strings.Contains(d, "HTTPRoute") {
			scores[i] = 0.9912
		} else {
			scores[i] = 0.1234
		}
	}
	return scores, nil
}

func TestChunkedHybridRAGRecall(t *testing.T) {
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	repo := persistence.KnowledgeRepo{Store: persistence.NewStore(db)}
	ret := rag.NewRetriever(repo)
	ret.SetEmbedder(stubEmbedder{})
	ret.SetReranker(stubReranker{})

	ctx := context.Background()
	longRunbook := strings.Repeat("普通集群巡检说明与基础配置步骤。\n", 35) +
		"\n\n## Gateway API & TLS 证书规范\n生产 Ingress 统一迁移至 Gateway API HTTPRoute，TLS 证书由 cert-manager 自动签发。"

	// Create docs WITHOUT embeddings first to test BackfillMissingEmbeddings
	doc := &domain.KnowledgeDoc{
		ID:        "doc-gateway",
		Title:     "企业网关与证书手册",
		Category:  "manifest",
		Tags:      "gateway,tls,cert-manager",
		Content:   longRunbook,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	other := &domain.KnowledgeDoc{
		ID:        "doc-other",
		Title:     "Operator 与 TLS 证书规范",
		Category:  "operator",
		Tags:      "operator,finalizer,tls",
		Content:   "Operator 必须实现 Finalizer 清理逻辑，Webhook 需配置 TLS 证书。",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := repo.Create(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, other); err != nil {
		t.Fatal(err)
	}

	if backfilled := ret.BackfillMissingEmbeddings(ctx); backfilled != 2 {
		t.Fatalf("expected 2 backfilled embeddings, got %d", backfilled)
	}

	hits, err := ret.Search(ctx, "Gateway API TLS cert-manager", 2)
	if err != nil || len(hits) == 0 {
		t.Fatalf("expected RAG hits, got %+v (err=%v)", hits, err)
	}
	if !strings.Contains(hits[0].Snippet, "HTTPRoute") {
		t.Fatalf("expected chunked retrieval to surface the tail Gateway section, got snippet: %q", hits[0].Snippet)
	}
	if hits[0].Score != 0.9912 {
		t.Fatalf("expected reranked top score 0.9912, got %.4f", hits[0].Score)
	}
}
