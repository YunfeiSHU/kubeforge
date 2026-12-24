# KubeForge Incident Agent

第一次阅读建议从[项目导读：需求、系统架构与排障业务流程](docs/project-guide.zh-CN.md)开始。

KubeForge Incident Agent 是一个面向 Kubernetes 生产故障的 **CloudWeGo Eino 7 节点 StateGraph 诊断与受控修复闭环 Agent**：
自动完成 **确定性预检 → ReAct 证据链推理与变更溯源 → 修复方案与 Dry-Run Diff → Eino `Interrupt` 人工审批 → 审批放行后 `Resume` 双轨交付（Direct Apply / GitOps PR） → Rollout 稳态复核与受控回退**，并内置 **Kind 6 场景故障注入评测基准**、**规则终态断言** 与 **LLM-as-a-Judge**。

## 核心架构

- **Eino 7 节点 StateGraph 编排**：`DeterministicPreflight → ContextAssembler → LLMPlanner → ReadOnlyToolsNode → DryRunPolicyGate → ResumeExecutor → PostFixVerifier`，原生 `compose.Interrupt / Resume` + `SQLCheckPointStore` 断点持久化。
- **三层熔断**：L1 步数预算、L2 工具签名 SHA-256 防重、L3 Tool/LLM/Run 分层超时。
- **KV Cache 友好上下文工程**：Static Prefix（系统 Prompt + 冻结工具 Schema）字节级恒定；三阶梯压缩（YAML/日志瘦身 → Tool Result Clearing → 兜底摘要）；结构化 Incident Runbook 混合检索。
- **极简单库持久化**：本地零配置纯 Go **SQLite**，生产无缝切换 **PostgreSQL 16 + `pgvector` + `tsvector`**；会话、Checkpoint、审批单、事件流、Trace、Runbook 共享 ACID 事务。
- **高危变更防线**：静态合规 + 动态策略门禁、Server-Side Apply Dry-Run Unified Diff、审批单 TTL + DB 乐观锁 CAS、集群 `resourceVersion` 防漂移校验、`PreviousYAML` 回滚快照。
- **GitOps 双轨交付**：自动嗅探 Argo CD / Flux 托管工作负载；托管资源强制走 PR，避免与 Self-Heal 冲突。
- **只读 MCP Client 与 OTel GenAI**：通过 `mcp.yaml` 挂载外部只读观测源（Prometheus / Loki）；Eino Callback 生成 `k8s_agent.run → node → gen_ai.chat/tool` 树状 Trace，采集 `cached_tokens`、KV Cache 命中率与成本，本地 `trace_spans` + 可选 OTLP 双写。
- **Web 三栏排障工作台**：Run 列表、实时 SSE 推理轨迹与 OTel 瀑布图、证据 / Diff 审批 / 复核回滚面板。

## Kind 6 场景故障注入评测基准

`evals/scenarios/` 中提供 6 类声明式 Kind 故障场景（`task.yaml` + `setup.yaml`），每个场景在隔离临时 Namespace `eval-<id>-<rand>` 中注入故障，自动放行合规审批单触发 `Resume + Verify`，执行终态规则断言（`pod_ready`、`endpoints_non_empty`、`approval_triggered`、`policy_clean`）与 LLM-as-a-Judge（根因 40 + 证据链 30 + 最小改动 30），最后 `defer` 清理 Namespace：

| 场景 ID | 注入故障 | 核心能力 | 终态断言 |
| :--- | :--- | :--- | :--- |
| `crashloop-bad-cmd` | 错误启动命令导致 `CrashLoopBackOff` | `previous=true` 日志取证 + 精简 Patch | Pod Ready=True 且稳定运行 |
| `oom-killed-limit` | 内存 Limit `16Mi` 触发 `OOMKilled` / 137 | ExitCode 137 识别与资源合规 | Limit 合理上调且 Pod Ready |
| `image-pull-typo` | 镜像 Tag 拼写错误触发 `ImagePullBackOff` | Events 定位 + 固定 Tag 策略 | 合法固定版本 Tag 且 Pod Ready |
| `probe-port-mismatch` | ReadinessProbe 端口与容器监听端口失配 | Pod Spec 与监听端口比对 | Pod Ready 且 Endpoints 可用 |
| `service-selector-mismatch` | Service Selector 与 Pod Label 失配 | Service ↔ Endpoints ↔ Pod 关联诊断 | Endpoints 非空且指向健康 Pod |
| `bad-rollout-regression` | 健康 v1 后发布错误 env 的 v2 | `k8s_rollout_history` 溯源 + `rollout_undo` | 回滚健康 Revision 且 Pod Ready |

