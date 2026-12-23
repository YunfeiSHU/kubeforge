# KubeForge Incident Agent — 分阶段改造留痕日志

> 本文档按小阶段持续记录每次主控验收、DS 会话追踪、核心变更、验证命令输出与对应 Git Commit，保证每一步可追溯、可回滚。
> 架构设计依据：[eino-k8s-incident-agent-design.md](file:///c:/Users/79042/Desktop/k8s-oprerator/docs/eino-k8s-incident-agent-design.md)

---

## 阶段总览

| 阶段 | 名称 | 状态 | Commit / Tag | 验收结论 |
| :--- | :--- | :---: | :--- | :--- |
| **Phase 0** | Git 基线建仓、备份标签与设计 RFC 落盘 | ✅ Done | `archive/pre-eino-platform` | 基线 `go test ./...` 全绿 |
| **Phase 1A** | 仓库安全瘦身（剥离 Operator/Sandbox/Helm，保留 GitOps） | ⏳ Pending | — | — |
| **Phase 1B** | 单库底座升级（Runs/Events/CheckPointStore/Spans/CAS Approval） | ⏳ Pending | — | — |
| **Phase 2A** | 引入 CloudWeGo Eino、LLM 适配与 7 节点 StateGraph 核心编排 | ⏳ Pending | — | — |
| **Phase 2B** | Interrupt/Resume 审批闭环、集群 RV 漂移校验、GitOps 双轨与 PostFixVerifier | ⏳ Pending | — | — |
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
