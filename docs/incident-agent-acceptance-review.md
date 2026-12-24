# KubeForge 实现与验收复审

基线为 `4af469e`。以 [设计第 9 节](eino-k8s-incident-agent-design.md#9-分阶段实施路线图与验收门禁) 为验收合同，用 [阶段记录](phase-progress-log.md) 核对证据，用 README 核对对外承诺。以下 P0/P1 是复审给出的发布优先级。

**结论为暂缓总体验收。** 已有可测试的诊断、审批和执行主链。Phase 5 尚缺合同要求的真实集群证据，且评测存在假阳性。生产写入和自动放行评测应先解决以下 P0。

## 同类实现的取舍

| 参照 | 实现思路 | 对本项目的意义 |
|---|---|---|
| [K8sGPT](https://github.com/k8sgpt-ai/k8sgpt) | 分析器提取异常，AI 补充解释 | 保留确定性预检，将故障发生与消失都写成可重复检查的条件 |
| [kubectl-ai](https://github.com/gke-labs/kubectl-ai) | 从自然语言意图生成 Kubernetes 操作 | 评审实际工具参数和 API 对象，限制可执行动作及目标 |
| [kagent 人工审批](https://kagent.dev/docs/kagent/latest/tutorials/build-and-configure/human-in-the-loop/) | 工具绑定可要求调用前暂停，拒绝原因反馈给 Agent | 审批必须覆盖所有写路径，含回滚和外部工具 |
| [Kubernetes API 语义](https://kubernetes.io/docs/reference/using-api/api-concepts/#updates-to-existing-resources) | Dry-run 预演，条件写入防止更新丢失 | 将审批时版本传入实际写请求，在 API Server 端处理冲突 |

## 逐阶段判断

| 阶段 | 判断 | 证据与边界 |
|---|---|---|
| 1 | 基础门禁有覆盖 | 归档标签存在。`internal/infra/persistence/incident_store_test.go:31,121,273,458` 覆盖 10 并发 CAS、过期、去重、Checkpoint。未独立复测 PostgreSQL |
| 2 | Mock 主链基本覆盖，交付路径需补验 | `internal/agent/incident_graph_test.go:473–977` 覆盖跨实例恢复、拒绝、漂移、GitOps 分支、熔断。探测与分流分别测试，需补真实适配器从托管标记到 PR 且零直写的联测 |
| 3 | 样本范围内有依据 | 前缀五轮、Revision Diff 和六条 Runbook 召回有专测。六条样本的命中率仅代表该样本集 |
| 4 | 部分通过 | 阶段记录有 MCP、回调和工作台诊断证据，未展示完整审批、复核失败、回滚交互及对应 trace 接口断言 |
| 5 | 未通过 | 设计第 406 行要求实跑六场景并交付两种报告。日志第 138–140 行只记录 Fake、计划校验与构建测试。本次本机无 Kind 集群，bin 下未见报告。不能据此推断历史上从未实跑 |

## P0 发布阻断项

1. **评测目标没有强制隔离。** `Makefile:38–39` 未指定 context，`internal/evals/kind_runner.go:783–806,834–850` 可沿用当前上下文。`cmd/eval/main.go:244–254` 将目标登记为可写 dev，评测器自动批准，`CheckApprovalCompliance:693–719` 未校验本轮命名空间。`internal/infra/k8sclient/manager.go:763–772` 接受显式命名空间及集群级资源。要求显式绑定临时 Kind、校验目标身份，使用限权凭据，逐对象约束本轮范围。反测错误上下文及越界对象均须在写入前中止。
2. **两条回滚路径缺少不同的约束。** `internal/application/incident_service.go:634–697` 读取快照后可直接 Apply，未限定已执行状态、交付渠道、并发占用或执行后版本。普通 Apply 仍有集群写保护，但 GitOps 审批也可能走直写。另一路 `incident_adapters.go:256–310,372–381` 对空清单 undo 直接判有效，无目标版本 Diff，未传指定 revision。`internal/infra/k8sclient/incident.go:182–254` 自选上一版本并 Update，缺少普通 Apply 的只读和生产禁写检查。统一写检查，审批绑定实际目标模板。反测待批、拒绝、过期、只读、禁写、已漂移均零写入，GitOps 只提 PR，并发回滚仅一次成功。
3. **评测能放过复核失败。** `internal/agent/incident_graph.go:1613–1651` 将错误转为 verification_failed 正常输出。`internal/evals/kind_runner.go:504–506,652–679` 记录复核结果，最终只要求无运行错误、规则、Judge 与必要审批通过。`cmd/eval/main.go:99–119` 写报告后也未依据失败数返回错误。对当前六个直接修复场景，要求成功终态、复核存在且成功、合规执行与确定性规则全部满足。Judge 单列评分。保留失败报告并令验收命令返回非零。

## P1 影响结果可信度的缺口

- **Service 复核不匹配。** `service-selector-mismatch/task.yaml` 的目标为 Service，`incident_adapters.go:427–445` 统一调用工作负载复核，`k8sclient/incident.go:469–549` 仅支持 Deployment、StatefulSet、DaemonSet。应按资源类型分派，验证 Service 选择器、就绪后端与预期 Pod 的对应关系。
- **故障与恢复断言偏弱。** `kind_runner.go:878–898` 发现任意 Pod 后等待三秒即返回。回归场景只要求一个 Ready Pod、审批和策略通过，旧版健康副本即可满足 Pod 条件。先确认新版本确实故障，再断言目标模板恢复、旧故障副本清退及稳定窗口。OOM 应校验终止原因和实际 limit，镜像应校验目标 tag，探针应检查端口和后端。为每个场景加一个未修复对照组。
- **审批版本与实际写入未牢固绑定。** `incident_graph.go:1474–1509` 先读再写，空锚点跳过比较。`incident_adapters.go:347–365` 读取用 Run 命名空间，写入可用提案命名空间。`manager.go:773–807` 循环覆盖单份目标元数据，未强制给每个 PATCH 传审批版本。限制单对象或逐对象保存身份与版本，写入时带条件。加入检查后并发修改测试。
- **策略及 MCP 需默认拒绝。** `incident_adapters.go:273–277` 忽略动态规则读取错误。`internal/tools/mcpclient/manager.go:342–377,417` 依赖工具名过滤，包装器固定标为 L0。策略不可用时阻止变更，外部工具采用明确白名单和只读凭据。

## 本次反例与测试

`go test -count=1 ./...` 的 15 个有测试的包均通过，前端 `npm run build` 通过。另用 Go 的 `-overlay` 临时替换 `internal/evals/kind_runner_test.go:488`，将 Fake 返回的 VerifyReport.Passed 置为 false，摘要改为 verification failed，保留原有 succeeded 状态、健康 Pod 和评分输入。在取出 results[0] 后打印两个布尔值，运行 `TestKindRunnerFullOrchestrationAndCleanup`，得到：

```text
Passed=true VerificationPassed=false
--- PASS: TestKindRunnerFullOrchestrationAndCleanup
```

该反例证明评测器接受相互矛盾的成功状态与失败复核。真实图的失败状态为 verification_failed，评测公式同样未检查该状态。此次未在真实集群制造故障，也未复跑 race、真实模型和浏览器 E2E。临时覆盖未更改仓库测试。

`go build ./...` 退出码为 0，Go 提示模块 stat 缓存写入被拒。`go run ./cmd/eval --dry-run` 列出 6 个场景并明确未连接集群。`kind get clusters` 未发现本机 Kind 集群。

## 复验交付标准

先用 Fake 和临时集群证明上述拒绝路径，禁止直接使用未绑定目标的默认评测命令。随后在独立 Kind 上按六场景各三次保存 18 条明细、Markdown 和 JSON，记录提交、模型、Judge 模式、故障前后证据、审批、执行、复核和清理结果。核对 Pass@1、Pass^3、审批触发率 100% 和策略拦截准确率。策略准确率需有标注的允许和拒绝样本。设计未指定 Pass@1 或 Pass^3 的最低值，不能自行宣称达到生产阈值。
