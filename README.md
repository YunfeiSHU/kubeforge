# KubeForge Incident Agent

用中文描述 Kubernetes 故障，查看 Agent 收集的证据和建议修改的 YAML，在审批后跟踪修复结果。KubeForge 支持直接应用变更，也能为 GitOps 托管的资源创建 PR。

[项目导读与架构图](docs/project-guide.zh-CN.md) · [真实验收记录](docs/acceptance-2026-12-24/README.md) · [两轮评测对比](docs/acceptance-2026-12-24/comparison.md) · [GitOps 接入与回退](docs/acceptance-2026-12-24/gitops.md)

## 真实故障排查视频

[观看完整 MP4 · 49 秒 · 中文字幕](https://raw.githubusercontent.com/YunfeiSHU/kubeforge/main/docs/demo.mp4) · [仓库内视频文件](docs/demo.mp4)

[![Playwright 实录：从 nginx 探针告警、Agent 取证、审批到服务恢复](docs/demo.gif)](https://raw.githubusercontent.com/YunfeiSHU/kubeforge/main/docs/demo.mp4)

视频来自 Playwright 在独立 Kind 集群中的真实操作。nginx 进程已经启动，但就绪探针访问了错误端口。审批后 Pod 从 0/1 恢复至 1/1，EndpointSlice 后端就绪，集群内访问 Service 返回 HTTP 200。视频剪去了 20 秒稳态等待，保留了原始操作和复核结果。

## 本地启动

准备 Go 1.26、Node.js 22.12+ 和 npm。要诊断真实集群，还需可用的 Kubernetes 上下文及对应权限。

1. 首次配置时将 [.env.example](.env.example) 复制为 `.env`，保留已有配置。填写 `KF_LLM_BASE_URL`、`KF_LLM_MODEL` 和 `KF_LLM_API_KEY`。未接入真实模型时请检查健康接口的提供方，避免把离线演示当成真实诊断。
2. 在存入集群凭据前设置独立的 `KF_SECURITY_ENCRYPTION_KEY` 并妥善保存。默认使用 SQLite，可通过 `KF_DB_DRIVER` 和 `KF_DB_DSN` 切换 PostgreSQL。不要提交本地密钥、数据库或 kubeconfig。
3. 分别从仓库根目录打开两个终端。

**后端**

```bash
go run ./cmd/server
```

**前端**

```bash
cd web
npm ci
npm run dev
```

访问 [工作台](http://localhost:5173) 和 [服务健康检查](http://127.0.0.1:8080/api/v1/health)。初次使用建议接入只读测试集群，点击“测试连接”，再新建排障任务。可先尝试“检查这个 Deployment 的副本、事件和探针，只诊断，不修改资源”。

## 一次排障如何执行

| 阶段 | 系统行为 | 审核重点 |
| --- | --- | --- |
| 取证 | Eino 状态图组织预检、Runbook 检索、模型规划与只读工具调用 | 目标集群和命名空间是否正确，证据是否充分 |
| 提案 | 对单个已有对象执行策略检查和 Server-Side Apply 预演 | 对比原始快照、提案和预演结果，拒绝无关变更 |
| 审批 | 挂起任务并持久化检查点，批准或拒绝后恢复执行 | 审批有效期、内容摘要、资源 UID 和版本 |
| 直接交付 | 应用变更后观察活动副本、重启、告警和就绪后端 | 写入成功并不代表服务已恢复。符合条件的快照回退需独立审批 |
| GitOps 交付 | 创建 PR，依次等待合并和外部控制器同步，再验证配置与稳态 | 监控器默认每 30 秒检查，进入等待同步后限时 15 分钟 |
| 复盘 | SSE 时间线记录任务进度，Trace 展示耗时和模型用量，审计记录操作 | 诊断完成、审批执行和实际恢复是不同结果 |

外部 MCP 工具需要显式允许列表和只读配置。生产接入前应核对 RBAC、API 认证、加密密钥和 Git 仓库布局。详见[应用入口](cmd/server/main.go)及[配置说明](config.yaml)。

## 验收结果

| 指标 | 6406924 | 1c3efc1 |
| --- | ---: | ---: |
| 功能及稳态通过 | 16/18 | 18/18 |
| 三次全过的场景 | 4/6 | 6/6 |
| 功能与 Judge 同时通过 | 16/18 | 17/18 |
| Judge 均分 | 87.28 | 92.50 |
| 平均 KV Cache 命中率 | 69.63% | 69.67% |

最新正式基准使用 deepseek-chat。探针场景第 2 次修复符合恢复规则，Judge 将故障端口误作目标端口，保留原始 60 分。每个场景仅三次，不能据此推断长期可靠性。GitOps 另用本地 Git API 和模拟同步器连接真实 Kind 验证，未覆盖实际 Argo CD 或 Flux 部署。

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

### 复现评测

```powershell
# 仅打印执行计划
go run ./cmd/eval --dry-run --repeat 3

# 需要 Docker、Kind 和 kubectl。检查临时集群创建与清理
./scripts/eval-kind.ps1 -CheckOnly

# 执行六场景各三次，会调用配置的模型并可能产生费用
./scripts/eval-kind.ps1 -Repeat 3 -Output bin/eval-report
```

脚本创建专用集群并在结束时清理。评测器为每次试验创建独立命名空间，以短期受限凭据执行 Agent，在合规检查后自动审批。仅运行可信场景。生成的 Markdown 和 JSON 分别用于阅读和逐条核验。功能通过字段为 `passed`，同时要求 Judge 通过时看 `combined_passed`。评测中的自动审批不能替代人工交互验收。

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
