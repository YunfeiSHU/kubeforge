# KubeForge 项目导读

本文按仓库版本 `fe092b0` 整理。想了解产品，先读第 1、2 节。想修改代码，从第 3、4 节进入。要自行验收，直接看第 6 节。

## 1. 用户要解决什么问题

想象一次发布后，应用显示运行中，Service 却没有可用后端。值班人员需要知道是容器启动失败、就绪探针配置错误，还是 Service 选错了 Pod。即使找到了原因，仍有三个问题要回答：改动会影响什么？谁允许执行？如何证明服务恢复了？

KubeForge 把这次处置组织成一个 **Run（排障任务）**。模型负责提出假设、选择只读工具和建议变更。后端负责检查权限、生成差异、记录审批和执行。最终是否恢复，要看集群重新观测到的状态。

### 从需求看功能

| 使用者及目标 | 系统怎样满足 | 可检查的结果 |
| --- | --- | --- |
| 值班人员想快速定位故障 | 选择集群和命名空间，提交现象，可指定资源类型和名称 | 时间线中有预检、工具结果、结论或待审方案 |
| 审批人想控制影响范围 | 预演实际变更，展示目标、风险、差异和交付通道 | 可以拒绝并提供修改意见，批准前不会直接应用提案 |
| 平台人员想遵循已有发布流程 | 识别托管资源，区分直接应用和 GitOps PR | 能区分已提交 PR、已合并、已同步和已恢复 |
| 运维人员想验证修复 | 检查副本、重启、告警或就绪后端 | 写入成功后仍可能复核失败，保留失败证据 |
| 研发人员想定位性能或质量问题 | 用 Trace 查看调用耗时和用量，用隔离集群重复注入故障 | 可以分别比较恢复率、诊断评分和估算成本 |

### 如何使用新版工作台

[观看真实 Kind 故障排查与审批视频（MP4，49 秒）](demo.mp4)

- 左侧用 Ctrl + K 搜索任务或会话。集群连接失败时可直接选中完整报错，长内容会换行并可滚动。
- 中间切换诊断时间线与调用链 Trace。诊断摘要取自实际任务报告。多次排障可共享会话，审批面板按当前 Run 及关联逆向审批筛选。
- 右侧可以检查变更前内容、完整 YAML、预演结果和统一差异。桌面端支持拖动分隔条、双击复位及展开审批面板。窄屏通过导航栏切换面板。

### 入口怎么选

- **排障任务**适用于需要跟踪状态、人工审批、复核的故障。工作台左侧选目标，中间看事件和 Trace，右侧检查审批及治理信息。
- **会话聊天**适用于连续追问，走普通对话引擎。Session 保存对话上下文，Run 记录一次有明确状态的处置。查某次执行时优先用 Run ID。
- **评测**由独立命令在临时 Kind 集群执行。线上工作台的审批流程和评测中的受限自动审批应分开理解。

## 2. 跟着一次探针故障走完全程

以下取自仓库的[探针故障样例](../evals/scenarios/probe-port-mismatch/setup.yaml)。这里的端口结论只适用于该样例。

1. **描述现象。** nginx 容器已启动，Pod 未就绪。提交任务时指定集群、命名空间和 Deployment，便于预检获取目标快照，也便于识别已有的同目标任务。
2. **收集证据。** 查看容器端口、探针、事件与 Service。容器声明端口、存活探针和 Service 目标端口均为 80，就绪探针却访问 8080。结合探测失败事件，把问题定位到就绪检查。
3. **提出最小变更。** 把 readinessProbe 的 HTTP 端口从 8080 改为 80，保留探针。服务端对提案执行策略检查和 Kubernetes 服务端预演。审批人应确认实际差异仅涉及预期字段。
4. **等待决策。** 任务挂起，检查点保存执行位置。拒绝意见可反馈给模型重新规划。批准后重新检查目标身份与版本，避免覆盖审批期间别人做出的修改。
5. **交付。** 普通目标可执行 Server-Side Apply。托管目标创建 PR，等待外部控制器同步。两条路径都需要验证运行状态。
6. **验收。** 检查新副本是否就绪、观察窗口内是否出现新增重启或告警。该场景还独立检查探针端口及 Service 后端。只改成任意一个能通过语法校验的端口无法满足这些条件。

