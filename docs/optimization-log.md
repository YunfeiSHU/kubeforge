# 逐轮优化记录

第 0 轮基线为 `17f3695`。各阶段对应本文件的提交历史，最终评测固定到构建版本。
## A · go test -count=1 ./cmd/eval ./internal/evals 通过，失败或重复试验返回非零，输出文件不得重叠。
## B · scripts/eval-kind.ps1 -CheckOnly 已实测创建、Ready 与删除，无残留集群。去掉 -CheckOnly 执行完整评测。
## C · SQLite 和 PostgreSQL 16 临时库自动迁移、10 路 CAS、内容篡改拦截及超时隔离通过。agent 与 HTTP 测试通过。旧审批缺摘要需重新提案，启动时超过 30 分钟未完成的写入标记 needs_review，不自动重放。
