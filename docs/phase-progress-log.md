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
| **Phase 2A** | 引入 CloudWeGo Eino、LLM 适配与 7 节点 StateGraph 核心编排 | ✅ Done | `1774569` | `-race` 14 组 Eino 图/中断恢复/熔断单测 + 全库 12/12 包全绿 |
| **Phase 2B** | Interrupt/Resume 审批闭环、集群 RV 漂移校验、GitOps 双轨与 PostFixVerifier | ✅ Done | `d05bb31` | `-race` K8s 稳态/GitOps + HTTP 并发审批/SSE 回放全绿 + 全库 12/12 包全绿 |
| **Phase 3** | KV Cache Static Prefix + 三阶梯上下文压缩 + 变更溯源工具 + Runbook 混合检索 | ✅ Done | `84217b8` | `-race` 上下文三阶梯 + Revision Diff + 6 类 Runbook Top-1 100% 命中 |
| **Phase 4A** | MCP Client（`eino-ext`）+ OTel GenAI Callback 树状可观测与成本归因 | ✅ Done | `0493a30` | `-race` MCP HTTP Mock/写拦截 + OTel 父子 Span 树/成本归因 + 全库 14/14 包全绿 |
| **Phase 4B** | 前端收敛为三栏故障排障工作台（含 OTel 耗时树、Diff 审批与回滚） | ✅ Done | `2143b28` | `npm run build` 2.59s 零错误 + 真实 Go/DeepSeek/Playwright E2E 全绿（71.2% KV Cache 命中 / 21 Spans） |
| **Phase 5** | Kind 6 场景故障注入评测基准（`Pass@1 / Pass^3` + LLM-as-a-Judge） | ✅ Done | `feat(phase-5)` | `-race` 8 组评测单测 + `cmd/eval --dry-run` 6 场景校验 + 全库 14/14 包全绿 |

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

---

