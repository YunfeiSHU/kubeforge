package rag_test

import (
	"context"
	"path/filepath"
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

func TestStructuredIncidentRunbookTop1Recall(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "runbooks.db")
	db, err := persistence.OpenDB(config.DatabaseConfig{Driver: "sqlite", DSN: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := db.DB(); err == nil {
		defer func() { _ = sqlDB.Close() }()
	}
	repo := persistence.KnowledgeRepo{Store: persistence.NewStore(db)}
	ret := rag.NewRetriever(repo)
	ctx := context.Background()
	if err := ret.SeedDefaults(ctx); err != nil {
		t.Fatalf("SeedDefaults: %v", err)
	}
	docs, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("list seeded runbooks: %v", err)
	}
	if len(docs) != 6 {
		t.Fatalf("expected 6 structured incident runbooks, got %d", len(docs))
	}
	for _, d := range docs {
		if strings.TrimSpace(d.SymptomPatterns) == "" || strings.TrimSpace(d.Scope) == "" ||
			strings.TrimSpace(d.ExclusionRules) == "" || strings.TrimSpace(d.Tags) == "" ||
			strings.TrimSpace(d.Content) == "" {
			t.Fatalf("runbook %q missing structured fields: %+v", d.Title, d)
		}
	}

	cases := []struct {
		name     string
		query    string
		expected string
	}{
		{
			name:     "crashloop",
			query:    "Pod 一直 CrashLoopBackOff，如何用 previous=true 日志取证定位根因",
			expected: "CrashLoopBackOff 排障与 previous 日志取证 Runbook",
		},
		{
			name:     "oomkilled-137",
			query:    "容器 OOMKilled ExitCode 137 内存限制怎么调整",
			expected: "OOMKilled (ExitCode 137) 内存限制诊断 Runbook",
		},
		{
			name:     "imagepull",
			query:    "Pod 报 ImagePullBackOff ErrImagePull 镜像拉取失败 imagePullSecrets 排查",
			expected: "ImagePullBackOff / ErrImagePull 镜像拉取排障 Runbook",
		},
		{
			name:     "probe-mismatch",
			query:    "ReadinessProbe LivenessProbe 探针失配 Unhealthy 导致 Pod NotReady",
			expected: "Readiness / Liveness Probe 探针失配排障 Runbook",
		},
		{
			name:     "service-endpoints",
			query:    "Service Endpoints 为空 Selector 错配 connection refused",
			expected: "Service Endpoints 为空与 Selector 错配排障 Runbook",
		},
		{
			name:     "rbac-403",
			query:    "应用调用 API 返回 403 Forbidden RBAC ServiceAccount 权限不足最小权限修复",
			expected: "RBAC 403 Forbidden 最小权限排障 Runbook",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := ret.Search(ctx, tc.query, 3)
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if len(hits) == 0 {
				t.Fatalf("expected runbook hits for %q", tc.query)
			}
			if hits[0].Title != tc.expected {
				t.Fatalf("Top-1 mismatch for %q: got %q, want %q (all hits: %+v)",
					tc.query, hits[0].Title, tc.expected, hits)
			}
			if !strings.Contains(hits[0].Snippet, "Scope:") {
				t.Fatalf("expected hit snippet to include Scope, got: %q", hits[0].Snippet)
			}
			if !strings.Contains(hits[0].Snippet, "ExclusionRules:") {
				t.Fatalf("expected hit snippet to include ExclusionRules, got: %q", hits[0].Snippet)
			}
		})
	}
}
