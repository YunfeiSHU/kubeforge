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
			ID:              "runbook-crashloop-backoff",
			Title:           "CrashLoopBackOff 排障与 previous 日志取证 Runbook",
			Category:        "incident",
			Tags:            "crashloopbackoff,backoff,previous-logs,restartcount,pod,container,exitcode,incident,runbook",
			SymptomPatterns: "CrashLoopBackOff,BackOff,previous=true,容器反复重启,restartCount,ExitCode 1,CrashLoopBackOff 排障,previous 日志",
			Scope:           "kind=Deployment,StatefulSet,DaemonSet,Pod; 适用于容器反复重启、容器状态 Waiting=CrashLoopBackOff/RunContainerError 的命名空间工作负载",
			ExclusionRules:  "不要只查看当前实例日志而忽略 previous=true 的终止实例日志；不要直接删除 Pod 或跳过 Events 取证；不要拉取超过 5MB 的二进制 core dump 或完整历史日志，先看 previous 容器最后 60 行与关键报错行；不要在未确认根因前直接修改镜像或启动命令。",
			Content: `## 症状与目标
Pod 的容器状态为 Waiting/CrashLoopBackOff，restartCount 持续增长，应用启动后数秒内退出并在 Events 中出现 BackOff。目标是先通过 previous=true 日志与 Events 定位首个致命错误，再给出最小变更修复方案。

## 取证步骤
1. 调用 k8s_get_pod_logs 并设置 previous=true，获取上一个终止容器实例的日志，重点抓取 panic、ERROR、FATAL、Exception、OOM、refused 等关键行。
2. 调用 k8s_list_resources(kind=events) 查看 BackOff 事件中的 ExitCode、Reason 与 Message，确认是启动参数错误、配置缺失、依赖连接失败还是 OOMKilled(137)。
3. 调用 k8s_get_resource(kind=pod/deployment) 检查 command/args、env、ConfigMap/Secret 挂载与镜像 Tag 是否与预期一致。
4. 若怀疑是变更引入，调用 k8s_rollout_history 对比最新与上一 Revision 的 PodTemplateSpec Unified Diff。

## 根因判定
- ExitCode 1/2 且日志出现 command not found、invalid flag、config parse error：启动命令/参数或配置文件错误。
- 日志出现 dial tcp ... connection refused / timeout：依赖服务、Service Selector 或 NetworkPolicy 问题。
- ExitCode 137 且事件包含 OOMKilled：转入 OOMKilled (ExitCode 137) 内存限制诊断 Runbook。
- 探针失败导致反复重启：转入 Readiness / Liveness Probe 探针失配排障 Runbook。

## 最小修复与护栏
遵循企业 K8s 生产安全基线：镜像必须使用固定不可变 Tag（严禁 :latest），显式声明 resources.requests/limits，配置 non-root securityContext readOnlyRootFilesystem 与 capabilities.drop=[ALL]；所有生产 Deployment 副本数 >= 2 并配套 PodDisruptionBudget。修复优先只调整错误的 command/args/env 或配置引用，通过 propose_remediation 提交后进入策略校验、Dry-Run Diff 与人工审批，禁止直接篡改运行中容器。

## 验证标准
修复后 Deployment observedGeneration==generation、availableReplicas==replicas，连续 20s 稳态窗内 restartCount 不再增长且无新增 Warning BackOff 事件。`,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:              "runbook-oomkilled-137",
			Title:           "OOMKilled (ExitCode 137) 内存限制诊断 Runbook",
			Category:        "incident",
			Tags:            "oomkilled,exitcode137,oom,memory,limits,requests,gomemlimit,jvm,incident,runbook",
			SymptomPatterns: "OOMKilled,ExitCode 137,exit code 137,137,OOM,OutOfMemory,内存限制,memory limit,limits.memory,GOMEMLIMIT,Java heap,OOMKilling",
			Scope:           "kind=Deployment,StatefulSet,DaemonSet,Pod; 适用于容器被内核 OOM Killer 终止、Last State ExitCode=137 且 Reason=OOMKilled 的工作负载",
			ExclusionRules:  "不要把 ExitCode 137 一律当作 OOMKilled：需同时核对 Events/Last Termination Reason，若因 livenessProbe 超时或节点驱逐导致 137 则走探针或节点健康排查；不要盲目大幅提高 memory limit 而不看实际工作集与 requests；不要忽略 JVM -Xmx/MaxRAMPercentage 或 Go GOMEMLIMIT 与容器 limit 不匹配的问题。",
			Content: `## 症状与目标
容器频繁重启，Previous Last State 显示 Reason=OOMKilled、ExitCode=137，Events 出现 OOMKilling；或应用在内存峰值时被直接 SIGKILL。目标是确认实际工作集、找到泄漏或配置不匹配，并给出合理且合规的 requests/limits 调整。

## 取证步骤
1. 调用 k8s_get_resource(kind=pod) 查看 lastState.terminated.reason、exitCode 与 resources.requests/limits；调用 k8s_get_resource(kind=deployment) 查看模板中的资源配置。
2. 调用 k8s_get_pod_logs(previous=true) 查看 OOM 前的 ERROR/panic/FATAL 日志，例如内存分配失败、GC overhead limit exceeded、OutOfMemoryError。
3. 调用 k8s_list_resources(kind=events) 确认 OOMKilling 事件与 Pod 所在 Node 的内存压力。
4. 调用 k8s_check_node_health 检查节点是否同时存在 MemoryPressure=True（节点级内存耗尽需单独处理）。

## 根因判定
- 容器 limit 明显低于应用启动/稳态工作集（如 16Mi 配 Go/Java 应用）：调大 limit 并保证 requests 与 limit 比例合理。
- requests 过低而 limit 过高：调度过载导致节点内存压力，应同时校准 requests。
- 应用内存泄漏或并发突增：保留证据并建议代码/参数修复，而不是无限提高 limit。
- JVM 需设置 -XX:MaxRAMPercentage=75 或显式 -Xmx 低于容器 limit；Go 需设置 GOMEMLIMIT 低于 limit 并保留 headroom。

## 最小修复与护栏
仅调整目标容器 resources（必要时同步 JVM/Go 内存上限 env），保持镜像固定 Tag、非 root securityContext 与显式 requests/limits；禁止无上限提升 limit 或移除 limit。通过 propose_remediation 提交 apply_manifest 并等待人工审批与 Dry-Run Diff。

## 验证标准
修复后 Pod 重启 0 次、无新增 OOMKilling 事件，稳态窗内内存使用稳定低于新 limit 的 80%，节点无 MemoryPressure。`,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:              "runbook-imagepull-backoff",
			Title:           "ImagePullBackOff / ErrImagePull 镜像拉取排障 Runbook",
			Category:        "incident",
			Tags:            "imagepullbackoff,errimagepull,image,pull,registry,imagepullsecrets,dockerconfig,incident,runbook",
			SymptomPatterns: "ImagePullBackOff,ErrImagePull,imagePullSecrets,镜像拉取,image pull,manifest unknown,pull access denied,ErrImageNeverPull,registry",
			Scope:           "kind=Deployment,StatefulSet,DaemonSet,Pod; 适用于容器状态 Waiting=ImagePullBackOff/ErrImagePull、镜像拉取失败的命名空间工作负载",
			ExclusionRules:  "不要通过修改业务逻辑或探针来绕过镜像拉取失败；严禁使用 :latest 或不存在/猜测的 Tag；不要把镜像仓库凭据明文写入 Manifest env；不要在未验证 registry 可达性与 pull secret 存在前直接改集群。",
			Content: `## 症状与目标
Pod 容器处于 Waiting/ImagePullBackOff 或 ErrImagePull，Events 显示 Failed to pull image、manifest unknown、unauthorized 或 pull access denied。目标是区分镜像地址/Tag 错误、缺失 imagePullSecrets 或网络/registry 不可达，并修复为可拉取的固定版本镜像。

## 取证步骤
1. 调用 k8s_list_resources(kind=events) 查看 Failed/BackOff 事件中的完整镜像引用与错误信息（manifest unknown、unauthorized、no such host、i/o timeout）。
2. 调用 k8s_get_resource(kind=pod/deployment) 核对 image 仓库地址、Tag 与 namespace、imagePullSecrets 名称。
3. 调用 k8s_list_resources(kind=secrets)（Secret 值会被脱敏）确认 dockerconfigjson 类型 pull secret 是否存在且被 Pod serviceAccount 引用。
4. 若为变更引入（Tag 拼写错误），调用 k8s_rollout_history 对比最新与上一 Revision 的 image/env Diff。

## 根因判定
- manifest unknown / not found：镜像 Tag 拼写错误或仓库中无该版本，改为仓库中存在的固定版本 Tag。
- unauthorized / pull access denied：未配置 imagePullSecrets、Secret 类型/命名空间不匹配或 Token 过期。
- no such host / i/o timeout：节点到 registry 的 DNS/网络策略/代理问题，可结合 k8s_check_node_health 判断是否节点异常。
- ErrImageNeverPull：imagePullPolicy=Never 且节点无本地镜像。

## 最小修复与护栏
修复 Deployment 的 image 为合法且固定不可变 Tag（禁止 :latest），必要时在 Pod template 中补充正确的 imagePullSecrets 引用；不得明文写入凭据。通过 propose_remediation 提交申请，经策略校验与 Dry-Run Diff 后由人工审批执行。

## 验证标准
修复后 Events 不再出现 Failed/BackOff，容器镜像拉取成功且 Pod Ready，Deployment availableReplicas==replicas。`,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:              "runbook-probe-mismatch",
			Title:           "Readiness / Liveness Probe 探针失配排障 Runbook",
			Category:        "incident",
			Tags:            "readinessprobe,livenessprobe,startupprobe,probe,unhealthy,port,path,timeout,incident,runbook",
			SymptomPatterns: "ReadinessProbe,LivenessProbe,startupProbe,Unhealthy,probe failed,探针失配,探针失败,connection refused,readiness,liveness,503,startup",
			Scope:           "kind=Deployment,StatefulSet,DaemonSet,Pod,Service; 适用于 Pod Ready=False、Liveness 探针触发重启、Service Endpoints 因 Probe 失败为空的工作负载",
			ExclusionRules:  "不要为消除告警直接删除 readinessProbe/livenessProbe；不要在未确认容器实际监听端口与路径前盲目调大 initialDelaySeconds；不要把应用启动慢与端口/路径配置错误混为一谈；严禁放宽为 privileged 或跳过健康检查。",
			Content: `## 症状与目标
Pod 状态 Running 但 Ready=False，Events 出现 Unhealthy、Readiness probe failed 或 Liveness probe failed，导致重启或 Service Endpoints 为空。目标是核对探针端口、路径、scheme、超时与容器实际监听配置是否一致。

## 取证步骤
1. 调用 k8s_get_resource(kind=pod/deployment) 查看容器 containerPort、readinessProbe/livenessProbe/startupProbe 的 httpGet path/port、tcpSocket port、exec command、initialDelaySeconds、periodSeconds、timeoutSeconds、failureThreshold。
2. 调用 k8s_get_pod_logs(previous=true) 查看应用实际启动日志与监听地址（例如应用监听 8080 而探针指向 80，或 health 路径应为 /healthz 而非 /health）。
3. 调用 k8s_list_resources(kind=events) 查看 probe failed 的具体错误（connection refused、HTTP 404、timeout）。
4. 调用 k8s_list_resources(kind=endpoints) 确认 Endpoints 是否因 Pod NotReady 为空。

## 根因判定
- connection refused：探针 port 与容器 containerPort/实际监听端口不一致，或应用尚未监听。
- HTTP 404：探针 path 错误或端口指向了错误的容器/管理端口。
- timeout / 上下文超限：启动耗时超过 initialDelaySeconds 或 timeoutSeconds 过小，应增加 startupProbe 或合理调整阈值。
- 应用依赖未就绪但 liveness 过早介入：应使用 startupProbe 保护启动阶段。

## 最小修复与护栏
优先修正探针端口/路径以匹配真实健康检查端点，或在确属启动慢时增加 startupProbe 与合理阈值；保持 resources.requests/limits、非 root securityContext 与镜像固定 Tag 等生产基线；通过 propose_remediation 提交修改并完成审批、Dry-Run 与稳态验证。

## 验证标准
Pod Ready=True 且持续稳定，Liveness 不再触发重启，Endpoints 中出现健康 Pod 地址，连续 20s 重启数为 0。`,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:              "runbook-service-endpoints",
			Title:           "Service Endpoints 为空与 Selector 错配排障 Runbook",
			Category:        "incident",
			Tags:            "service,endpoints,selector,labels,dns,networkpolicy,connection refused,incident,runbook",
			SymptomPatterns: "Service Endpoints 为空,Endpoints 为空,Endpoints,Selector 错配,selector mismatch,no endpoints,connection refused,DNS 不可达,service selector,NetworkPolicy",
			Scope:           "kind=Service,Endpoints,Pod,NetworkPolicy; 适用于 Service 无 ClusterIP 后端或 Endpoints subsets 为空、调用方出现 connection refused/DNS 解析失败的服务发现故障",
			ExclusionRules:  "不要直接把 Service 改为 NodePort/LoadBalancer 或删除 NetworkPolicy 来绕过问题；不要只检查 Service 而不检查 Pod Ready 状态与 label 实际值；不要在未验证 selector 与 pod labels 匹配前重启业务 Pod；不要忽略 readinessProbe 导致 Pod NotReady 的情况。",
			Content: `## 症状与目标
调用方访问 Service 出现 connection refused、DNS 解析失败或 502/503，kubectl 查看 Endpoints/EndpointSlice 为空。目标是核对 Service selector 与 Pod labels、Pod Ready 状态、targetPort 与容器端口以及 NetworkPolicy。

## 取证步骤
1. 调用 k8s_get_resource(kind=service) 记录 spec.selector、spec.ports（port/targetPort/protocol）与 clusterIP。
2. 调用 k8s_list_resources(kind=pods) 与 k8s_get_resource(kind=pod) 对比 Pod metadata.labels、Ready Condition 与 containerPort。
3. 调用 k8s_list_resources(kind=endpoints) 确认 subsets 是否为空或指向错误的 IP/端口。
4. 调用 k8s_list_resources(kind=networkpolicy) 检查入站规则是否阻止了调用方 namespace/Pod 到目标端口的流量；检查 CoreDNS 组件是否健康。
5. 调用 k8s_get_pod_logs(previous=true) 检查后端应用是否真正监听 targetPort。

## 根因判定
- selector 与 Pod labels 不一致（拼写、版本标签缺失、namespace 不匹配）：修正 Service selector 或 Pod template labels（优先修正单侧最小改动并确保 Deployment selector 不可变约束）。
- Pod 全部 NotReady：转入 Probe 排障 Runbook，而非仅改 Service。
- targetPort 与 containerPort/应用监听端口不一致：修正 targetPort 或容器端口声明。
- NetworkPolicy 拒绝或 DNS 异常：补充最小放行规则或修复 CoreDNS，不应删除全部安全策略。

## 最小修复与护栏
仅做最小 selector/targetPort 或 NetworkPolicy 修正，保持 Service 默认 ClusterIP、禁止无审批暴露公网；所有变更通过 propose_remediation 进入策略校验、Dry-Run Diff 与人工审批。

## 验证标准
Endpoints subsets 非空且指向 Ready Pod，Service 后端端口与容器监听端口一致，调用方连接成功且无 connection refused。`,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:              "runbook-rbac-403",
			Title:           "RBAC 403 Forbidden 最小权限排障 Runbook",
			Category:        "incident",
			Tags:            "rbac,403,forbidden,serviceaccount,role,rolebinding,clusterrole,clusterrolebinding,incident,runbook",
			SymptomPatterns: "403 Forbidden,Forbidden,RBAC,ForbiddenError,ServiceAccount,RoleBinding,ClusterRole,ClusterRoleBinding,权限不足,最小权限,Unauthorized,cannot list",
			Scope:           "kind=Role,RoleBinding,ClusterRole,ClusterRoleBinding,ServiceAccount,Pod; 适用于应用或控制器调用 K8s API 返回 403 Forbidden、无法 list/get/watch/create 资源的鉴权故障",
			ExclusionRules:  "严禁赋予 cluster-admin、resources=*、verbs=* 或通配符权限；不要把 ServiceAccount Token 直接写入明文配置或日志；不要用用户个人 kubeconfig 替代最小权限 ServiceAccount；不要在未确认具体 verb/resource/namespace 前扩大授权范围。",
			Content: `## 症状与目标
应用日志或 Events 出现 403 Forbidden、cannot list resource ... in API group ...、User "system:serviceaccount:ns:sa" cannot get/watch/create 等错误。目标是定位缺失的最小 verb/resource 权限并只授予必要 RBAC。

## 取证步骤
1. 调用 k8s_get_pod_logs(previous=true) 抓取完整 403 错误文本，记录 user、group、verb（get/list/watch/create/update/patch）、resource、apiGroup 与 namespace。
2. 调用 k8s_get_resource(kind=pod/deployment) 确认 spec.serviceAccountName 与自动挂载 Token 配置。
3. 调用 k8s_get_resource(kind=serviceaccount) 确认 ServiceAccount 存在；调用 k8s_list_resources(kind=rolebindings/clusterrolebindings) 或读取对应 Role/ClusterRole 查看当前授权。
4. 检查是否因 namespace 不匹配、使用了 ClusterRole 但未绑定 RoleBinding、或资源名/子资源（pods/log、pods/exec）未授权导致。

## 根因判定
- ServiceAccount 不存在或 Pod 使用了 default ServiceAccount：创建/指定专用 ServiceAccount。
- Role/RoleBinding 缺失或绑定到错误 namespace：在目标 namespace 创建最小 Role 并 RoleBinding。
- verb 或 resource 不完整（例如只有 get 缺 list/watch，或 pods/log 子资源缺失）：按错误文本精确补齐。
- 集群级资源（nodes、clusterroles、CRD）需要 ClusterRole+ClusterRoleBinding：仅授予明确列出的 resource/verb。

## 最小修复与护栏
遵循最小权限原则：仅授权具体 resources（禁止 *）、具体 verbs（get/list/watch 等，禁止 *）、必要时使用 resourceNames 限定对象；使用非 root securityContext 与固定镜像 Tag。通过 propose_remediation 提交 RBAC/工作负载变更，进入策略校验、Dry-Run Diff 与人工审批，禁止直接应用 cluster-admin。

## 验证标准
应用日志不再出现 403 Forbidden，目标 API 调用成功；审计确认新增权限不包含通配符且范围仅限目标 namespace/资源。`,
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

	lowerQ := strings.ToLower(strings.TrimSpace(query))
	symptomBoostByDoc := make(map[string]float64, len(docs))
	for _, d := range docs {
		symptomBoostByDoc[d.ID] = symptomPatternBoost(d.SymptomPatterns, lowerQ)
	}

	// Build semantic chunks across all documents and compute chunk-level document frequency (DF)
	df := make(map[string]int)
	var chunks []scoredChunk
	for _, d := range docs {
		parts := chunkText(d.Content, 450)
		for _, part := range parts {
			combined := d.Title + " " + d.Category + " " + d.Tags + " " + d.SymptomPatterns + " " + part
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
		// Lexical channel: chunked TF-IDF plus high-weight exact/substring SymptomPatterns matching.
		lexScore := cosineTFIDF(qVec, ch.tf, df, nChunks) + symptomBoostByDoc[ch.doc.ID]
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
				Snippet:  formatKnowledgeSnippet(ch.doc, ch.chunkText),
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

// formatKnowledgeSnippet attaches structured Scope and ExclusionRules guidance to the recalled chunk.
func formatKnowledgeSnippet(doc *domain.KnowledgeDoc, chunk string) string {
	var b strings.Builder
	if doc != nil {
		if scope := strings.TrimSpace(doc.Scope); scope != "" {
			b.WriteString("Scope: ")
			b.WriteString(scope)
			b.WriteString("\n")
		}
		if exclusion := strings.TrimSpace(doc.ExclusionRules); exclusion != "" {
			b.WriteString("ExclusionRules: ")
			b.WriteString(exclusion)
			b.WriteString("\n")
		}
	}
	b.WriteString(chunk)
	return b.String()
}

// symptomPatternBoost gives exact/high-specificity SymptomPatterns hits a large lexical weight.
func symptomPatternBoost(patterns, lowerQuery string) float64 {
	if strings.TrimSpace(patterns) == "" || strings.TrimSpace(lowerQuery) == "" {
		return 0
	}
	query := strings.TrimSpace(lowerQuery)
	best := 0.0
	parts := strings.FieldsFunc(patterns, func(r rune) bool {
		switch r {
		case ',', '，', ';', '；', '|', '\n':
			return true
		default:
			return false
		}
	})
	for _, raw := range parts {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		score := 0.0
		switch {
		case query == p:
			score = 1.35
		case strings.Contains(query, p):
			runes := []rune(p)
			score = 0.85 + math.Min(0.35, float64(len(runes))*0.015)
		case len([]rune(query)) >= 4 && strings.Contains(p, query):
			score = 0.45
		}
		if score > best {
			best = score
		}
	}
	return best
}
