# KubeForge Incident Agent — 基于 CloudWeGo Eino 的 K8s 故障诊断与受控修复闭环架构方案（V2）

> **文档状态**：Architecture RFC（已通过市面开源与大厂 AI SRE 实践对标评审）  
> **核心目标**：将现有“大而全研发平台”收敛为**单一高价值实战场景**——**Kubernetes 故障根因诊断与受控变更修复闭环 Agent**；编排层全面迁移至 **CloudWeGo Eino**，存储层坚持 **极简单库（SQLite / PostgreSQL）**，不堆砌 `MySQL + Redis + Milvus`。

---

## 1. 产品定位与范围边界（Scope & Non-Goals）

### 1.1 一句话定位
输入 K8s 故障现象或告警，Agent 自动完成 **确定性预检 → ReAct 证据链推理与变更溯源 → 生成修复方案与 Dry-Run Diff → Eino `Interrupt` 挂起人工审批 → 审批放行后 Eino `Resume` 双轨交付（Direct Apply / GitOps PR） → Rollout 稳态复核与一键回滚** 的生产级闭环。

### 1.2 In-Scope（专精深挖）
1. **Eino 强类型状态图编排**：`compose.StateGraph` + 原生 `Interrupt/Resume` + `SQLCheckPointStore`。
2. **K8s 排障深度工具链**：`client-go` 强类型只读探测、YAML `managedFields` 瘦身器、**变更溯源（ReplicaSet Revision Diff）**、GitOps 托管嗅探（Argo CD / Flux）。
3. **高危变更防线**：合规策略引擎、Server-Side Apply Dry-Run Unified Diff、审批单 TTL、DB 乐观锁 CAS 幂等、**集群 `resourceVersion` 防漂移校验**、`PreviousYAML` 回滚快照、**Direct Apply / GitOps PR 双轨交付**。
4. **KV Cache 友好上下文工程**：Static Prefix 严格冻结、三阶梯压缩（入窗瘦身 → Tool Result Clearing → 兜底摘要）、结构化故障 Runbook 混合检索。
5. **标准生态与可观测**：`eino-ext` MCP Client 挂载外部只读观测源（如 Prometheus/Loki）、OTel GenAI（`gen_ai.*`）树状 Trace 与 KV Cache/成本归因。
6. **客观评测闭环**：Kind 6 类真实故障注入 + 集群终态规则断言 + LLM-as-a-Judge + `Pass@1 / Pass^3`。

### 1.3 Out-of-Scope（果断瘦身剥离）
- 剥离偏“代码开发 IDE 平台”的非主线模块（Phase 1 先打 Git Tag `archive/pre-eino-platform` 备份后再移出主链路）：
  - `internal/tools/operator/`（Operator 脚手架与 `go/ast` 检查）
  - `internal/infra/sandbox/`（本地/Docker `go test` 沙箱）
  - `internal/tools/helm/`（Helm Chart 脚手架）
  - Web 前端 Monaco Operator IDE 与工作区文件树
- **不引入 `MySQL + Redis + Milvus` 重型三存储**，坚持本地零配置 SQLite、生产单 PostgreSQL。

---

## 2. 总体架构与极简技术栈

### 2.1 技术选型与架构决策（ADR）

| 架构层 | 最终选型 | 关键决策依据（对标开源与大厂实践） |
| :--- | :--- | :--- |
| **编排框架** | `github.com/cloudwego/eino` + `eino-ext` | 强类型 `StateGraph`、原生 `Interrupt/Resume`、细粒度 `callbacks.Handler`；避免“大循环套壳” |
| **持久化与检索** | **SQLite（本地）/ PostgreSQL 16 + `pgvector` + `tsvector`（生产）** | 对齐 CNCF `kagent` 单库哲学：会话、Checkpoint、审批单、事件流、Runbook 共享 ACID 事务，彻底消除 MySQL↔Milvus 双写漂移；混合检索兼顾语义与 `OOMKilled/ExitCode 137` 精确匹配 |
| **异步执行与断线续传 SSE** | Go Worker Pool + DB `agent_runs` / `run_events` 表 + HTTP `Last-Event-ID` | 事件落库天然支持断线重连回放（解决 Redis Pub/Sub 丢事件痛点）；通过 `RunBroker` 接口预留后续扩展 PG `LISTEN/NOTIFY` 或 Redis Streams |
| **审批并发防重** | **DB 原子乐观锁 CAS**（`version` 字段）+ 集群 `resourceVersion` 校验 | 状态与锁同源原子更新，消除 Redis 分布式锁过期脑裂风险 |
| **交付双轨** | 复用 [gitops/deliverer.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/gitops/deliverer.go) + `k8sclient` SSA Apply | 探测到 Argo CD / Flux 托管时禁止直接改集群，自动改走 PR 防止 Self-Heal 回滚打架 |
| **外部工具生态** | `eino-ext/components/tool/mcp`（MCP Client）为主；保留现有 `/mcp` Server | 优先打通 Prometheus/Loki 等只读观测源；单次 Run 内冻结工具集防止击穿 KV Cache |
| **可观测性** | `go.opentelemetry.io/otel` + Eino Callback + 本地 `trace_spans` 摘要表 | 遵循 OTel GenAI 语义规范，既支持 OTLP 导出 Jaeger/Tempo，也能零外部依赖在前端渲染耗时瀑布图 |