这也是理解最新评测结果的关键。第 2 次试验实际修复成功，Judge 却把 8080 解释成应恢复的端口。功能结果和模型评分因此必须分别保存。

## 3. 系统架构

后端采用一个 Go 服务进程，内部按职责分层。React 前端通过 HTTP 请求数据，通过 SSE（服务端事件流）接收进度。模型服务、Kubernetes API 和 Git 服务位于进程外。

```mermaid
flowchart TD
  UI[React 工作台] -->|HTTP| API[Gin 路由]
  API --> S[应用服务]
  S -->|会话| Chat[Engine]
  S -->|任务队列| G[Eino IncidentRunner]
  G --> L[模型服务]
  Chat --> L
  G --> A[IncidentRuntimeAdapter]
  A --> T[只读工具 / MCP / Runbook]
  A --> K[Kubernetes API]
  A --> P[GitOps PR]
  P -->|合并后| C[外部同步控制器]
  C --> K
  S --> M[GitOps 监控器]
  M -->|查 PR| P
  M -->|查实际状态| K
  S --> DB[(SQLite 或 PostgreSQL)]
  G -->|检查点和 Trace| DB
  G --> H[RunEventHub]
  H --> DB
  H -->|SSE| UI
```

### 如何从代码找到各层

| 层次 | 关键文件 | 阅读时关注的问题 |
| --- | --- | --- |
| 启动与装配 | [cmd/server/main.go](../cmd/server/main.go) | 数据库、模型、工具、队列、清理器和监控器怎样连接 |
| 前端 | [App.tsx](../web/src/App.tsx)、[api.ts](../web/src/api.ts)、[WorkbenchPane](../web/src/components/WorkbenchPane.tsx) | 如何选择任务、续传事件、提交审批 |
| 接口 | [router.go](../internal/interfaces/http/router.go) | URL、认证中间件和处理函数如何对应 |
| 应用 | [incident_service.go](../internal/application/incident_service.go)、[service.go](../internal/application/service.go) | 如何创建任务、恢复执行、记录结果与回滚 |
| 编排 | [incident_graph.go](../internal/agent/incident_graph.go)、[incident_state.go](../internal/agent/incident_state.go) | 模型何时继续查证、申请审批或结束 |
| 运行时适配 | [incident_adapters.go](../internal/application/incident_adapters.go) | 把图中的预检、策略、执行接口连接到实际服务 |
| 集群和交付 | [manager.go](../internal/infra/k8sclient/manager.go)、[incident.go](../internal/infra/k8sclient/incident.go)、[deliverer.go](../internal/infra/gitops/deliverer.go) | 预演、写入、复核、PR 分别发生在哪里 |
| 数据和状态 | [领域对象](../internal/domain/incident.go)、[任务仓储](../internal/infra/persistence/incident_store.go)、[检查点](../internal/infra/persistence/checkpoint_store.go) | 哪些状态持久化，如何防止并发覆盖 |
| 评测 | [cmd/eval](../cmd/eval/main.go)、[kind_runner.go](../internal/evals/kind_runner.go) | 如何注入故障、驱动审批、记录每次试验 |

### 七个节点怎样协作

| 节点 | 主要工作 | 下一步 |
| --- | --- | --- |
| preflight | 读取集群概况、目标快照和托管标记 | 组装上下文 |
| context_assemble | 整理当前证据、历史消息和相关操作手册 | 模型规划 |
| llm_planner | 决定继续取证、提出修复或输出诊断 | 按决策分支 |
| readonly_tools | 执行只读工具，将结果送回推理过程 | 继续规划或结束 |
| policy_gate | 检查对象和策略、预演差异、建立审批 | 不合规则反馈，合规则挂起等决策 |
| resume_exec | 读取审批结果，检查目标并选择交付方式 | 拒绝可重规划，直接变更进入复核，PR 交给后台跟踪 |
| postfix_verify | 检查直接变更后的运行状态 | 输出复核结果和必要的回退建议 |

