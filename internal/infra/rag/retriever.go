package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

// Embedder computes dense vector embeddings for semantic RAG retrieval.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float64, error)
}

// Reranker re-scores candidate chunks using a Cross-Encoder model (e.g. Qwen/Qwen3-Reranker-4B).
type Reranker interface {
	Rerank(ctx context.Context, query string, documents []string, topN int) (map[int]float64, error)
}

// Retriever performs 2-stage chunked hybrid recall (TF-IDF + dense embeddings) + optional Cross-Encoder reranking
// over team K8s knowledge documents. Gracefully degrades to zero-config chunked TF-IDF when offline.
type Retriever struct {
	repo     domain.KnowledgeRepository
	embedder Embedder
	reranker Reranker
}

func NewRetriever(repo domain.KnowledgeRepository) *Retriever {
	return &Retriever{repo: repo}
}

// SetEmbedder attaches an optional OpenAI/SiliconFlow-compatible Embedder for hybrid vector+lexical retrieval.
func (r *Retriever) SetEmbedder(emb Embedder) {
	r.embedder = emb
}

// SetReranker attaches an optional Cross-Encoder Reranker for Stage 2 precision reranking.
func (r *Retriever) SetReranker(rr Reranker) {
	r.reranker = rr
}

// BackfillMissingEmbeddings computes and persists vector embeddings for existing docs lacking EmbeddingJSON.
func (r *Retriever) BackfillMissingEmbeddings(ctx context.Context) int {
	if r.repo == nil || r.embedder == nil {
		return 0
	}
	docs, err := r.repo.List(ctx)
	if err != nil {
		return 0
	}
	updated := 0
	for _, d := range docs {
		if strings.TrimSpace(d.EmbeddingJSON) != "" {
			continue
		}
		if embJSON := r.ComputeEmbeddingJSON(ctx, d); embJSON != "" {
			if err := r.repo.UpdateEmbedding(ctx, d.ID, embJSON); err == nil {
				updated++
			}
		}
	}
	return updated
}

// ComputeEmbeddingJSON computes and serializes a dense vector embedding for a document if an embedder is configured.
func (r *Retriever) ComputeEmbeddingJSON(ctx context.Context, d *domain.KnowledgeDoc) string {
	if r.embedder == nil || d == nil {
		return ""
	}
	text := strings.TrimSpace(d.Title + "\n" + d.Tags + "\n" + d.Content)
	if runes := []rune(text); len(runes) > 2000 {
		text = string(runes[:2000])
	}
	vec, err := r.embedder.Embed(ctx, text)
	if err != nil || len(vec) == 0 {
		return ""
	}
	b, err := json.Marshal(vec)
	if err != nil {
		return ""
	}
	return string(b)
}