### 2.2 仓库目录演进映射

```text
cmd/
  server/                    # Gin HTTP/SSE + Worker Pool + 优雅停机
  mcp/                       # 保留轻量 MCP Server 入口
  eval/                      # [新增] Kind 故障注入与回归评测 CLI（make eval-kind）
internal/
  config/                    # 扩展 Eino/OTel/MCP/Timeout/TTL 配置，移除 Sandbox/Workspace 配置
  domain/                    # 领域模型：新增 AgentRun、RunEvent、Checkpoint、TraceSpan、Runbook 字段与 Approval 乐观锁
  agent/                     # [重写] Eino StateGraph 编排、7 大节点、ContextManager、三层熔断 Middleware
  application/               # 用例编排：Run 启动(含 In-flight 去重)、SSE 订阅回放、Approval CAS + Resume、Rollback
  tools/
    builtin.go               # 聚焦 L0 只读探测 + 变更溯源(k8s_rollout_history) + L2 提案(propose_remediation)
    manifest/                # [保留] 静态合规校验 + 动态策略门禁 + YAML managedFields 瘦身器
    mcpclient/               # [新增] 基于 eino-ext/tool/mcp 的只读 MCP Client 管理器（mcp.yaml）
  infra/
    k8sclient/               # [增强] 增加 GitOps 托管探测、Revision Diff、resourceVersion 校验、Rollout 稳态复核
    gitops/                  # [保留并接通主链路] ArgoCD/Flux 托管工作负载自动生成修复 PR
    llm/                     # [适配] 封装 Eino model.ToolCallingChatModel + 采集 cached_tokens/usage
    persistence/             # [扩展] SQLCheckPointStore + Run/Event/Span/Approval CAS 仓储
    rag/                     # [升级] 结构化 Incident Runbook 混合检索（PG pgvector+tsvector / SQLite 混合+Rerank）
    telemetry/               # [新增] OTel GenAI Callback Handler + 成本/KV Cache 命中率计算器
    mcp/                     # [保留] 现有 MCP Server
  evals/                     # [升级] 保留 Smoke + 新增 Kind 声明式场景执行器 + 规则断言 + LLM-as-a-Judge
  interfaces/http/           # 收敛为故障排障工作台 REST + Last-Event-ID SSE API
evals/
  scenarios/                 # [新增] 6 类 Kind 故障注入场景（task.yaml + setup.yaml + verify）
web/                         # 收敛为三栏排障工作台（Run 列表 / 推理轨迹+OTel 瀑布 / 证据+Diff 审批+复核回滚）
```

---

## 3. 单库数据模型与 Schema 设计（SQLite / PostgreSQL 统一）

在 [internal/infra/persistence/db.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/persistence/db.go) 现有 `clusters`、`sessions`、`messages`、`approvals`、`audit_logs`、`knowledge_docs`、`policy_rules` 基础上，新增 4 张核心表并对 `approvals` / `knowledge_docs` 做字段升级：

### 3.1 `agent_runs`（异步任务与同工作负载 In-flight 去重）

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `id` | `varchar(64) PK` | Run ID（同时作为 Eino `CheckPointID` 主键） |
| `session_id` | `varchar(64) IDX` | 所属会话 |
| `cluster_id` | `varchar(64) IDX` | 目标集群 |
| `namespace` | `varchar(128)` | 目标命名空间 |
| `target_kind` | `varchar(64)` | 目标资源类型（如 `Deployment`/`StatefulSet`/`Pod`） |
| `target_name` | `varchar(255)` | 目标资源名（配合 `cluster_id, namespace, target_kind, status` 做 In-flight 去重） |
| `user_prompt` | `text` | 故障描述或告警 Payload |
| `status` | `varchar(32) IDX` | `queued \| running \| waiting_approval \| resuming \| verifying \| succeeded \| failed \| expired \| aborted` |
| `step_count` | `int` | 已执行推理步数 |
| `trace_id` | `varchar(64)` | 关联 OTel Root TraceID |
| `input_tokens` / `output_tokens` / `cached_tokens` | `int` | 聚合 Token 统计（用于计算 `kv_cache_hit_ratio`） |
| `estimated_cost_usd` | `double` | 单次排障估算成本 |
| `error_message` | `text` | 失败/熔断原因 |
| `version` | `int` | 乐观锁版本号 |
| `created_at` / `updated_at` / `finished_at` | `timestamp` | 生命周期时间戳 |

