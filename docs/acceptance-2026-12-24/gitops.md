# GitOps 交付与回退验收

适用范围为 Incident Run 的 gitops_pr 通道。配置 GitHub 兼容 API、仓库、分支及专用目录。控制器应同步该目录并把未显式指定 namespace 的清单部署至对应命名空间。目标文件约定为 `<prefix>/<namespace>/<小写kind>-<name>.yaml`。接入已有仓库时先核对文件布局，避免旧版 approval-*.yaml 或其他路径重复声明同一资源。程序不会自动删除旧文件。

- 修复使用 apply_manifest。Deployment 回退使用 rollout_undo 和健康 revision，物化历史模板并再次经过策略、预演和审批。两条路径只提交 PR。托管对象禁用集群直写的快照回滚入口。
- 通过 PR 源分支、目标分支核对关联关系。未合并为 awaiting_merge，关闭未合并为 failed。已合并进入 awaiting_sync，此时保留活动任务去重，等待控制器应用。
- 监控器每 30 秒轮询。复核前后读取完整对象并对照目标 UID 和预演 spec。复核不通过或等待同步超过 15 分钟会失败。成功后写入结束时间、gitops_verify 审计及 done 事件。PR 审批单的 executed 表示交付动作已执行，恢复结果以任务终态为准。
- 复现使用专用 Kind、KF_TEST_KIND_CONFIG 和 KF_TEST_KIND_CONTEXT。将 kind get kubeconfig 的输出传给 internal/evals 编译后的测试程序，选择 TestKindGitOps，在 internal/evals 下运行。测试使用本地 httptest 服务，独立模拟同步器消费 PR 中的实际 YAML。无需模型、外部 Git 凭据或远端仓库。
- 覆盖镜像修复新增文件、发布回退按已有 blob SHA 更新、同步前原故障仍存在、同步后实际恢复、重复处理单次审计。TestGitOpsTerminalFailures 覆盖未合并关闭和超时。此验收不涵盖实际 Argo CD 或 Flux 的配置与行为。