## Phase 2B：K8s 稳态复核、异步 Worker、`Last-Event-ID` SSE 与 CAS 审批恢复/回滚
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=38872f06-ebae-4a79-8398-bf4b3241fc9a`, `taskKey=PHASE-2B-RUNTIME-HTTP`, `effort=high`，260k 触发主控浓缩止损接管验收）+ 主控白盒验收与提交
- **核心动作**：
  - 持久化层为 `ApprovalRequest` / `ApprovalModel` 补齐 `InterruptID` 持久化，确保跨进程重启后精准恢复 Eino 中断点。
  - 新增 `internal/infra/k8sclient/incident.go` 及 `incident_test.go`：实现 `DetectGitOpsOwner`（Argo CD / Flux）、`StripNoisyManifestFields`、`GetResourceVersion`、`DryRunDiffWithMetadata`、`RolloutUndo`、`VerifyWorkloadSteadyState`。
  - 新增 `internal/application/incident_service.go` 与 `incident_adapters.go`：实现 `RunEventHub`（DB 持久化 + `Last-Event-ID` 回放 + 实时扇出）、Worker Pool 异步运行、同工作负载 In-flight 去重、CAS 审批 Resume、一键回滚 `RollbackApproval` 与后台 TTL 清理协程。
  - 升级 `internal/interfaces/http/router.go` 与 `cmd/server/main.go`：接入 `/api/v1/runs/*`（含 `Last-Event-ID` SSE 与 `/trace`）和 `/api/v1/approvals/:id/rollback`，完成全链路装配；新增 `internal/interfaces/http/incident_runs_test.go`。
- **主控白盒验收**：
  - 清理临时 `.gocache/`，核查边界无越界改动（`web/`、`docs/`、`internal/infra/gitops/` 完好）。
  - 实测命令：`go test -race -count=1 -v -timeout 90s ./internal/infra/k8sclient/... ./internal/interfaces/http/...` && `go build ./...` && `go test -count=1 ./...`
  - 结果：`TestDetectGitOpsOwner`、`TestStripNoisyManifestFields`、`TestVerifyWorkloadSteadyStateSuccess`、`TestVerifyWorkloadSteadyStateFailsOnRestartCountIncrease`、`TestIncidentRunInFlightDeduplication`、`TestIncidentRunStreamLastEventIDReplay`、`TestIncidentInterruptConcurrentApproveOnlyOneWinsAndResumes`、`TestIncidentApprovalRollbackWritesStatusAndAudit` 及全库 12/12 包全绿。

---

## Phase 3：KV Cache Static Prefix 守卫、三阶梯上下文压缩、变更溯源与结构化 Runbook 检索
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=98cf2a7f-0587-4f3a-b428-6891dc8a68bb`, `taskKey=PHASE-3-CONTEXT-ROLLOUT-RUNBOOK`, `effort=high`，经主控 1 次纠偏推进 + 2 处 1 行编译收尾）+ 主控白盒验收与提交
- **核心动作**：
  - 新增 `internal/agent/context_manager.go` 及 `context_manager_test.go` 并接入 `incident_graph.go`：实现 `ComputeStaticPrefixHash` 冻结守卫、Tier 1（YAML 瘦身 + >4KB 日志头尾与报错行智能裁剪 + `OffloadedBlobs` 索引）、Tier 2（保留最近 2 轮完整工具输出的 Tool Result Clearing）、Tier 3（超 60% 预算触发 Epoch 兜底摘要）。
  - 新增 `internal/infra/k8sclient/rollout_history.go` 及 `rollout_history_test.go`：实现 `RolloutHistoryWithDiff`（提取 Deployment 关联 ReplicaSets 并计算新旧 Revision PodTemplateSpec Unified Diff）与 `CheckNodeHealth`；在 `internal/tools/builtin.go` 注册 `k8s_rollout_history`、`k8s_check_node_health`、`runbook_search` 并同步至 `incident_adapters.go`。
  - 升级 `internal/infra/rag/retriever.go` 与 `retriever_test.go`：预置 6 份结构化 K8s 故障排障 Runbook（含 `SymptomPatterns`、`Scope`、`ExclusionRules`），强化症状词高权重混合召回。
- **主控白盒验收**：
  - 实测命令：`go test -race -count=1 -v -timeout 90s ./internal/agent/... ./internal/infra/k8sclient/... ./internal/infra/rag/...` && `go build ./...` && `go test -count=1 ./...`
  - 结果：`TestStaticPrefixHashConstantAcrossFiveRounds`、`TestTier1SmartTrimLogAndOffloadBlob`、`TestTier2ToolResultClearingKeepsRecentTwoRounds`、`TestTier3EpochCompactionOverSixtyPercentBudget`、`TestRolloutHistoryWithDiffProducesRevisionDiff`、`TestCheckNodeHealthDetectsMemoryPressureNode`、`TestStructuredIncidentRunbookTop1Recall`（6/6 场景 Top-1 命中率 100%）+ `-race` + 全库 12/12 包全绿。

---

## Phase 4A：只读 MCP Client 聚合与 OTel GenAI 树状可观测
- **时间**：2026-12-23
- **执行者**：DS Worker（初窗 `fe62e43b` 落盘 `config` + `telemetry`，345k 触发主控零 Token `dsh_condense_handoff` 换干净新窗 `b997f297-c4ff-49c8-aa7b-864c9ae69c12`, `taskKey=PHASE-4A-MCP-OTEL-CONT`, `effort=high`，97/97 工具零失败完成）+ 主控白盒验收与提交
- **核心动作**：
  - 扩展 `internal/config/config.go` 与 `config.yaml` 增加 `telemetry` 与 `mcp_client` 配置（缺省静默降级）。
  - 新增 `internal/tools/mcpclient/manager.go` 及 `manager_test.go`：基于 `mark3labs/mcp-go` + `eino-ext/components/tool/mcp` 解析 `mcp.yaml`，支持 `${ENV}` 展开、`read_only_only` 写操作动词拦截、`allowed_tools` 白名单过滤与 `mcp__<server>__<tool>` 命名空间隔离。
  - 新增 `internal/infra/telemetry/otel.go`、`eino_callback.go`、`telemetry_test.go`：实现 Eino Callback 自动串联 `k8s_agent.run -> k8s_agent.node.* -> gen_ai.chat / gen_ai.execute_tool` 树状 Span，记录 `gen_ai.usage.cache_read_input_tokens`、`k8s_agent.kv_cache_hit_ratio`、`k8s_agent.estimated_cost_usd` 并双写 OTLP 与本地 `trace_spans` 表。
  - 接通 `incident_graph.go`、`incident_service.go`、`cmd/server/main.go`，自动回写 `TraceID` 与 `EstimatedCostUSD`。
- **主控白盒验收**：
  - 实测命令：`go test -race -count=1 -v -timeout 90s ./internal/tools/mcpclient/... ./internal/infra/telemetry/...` && `go build ./...` && `go test -count=1 ./...`
  - 结果：`TestManagerLoadsHTTPMockServerAndInvokesTool`、`TestManagerDefaultsReadOnlyAndAppliesAllowedWhitelist`、`TestEinoOTelCallbackBuildsSpanTreeAndPersistsSpans`、`TestEstimateCostAndKVCacheHelpers` + `-race` + 全库 14/14 包全绿。

---

## Phase 4B：前端收敛为三栏故障排障工作台与真实服务白盒 E2E 验收
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=5951ed3d-7444-4074-8d2b-12c6bf642c05`, `taskKey=PHASE-4B-WEB-WORKBENCH`, `effort=high`，257k 触发主控止损接管并移除冗余 `monacoSetup.ts` 恢复 2.59s 轻量化构建）+ 主控真实服务 Playwright 白盒验收与截图复核
- **核心动作**：
  - 移除 `web/src/components/WorkspaceIDE.tsx` 及所有 `/api/v1/workspace/*`、`OperatorCoder` 死代码。
  - 更新 `web/src/types.ts`、`web/src/api.ts`，补齐 `/api/v1/runs*`、`Last-Event-ID`/`after_seq` SSE、`/trace`、`/rollback` 客户端封装。
  - 新增 `web/src/components/TraceWaterfall.tsx`，收敛 `App.tsx`、`WorkbenchPane.tsx`、`GovernancePane.tsx` 为左（集群 + Run/Session 列表 + 发起排障）/ 中（流式诊断时间线 + OTel 耗时瀑布）/ 右（Diff 审批与回滚 + 结构化 Runbook 治理）三栏工作台。
- **主控白盒验收**：
  - 构建：`cd web && npm run build` 2.59s 零错误产出 `web/dist`。
  - 真实 E2E：启动真实 Go 服务（`127.0.0.1:18088` + 临时 SQLite + 托管 `web/dist`），用本机 Playwright Edge 通道实测首页加载、6 份结构化 Runbook、真实发起 `POST /api/v1/runs`（DeepSeek 实跑 21 个父子 OTel Span，实测 **KV Cache 命中率 71.2%**、单次成本 \$0.0028、0 Console Error / 0 Page Error），静态截图视觉复核通过。

---

## Phase 5：Kind 6 场景故障注入评测基准、`cmd/eval` CLI 与 `README.md` 收官
- **时间**：2026-12-23
- **执行者**：DS Worker（`sessionId=d37c27a9-b41d-4843-847c-5aa4e934e593`, `taskKey=PHASE-5-KIND-EVAL-BENCH`, `effort=high`，最终沙箱 `pwsh` 卡顿后由主控安全接管独立复验）+ 主控白盒验收与提交
- **核心动作**：
  - 落地 `evals/scenarios/` 6 类声明式 Kind 故障注入场景目录（`crashloop-bad-cmd`、`oom-killed-limit`、`image-pull-typo`、`probe-port-mismatch`、`service-selector-mismatch`、`bad-rollout-regression` 含 v1/v2 双版注入）。
  - 新增 `internal/evals/scenarios.go`、`judge.go`（`RuleEvaluator` 规则终态断言 + `JudgeEvaluator` LLM-as-a-Judge 与降级评分）、`kind_runner.go`（`Pass@1 / Pass@k / Pass^k` 统计、KV Cache/成本汇总、Markdown/JSON 报告、隔离临时 Namespace `defer` 清理）及 `kind_runner_test.go`。
  - 新增 `cmd/eval/main.go`（支持 `--dry-run`、`--repeat`、`--scenario`、`--output-md`、`--output-json`），更新 `Makefile`（`eval-dry-run` / `eval-kind` / `build-all`）与 `README.md`。
- **主控白盒验收**：
  - 实测命令：`go test -race -count=1 -v -timeout 90s ./internal/evals/...` && `go run ./cmd/eval --dry-run` && `go build ./...` && `go test -count=1 ./...`
  - 结果：8 组评测单测（含 Fake Client 规则断言、LLM-as-a-Judge 含降级、`Pass@k/Pass^k` 精度、KindRunner 编排与清理）+ `cmd/eval --dry-run` 6 场景执行计划校验 + 全库 14/14 包全绿。