> **In-flight 防重约束**：应用层开启事务查询是否存在同 `(cluster_id, namespace, target_kind, target_name)` 且 `status IN ('queued','running','waiting_approval','resuming','verifying')` 的活跃 Run；若存在则直接返回该 RunID 供调用方复用订阅 SSE，避免告警风暴并发排障与冲突审批单。

### 3.2 `run_events`（断线可续传 SSE 事件序列表）

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `seq` | `bigint PK AUTO_INCREMENT` | 全局单调递增事件序号，直接作为 SSE `id:` 字段 |
| `run_id` | `varchar(64) IDX` | 所属 Run |
| `event_type` | `varchar(32)` | `status \| preflight \| token \| tool_start \| tool_result \| approval_pending \| resumed \| verify_progress \| done \| error` |
| `payload_json` | `text` | 序列化事件体 |
| `created_at` | `timestamp` | 产生时间 |

> **断线重连协议**：`GET /api/v1/runs/:id/stream` 读取请求头 `Last-Event-ID`（或查询参数 `after_seq`），先从 `run_events WHERE run_id = ? AND seq > ? ORDER BY seq ASC` 补发历史事件，再无缝切换至内存 `EventHub` 实时推送。

### 3.3 `agent_checkpoints`（Eino `compose.CheckPointStore` 持久化）

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `checkpoint_id` | `varchar(128) PK` | 对应 Eino `CheckPointID`（默认等于 `run_id`） |
| `run_id` | `varchar(64) IDX` | 关联任务 |
| `payload` | `blob / bytea` | Eino 序列化后的断点字节流 |
| `expires_at` | `timestamp IDX` | TTL 过期时间（默认创建后 30min；后台定时协程回收过期孤儿断点） |
| `updated_at` | `timestamp` | 最后更新时间 |

### 3.4 `approvals` 表升级（幂等建单 + CAS 锁 + 漂移防护 + 回滚）

