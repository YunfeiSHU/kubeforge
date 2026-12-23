# KubeForge Agent — K8s Cloud-Native Development Agent

KubeForge Agent 是一个基于 **Golang + React/Monaco** 构建的 **Kubernetes 云原生研发智能体平台**，聚焦 K8s 应用编排（Manifest/Helm）、Operator/CRD 研发辅助、集群上下文感知联调与分级审批安全治理（Human-in-the-Loop）。

## 核心特性（Phase 1 + Phase 2 + Phase 3 全链路就绪）

- **Phase 3 — 企业级治理与生态接入**：
  - **RAG 团队知识库**：支持录入企业 K8s 工程规范与模板（内置 3 份默认最佳实践），兼容本地 SQLite 与生产 PostgreSQL + `pgvector`，对话时自动召回 Top-K 规范注入 System Prompt，并提供 `knowledge_search` 工具。
  - **自定义合规策略引擎**：动态启停与配置团队策略（`require_label`、`forbid_service_type`、`allowed_registry`、`min_replicas`），实时接入 YAML 校验与 L2 审批门禁。
  - **标准 MCP Server（JSON-RPC 2.0）**：同时暴露 HTTP 端点 `POST /mcp` 与独立 Stdio 二进制 `bin/kubeforge-mcp.exe`（`cmd/mcp`），可无缝挂载到 Antigravity / Cursor / Claude Desktop。
  - **Agent Eval 评测基准**：内置 5 大端到端基准用例（安全护栏、策略引擎、RAG 召回、Operator 脚手架+AST+沙箱 `go test`、MCP 协议），支持在 Web 端一键运行并查看 Pass@1 报告。
- **Phase 2 — K8s Operator / CRD 研发与沙箱自愈闭环**：
  - `operator_scaffold`：按 Kubebuilder 规范一键生成 CRD Go Types（Markers / Status Conditions / PrintColumns）、幂等 Reconciler（Finalizer + OwnerReference）、Defaulting/Validating Webhook、CRD/RBAC YAML 与单元测试。
  - `operator_ast_inspect`：基于 Go 原生 `go/ast` 静态审查 Operator 规范与反模式（如 Reconcile 中阻塞 `time.Sleep`、RBAC 通配符等）。
  - `sandbox_run_go_check`：受控沙箱执行器（支持本地受限沙箱与无特权 `--network=none` Docker 隔离模式），执行 `go vet` / `go test` / `go build`，并将编译或测试失败日志自动回传给 `OperatorCoder` 实现自愈修复。
  - **Operator IDE 前端工作台**：内置工作区文件树、Go/YAML 多语言 Monaco 编辑器、一键沙箱运行与 AST 检查面板。
- **Phase 1 — K8s 多集群感知与 L2 审批门禁（`client-go`）**：
  - Kubeconfig 落库强制 **AES-256-GCM** 加密存储；生产集群默认只读保护。
  - **L0 只读探测**：获取集群版本、Namespace、StorageClass、IngressClass、Workloads、Warning Events 与防注入隔离的 Pod Logs。
  - **L0 静态合规校验器**：自动检查 YAML 语法、非 Root `securityContext`、禁止 `privileged` 容器、固定镜像版本、资源配额（Requests/Limits）、探针与最小权限 RBAC。
  - **Server-Side Apply Dry-Run + Unified Diff**：在不修改集群的前提下计算精确差异。
  - **L2 Human-in-the-Loop 审批门禁**：Agent 绝不直接变更集群，必须提交审批单并在工作台经人工审阅 Monaco Diff 后放行执行，全程写入审计日志。
- **双模式持久化（GORM）**：本地开发默认零配置纯 Go SQLite（无 CGO 依赖），生产环境无缝切换 PostgreSQL 16 + `pgvector`（`deploy/docker/docker-compose.yaml`）。
- **Web 研发工作台**：React 19 + Vite + Tailwind CSS + Monaco Editor & DiffEditor，支持 SSE 实时思考链流、Tool 调用轨迹可视化、YAML 静态检查与 L2 审批。

## 快速开始

### 1. 启动后端（零配置本地模式）

```bash
# 可选：配置真实 OpenAI 兼容模型（留空则运行内置 Demo 模式）
# export KF_LLM_BASE_URL=https://api.openai.com/v1
# export KF_LLM_API_KEY=sk-...
# export KF_LLM_MODEL=gpt-4o

go run ./cmd/server
```

服务默认监听 `http://127.0.0.1:8080`。

### 2. 启动前端工作台

```bash
cd web
npm install
npm run dev
```

访问 `http://localhost:5173`。

### 3. 切换 PostgreSQL + pgvector（可选）

```bash
docker compose -f deploy/docker/docker-compose.yaml up -d
# 修改 config.yaml 或环境变量：
# KF_DB_DRIVER=postgres
# KF_DB_DSN=postgres://kubeforge:kubeforge@localhost:5432/kubeforge?sslmode=disable
```

## 目录结构（Clean Architecture）

```text
cmd/server/               # 服务入口与优雅停机
internal/config/          # Viper 配置加载与环境变量覆盖
internal/domain/          # 领域实体与仓储接口（零外部框架依赖）
internal/application/     # 应用用例编排（集群、会话、L2 审批执行）
internal/agent/           # 轻量 ReAct 引擎与系统 Prompt
internal/tools/           # L0/L1/L2 工具注册中心与静态 Manifest 校验器
internal/infra/           # GORM 持久化、client-go 管理器、OpenAI 兼容流式客户端
internal/interfaces/http/ # Gin REST API 与 SSE 流式推送
pkg/                      # AES-256-GCM 加密、Unified Diff 等通用库
web/                      # React + TypeScript + Tailwind + Monaco 前端工作台
deploy/docker/            # Dockerfile 与 PostgreSQL(pgvector)/Redis Compose
```

## 测试

```bash
go test -v ./...
```
