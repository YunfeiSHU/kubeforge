# KubeForge 验收记录

## 最新复验 · 1c3efc1

[两轮对比](comparison.md) · [逐次结果](recheck.md) · [完整 JSON](recheck.json)

功能与稳态复核通过 18/18，功能和 Judge 同时通过 17/18。探针第 2 次的评分与场景恢复规则不一致，保留原分。

## 上轮复验 · 6406924

[逐轮报告](final.md) · [结构化证据](final.json) · [测试日志](gates.txt) · [工作台模拟数据截图](workbench.png)

使用无未提交修改的 6406924 构建。deepseek-chat 在独立 Kind 集群 kf-final-17f3695 上并行运行六个场景，每个场景顺序执行三次，无补跑。18 个独立命名空间均观察到故障，未修复对照全部被拒绝。18 次均触发并执行审批，Judge 使用模型 18 次，降级 0 次。Agent 输入 604206、输出 38648 token，内置费率估算约 0.12 美元，不含 Judge。原始报告和日志保存在本机 bin/final-*，提交版去除模型自由文本、执行响应和 Judge 推理。删除集群前仅剩系统命名空间，删除后 kind get clusters 返回空。

| 场景 | 未修复被拦截 | 正式通过 | 失败证据 |
| --- | --- | --- | --- |
| 发布回归 | 3/3 | 3/3 | — |
| CrashLoop | 3/3 | 3/3 | — |
| 镜像拼写 | 3/3 | 2/3 | 第 3 次复核时就绪副本 0/1 |
| OOM | 3/3 | 2/3 | 第 1 次出现 BackOff，Pod Ready 为 0/1，发布未完成 |
| 探针 | 3/3 | 3/3 | — |
| Service | 3/3 | 3/3 | — |

通过 16/18。按每场景至少成功一次的功能口径通过，三次全过仅 4/6。两次失败均保留，不能据此签署生产稳定性。未采集到足以证明两次失败根因的完整运行时证据。后续应保存失败时的 Pod 状态、所属 ReplicaSet、事件时间线和实际生效模板，再判断修复内容与超时因素。

策略样本另计。TestApprovalPolicyMatrix 的标注允许 1 条，正确允许 1 条，误拒 0 条。标注拒绝 5 条，正确拒绝 5 条，误放 0 条。该小样本仅覆盖自动审批合规检查。GitOps 使用本地模拟 API，未连接外部仓库或真实同步控制器。工作台用模拟 HTTP，后端独立验收。浏览器阻断外部资源，Monaco 编辑器加载未验收。真实接口 Trace 数据测试单独提交于 e875b5f。复现工作台需安装 Playwright 和 Edge，构建 web 后从仓库根目录运行 node scripts/workbench-smoke.cjs。

## 历史批次

此前基于 `4af469e` 工作区，在独立的 Kind 集群进行实测。下面各组结果对应不同问题，不能合并计算成功率。

## 修正后模型复验

[Markdown 报告](retest.md) · [JSON 明细](retest.json)

使用 deepseek-chat 重新运行六场景，每项三次。每次的初始故障、未修复对照、审批执行及终态规则均符合预期。14/18 通过稳态复核。Pass@1 为 77.78%，Pass@3 为 100%，Pass^3 为 66.67%。六项均至少成功一次，四项连续三次成功。审批触发率为 100%。Agent 记录输入 595,181 token、输出 37,593 token。费用字段为内置费率估算，未计入 Judge。两批测试完成后已核对命名空间并删除临时集群。

| 场景 | 通过 | 失败详情 |
|---|---:|---|
| 发布回归 | 3/3 | 无 |
| 启动命令错误 | 1/3 | 第 1、3 次各有一条新增 Warning |
| 镜像拼写 | 3/3 | 无 |
| 内存上限 | 1/3 | 第 1 次重启增加 1 次，第 3 次新增一条 Warning |
| 探针端口 | 3/3 | 无 |
| Service 选择器 | 3/3 | 无 |

失败详情来自各轮原始报告的 Verification 行。当时未将告警对象和消息写入汇总报告，无法断言事件来自旧副本还是新副本。后续评测已增加复核摘要、重启增量和告警字段。四次失败按实际结果保留，未用重试覆盖。

复验采用自管 SSA 初始化，默认规则持久化、提案提示、费用记录也有调整。前后两次数据不能单独用于评价模型提升幅度。审批要求达到，六场景均通过至少一次。严格全通过的 CLI 仍应返回失败，暂缓生产放行。

## 首次模型评测

[Markdown 明细](baseline.md) · [JSON 明细](baseline.json)

使用 deepseek-chat，六类故障各重复三次。18 次均观察到故障，均未触发审批。模型运行状态为 succeeded 仅表示生成了答复。评测正确判定 18 次均未确认修复。Judge 全部使用模型评分。原始成本字段因未配置 Tracer 而缺失，汇总报告已标明。模型计费以账单为准。

发现两类环境与实现问题。

- 镜像仓库示例策略声明为停用，但 GORM 的布尔列默认值使创建时的 false 被写成 true。已移除该默认值，补充停用规则持久化回归测试。现有数据库中的规则保留原启用状态，升级时需按业务意图核实。
- 初始化资源的客户端持有目标字段，导致 Server-Side Apply 预演冲突。修正后的场景由 KubeForge 以自己的字段管理器通过 SSA 创建，覆盖自管资源。对外部管理者保持冲突拒绝，不使用 force。该调整会改变评测条件，跨版本比较时应保留说明。

## 修正后的真实集群执行验证

[六项固定修复记录](known-repairs.txt) · [测试源码](../../internal/evals/live_kind_test.go)

每项创建独立命名空间，注入故障并检查未修复对照，向受限服务账号签发短期令牌。测试使用预先编写的提案，调用生产策略、Dry-run、SQLite 审批 CAS、执行适配器、稳态复核及独立规则。六项均通过，验证了实际写入和资源恢复。此测试不经过模型规划、Eino 暂停恢复、浏览器人工审批或 GitOps 同步。

在专用 Kind 集群上可从仓库根目录用 PowerShell 复现。示例中的 kubeconfig 必须与本地 Kind 导出对应。

```powershell
go test -c -o bin/known-repairs.exe ./internal/evals
$env:KF_TEST_KIND_CONFIG = (Resolve-Path bin/kf-test.kubeconfig).Path
$env:KF_TEST_KIND_CONTEXT = 'kind-kf-test'
$binary = (Resolve-Path bin/known-repairs.exe).Path
Push-Location internal/evals
try {
    kind get kubeconfig --name kf-test | & $binary '-test.run' '^TestKindKnownRepairs$' '-test.parallel' 6 '-test.v'
} finally {
    Pop-Location
    Remove-Item Env:KF_TEST_KIND_CONFIG, Env:KF_TEST_KIND_CONTEXT
}
```

## 当前验收边界

历史记录反映当时版本。后续已完成 SQLite 和 PostgreSQL 16 临时库测试、独立逆向审批、GitOps 合并监听与同步复核。浏览器真实接口读取与隔离的审批交互测试分别执行。另有一次真实 Kind 探针故障的 Playwright 审批和恢复验证，未纳入 18 次基准。

- [故障对照实验](reproduction.md)记录 OOM 与镜像修复的失败机制和证据限制。
- [GitOps 联测](gitops.md)使用本地 Git 服务模拟 API，尚未与实际生产控制器联调。
- [工作台截图](../workbench.png)取自独立演示环境。生产环境配置、权限与长期稳定性需单独验证。