// SeedDefaults populates built-in Kubernetes engineering standards if the knowledge base is empty.
func (r *Retriever) SeedDefaults(ctx context.Context) error {
	if r.repo == nil {
		return nil
	}
	existing, err := r.repo.List(ctx)
	if err != nil || len(existing) > 0 {
		return err
	}
	now := time.Now()
	defaults := []*domain.KnowledgeDoc{
		{
			ID:        uuid.NewString(),
			Title:     "企业 K8s 工作负载安全与高可用基线",
			Category:  "security",
			Tags:      "deployment,securityContext,pdb,probes,resources,non-root",
			Content:   "1. 所有生产 Deployment 副本数 >= 2，并配套 PodDisruptionBudget (minAvailable: 1)。\n2. 必须配置 securityContext: runAsNonRoot: true, allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities.drop: [ALL]。\n3. 严禁使用 :latest 镜像标签；必须显式声明 resources.requests 与 resources.limits。\n4. 所有长期运行容器必须定义 readinessProbe 和 livenessProbe。\n5. 统一添加标准标签 app.kubernetes.io/name、app.kubernetes.io/part-of、app.kubernetes.io/managed-by。",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        uuid.NewString(),
			Title:     "Kubernetes Operator / Controller-Runtime 研发规范",
			Category:  "operator",
			Tags:      "operator,crd,reconcile,finalizer,webhook,kubebuilder,rbac",
			Content:   "1. CRD Types 必须包含 +kubebuilder:object:root=true、+kubebuilder:subresource:status 与 +kubebuilder:printcolumn 注解。\n2. Reconcile 必须保证幂等性，严禁在调谐循环内使用 time.Sleep，重试统一返回 Result{RequeueAfter: ...}。\n3. 涉及外部资源或受控子资源清理时，必须使用 Finalizer 机制（DeletionTimestamp 检查 -> 清理 -> 移除 Finalizer）。\n4. 所有 +kubebuilder:rbac 注解遵循最小权限原则，禁止 resources=* 或 verbs=*。\n5. 必须实现 Admission Webhook（Default + ValidateCreate + ValidateUpdate）拦截非法副本数与不可变字段变更。",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        uuid.NewString(),
			Title:     "Redis / 有状态中间件 K8s 部署规范",
			Category:  "manifest",
			Tags:      "redis,statefulset,pvc,storage,service,networkpolicy",
			Content:   "1. 生产环境 Redis 优先使用 StatefulSet 或专用 RedisCluster Operator，并配置持久化 VolumeClaimTemplate。\n2. Service 默认使用 ClusterIP，禁止直接暴露 NodePort 或公网 LoadBalancer。\n3. 建议配套 NetworkPolicy 仅允许同命名空间带 app 标识的业务 Pod 访问 6379 端口。",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
	for _, d := range defaults {
		d.EmbeddingJSON = r.ComputeEmbeddingJSON(ctx, d)
		if err := r.repo.Create(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

type scoredChunk struct {
	doc       *domain.KnowledgeDoc
	chunkText string
	tf        map[string]float64
}

// Search retrieves the topK most relevant knowledge chunks for the query using
// chunked TF-IDF fused with optional dense vector cosine similarity.
func (r *Retriever) Search(ctx context.Context, query string, topK int) ([]domain.KnowledgeHit, error) {
	if r.repo == nil || strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if topK <= 0 {
		topK = 3
	}

	docs, err := r.repo.List(ctx)
	if err != nil || len(docs) == 0 {
		return nil, err
	}

	qTokens := tokenize(query)
	if len(qTokens) == 0 {
		return nil, nil
	}
	qVec := termFreq(qTokens)

	// Optional dense query embedding for hybrid semantic retrieval
	var qEmbed []float64
	if r.embedder != nil {
		if emb, err := r.embedder.Embed(ctx, query); err == nil && len(emb) > 0 {
			qEmbed = emb
		}
	}

	// Build semantic chunks across all documents and compute chunk-level document frequency (DF)
	df := make(map[string]int)
	var chunks []scoredChunk
	for _, d := range docs {
		parts := chunkText(d.Content, 450)
		for _, part := range parts {
			combined := d.Title + " " + d.Category + " " + d.Tags + " " + part
			tf := termFreq(tokenize(combined))
			for tok := range tf {
				df[tok]++
			}
			chunks = append(chunks, scoredChunk{
				doc:       d,
				chunkText: part,
				tf:        tf,
			})
		}
	}

	// Pick best matching chunk per document (prevents duplicate doc spam in Top-K)
	nChunks := float64(len(chunks))
	lowerQ := strings.ToLower(query)
	bestPerDoc := make(map[string]domain.KnowledgeHit)

	// Pre-parse stored embeddings per doc (lazily compute & persist if embedder is active and doc was previously unembedded)
	docEmbeds := make(map[string][]float64)
	if len(qEmbed) > 0 {
		for _, d := range docs {
			embStr := d.EmbeddingJSON
			if strings.TrimSpace(embStr) == "" {
				if computed := r.ComputeEmbeddingJSON(ctx, d); computed != "" {
					embStr = computed
					d.EmbeddingJSON = computed
					_ = r.repo.UpdateEmbedding(ctx, d.ID, computed)
				}
			}
			if embStr != "" {
				var vec []float64
				if err := json.Unmarshal([]byte(embStr), &vec); err == nil && len(vec) == len(qEmbed) {
					docEmbeds[d.ID] = vec
				}
			}
		}
	}

	for _, ch := range chunks {
		lexScore := cosineTFIDF(qVec, ch.tf, df, nChunks)
		score := lexScore
		if docVec, ok := docEmbeds[ch.doc.ID]; ok {
			vecSim := cosineDense(qEmbed, docVec)
			if vecSim < 0 {
				vecSim = 0
			}
			score = 0.40*lexScore + 0.60*vecSim
		}
		if ch.doc.Category != "" && strings.Contains(lowerQ, strings.ToLower(ch.doc.Category)) {
			score += 0.15
		}
		if score <= 0.02 {
			continue
		}
		rounded := math.Round(score*1000) / 1000
		prev, exists := bestPerDoc[ch.doc.ID]
		if !exists || rounded > prev.Score {
			bestPerDoc[ch.doc.ID] = domain.KnowledgeHit{
				DocID:    ch.doc.ID,
				Title:    ch.doc.Title,
				Category: ch.doc.Category,
				Snippet:  ch.chunkText,
				Score:    rounded,
			}
		}
	}

	hits := make([]domain.KnowledgeHit, 0, len(bestPerDoc))
	for _, h := range bestPerDoc {
		hits = append(hits, h)
	}
	sort.Slice(hits, func(i, j int) bool {
		return hits[i].Score > hits[j].Score
	})

	// Stage 2: Cross-Encoder Reranking (e.g. Qwen/Qwen3-Reranker-4B) over Top-N recalled candidates
	if r.reranker != nil && len(hits) > 0 {
		candLimit := topK * 3
		if candLimit < 8 {
			candLimit = 8
		}
		if len(hits) > candLimit {
			hits = hits[:candLimit]
		}
		candTexts := make([]string, len(hits))
		for i, h := range hits {
			candTexts[i] = fmt.Sprintf("[%s] %s\n%s", h.Category, h.Title, h.Snippet)
		}
		if rerankScores, err := r.reranker.Rerank(ctx, query, candTexts, len(hits)); err == nil && len(rerankScores) > 0 {
			for i := range hits {
				if rs, ok := rerankScores[i]; ok {
					hits[i].Score = math.Round(rs*10000) / 10000
				}
			}
			sort.Slice(hits, func(i, j int) bool {
				return hits[i].Score > hits[j].Score
			})
		}
	}

	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits, nil
}

// chunkText splits long documents by paragraph boundaries into chunks of up to maxRunes.
func chunkText(content string, maxRunes int) []string {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}
	if len([]rune(content)) <= maxRunes {
		return []string{content}
	}
	paragraphs := strings.Split(content, "\n\n")
	var chunks []string
	var cur strings.Builder

	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			chunks = append(chunks, t)
		}
		cur.Reset()
	}

	for _, p := range paragraphs {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		pRunes := []rune(p)
		if len(pRunes) > maxRunes {
			flush()
			// Split oversized single paragraph by lines or sliding window
			step := maxRunes - 60
			if step <= 0 {
				step = maxRunes
			}
			for start := 0; start < len(pRunes); start += step {
				end := start + maxRunes
				if end > len(pRunes) {
					end = len(pRunes)
				}
				chunks = append(chunks, strings.TrimSpace(string(pRunes[start:end])))
				if end == len(pRunes) {
					break
				}
			}
			continue
		}
		if cur.Len() > 0 && len([]rune(cur.String()))+len(pRunes)+2 > maxRunes {
			flush()
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
		}
		cur.WriteString(p)
	}
	flush()
	return chunks
}

func cosineDense(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// tokenize extracts both ASCII words and CJK bigrams/unigrams so Chinese + English K8s queries both match cleanly.
func tokenize(text string) []string {
	lower := strings.ToLower(text)
	var tokens []string
	var asciiBuf strings.Builder
	var cjkRunes []rune

	flushASCII := func() {
		if asciiBuf.Len() > 0 {
			w := asciiBuf.String()
			if len(w) >= 2 {
				tokens = append(tokens, w)
			}
			asciiBuf.Reset()
		}
	}
	flushCJK := func() {
		if len(cjkRunes) == 0 {
			return
		}
		for i, r := range cjkRunes {
			tokens = append(tokens, string(r))
			if i+1 < len(cjkRunes) {
				tokens = append(tokens, string(cjkRunes[i:i+2]))
			}
		}
		cjkRunes = cjkRunes[:0]
	}

	for _, r := range lower {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjkRunes = append(cjkRunes, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			flushCJK()
			asciiBuf.WriteRune(r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return tokens
}

func termFreq(tokens []string) map[string]float64 {
	m := make(map[string]float64, len(tokens))
	for _, t := range tokens {
		m[t]++
	}
	return m
}

func cosineTFIDF(a, b map[string]float64, df map[string]int, nDocs float64) float64 {
	var dot, normA, normB float64
	idf := func(tok string) float64 {
		return math.Log(1.0+nDocs/(1.0+float64(df[tok]))) + 1.0
	}
	for k, va := range a {
		w := va * idf(k)
		normA += w * w
		if vb, ok := b[k]; ok {
			dot += w * (vb * idf(k))
		}
	}
	for k, vb := range b {
		w := vb * idf(k)
		normB += w * w
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}
