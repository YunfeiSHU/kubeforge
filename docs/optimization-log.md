# 逐轮优化记录

第 0 轮基线为 `17f3695`。各阶段对应本文件的提交历史，最终评测固定到构建版本。
## A · go test -count=1 ./cmd/eval ./internal/evals 通过，失败或重复试验返回非零，输出文件不得重叠。
## B · scripts/eval-kind.ps1 -CheckOnly 已实测创建、Ready 与删除，无残留集群。去掉 -CheckOnly 执行完整评测。