模型可能多次往返于规划和只读取证之间，也可以只给诊断而不写入。步数预算、重复工具调用检测和分层超时用于限制循环。检索到的 Runbook 提供处置经验，真正的写入权限仍由后端控制。

## 4. 业务状态与安全边界

### 一次审批涉及哪些数据

| 数据 | 作用 |
| --- | --- |
| Cluster | 保存环境、接入方式、只读标志和交付配置 |
| Session / Message | 组织对话、历史追问及关联审批 |
| AgentRun | 保存目标、任务状态、版本、用量、执行时间和错误 |
| RunEvent | 按序号保存时间线，支持断线后从上次位置读取 |
| Checkpoint | 保存图执行位置与上下文，让审批后能继续运行 |
| ApprovalRequest | 保存提案、原始快照、预演结果、差异、目标 UID、资源版本和审批状态 |
| TraceSpan / AuditLog | 前者解释调用关系、耗时与成本，后者记录操作和结果 |

审批单和任务有独立状态。例如 GitOps 审批单为 `executed` 表示建 PR 动作已执行，任务此时仍可能在 `awaiting_merge`。判断恢复应看任务终态和复核证据。

```mermaid
flowchart LR
 Q[queued] --> R[running]
 R -->|提出变更| W[waiting_approval]
 R -->|只需诊断| D[诊断结果]
 W -->|审批决定| E[resuming]
 E -->|拒绝后重规划| R
 E -->|直接应用| V[稳态复核]
 E -->|创建 PR| P[awaiting_merge]
 P -->|已合并| S[awaiting_sync]
 S -->|实际配置匹配| V
 V --> OK[succeeded]
 V --> F[failed]
 P -->|未合并关闭| F
 S -->|同步超时| F
```

图中概括业务步骤，省略了部分异常、过期和中止分支。队列默认容量 256，进程内有 4 个工作协程。数据库记录与检查点可以持久化，内存队列本身不具备持久消息队列的重投能力。

### 为什么批准后还可能失败

- **内容或目标变化。** 审批内容摘要用于发现已绑定字段被修改。UID 区分同名重建对象，resourceVersion 用于识别审批后资源变化。发现漂移应重新读取和预演。
- **重复操作或过期。** CAS 即按期望版本和状态有条件地更新，避免两次点击都取得执行权。启动时对超时且结果不明的执行做隔离，标记 needs_review，避免自动重复写入。
- **权限与策略不满足。** 只读设置、生产写入开关、Kubernetes RBAC 和策略分别限制操作。外部 MCP 工具还受只读配置及允许列表约束。
- **提案超出修复范围。** [字段检查](../internal/application/repair_scope.go)对 Deployment 镜像和内存修改检查预演前后差异，避免同时改变安全上下文、命令或标签。评测 OOM 样例的内存范围只用于该样例。
- **实际运行失败。** 资源写入成功后，容器仍可能拉取失败、重启或无法通过就绪探针。复核会跟踪活动 Pod 身份，副本集合变化时重新观察。

### 两条交付和回退路径

| 事项 | Direct Apply | GitOps PR |
| --- | --- | --- |
| 谁改变集群 | 后端经批准调用 Kubernetes API | 外部控制器同步合并后的仓库内容 |
| 成功依据 | 目标状态与稳态窗口满足要求 | 合并后核对 UID 和完整 spec，稳态复核前后都检查 |
| 回退方式 | 符合条件的已执行变更可用快照生成独立逆向审批，批准后才执行 | Deployment 通过 rollout_undo 选取健康历史版本，物化模板后走审批和 PR |
| 失败时先查 | 策略、版本漂移、Pod 事件与重启 | PR 分支、仓库文件、控制器同步、实际资源差异 |

[后台监控器](../internal/application/gitops_monitor.go)默认每 30 秒检查一次，进入等待同步后超过 15 分钟仍未完成会判失败。托管对象不走直接快照回滚。已有仓库应先核对[文件路径约定](acceptance-2026-12-24/gitops.md)，防止重复声明同一对象。

