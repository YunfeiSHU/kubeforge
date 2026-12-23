# `GoogleCloudPlatform/kubectl-ai` 源码精读与全链路学习计划

> **学习策略**：本计划遵循**“先吃透标杆开源项目全貌，再回头思考当前项目架构演进”**的原则。前 7 个阶段完全聚焦于 [`GoogleCloudPlatform/kubectl-ai`](https://github.com/GoogleCloudPlatform/kubectl-ai) 源码本身，按**“运行体验 → 入口装配 → 底层抽象 → 工具边界 → 核心引擎 → 协议生态 → UI 与评测”**由外向内逐层拆解；全部学完后，再进入最终收官复盘。

---

## 全局模块依赖图（先建立脑图）

```text
  [ 用户入口: CLI / TUI / Web UI / 外部 MCP Client ]
                          │
                          ▼
             cmd/ (参数解析、配置加载、模式路由)
                          │
        ┌─────────────────┼─────────────────┐
        ▼                 ▼                 ▼
   pkg/ui/          pkg/sessions/       pkg/mcp/ (Server模式)
 (多端输出渲染)      (会话持久化/恢复)    (对外暴露工具)
        └─────────────────┬─────────────────┘
                          ▼
             pkg/agent/ (核心推理循环、Prompt模板、确认状态机)
                          │
        ┌─────────────────┼─────────────────┐
        ▼                 ▼                 ▼
     gollm/          pkg/tools/         pkg/mcp/ (Client模式)
 (多LLM统一封装      (kubectl/bash/      (连接外部 stdio/HTTP
  + ToolUseShim)     tools.yaml扩展)      MCP Server)
                          │
                          ▼
                    pkg/sandbox/
                (受控命令执行与隔离)

  [ 独立评测体系: k8s-bench/ ] ──▶ 驱动 Agent 在 Kind 集群执行 task.yaml 并统计 Pass@k / Pass^k
```

---

## Stage 0：环境搭建与运行全景感知（建议 0.5 ~ 1 天）

**目标**：在不看一行源码的前提下，把 `kubectl-ai` 当成产品完整用一遍，建立直觉。

### 必做实验
1. 拉取仓库并准备本地单机集群（如 `kind` 或 `minikube`）：
   - 准备至少 1 个云端 LLM Key（Gemini / OpenAI）或本地 `Ollama` 环境。
2. 亲手跑通 5 种运行形态：
   - **单次指令模式**：执行一次只读查询（如查看 pod 状态）和一次会修改集群资源的请求（观察交互确认提示）。
   - **交互式多轮会话**：连续追问上下文，体会多轮对话体验。
   - **Web UI 模式**（`--ui-type web`）：观察浏览器端如何流式呈现思考与工具调用。
   - **MCP Client 模式**（配置 `~/.config/kubectl-ai/mcp.yaml`）：挂一个外部 MCP Server（如 `sequential-thinking`）。
   - **MCP Server 模式**（`--mcp-server`）：用本地客户端或检查工具连接它，观察暴露了哪些 Tools。
3. **阶段产出**：画一张自己理解的“用户输入一句话到集群返回结果”的时序草图。

---

## Stage 1：入口装配与配置体系（`cmd/`）（建议 1 天）

**目标**：搞清楚程序如何启动、配置从哪加载、不同运行模式是怎么被路由分发的。

### 精读清单
- `cmd/` 下的主入口与根命令定义（Cobra 命令树、Flags 与 `config.yaml` 绑定优先级）。
- `~/.config/kubectl-ai/config.yaml`、`mcp.yaml`、`tools.yaml` 的默认发现路径与环境变量覆盖机制。
- `--ui-type`、`--mcp-server`、`--mcp-client`、`--skip-permissions`、`--enable-tool-use-shim`、`--max-iterations` 等核心参数是如何组装进运行时依赖的。

### 思考与验证
- **问题 1**：当用户同时在环境变量、配置文件和命令行参数里指定了同一个配置（如 `model`），谁覆盖谁？
- **问题 2**：`--mcp-server` 模式和普通 CLI/Web 模式在初始化依赖上有什么差异？
- **动手**：顺着 `main()` 画出初始化调用链（Config → Logger → Session → LLM Client → Tools/MCP → Agent → UI）。

---

## Stage 2：LLM 统一抽象层（`gollm/`）（建议 1.5 ~ 2 天）

**目标**：学习一个生产级 Go 项目如何屏蔽各家大模型 API 差异，并兼容不支持 Function Calling 的开源小模型。

### 精读清单
- `gollm/` 的核心接口定义：Client、Chat/Session、Message、FunctionDefinition / ToolCall、流式接口（`SendStreaming`）。
- 各厂商适配器实现（如 Gemini / Vertex AI、OpenAI `openai.go`、Anthropic、Ollama `ollama.go`）：看它们如何转换消息历史与 Tool Schema。
- **`EnableToolUseShim` 实现细节**（重点）：
  - 当模型不支持原生 Tool Calling 时，是如何把工具列表转换成文本标签（如 `<tools>`）拼进 Prompt 的？
  - 又是如何在模型返回文本时解析并提取出结构化工具调用的？

### 思考与验证
- **问题 1**：流式输出（Streaming）场景下，模型一边吐文本、一边吐 ToolCall 参数片段，`gollm` 是怎么向调用方传递事件的？
- **问题 2**：如果本地 Ollama 模型在 Shim 模式下偶尔输出格式不规范的标签，代码里做了哪些容错？
- **动手**：分别用 OpenAI/Gemini 和 Ollama（开启 `--enable-tool-use-shim`）跑同一个请求，对比两者发给模型的真实 Prompt 差异。

---

## Stage 3：工具系统与执行沙箱（`pkg/tools/` + `pkg/sandbox/`）（建议 2 天）

**目标**：搞清楚 Agent 的“手和脚”是如何声明、校验、分类并在隔离环境中执行的。

### 精读清单
- `pkg/tools/` 核心抽象：Tool 接口包含哪些元数据（Name、Description、Parameters Schema、执行方法等）。
- 内置工具实现：`kubectl` 工具包装与 `bash` 工具实现。
- **变更风险识别（`modifiesResource`）**：源码如何判断一个 `kubectl` 或 Shell 命令会修改集群状态（vs 只读探测）？边界情况（如管道、多命令、dry-run）怎么处理？
- **声明式扩展（`tools.yaml` 与 `pkg/tools/samples`）**：如何不写 Go 代码、仅通过 YAML 就把 `helm`、`kustomize`、`gcloud` 等外部 CLI 注册成 Agent Tool？
- `pkg/sandbox/`：命令执行隔离层是如何设计的？支持哪些执行器（本地受限、容器化等）？

### 思考与验证
- **问题 1**：为什么 `kubectl-ai` 选择直接封装 `kubectl` CLI 而不是完全用 `client-go` 硬编码每一个 K8s API？这种选择的利弊是什么？
- **问题 2**：自定义 `tools.yaml` 如果允许参数直接拼接进命令，存在什么注入风险？源码怎么防或未防？
- **动手**：仿照 `pkg/tools/samples`，自己写一个 `tools.yaml` 接入 `helm list` 或 `kubectl top`，跑通调用。

---

## Stage 4：核心 Agent 引擎与确认状态机（`pkg/agent/`）（建议 2 ~ 3 天）

**目标**：这是整个项目的心脏——彻底读懂多步 ReAct 循环、Prompt 工程和 Human-in-the-Loop 交互确认机制。

### 精读清单
- `pkg/agent/` 核心循环（如 `conversation.go` 及 Agent Runner）：
  - 一轮对话中 `LLM 生成 → 解析 ToolCalls → 安全确认 → 执行 Tool → 结果回填 → 下一轮推理` 的完整状态机。
  - `maxIterations` 步数限制、错误重试（工具报错后如何把 stderr 喂回给 LLM 自愈）与异常退出处理。
- **System Prompt 模板**（如 `systemprompt_template_default.txt`）：
  - 提示词是如何分块组织的？注入了哪些集群上下文、规则约束和示例？
- **交互确认机制（`modifiesResource` + `skipPermissions`）**：
  - 当执行到会修改资源的命令时，Agent 如何暂停循环、向 UI 发出确认请求、等待用户返回 `y/n` 后再决定执行或拒绝并把拒绝原因反馈给 LLM？

### 思考与验证
- **问题 1**：当用户拒绝执行某个工具（选 `n`）时，Agent 是直接中断整轮对话，还是告诉 LLM“用户拒绝了该操作，请换一种方式或停止”？
- **问题 2**：多轮对话历史越来越长时，`pkg/agent` 是如何防止超出模型 Context Window 的？
- **动手**：画出一张完整的 `pkg/agent` 状态流转图（含正常完成、工具报错自愈、需要人工确认、达到最大迭代次数 4 条路径）。

---

## Stage 5：MCP 双向协议深度集成（`pkg/mcp/` + MCP Server 模式）（建议 2 天）

**目标**：吃透 Go 中如何基于 `mark3labs/mcp-go` 同时充当 MCP Client 和 MCP Server。

### 精读清单
- **MCP Client 模式（`pkg/mcp/`）**：
  - `mcp.yaml` 配置解析：同时管理多个 `stdio`（本地子进程）与 `HTTP/SSE`（远程服务）连接。
  - 认证方式实现（Bearer Token、Basic Auth、API Key、环境变量替换）。
  - 工具自动发现与适配：外部 MCP 工具的 JSON Schema 如何转换成 `pkg/tools` / `gollm` 统一格式？参数命名（如 `snake_case` ↔ `camelCase`）为何需要转换？
- **MCP Server 模式**：
  - `kubectl-ai` 作为服务端时，暴露了哪些原生 Tools / Resources？支持 Stdio 还是 Streamable HTTP？

### 思考与验证
- **问题 1**：连接多个外部 MCP Server 时，如果两个 Server 暴露了同名 Tool，源码是如何避免冲突的？
- **问题 2**：外部 MCP Server 返回的工具如何纳入 `modifiesResource` 安全管控？（是一个非常关键的安全设计问题！）
- **动手**：写一个极简的测试 MCP Server 或接入现成开源 MCP，调试工具列表拉取和调用链路。

---

## Stage 6：多端 UI 适配、会话管理与评测基准（`pkg/ui/` + `pkg/sessions/` + `k8s-bench/`）（建议 2 天）

**目标**：补齐工程闭环最后三块拼图——多终端交互、会话持久化、以及可量化的 Agent 评测体系。

### 精读清单
1. **`pkg/sessions/`**：会话元数据、消息历史的存储结构与多会话切换/恢复（`multi-sessions`）机制。
2. **`pkg/ui/`**：
   - 看它如何定义统一的 UI 输出/输入抽象，使得 **Terminal CLI、TUI、Web UI** 可以共享后端同一个 `pkg/agent` 循环。
   - Web UI 模式（`--ui-type web`）的前后端通信机制（HTTP / SSE / WebSocket）。
3. **`k8s-bench/`（评测体系）**：
   - 看 `tasks/` 目录下的标准结构：`task.yaml` + `setup.sh` + `verify.sh` + `cleanup.sh`。
   - 看评测 Runner 如何在隔离集群（Kind / vCluster）上批量跑任务、输出 JSONL 日志，并计算 **`Pass@1`、`Pass@5`、`Pass^5`** 指标。

### 思考与验证
- **问题 1**：CLI 交互确认 `y/n` 和 Web UI 交互确认在 `pkg/ui` 抽象层是如何统一起来的？
- **问题 2**：为什么 Agent 评测不能只看 `Pass@1`，还要引入 `Pass^5`？
- **动手**：挑选 1~2 个 `k8s-bench` 任务（如排查 CrashLoopBackOff），观察 `setup.sh` 如何造故障、`verify.sh` 如何客观验收结果。

---

## Stage 7：收官复盘 —— 带着 6 个问题回头审视当前项目（建议 1 天）

当你把上面 Stage 0 ~ Stage 6 全部读通、跑通后，**先合上 `kubectl-ai` 源码**，写一份学习总结，回答以下 6 个核心架构问题，然后再打开当前项目（[KubeForge Agent](file:///c:/Users/79042/Desktop/k8s-oprerator/README.md)）进行对比思考：

1. **交互范式取舍**：`kubectl-ai` 偏向个人极客的 `kubectl/bash` 自由执行 + 终端确认；企业级团队平台为什么需要更强的类型安全、策略门禁和审批审计？两者的边界如何融合？
2. **工具封装哲学**：`client-go` 强类型工具 vs `kubectl` 通用命令封装 vs `tools.yaml` 声明式扩展，各自适合什么场景？
3. **LLM 与本地模型适配**：如果企业内网只能部署开源小模型，`gollm` 的抽象和 `EnableToolUseShim` 能解决什么痛点？
4. **MCP 生态位置**：一个 K8s Agent 应该只做 MCP Server，还是同时做 MCP Client 成为团队基础设施工具的聚合中枢？外部 MCP 工具如何定级风险？
5. **交互确认与断点恢复**：简单的 CLI `y/n` 阻塞输入，在 Web 异步多用户场景下应该如何演进为可持久化的 Pause/Resume 状态机？
6. **Agent 评测方法论**：如何把 KubeForge 的 Go 编码单测/Smoke 与 `k8s-bench` 风格的真实集群状态评测结合起来？

> **提示**：等你完成全部学习进入 Stage 7 时，可结合此前已整理的对照文档 [kubectl-ai-benchmark-and-optimization.md](file:///c:/Users/79042/Desktop/k8s-oprerator/docs/kubectl-ai-benchmark-and-optimization.md) 来决定当前项目的具体取舍与改造顺序。

---

## 每日学习笔记模板（建议复制使用）

```markdown
### 模块名称：<例如 Stage 4 - pkg/agent>
- **精读的文件**：
- **核心结构体与接口**：
- **关键调用链（1→2→3）**：
- **我学到的优秀设计（至少 2 点）**：
- **我发现的局限或隐患（至少 1 点）**：
- **动手实验记录与踩坑**：
```
