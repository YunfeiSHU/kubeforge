# KubeForge Incident Agent — 分阶段改造留痕日志

> 本文档按小阶段持续记录每次主控验收、DS 会话追踪、核心变更、验证命令输出与对应 Git Commit，保证每一步可追溯、可回滚。
> 架构设计依据：[eino-k8s-incident-agent-design.md](file:///c:/Users/79042/Desktop/k8s-oprerator/docs/eino-k8s-incident-agent-design.md)

---

## 阶段总览

| 阶段 | 名称 | 状态 | Commit / Tag | 验收结论 |
| :--- | :--- | :---: | :--- | :--- |
| **Phase 0** | Git 基线建仓、备份标签与设计 RFC 落盘 | ✅ Done | `archive/pre-eino-platform` | 基线 `go test ./...` 全绿 |
| **Phase 1A** | 仓库安全瘦身（剥离 Operator/Sandbox/Helm，保留 GitOps） | ✅ Done | `6614646` | `go build` & `go test -count=1 ./...` 11/11 包全绿 |
| **Phase 1B** | 单库底座升级（Runs/Events/CheckPointStore/Spans/CAS Approval） | ✅ Done | `b02d46c` | `-race` 6 组并发/幂等单测 + 全库 12/12 包全绿 |
| **Phase 2A** | 引入 CloudWeGo Eino、LLM 适配与 7 节点 StateGraph 核心编排 | ✅ Done | `feat(phase-2a)` | `-race` 14 组 Eino 图/中断恢复/熔断单测 + 全库 12/12 包全绿 |
| **Phase 2B** | Interrupt/Resume 审批闭环、集群 RV 漂移校验、GitOps 双轨与 PostFixVerifier | 🔄 In Progress | — | — |
| **Phase 3** | KV Cache Static Prefix + 三阶梯上下文压缩 + 变更溯源工具 + Runbook 混合检索 | ⏳ Pending | — | — |
| **Phase 4** | MCP Client（`eino-ext`）+ OTel GenAI Callback 可观测 + 三栏前端收敛 | ⏳ Pending | — | — |
| **Phase 5** | Kind 6 场景故障注入评测基准（`Pass@1 / Pass^3` + LLM-as-a-Judge） | ⏳ Pending | — | — |

---

## Phase 0：Git 基线建仓与备份留痕
- **时间**：2026-12-23
- **执行者**：主控（Antigravity）
- **核心动作**：
  - 写入架构设计 RFC：[eino-k8s-incident-agent-design.md](file:///c:/Users/79042/Desktop/k8s-oprerator/docs/eino-k8s-incident-agent-design.md)
  - 初始化 Git 仓库，提交改前完整代码基线，并创建备份标签 `archive/pre-eino-platform`
- **基线验证**：
  - 命令：`go test ./...`
  - 结果：14/14 测试包全绿（`agent`, `config`, `evals`, `gitops`, `k8sclient`, `llm`, `mcp`, `rag`, `sandbox`, `http`, `helm`, `manifest`, `operator`, `crypto`, `safepath`）

---

## Phase 1A：仓库安全瘦身（剥离非主线平台模块，保留 GitOps）
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=f585887d-061b-4009-acd6-a3841136aa25`, `taskKey=PHASE-1A-SLIMDOWN`, `effort=high`）+ 主控白盒验收与提交
- **核心动作**：
  - 主控 `git rm` 移除已备份于 `archive/pre-eino-platform` 的 11 个非主线文件（`internal/tools/operator/*`、`internal/infra/sandbox/*`、`internal/tools/helm/*`、`internal/application/workspace.go`、`deploy/docker/Dockerfile.sandbox`），完整保留 `internal/infra/gitops/`。
  - DS 清理 20 个 Go 后端文件与配置（`cmd/server`、`cmd/mcp`、`config.yaml`、`internal/config`、`internal/application/service.go`、`internal/interfaces/http/router.go`、`internal/agent/*`、`internal/tools/builtin.go`、`internal/infra/llm/client.go`、`internal/infra/mcp/server.go`、`internal/evals/*`），移除 `/api/v1/workspace/*` 路由及 `OperatorCoder` / `Helm` / `Sandbox` 依赖，收敛角色为 `ClusterInspector` + `ManifestEngineer`。
- **主控白盒验收**：
  - 边界审查：`git status --short` 确认 `web/`、`docs/`、`internal/infra/gitops/` 零越界改动。
  - 实测命令：`go build ./...` && `go test -count=1 ./...`
  - 结果：11/11 测试包全绿（`agent`, `config`, `evals`, `gitops`, `k8sclient`, `llm`, `mcp`, `rag`, `http`, `manifest`, `crypto`, `safepath`）。

---

## Phase 1B：单库底座升级（Runs / Events / CheckPointStore / TraceSpans / CAS Approval）
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=7e726794-fcf3-4c4a-86fc-0223f1e2a665`, `taskKey=PHASE-1B-STORAGE`, `effort=high`）+ 主控白盒验收与提交
- **核心动作**：
  - 领域层新增 `internal/domain/incident.go`，扩展 `internal/domain/models.go` 与 `internal/domain/phase3.go`：定义 `AgentRun`、`RunEvent`、`TraceSpan`、Eino 签名兼容的 `CheckPointStore` 接口、Approval 乐观锁 CAS / 幂等建单 / TTL 过期 / 集群 `target_resource_version` 锚点及 Runbook 结构化字段。
  - 持久化层升级 `db.go` / `store.go` / `phase3.go`，新增 `incident_store.go`、`checkpoint_store.go`、`incident_store_test.go`：SQLite 开启 WAL + `busy_timeout=5000`，`approvals` 使用 NULL 安全的 `(run_id, step_seq)` 联合唯一索引，实现 `CreateOrFindActiveRun`、`TransitionApprovalStatusCAS`、`SQLCheckPointStore`（30min 默认 TTL）。
- **主控白盒验收**：
  - 边界审查：`git status --short` 确认仅触碰 `internal/domain/` 与 `internal/infra/persistence/`。
  - 实测命令：`go test -race -count=1 -v ./internal/infra/persistence/...` && `go build ./...` && `go test -count=1 ./...`
  - 结果：`TestApprovalStatusCASConcurrentRace`（10 协程并发 CAS 仅 1 胜出）、`TestApprovalUpsertIdempotencyAndExpiry`、`TestInFlightRunDeduplication`、`TestRunEventReplayAfterLastEventID`、`TestSQLCheckPointStore`、`TestTraceSpanTreeAndStructuredRunbook` 全绿；全库 12/12 包全绿。

---

## Phase 2A：CloudWeGo Eino 7 节点 StateGraph 核心编排与三层熔断
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=bbf5f6bf-91ce-4e70-887a-6890f0745540`, `taskKey=PHASE-2A-EINO-GRAPH`, `effort=high`，270k 触发主控浓缩止损接管验收）+ 主控白盒验收与提交
- **核心动作**：
  - 引入 `github.com/cloudwego/eino v0.9.24`。
  - 升级 `internal/infra/llm/client.go` 解析 OpenAI `prompt_tokens_details.cached_tokens` 与 DeepSeek `prompt_cache_hit_tokens`；新增 `eino_adapter.go` 将 `Provider` 适配为 Eino `model.ToolCallingChatModel`。
  - 新增 `internal/agent/incident_state.go`（纯可序列化 State + `schema.RegisterName`）、`incident_deps.go`、`incident_graph.go`（7 节点 `compose.StateGraph` + `WithGenLocalState` + `WithCheckPointStore` + `StatefulInterrupt`/`ResumeWithData` + 三层熔断 + 静态前缀冻结）、`incident_graph_test.go`。
- **主控白盒验收**：
  - 结构审查：确认 7 节点真实 Eino Graph 拓扑（`preflight` / `context_assemble` / `llm_planner` / `readonly_tools` / `policy_gate` / `resume_exec` / `postfix_verify`），Static System Prompt 零动态变量。
  - 实测命令：`go test -race -count=1 ./internal/infra/llm/... ./internal/agent/...` && `go build ./...` && `go test -count=1 ./...`
  - 结果：14 组核心单测（含跨实例重启恢复、审批拒绝自愈、RV 漂移中止、GitOps 双轨、三层熔断、策略违规自愈、回滚快照、Rollout Undo）+ `-race` + 全库 12/12 包全绿。
