# 逐轮优化记录

第 0 轮基线为 `17f3695`。各阶段对应本文件的提交历史，最终评测固定到构建版本。
## A · go test -count=1 ./cmd/eval ./internal/evals 通过，失败或重复试验返回非零，输出文件不得重叠。
## B · scripts/eval-kind.ps1 -CheckOnly 已实测创建、Ready 与删除，无残留集群。去掉 -CheckOnly 执行完整评测。
## C · SQLite 和 PostgreSQL 16 临时库自动迁移、10 路 CAS、内容篡改拦截及超时隔离通过。agent 与 HTTP 测试通过。旧审批缺摘要需重新提案，启动时超过 30 分钟未完成的写入标记 needs_review，不自动重放。
## D · Go agent、HTTP、GitOps 本地模拟 API 测试和前端构建通过。真实 Kind Service 已验证生成逆向审批时资源不变，批准后才恢复旧选择器。PR 轮询与集群同步未做真实外部服务联调。
## E · 客户端测试及真实 Kind 六项已知修复全部通过，副本变更重置稳定窗口
## F · Edge 模拟 HTTP 验证取消和确认、漂移、拒绝、续传、Trace、等待合并，Go HTTP/MCP/评测测试和前端构建通过
## F 补测 · 真实 HTTP 路由和数据库下父子 span、最大耗时、输入输出、缓存比例和成本通过 race 测试
## 最终复验 · 6406924 通过 16/18，审批执行 18/18，Judge 无降级，双格式归档，生产稳定性未签署
## G · 四组对照复现，六场景已知修复通过，追加两项 Kind 复测通过。历史根因证据边界见 reproduction.md
## H · 本地 Git API 联调真实 Kind 镜像修复，关闭未合并、超时、重复处理测试及全量 race、前端构建与工作台冒烟通过
## I · 全量 Go 测试通过。真实 Kind 镜像修复与发布回退分别为 27.40s、29.89s，均经本地 PR 文件同步并复核成功