## 5. 从工作台追到接口

这些接口均以 `/api/v1` 为前缀。按下表顺序观察浏览器 Network 面板，就能跟踪一条任务。

| 动作 | 方法与路径 | 重点检查 |
| --- | --- | --- |
| 确认服务运行 | GET /health | 模型提供方、数据库驱动、是否要求认证 |
| 确认目标可访问 | GET /clusters，POST /clusters/:id/test | 已登记的集群是否真的可连接 |
| 发起排障 | POST /runs | 任务 ID、目标范围和是否复用已有任务 |
| 看状态与进度 | GET /runs/:id，GET /runs/:id/stream | 任务状态、事件序号、after_seq 续传位置 |
| 查看待办 | GET /approvals/pending | 提案与当前任务是否对应 |
| 做出决定 | POST /approvals/:id/approve 或 /reject | 参数中的 ID 为审批单 ID |
| 申请直接变更回退 | POST /approvals/:id/rollback | 检查返回的新审批单及逆向差异 |
| 复盘 | GET /runs/:id/trace，GET /audit-logs | 调用耗时、缓存用量、审批和交付记录 |

当页面没有数据时，先检查健康接口，再检查浏览器请求是否返回认证或连接错误。健康接口返回成功只说明后端能响应，不能证明 Kubernetes 或模型调用一定成功。开发前端使用 [Vite 代理](../web/vite.config.ts)访问后端。独立的 workbench-smoke.cjs 使用模拟接口，不能作为真实后端联调证据。

## 6. 如何运行和判断验收结果

从仓库根目录在两个终端分别启动服务。已启动的服务无需重复运行。

```powershell
go run ./cmd/server
```

```powershell
Set-Location web
npm ci
npm run dev
```

默认从 [前端工作台](http://127.0.0.1:5173/) 进入，后端为 [健康检查](http://127.0.0.1:8080/api/v1/health)。配置入口见 [config.go](../internal/config/config.go)。运行前核对 KF_DB_DRIVER、KF_DB_DSN、KF_LLM_MODEL、KF_LLM_BASE_URL 及认证配置。密钥不应写入文档或版本库。

建议先做只读验收。在已授权的测试集群上选择一个现有工作负载，要求“只诊断当前副本是否健康，列出证据，不修改资源”。对照 Kubernetes 实际状态和 Trace。需要测试写入时再使用隔离集群和可丢弃的故障样例。

```powershell
go test -count=1 ./...
go run ./cmd/eval --dry-run --repeat 3
```

预演只列出评测计划。真实评测需要独立 Kind 环境和模型额度。HTTP 的 /evals/run 与命令行的真实 Kind 评测入口不同。

| 场景 | 验收重点 |
| --- | --- |
| CrashLoop | 修复启动命令，新副本就绪且无新增重启 |
| OOM | 先观察 OOMKilled，保留原负载并调整内存上限 |
| 镜像错误 | 标签正确且新副本实际启动 |
| 探针错误 | 保留探针、修正端口并检查可用后端 |
| Service 选择器 | 后端地址指向预期的就绪 Pod |
| 发布回归 | 先有健康版本，再确认新版本故障，回退并验证发布完成 |

最近一次正式评测基于 `1c3efc1`，报告提交为 `01f2fa5`。六场景各三次，功能通过 **18/18**，功能与 Judge 同时通过 **17/18**。未修复负对照均被拦截。每个场景仅三次，无法推断长期生产可靠性。GitOps 联测使用本地 Git API 和模拟同步器连接真实 Kind，尚未覆盖实际 Argo CD 或 Flux 部署。

延伸阅读：[原始需求设计](eino-k8s-incident-agent-design.md) · [验收审查](incident-agent-acceptance-review.md) · [分轮实施记录](optimization-log.md) · [两轮实测对比](acceptance-2026-12-24/comparison.md) · [逐次证据](acceptance-2026-12-24/recheck.json)。早期设计和历史验收反映当时的目标或限制，判断当前行为时优先查对应实现及最新实测。