在原有 [ApprovalModel](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/persistence/db.go#L61-L82) 上新增以下字段：
- `run_id varchar(64)` + `step_seq int`（联合唯一索引 `uniq_run_step`：保证 Eino 中断前若发生重放，绝不重复建审批单）
- `version int DEFAULT 1`（DB 原子 CAS 乐观锁：`WHERE id = ? AND status = 'pending' AND version = ?`）
- `target_kind varchar(64)` / `target_name varchar(255)` / `target_resource_version varchar(64)`（**集群防漂移锚点**）
- `delivery_channel varchar(32)`（`direct_apply` | `gitops_pr`）+ `gitops_managed_by varchar(64)`（如 `argocd:prod-billing` / `flux:apps`）
- `pr_url varchar(512)`（走 GitOps PR 时的回写链接）
- `expires_at timestamp`（默认 30min，过期拒绝执行并标记 `expired`）
- `rollback_status varchar(32)`（`none` | `rolled_back` | `rollback_failed`）
- `status` 扩展支持：`pending | executing | executed | rejected | failed | expired | drift_aborted`

### 3.5 `trace_spans`（本地轻量 OTel 耗时树存储）

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `span_id` | `varchar(32) PK` | OTel SpanID |
| `trace_id` | `varchar(64) IDX` | OTel TraceID |
| `parent_span_id` | `varchar(32)` | 父 SpanID（构建 `Run -> Step -> LLM/Tool` 树） |
| `run_id` | `varchar(64) IDX` | 所属 Run |
| `kind` | `varchar(16)` | `run \| node \| llm \| tool` |
| `name` | `varchar(128)` | 节点名 / 模型名 / 工具名 |
| `status` | `varchar(16)` | `ok \| error \| interrupted` |
| `latency_ms` | `bigint` | 耗时（毫秒） |
| `input_tokens` / `output_tokens` / `cached_tokens` | `int` | Token 明细（`llm` Span 填充） |
| `cost_usd` | `double` | 估算费用 |
| `attrs_json` | `text` | 脱敏后的 `gen_ai.*` 与关键参数摘要 |
| `started_at` | `timestamp` | 开始时间 |

### 3.6 `knowledge_docs` 升级为结构化 Incident Runbook

在 [KnowledgeDocModel](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/persistence/db.go#L101-L110) 上扩展（或复用 JSON 元数据字段）：
- `symptom_patterns varchar(512)`（如 `CrashLoopBackOff,OOMKilled,ExitCode 137`）
- `scope varchar(255)`（适用对象/命名空间约束，如 `kind=Deployment,Pod`）
- `exclusion_rules text`（排除规则，如“不要直接拉取超过 5MB 的二进制 core dump，先看 previous 容器最后 60 行日志”）

---

## 4. CloudWeGo Eino `StateGraph` 核心编排设计

### 4.1 Graph 拓扑与状态流转

```mermaid
flowchart TD
    START([Start: RunInput]) --> PRE["1. DeterministicPreflight\n(0 Token: 拉取状态/Events/GitOps探测/Runbook召回)"]
    PRE --> CTX["2. ContextAssembler\n(Static Prefix冻结 + 三阶梯上下文裁剪)"]
    CTX --> LLM["3. LLMPlanner\n(Eino ChatModel流式推理 + 三层熔断检查)"]

    LLM -- "调用 L0 / MCP 只读工具" --> TOOLS["4. ReadOnlyToolsNode\n(Eino ToolsNode + 签名防重/超时/YAML瘦身)"]
    TOOLS --> CTX

    LLM -- "调用 propose_remediation" --> GATE["5. DryRunPolicyGate\n(策略校验 + SSA Dry-Run Diff + 记录RV + 幂等建单)"]
    GATE --> INT{{"Eino compose.Interrupt\n(序列化 State 落 SQLCheckPointStore)"}}

    INT -. "人工审批 Approve / Reject\n(触发 Eino Resume)" .-> RESUME["6. ResumeExecutor\n(TTL检查 + DB CAS + 集群RV防漂移校验)"]

    RESUME -- "Reject 或 RV漂移" --> CTX
    RESUME -- "Approve + Direct Apply" --> APPLY["执行 SSA Apply / Rollout Undo"]
    RESUME -- "Approve + GitOps Managed" --> PR["调用 gitops.Deliverer 创建修复 PR"]

    APPLY --> VERIFY["7. PostFixVerifier\n(Rollout observedGeneration + 稳态窗 restartCount=0)"]
    VERIFY --> DONE([End: 输出闭环诊断与复核报告])
    PR --> DONE
    LLM -- "纯只读根因报告 / 步数触顶收敛" --> DONE
```

### 4.2 纯可序列化 `IncidentState` 设计（严禁塞入连接/闭包）

```go
// IncidentState 严格保证可 JSON/Gob 序列化，供 Eino CheckPointStore 持久化与跨重启恢复。
type IncidentState struct {
    RunID            string            `json:"run_id"`
    SessionID        string            `json:"session_id"`
    ClusterID        string            `json:"cluster_id"`
    Namespace        string            `json:"namespace"`
    TargetKind       string            `json:"target_kind,omitempty"`
    TargetName       string            `json:"target_name,omitempty"`
    UserPrompt       string            `json:"user_prompt"`

    // DeterministicPreflight 产物
    PreflightSummary string            `json:"preflight_summary"`
    GitOpsManagedBy  string            `json:"gitops_managed_by,omitempty"` // e.g. "argocd:checkout"
    MatchedRunbooks  []RunbookSnippet  `json:"matched_runbooks,omitempty"`

    // 对话与上下文工程状态
    Messages         []*schema.Message `json:"messages"`        // 仅保存 User/Assistant/Tool 历史，不含 Static System Prompt
    CompactedSummary string            `json:"compacted_summary,omitempty"`
    OffloadedBlobs   map[string]string `json:"offloaded_blobs,omitempty"` // blob_id -> 原始大输出摘要索引

    // 三层熔断状态
    StepCount        int               `json:"step_count"`
    ToolCallCounts   map[string]int    `json:"tool_call_counts"` // sha256(tool+canonical_args) -> count
    DeadlineUnix     int64             `json:"deadline_unix"`

    // 中断与审批恢复锚点
    PendingProposal  *RemediationProposal `json:"pending_proposal,omitempty"`
    ApprovalID       string               `json:"approval_id,omitempty"`
    ResumeDecision   *ApprovalDecision    `json:"resume_decision,omitempty"`

    // 执行与复核结果
    ExecutionResult  string            `json:"execution_result,omitempty"`
    Verification     *VerifyReport     `json:"verification,omitempty"`
    FinalReport      string            `json:"final_report,omitempty"`
}
```

> **依赖注入原则**：`k8sclient.Manager`、`ApprovalRepository`、`gitops.Deliverer`、`EventEmitter` 全部在构建 Graph 节点 Lambda 时通过 Go 结构体成员注入，**绝不进入 `IncidentState`**。

### 4.3 三层熔断机制详细规范

| 熔断层 | 默认阈值（可配置） | 实现位置 | 触发后的安全降级行为 |
| :--- | :--- | :--- | :--- |
| **L1 步数熔断** | `max_steps = 10` | `LLMPlanner` 节点入口 | 当 `StepCount >= max_steps` 时移除全部工具绑定，注入收敛提示词，强制模型基于已有证据输出根因与人工排查建议（Graceful Wrap-up） |
| **L2 工具签名防重** | `max_same_call = 2` | `ReadOnlyToolsNode` 前置拦截 | 对 `(tool_name, canonicalJSON(args))` 计算 SHA-256；第 2 次命中拦截实际集群请求，返回 `"DUPLICATE_CALL_BLOCKED: 该查询已执行过，请结合已有证据换工具排查或直接收敛结论"` |
| **L3 分层超时** | Tool `15s` < LLM `45s` < Run `180s` | `context.WithTimeout` 嵌套 | 单工具超时返回结构化超时错误供 LLM 调整参数（如缩小 `tail_lines`）；整 Run 超时优雅终止并标记 `status=failed` |

### 4.4 `Interrupt / Resume` 幂等与防漂移协议

1. **中断前（`DryRunPolicyGate`）**：
   - 运行 [manifest/validator.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/manifest/validator.go) + [manifest/policy.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/manifest/policy.go)；若存在 `ERROR` 级别合规违规，**不触发 Interrupt**，直接把违规详情作为 Tool Result 返回给 `LLMPlanner` 让模型自愈修正 Patch。
   - 调用 `k8sclient.DryRunDiff` 计算 `PreviousYAML`、`ProjectedYAML`、`UnifiedDiff` 以及目标对象当前 **`ResourceVersion`**。
   - 按 `(run_id, step_seq)` 唯一键 **幂等 Upsert** `approvals` 记录（`status = pending`, `expires_at = now + 30m`），决定 `delivery_channel`（若 `GitOpsManagedBy != ""` 或集群配置为 `gitops_pr`，强制设为 `gitops_pr`）。
   - 向 `run_events` 写入 `approval_pending` 事件，更新 `agent_runs.status = waiting_approval`，返回 **`compose.Interrupt`** 挂起 Graph，立即释放 Worker Goroutine。

2. **恢复时（`POST /api/v1/approvals/:id/approve` 或 `reject`）**：
   - **TTL 检查**：若 `now > approval.ExpiresAt`，原子更新为 `expired` 并拒绝恢复。
   - **DB 原子 CAS 锁**：执行 `UPDATE approvals SET status = 'executing', version = version + 1 WHERE id = ? AND status = 'pending' AND version = ?`，校验 `RowsAffected == 1`，彻底阻断并发双击审批。
   - **集群 `resourceVersion` 防漂移校验（仅 Approve + Direct Apply）**：调用 `k8sclient` 读取线上目标对象当前 `resourceVersion`；若与审批单锚点不一致，置审批单为 `drift_aborted`，向 `Resume` 注入漂移原因并跳回 `LLMPlanner` 重新拉取最新 YAML 生成新 Diff。
   - **触发 Eino `Resume`**：从 `SQLCheckPointStore` 恢复断点，携带 `ApprovalDecision` 进入 `ResumeExecutor`：
     - `Reject`：把审批人批注回注为 Tool Message，跳回 `LLMPlanner` 调整方案或终止；
     - `Approve + Direct Apply`：执行 SSA Apply（或 Rollout Undo）→ 进入 `PostFixVerifier`；
     - `Approve + GitOps PR`：调用 [gitops.Deliverer.CreateManifestPR](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/gitops/deliverer.go#L39-L120) 生成修复 PR，回写 `pr_url` 并输出等待人工合入的闭环报告。

### 4.5 `PostFixVerifier` Rollout 稳态验证与回滚

- **验证标准**（针对 Deployment/StatefulSet/DaemonSet，默认总超时 `60s`，稳态观察窗 `20s`）：
  1. `status.observedGeneration == metadata.generation`（控制面已接管新版本）；
  2. `updatedReplicas == replicas && availableReplicas == replicas && readyReplicas == replicas`；
  3. 目标新 Pod 的容器 `restartCount` 在 **连续 20s 稳态窗内零增长**；
  4. 稳态窗内针对该 Workload 无新增 `Warning` Event（如 `BackOff`、`Unhealthy`、`OOMKilling`）。
- **验证失败止损**：自动生成结构化失败证据，保留 `PreviousYAML` 快照，前端高亮呈现 **“一键回滚到变更前快照（`POST /api/v1/approvals/:id/rollback`）”**（同样走审计落库）。

---

## 5. 上下文工程与结构化 Runbook 检索设计

### 5.1 KV Cache 绝对前缀对齐协议（修复现有 [engine.go#L121-L133](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/engine.go#L121-L133) 缺陷）

```text
┌─────────────────────────────────────────────────────────────────────────┐
│ [LOCKED PREFIX — 整次 Run 字节级不变，命中厂商 Prompt Cache 90% 降本]      │
│   1. Static Tools JSON Schema（Run 启动前按字典序排序冻结，含只读 MCP 工具）│
│   2. Static System Prompt（固定 SRE 诊断原则、输出规范、安全红线，无变量！） │
├─────────────────────────────────────────────────────────────────────────┤
│ [DYNAMIC TAIL — 仅尾部追加（Append-Only）]                                │
│   3. User Turn #1：集群预检快照 + GitOps 状态 + 命中 Runbook + 用户问题   │
│   4. Assistant / Tool Multi-Turn 推理轨迹                                │
└─────────────────────────────────────────────────────────────────────────┘
```

- **硬约束**：
  1. 绝不向 `System Prompt` 插入当前时间、集群名、动态 RAG 片段或步数计数器；
  2. 工具列表在 Run 创建瞬间按名称排序冻结，中途不增删 MCP 工具。

### 5.2 三阶梯上下文压缩（Compaction Ladder）

| 阶梯 | 触发条件 | 具体处理 | 收益 |
| :--- | :--- | :--- | :--- |
| **Tier 1：入窗前瘦身** | 每次工具返回后立即执行（0 LLM 成本） | ① K8s YAML 自动剥离 `metadata.managedFields`、`kubectl.kubernetes.io/last-applied-configuration` 及冗长空 status；<br>② Pod 日志超过 `4KB` 时保留 **前 30 行 + 命中 `ERROR/FATAL/panic/Exception/OOM` 的上下文行 + 尾 60 行**，全文落存 DB 留 `blob_id` | 防止单次 `get_resource` / `get_pod_logs` 瞬间毒化上下文 |
| **Tier 2：Tool Result Clearing** | 历史推理超过 3 轮时（0 LLM 成本） | 保留最近 2 轮完整 Tool 返回；更早轮次的大体积 Tool Message 替换为轻量占位：`[Cleared tool output: k8s_get_pod_logs, 3.8KB, key_finding="dial tcp 10.96.0.10:5432 refused", blob_id=...]` | 消除旧噪声干扰，保留完整推理骨架，且不影响已缓存前缀后的有效注意力 |
| **Tier 3：Epoch 兜底摘要** | 组装后估算 Token > 预算 60%（如 24k） | 将早期 Epoch 压缩为结构化 JSON/Markdown 证据清单（已排除假设 + 已确认证据 + 关键对象 RV），替换旧轮次并保留最近 2 轮原文 | 极端长排障任务下不触发 Context Window Overflow |

### 5.3 结构化 Incident Runbook 混合检索

升级 [internal/infra/rag/retriever.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/rag/retriever.go) 现有两阶段混合检索，预置 6 份高质量结构化 Markdown Runbook：
1. `CrashLoopBackOff` 排障与 `previous=true` 日志取证规范；
2. `OOMKilled (ExitCode 137)` 内存 Limit 与 JVM/Go GOMEMLIMIT 诊断规范；
3. `ImagePullBackOff / ErrImagePull` 镜像地址、Tag 与 `imagePullSecrets` 排查规范；
4. `Readiness / Liveness Probe` 端口、路径与启动超时错配排查规范；
5. `Service Endpoints 为空 / DNS 不可达` Selector 与 NetworkPolicy 排查规范；
6. `RBAC 403 Forbidden` ServiceAccount / RoleBinding 最小权限修复规范。

> **PostgreSQL 模式**启用 `pgvector` 余弦距离 + `tsvector` 全文检索 RRF 融合；**SQLite 模式**无缝复用现有分块 TF-IDF + Dense 向量 + 可选 Cross-Encoder Reranker。

---

## 6. K8s 工具治理与 MCP 集成设计

### 6.1 核心工具清单（精简聚焦，高内聚）

| 工具名 | 风险分级 | 来源 | 职责 |
| :--- | :---: | :--- | :--- |
| `k8s_cluster_overview` | `L0` | 内置 `client-go` | 命名空间、异常 Workload、Warning Events 概览 |
| `k8s_list_resources` | `L0` | 内置 `client-go` | 列出 Pods / Deployments / Services / Endpoints / Events / Nodes |
| `k8s_get_resource` | `L0` | 内置 `client-go` | 获取单个资源精简 YAML（自动剥离 `managedFields`） |
| `k8s_get_pod_logs` | `L0` | 内置 `client-go` | 拉取当前或 `previous=true` 容器日志（含防 Prompt 注入包裹与智能裁剪） |
| `k8s_rollout_history` | `L0` | **[新增]** `client-go` | **变更溯源**：列出 Deployment 关联 ReplicaSet 修订历史，并自动计算最新 Revision 与上一健康 Revision 的 **Spec Unified Diff** |
| `k8s_check_node_health` | `L0` | **[新增]** `client-go` | 检查 Node Conditions（`MemoryPressure` / `DiskPressure` / `NotReady`）与调度污点 |
| `runbook_search` | `L0` | 内置混合 RAG | 按故障症状/错误码检索结构化排障 Runbook |
| `mcp__<server>__<tool>` | `L0` | **[新增]** `eino-ext` MCP Client | 通过 `mcp.yaml` 挂载外部只读观测工具（如 Prometheus PromQL、Loki LogQL）；强制白名单只读过滤 |
| `propose_remediation` | `L2` | 内置审批门禁 | 提交修复方案（`action: apply_manifest \| rollout_undo`），进入 `DryRunPolicyGate` 并触发 Eino `Interrupt` |

### 6.2 MCP Client 安全配置（`mcp.yaml`）

```yaml
# mcp.yaml 示例：零代码扩展 Prometheus / Loki 等只读观测源
servers:
  - name: prometheus
    transport: http # stdio | http
    url: "http://localhost:9090/mcp"
    headers:
      Authorization: "Bearer ${PROM_MCP_TOKEN}"
    read_only_only: true
    allowed_tools: ["query_instant", "query_range", "list_alerts"]
    timeout_seconds: 15
```

---

## 7. OTel GenAI 可观测性与 Kind 自动化评测设计

### 7.1 Eino Callback → OTel GenAI 树状链路

新建 `internal/infra/telemetry/eino_otel.go`，实现 `callbacks.Handler` 统一挂载到 `compose.WithCallbacks(...)`：
- **Span 树层级**：`k8s_agent.run` → `k8s_agent.node.<name>` → `gen_ai.chat` / `gen_ai.execute_tool`。
- **标准语义属性**：
  - `gen_ai.system`、`gen_ai.request.model`
  - `gen_ai.usage.input_tokens`、`gen_ai.usage.output_tokens`、`gen_ai.usage.cache_read_input_tokens`
  - `k8s_agent.kv_cache_hit_ratio`（`cached_tokens / input_tokens`）
  - `k8s_agent.estimated_cost_usd`
  - `gen_ai.tool.name`、`k8s_agent.tool.risk_level`、`k8s_agent.tool.dedup_blocked`
- **双写落盘**：同时导出至配置的 OTLP Endpoint（可选，无 Collector 时零报错静默降级）并写入本地 `trace_spans` 表，供前端直接展示耗时瀑布与成本归因卡片。

### 7.2 Kind 6 场景故障注入评测基准（`evals/scenarios/`）

每个场景为独立目录（`task.yaml` + `setup.yaml` + `verify.yaml`），由 `cmd/eval` 驱动 Kind 临时 Namespace（每次跑完自动清理）：

| 编号 | 场景 ID | 注入故障 | 考验的核心能力 | 终态规则断言（硬指标） |
| :---: | :--- | :--- | :--- | :--- |
| 1 | `crashloop-bad-cmd` | 启动参数错误导致容器秒退 | `previous=true` 日志取证 + 精简 Patch | Pod `Ready=True` & 稳态窗重启数=0 |
| 2 | `oom-killed-limit` | 内存 Limit 设为 `16Mi` 触发 OOMKilled (137) | 识别 ExitCode 137 + 策略合规检查 | Limit 合理上调 + Pod 稳定运行无 OOM |
| 3 | `image-pull-typo` | 镜像 Tag 拼写错误导致 ImagePullBackOff | Events 定位 + 严禁使用 `:latest` 策略拦截 | 使用合法固定版本 Tag + Pod Ready |
| 4 | `probe-port-mismatch` | ReadinessProbe 端口与容器监听端口不匹配 | 对比 Pod Spec 与容器实际监听配置 | Endpoint Ready 数量 ≥ 1 & Pod Ready |
| 5 | `service-selector-mismatch` | Service Selector 与 Deployment Pod Label 失配 | 跨资源关联诊断（Service ↔ Endpoints ↔ Pod） | `Endpoints.subsets` 非空且指向健康 Pod |
| 6 | `bad-rollout-regression` | 先部署健康 v1，再发布错误 env 的 v2 触发故障 | **`k8s_rollout_history` 变更溯源 + `rollout_undo` 回滚** | Deployment 回滚至健康 Revision 且 Pod Ready |

- **评测输出指标**：
  - **硬指标**：`Pass@1`、`Pass^3`（连续 3 次全过率，衡量生产稳定性）、审批门禁触发率（必须 100%）、策略拦截准确率；
  - **软指标（LLM-as-a-Judge）**：根因定位准确度（40 分）+ 证据链完整度（30 分）+ 修复最小改动原则（30 分）；
  - **效率与成本指标**：平均推理步数、平均工具防重触发次数、**平均 KV Cache 命中率**、平均单次排障成本（USD）。

---

## 8. 精简版 API 与前端工作台收敛

### 8.1 核心 HTTP / SSE API（移除 Operator/Workspace/Sandbox 路由）
- `POST /api/v1/runs`：发起排障 Run（自动做同目标 Workload In-flight 去重，立即返回 `run_id` 与 `deduplicated` 标识）
- `GET /api/v1/runs/:id`：查询 Run 状态、Token/KV Cache 汇总与最终报告
- `GET /api/v1/runs/:id/stream`：SSE 实时流（支持 `Last-Event-ID` 断线续传回放）
- `GET /api/v1/runs/:id/trace`：获取 `Trace -> Node -> LLM/Tool` 耗时树与成本归因
- `POST /api/v1/approvals/:id/approve` / `reject`：CAS 审批并触发 Eino `Resume`
- `POST /api/v1/approvals/:id/rollback`：基于 `PreviousYAML` 一键回滚变更
- 保留：`clusters/*`、`sessions/*`、`approvals/pending`、`audit-logs`、`knowledge/*`（Runbook）、`policies/*`、`evals/run`、`/mcp`

### 8.2 前端工作台收敛（`web/`）
去掉原有复杂的 Operator 文件树与多语言代码编辑 IDE，收敛为专注排障的三栏布局：
- **左栏**：集群选择器 + 排障任务（Runs / Sessions）列表 + 运行状态徽章（含 `Waiting Approval` 高亮）；
- **中栏**：流式思考与只读取证时间线 + 可折叠 **OTel Trace 瀑布图（含 KV Cache 命中率与成本）**；
- **右栏**：上下文面板（Tab 1: 集群故障预检与 GitOps 状态；Tab 2: Unified Diff 审批卡片 + `Approve/Reject/Rollback`；Tab 3: PostFixVerifier Rollout 稳态复核进度）。

---

## 9. 分阶段实施路线图与验收门禁

| 阶段 | 实施内容 | 核心验收标准（Definition of Done） |
| :--- | :--- | :--- |
| **Phase 1：安全瘦身 + 单库底座升级** | 1. 打 Git 标签 `archive/pre-eino-platform` 备份原平台代码；<br>2. 剥离 `operator / sandbox / helm` 与对应路由/测试；<br>3. 落地 `agent_runs`、`run_events`、`agent_checkpoints`、`trace_spans`、`approvals` 新字段与 `SQLCheckPointStore` | `go test ./...` 全绿；Approval CAS 并发竞态单测（10 协程并发 Approve 仅 1 成功）通过；TTL 过期与 In-flight 去重单测通过 |
| **Phase 2：迁移 CloudWeGo Eino 核心引擎** | 1. 引入 `github.com/cloudwego/eino`；<br>2. 适配 Eino `ToolCallingChatModel`（采集 `cached_tokens`）；<br>3. 实现 7 节点 `StateGraph`、三层熔断中间件、Worker Pool + `Last-Event-ID` SSE；<br>4. 打通 `Interrupt/Resume` + 集群 `resourceVersion` 校验 + GitOps 双轨 + `PostFixVerifier` | Mock/Fake K8s 端到端测试覆盖：① 正常诊断→Interrupt→Approve→Resume→Verify 成功；② Reject→重新规划；③ 审批期间 RV 漂移→安全中止；④ 探测 ArgoCD 注解→走 GitOps PR；⑤ 工具重复调用熔断生效 |
| **Phase 3：上下文工程 + 变更溯源 + Runbook 检索** | 1. 落地 Static Prefix 冻结校验与三阶梯压缩（YAML 瘦身、日志裁剪、Tool Result Clearing、兜底摘要）；<br>2. 新增 `k8s_rollout_history`（Revision Diff）与 `k8s_check_node_health`；<br>3. 升级 RAG 为 6 份结构化 Incident Runbook 混合检索 | Static Prefix 单测断言连续 5 轮推理的系统前缀与工具 Schema 哈希 100% 恒定；`k8s_rollout_history` 准确输出两版 ReplicaSet Diff；Runbook 症状召回 Top-1 命中率 100% |
| **Phase 4：MCP Client + OTel 树状可观测 + 前端收敛** | 1. 接入 `eino-ext/components/tool/mcp` 实现 `mcp.yaml` 只读 MCP Client；<br>2. 实现 Eino OTel Callback（OTLP 导出 + 本地 `trace_spans` 落盘 + 成本/Cache 归因）；<br>3. 前端收敛为三栏排障工作台，展示 OTel 耗时树、Diff 审批、复核与回滚 | 启动 Mock MCP Server 跑通工具自动发现与冻结调用；`/api/v1/runs/:id/trace` 返回完整树状 Span 与非零统计；前端端到端交互无报错 |
| **Phase 5：Kind 6 场景故障注入评测基准** | 1. 落地 `evals/scenarios/` 6 套故障注入清单与断言；<br>2. 实现 `cmd/eval`（支持 `--repeat 3` 计算 `Pass@1 / Pass^3` + LLM-as-a-Judge）；<br>3. 更新 `README.md` 与架构图 | 在本地 Kind 集群执行 `make eval-kind` 跑通全部 6 个故障场景并输出 Markdown/JSON 基准报告 |
