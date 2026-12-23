# KubeForge Agent 对标 Google Cloud `kubectl-ai` 同步优化方案与学习指南

> 本文档结合当前项目（**KubeForge Agent**）的真实代码架构与 Google Cloud 开源项目 [`GoogleCloudPlatform/kubectl-ai`](https://github.com/GoogleCloudPlatform/kubectl-ai) 的核心设计，制定**“保留企业级治理与 Operator 研发优势、吸收 `kubectl-ai` 生态扩展与工程实践”**的同步优化方案，并梳理各模块对照学习指南。

---

## 1. 整体定位对比与改造总原则

### 1.1 双方核心能力对照

| 维度 | `GoogleCloudPlatform/kubectl-ai`（参考标杆） | KubeForge Agent（当前项目现状） | 改造策略 |
| :--- | :--- | :--- | :--- |
| **核心定位** | 轻量、通用的 K8s CLI/TUI/Web 智能助手与 MCP 枢纽 | 企业级 K8s 研发平台（Manifest + Operator + 安全治理 + Web IDE） | **保留 KubeForge 平台纵深，吸收 `kubectl-ai` 通用底座** |
| **LLM 接入层** | `gollm` 抽象层：原生支持 Gemini/OpenAI/Anthropic/Ollama，具备 `EnableToolUseShim` 降级能力 | [internal/infra/llm/client.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/llm/client.go) 仅支持 OpenAI 兼容流式接口 + `DemoProvider` | **改造**：引入多 Provider 工厂与本地小模型 Tool-Use Shim |
| **MCP 生态** | 基于 `mark3labs/mcp-go`，同时支持 **MCP Server** 与 **MCP Client（`mcp.yaml`）** | [internal/infra/mcp/server.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/mcp/server.go) 手写 JSON-RPC 2.0，仅实现 **MCP Server** | **改造**：迁移至标准 Go MCP SDK，补齐 **MCP Client** |
| **工具系统** | 内置 `kubectl`/`bash` + `tools.yaml` 声明式扩展 + `modifiesResource` 变更标识 | [internal/tools/registry.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/registry.go) 与 [builtin.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/builtin.go) 全 Go 代码硬编码注册 | **增强**：保留强类型安全工具，新增 `tools.yaml` 声明式 CLI 工具加载器 |
| **Agent 编排** | `pkg/agent`：模板化 Prompt、交互式写操作确认（及 `--skip-permissions`） | [internal/agent/engine.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/engine.go) + [roles.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/roles.go)：三专家路由与 `handoff_specialist` | **增强**：保留多专家协同，外部化 Prompt 模板并引入审批中断/恢复状态机 |
| **安全与治理** | 运行时交互确认 `y/n`（单机信任模式） | L0/L1/L2 风险分级、动态策略引擎、[propose_apply](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/builtin.go) Unified Diff 审批、AES-256-GCM 凭证加密 | **绝对优势，完整保留**，与外部 MCP 工具风险定级打通 |
| **领域纵深** | 通用 `kubectl` 操作与集群排障 | Operator 脚手架、`go/ast` 静态检查、沙箱 `go test` 自愈、RAG 知识库、GitOps PR | **绝对优势，完整保留** |
| **评测基准** | `k8s-bench`：声明式 `task.yaml` + `verify.sh` + Kind 集群 + `Pass@1 / Pass@5 / Pass^5` | [internal/evals/runner.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/evals/runner.go) 硬编码 5 个 Smoke + 4 个 Agent 用例 | **升级**：补充声明式任务评测与 `Pass@k` / `Pass^k` 多次稳定性统计 |
| **交互载体** | CLI / TUI / Web UI 多端一体 | Gin HTTP/SSE + React/Monaco Web IDE（`cmd/server` + `web/`） | **增强**：增加轻量 `cmd/cli` 交互模式，复用核心引擎 |

### 1.2 改造核心原则

1. **绝不退化为纯 Shell 包装器**：`kubectl-ai` 直接让 LLM 拼 `kubectl` / `bash` 命令适合个人开发者，但企业研发平台必须保留 KubeForge 基于 `client-go` 的强类型只读探测、Server-Side Apply Dry-Run 与 L2 审批门禁。
2. **协议与扩展机制向标准靠拢**：手写的 JSON-RPC 2.0 MCP 服务、硬编码的工具注册与单一 OpenAI 客户端，是当前项目最容易在后续演进中成为瓶颈的部分，优先向 `kubectl-ai` 的成熟设计对齐。

---

## 2. 六大核心模块同步修改与优化方案

### 模块一：LLM 多模型抽象与 Tool-Use Shim（对标 `gollm`）

#### 1. 当前项目现状
- [internal/infra/llm/client.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/llm/client.go) 定义了简洁的 `Provider` 接口（`Name()` 和 `ChatStream()`），但实现上只有 `OpenAICompatClient` 和 `DemoProvider`。
- 缺乏原生 Gemini / Anthropic 协议适配，且当用户接入本地 Ollama / llama.cpp 等不支持稳定 Function Calling 的开源模型时，工具调用容易失效或返回纯文本。

#### 2. 向 `kubectl-ai` 学什么
- **Provider 工厂化**：通过配置 `llm.provider`（`openai` / `gemini` / `anthropic` / `ollama`）统一创建底层客户端，向上屏蔽各家消息格式与流式 chunk 差异。
- **`EnableToolUseShim` 机制**：当模型不具备可靠原生 Tool Calling 时，自动把工具 JSON Schema 注入系统 Prompt（例如用 `<tools>` / `<tool_call>` 标签规范），再在流式/非流式响应解析层将其还原为标准的 `[]ToolCall`。

#### 3. 同步改造方案
- **配置扩展**（修改 [internal/config/config.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/config/config.go)）：
  ```yaml
  llm:
    provider: "openai-compat"   # openai-compat | gemini | anthropic | ollama
    base_url: "https://api.openai.com/v1"
    api_key: ""
    model: "gpt-4o"
    enable_tool_use_shim: false # 本地小模型开启文本标签工具调用降级
  ```
- **结构拆分**（在 `internal/infra/llm/` 下）：
  - `provider.go`：保留统一 `Provider` 接口，增加 `NewProvider(cfg)` 多厂商路由。
  - `shim.go`：实现装饰器模式的 `ShimProvider`（包装任意 `Provider`），在请求前注入工具调用格式约束，在响应后解析标签提取 `ToolCall`。
  - `gemini.go` / `anthropic.go`（按需分阶段补齐原生协议）。

---

### 模块二：双向 MCP 生态（对标 `pkg/mcp` + `mcp.yaml`）

#### 1. 当前项目现状
- [internal/infra/mcp/server.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/mcp/server.go) 与 [cmd/mcp/main.go](file:///c:/Users/79042/Desktop/k8s-oprerator/cmd/mcp/main.go) 手工实现了 MCP JSON-RPC 2.0 服务端（支持 `tools/*`、`resources/*`、`prompts/*`）。
- **缺失 MCP Client 能力**：KubeForge 自身作为 Agent 时，无法连接外部现成的 MCP Server（如 Prometheus MCP、Istio MCP、GitHub MCP、Context7 文档 MCP 等）。

#### 2. 向 `kubectl-ai` 学什么
- **采用成熟 Go MCP SDK**：`kubectl-ai` 使用 `github.com/mark3labs/mcp-go`（目前也有官方 `github.com/modelcontextprotocol/go-sdk`），避免手写 JSON-RPC 解析、通知处理和 SSE/HTTP 传输边界逻辑。
- **MCP Client 多服务端聚合（`mcp.yaml`）**：
  - 同时支持本地 `stdio` 子进程型和远程 `HTTP/SSE` 型 MCP Server。
  - 支持鉴权配置（Bearer Token、API Key、环境变量注入）。
  - 自动发现外部工具并完成命名空间前缀隔离（如 `mcp__prometheus__query_range`）与 Schema 参数映射。

#### 3. 同步改造方案
1. **SDK 替换 Server**：引入 `github.com/mark3labs/mcp-go`（或官方 `go-sdk`），重写 [internal/infra/mcp/server.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/mcp/server.go) 的传输层和 JSON-RPC 路由，保留现有的知识库 Resource、Workspace Resource 和 K8s Prompt 暴露逻辑。
2. **新增 MCP Client 管理器**（新建 `internal/infra/mcp/client_manager.go`）：
   - 新增配置文件 `mcp.yaml`（并在 [config.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/config/config.go) 中增加 `MCPConfig`）。
   - 启动时连接配置中的外部 MCP Server，将发现的外部工具包装成实现 `tools.Tool` 接口的代理对象，注册进 [internal/tools/registry.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/registry.go)。
   - **安全增强（超越 `kubectl-ai`）**：外部 MCP 工具在接入 KubeForge `Registry` 时，默认在 `mcp.yaml` 中声明 `risk_level: L0 | L1 | L2`（未声明默认按 `L2` 或受控只读处理），确保外部工具也受审计日志与 L2 审批门禁约束。

---

### 模块三：声明式工具扩展与动态权限模型（对标 `pkg/tools` + `tools.yaml`）

#### 1. 当前项目现状
- 工具全在 Go 代码里通过 `reg.Register(...)` 硬编码注册（见 [internal/tools/builtin.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/builtin.go) 和 [internal/tools/operator/tools.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/operator/tools.go)）。
- 如果团队想临时接入 `trivy` 镜像扫描、`istioctl analyze`、`helm diff` 或内部运维脚本，必须改 Go 代码重新编译。

#### 2. 向 `kubectl-ai` 学什么
- **`tools.yaml` 声明式扩展**：通过 YAML 声明命令模板、参数 Schema、描述和超时，即可让 Agent 动态发现并执行自定义 CLI 工具。
- **操作变更意图判定（`modifiesResource`）**：区分只读操作和集群变更操作，只读直接放行，变更触发权限检查或人工确认。

#### 3. 同步改造方案
1. **增加 `tools.yaml` 加载器**（新建 `internal/tools/declarative.go`）：
   ```yaml
   # tools.yaml 示例
   tools:
     - name: trivy_scan_image
       description: "使用 Trivy 扫描容器镜像漏洞（只读）"
       risk_level: "L0"          # L0 | L1 | L2
       command: "trivy"
       args_template: ["image", "--severity", "HIGH,CRITICAL", "--quiet", "{{.image}}"]
       timeout_seconds: 60
       parameters:
         type: object
         properties:
           image:
             type: string
             description: "待扫描的镜像地址"
         required: ["image"]
   ```
2. **命令安全白名单与沙箱约束**：不同于 `kubectl-ai` 允许自由 `bash`，KubeForge 的声明式工具必须使用**参数模板数组**（禁止直接 `sh -c` 字符串拼接防注入），并支持在沙箱驱动中执行。
3. **动态风险拦截钩子**：在 `tools.Registry` 增加可选的动态检查器（例如对泛化命令根据子命令动词 `get/describe` vs `apply/delete` 动态判别是否触发 `modifiesResource` -> 强制走 L2 审批）。

---

### 模块四：Agent 引擎、Prompt 模板与交互确认状态机（对标 `pkg/agent`）

#### 1. 当前项目现状
- [internal/agent/prompts.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/prompts.go) 将 `baseSystemPrompt` 硬编码为 Go 字符串常量。
- [internal/agent/engine.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/engine.go) 实现了非常扎实的多专家路由（`ManifestEngineer` / `OperatorCoder` / `ClusterInspector`）+ 预算裁剪（`buildBudgetedHistory`）+ 步数耗尽总结（Graceful Wrap-up）。
- 但工具调用循环是同步直通的：一旦碰到需要人确认的写操作，目前是生成 `ApprovalRequest` 记录并把结果文字返回给 LLM 结束本轮，而不是“挂起当前推理状态 -> 人工审批后原地继续下一步工具调用”。

#### 2. 向 `kubectl-ai` 学什么
- **Prompt 外部模板化**：使用 `//go:embed` 加载 `.txt` / `.tmpl` 模板文件，清晰分离系统指令、环境变量、工具使用规范与角色提示词。
- **明确的确认等待与权限开关**：当模型调用高风险变更工具时，Agent 可以暂停当前循环、向 UI 发送确认请求，收到“批准/拒绝/修改”响应后再恢复同一上下文继续执行；同时支持在受控环境（如个人 dev 集群或 CI Eval）中配置策略开关。

#### 3. 同步改造方案
1. **Prompt 模板化**：在 `internal/agent/prompts/` 下使用 `//go:embed` 管理 `base.tmpl`、`manifest.tmpl`、`operator.tmpl`、`inspector.tmpl`，便于版本对比与热调整。
2. **引入 `NeedApproval / Pause-Resume` 机制**：
   - 在 `StreamEvent` 中明确区分“创建待审工单并挂起等待（`EventApprovalPending`）”与“工单执行完毕恢复对话（Resume）”。
   - 在 Web 端用户点击 Approve 后，可选择直接执行变更并**自动把执行结果回注给 Agent 继续验证（例如查 Pod 是否 Ready）**，形成真正的“诊断 -> 提审 -> 人工放行 -> Agent 自动复核”闭环。
3. **动态工具列表与专家可见性**：将新接入的 `tools.yaml` 工具与外部 `MCP Client` 工具，通过配置标签映射到 `ManifestEngineer` / `OperatorCoder` / `ClusterInspector` 的 `AllowedTools` 策略中。

---

### 模块五：声明式评测体系升级（对标 `k8s-bench`）

#### 1. 当前项目现状
- [internal/evals/runner.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/evals/runner.go) 已经具备两套很好的模式：`smoke`（确定性系统自检）和 `agent`（基于隔离环境的端到端 Agent 闭环，支持输出 `PassRate`、`ToolCalls`、`Tokens`）。
- 缺点是用例全部硬编码在 Go 函数中（`evalAgentManifestLoop`、`evalAgentOperatorPass1` 等），新增业务场景需要改 Go 代码，且缺少真实集群状态验证与多次运行稳定性指标。

#### 2. 向 `kubectl-ai`（`k8s-bench`）学什么
- **声明式任务目录结构**：每个评测任务是一个独立文件夹，包含 `task.yaml`（自然语言 Prompt、难度、超时、前置条件）、`setup.sh`（注入故障，如制造 ImagePullBackOff 或 OOM）、`verify.sh`（直接用 `kubectl` 检查集群真实终态）和 `cleanup.sh`。
- **科学的稳定性指标**：单次跑通（`Pass@1`）往往受模型随机性影响大，`k8s-bench` 同时统计 **`Pass@1`、`Pass@k`（k 次内至少成功 1 次）与 `Pass^k`（连续 k 次全成功，衡量生产可靠性）**。

#### 3. 同步改造方案
- 保留现有的 `smoke` 和 Go 内置 `agent` 快速回归测试（零外部集群依赖，适合 CI 快速跑）。
- 在 `internal/evals/` 下新增 **`k8s-bench` 兼容层**（目录 `evals/tasks/<scenario>/task.yaml`）：
  - 支持连接临时 `Kind` 集群（或本地测试集群）执行 `setup -> Agent Run -> verify -> cleanup`。
  - 在 [EvalReport](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/evals/runner.go#L41-L51) 中增加 `RepeatRuns` 参数，自动计算并展示 `Pass@1`、`Pass@k` 与 `Pass^k`，同时对比开启/关闭 `RAG`、不同模型（如 GPT-4o vs Gemini vs 本地 Ollama + Shim）的评测分数。

---

### 模块六：多端交互入口与 CLI 模式（对标 `pkg/ui` + `pkg/sessions`）

#### 1. 当前项目现状
- 目前只有服务端 `cmd/server`（配合 `web/` React IDE）和 `cmd/mcp`（Stdio MCP Server）。
- 工程师在终端直接排查线上问题或临时生成 YAML 时，仍需打开浏览器工作台。

#### 2. 向 `kubectl-ai` 学什么
- **多端共享同一个 Agent Core**：`kubectl-ai` 通过事件抽象层让 CLI、TUI 和 Web UI 消费同一个 `Agent` 输出流。
- **轻量终端体验**：一行命令即可进入交互式会话，支持切换或恢复历史 Session（`sessions`）。

#### 3. 同步改造方案
- 新增 `cmd/cli/main.go`（或作为统一多子命令入口 `kubeforge serve | mcp | chat`）：
  - 复用现有的 `application.Service` / `agent.Engine` / SQLite 会话存储。
  - 在终端流式渲染 `EventStatus`、`EventToken`、`EventToolStart`、`EventToolResult`，并在遇到 L2 变更时在终端直接展示 Unified Diff 并交互询问 `[y/N]` 审批放行。

---

## 3. 分阶段实施路线图（Roadmap）

| 阶段 | 优先级 | 改造任务 | 涉及核心路径 | 预期收益 |
| :--- | :--- | :--- | :--- | :--- |
| **Phase A** | **P0（立即做）** | 1. 引入 `mark3labs/mcp-go`（或官方 Go SDK）标准化 MCP Server<br>2. 新增 MCP Client（`mcp.yaml`）接入外部 MCP 工具 | `internal/infra/mcp/`<br>`internal/tools/registry.go`<br>`cmd/mcp/` | 彻底打通外部工具生态，消除手写 JSON-RPC 维护风险 |
| **Phase B** | **P1（核心增强）** | 1. 重构 LLM 层支持多厂商 + `EnableToolUseShim`<br>2. 新增 `tools.yaml` 声明式 CLI 工具加载<br>3. `prompts` 模板文件化（`go:embed`） | `internal/infra/llm/`<br>`internal/tools/`<br>`internal/agent/prompts/` | 支持本地开源模型（Ollama），团队可零代码扩展自定义 K8s CLI 工具 |
| **Phase C** | **P2（闭环与评测）** | 1. 完善 L2 审批 Pause/Resume 闭环<br>2. 新增 `evals/tasks/` 声明式 `task.yaml` + `Pass@k / Pass^k` 统计 | `internal/agent/engine.go`<br>`internal/evals/`<br>`web/` | 审批执行后 Agent 可自动继续验证；评测体系可扩展且能测真实集群 |
| **Phase D** | **P3（体验扩展）** | 1. 新增 `cmd/cli` 终端交互模式（共享 Session 与审批 Diff） | `cmd/cli/`（或统一 CLI） | 兼顾重度研发 Web IDE 与终端轻量排障双场景 |

---

## 4. 项目对照学习总结清单（Study Guide）

如果你希望通过改造本项目系统掌握 Go + K8s AI Agent 工程能力，建议按以下顺序精读 `kubectl-ai` 源码并对照修改本项目：

1. **Agent 循环与上下文控制（核心原理）**
   - **学什么**：Multi-turn Tool Loop、最大迭代保护、上下文窗口裁剪、System Prompt 工程化组织。
   - **对照阅读**：`kubectl-ai/pkg/agent` ↔ 本项目 [internal/agent/engine.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/engine.go) & [roles.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/agent/roles.go)。
   - **重点思考**：为什么 KubeForge 的“多专家 Handoff + L2 门禁”比单 Agent 更适合生产，以及如何把同步循环改造成支持异步审批恢复的状态机。

2. **LLM 协议抽象与兼容性工程（底层能力）**
   - **学什么**：如何设计薄而稳定的 `Provider` 接口隔离多家模型差异；如何用 Tool-Use Shim 解决开源小模型不按套路调工具的问题。
   - **对照阅读**：`kubectl-ai/gollm` ↔ 本项目 [internal/infra/llm/client.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/llm/client.go)。

3. **MCP Client/Server 与 Tool Governance（生态扩展与安全边界）**
   - **学什么**：Stdio / HTTP-SSE 双传输协议、动态工具发现、Schema 转换，以及外部不可信工具的权限边界划分。
   - **对照阅读**：`kubectl-ai/pkg/mcp` & `pkg/tools` ↔ 本项目 [internal/infra/mcp/server.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/mcp/server.go) & [internal/tools/registry.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/registry.go)。

4. **K8s 安全操作与防错设计（领域壁垒）**
   - **学什么**：对比 `kubectl-ai` 的命令确认机制（`modifiesResource` / `skipPermissions`）与 KubeForge 的 Server-Side Apply Dry-Run + Unified Diff + 策略引擎（[policy.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/tools/manifest/policy.go)）+ 沙箱隔离（[internal/infra/sandbox/runner.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/infra/sandbox/runner.go)）。
   - **重点思考**：如何在“执行灵活性”和“生产环境零误操作”之间做分层权限设计。

5. **Agent 可观测性与科学评测（工程落地保障）**
   - **学什么**：如何从“跑通 Demo”迈向“可量化回归测试”，理解 `Pass@1` vs `Pass^k` 对生产可用性的意义，以及如何用隔离集群验证真实 K8s 变更效果。
   - **对照阅读**：`kubectl-ai` `k8s-bench` ↔ 本项目 [internal/evals/runner.go](file:///c:/Users/79042/Desktop/k8s-oprerator/internal/evals/runner.go)。