评测指标：`Pass@1`、`Pass@k`、`Pass^k`（连续 k 次全通过率）、审批门禁触发率、平均步数、平均 KV Cache 命中率、平均单次成本（USD）；无真实 LLM Provider 时 Judge 自动降级为确定性关键词兜底并标记 `judge_mode: "heuristic_fallback"`。

```bash
# 仅校验 6 个场景并打印执行计划（不连接集群）
go run ./cmd/eval --dry-run
# 等价 Makefile 入口
make eval-dry-run

# 在本地 Kind 集群执行全量场景（repeat=3 计算 Pass@1 / Pass^3）并输出报告
go run ./cmd/eval --repeat 3 \
  --kubeconfig ~/.kube/config --context kind-kind \
  --output-md bin/eval-report.md --output-json bin/eval-report.json
make eval-kind EVAL_CONTEXT=kind-kind EVAL_KUBECONFIG="$HOME/.kube/config"
```

若评测进程无 Docker 套接字权限，可由宿主 Kind 命令传递临时导出。PowerShell 示例使用同一个专用集群，评测入口还会校验本地回环地址及控制平面节点身份。

```powershell
kind get kubeconfig --name kf-test | .\bin\kubeforge-eval.exe --kind-export-stdin --context kind-kf-test --kubeconfig .\bin\kf-test.kubeconfig --repeat 3 --output-md bin/eval-report.md --output-json bin/eval-report.json
```

### 验收与变更限制

- 故障清单按 KubeForge 自管资源初始化，使用相同的 SSA field manager，不允许强制接管其他控制器拥有的字段。外部托管对象需另做冲突与 GitOps 验收。
- 真实评测需要本机独立 Kind 集群、显式上下文和 kubeconfig。评测器核对 Kind 导出的 API 地址和 CA，使用 Kind 管理凭据创建隔离命名空间、故障资源和 RBAC。Agent 仅使用本轮命名空间的短期令牌。请仅运行可信的场景清单。
- `kind-v2` 报告的 `passed` 由故障观测、合规审批执行、运行终态、复核及资源规则共同决定，清理失败也计为失败。`combined_passed` 另要求 Judge 通过。新旧报告不可直接混算。直接执行编译出的 eval 程序时，退出码 0 表示全部通过，1 表示存在失败或缺失试验，2 表示参数、初始化或报告错误。
- 审批写入限单个已存在的命名空间对象。旧审批缺少 UID 或版本时请重新提案。GitOps 创建 PR 后状态为 `awaiting_merge`，合并和同步需另行确认。快照回滚限已执行的 Direct Apply，要求当前对象与原预演结果相符。回滚失败后请重新诊断。
- MCP 只注册 `allowed_tools` 显式列出且通过只读筛选的工具。设置 `read_only_only: false` 的服务器不会向 L0 暴露工具。外部服务仍需配置只读凭据。

## 快速开始

```bash
# 1. 启动后端（默认零配置 SQLite + 内置 Demo Provider；配置 KF_LLM_API_KEY 后接入真实模型）
go run ./cmd/server

# 2. 启动前端三栏排障工作台
cd web && npm install && npm run dev

# 3. 可选：切换 PostgreSQL + pgvector
docker compose -f deploy/docker/docker-compose.yaml up -d
# KF_DB_DRIVER=postgres KF_DB_DSN=postgres://kubeforge:kubeforge@localhost:5432/kubeforge?sslmode=disable
```

服务默认监听 `http://127.0.0.1:8080`，前端工作台访问 `http://localhost:5173`。

## 目录结构

```text
cmd/server/               # HTTP/SSE 服务入口（Worker Pool + 优雅停机）
cmd/mcp/                  # 独立 Stdio MCP Server 入口
cmd/eval/                 # Kind 故障注入评测 CLI（--dry-run / --repeat / Markdown+JSON 报告）
internal/agent/           # Eino 7 节点 StateGraph、ContextManager、三层熔断
internal/application/     # Run 编排、审批 CAS + Resume、Rollback、SSE 事件中枢
internal/evals/           # 场景加载、规则断言、LLM-as-a-Judge、KindRunner、统计报告
internal/domain/          # 领域实体与仓储接口
internal/tools/           # L0 只读工具、变更溯源、propose_remediation、MCP Client
internal/infra/           # 持久化、k8sclient、GitOps、MCP、OTel GenAI、RAG
internal/interfaces/http/ # REST + Last-Event-ID SSE API
evals/scenarios/          # 6 类 Kind 声明式故障注入场景
pkg/                      # AES-256-GCM、Unified Diff 等通用库
web/                      # React + TypeScript 三栏排障工作台
deploy/docker/            # Dockerfile 与 PostgreSQL(pgvector) Compose
```

## 测试与构建

```bash
go test -race -count=1 -v ./internal/evals/...
go test -count=1 ./...
go build ./...
make build-all            # 构建 server / mcp / eval 与前端
```
