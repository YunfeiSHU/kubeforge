# 1c3efc1 与 6406924 的 Kind 验收对比

[本轮逐次报告](recheck.md) · [本轮 JSON](recheck.json) · [上轮 JSON](final.json)

使用 deepseek-chat 执行 Agent 与 Judge，六个场景并行，各自按顺序执行三次。Kind 节点 v1.37.0，预拉取 busybox:1.36 和 nginx:1.27-alpine。每次均使用独立命名空间和 Run ID。保留全部首跑结果，无付费补跑。

## 总体结果

| 指标 | 上轮 | 本轮 |
| --- | ---: | ---: |
| 功能通过 | 16/18 | 18/18 |
| 故障已观察 | 18/18 | 18/18 |
| 未修复对照被拦截 | 18/18 | 18/18 |
| 触发审批 | 18/18 | 18/18 |
| 执行审批 | 18/18 | 18/18 |
| 稳态复核通过 | 16/18 | 18/18 |
| 功能与 Judge 同时通过 | 16/18 | 17/18 |
| Pass@1 | 88.89% | 100.00% |
| Pass@3 | 100.00% | 100.00% |
| Pass^3 | 66.67% | 100.00% |
| 平均缓存命中率 | 69.63% | 69.67% |
| 模型 Judge 评分次数 | 18 | 18 |
| Judge 通过 | 18/18 | 17/18 |
| Judge 平均分 | 87.28 | 92.50 |
| 平均步骤 | 5.44 | 5.28 |
| 平均耗时（秒） | 39.13 | 36.55 |
| input_tokens | 604206 | 578689 |
| output_tokens | 38648 | 32372 |
| cached_tokens | 422144 | 403328 |
| Agent 估算费用（美元） | 0.121220 | 0.111190 |

Pass@1 按全部单次试验计算，Pass@3 和 Pass^3 分别统计至少一次和三次全部通过的场景占比。费用按项目内置费率估算，未含 Judge。

## 各场景功能通过次数与 Judge 均分

| 场景 | 上轮 | 本轮 | 上轮均分 | 本轮均分 | 本轮第 1 至 3 次得分 |
| --- | ---: | ---: | ---: | ---: | --- |
| bad-rollout-regression | 3/3 | 3/3 | 95.67 | 95.67 | 95 / 95 / 97 |
| crashloop-bad-cmd | 3/3 | 3/3 | 80.00 | 92.33 | 92 / 90 / 95 |
| image-pull-typo | 2/3 | 3/3 | 75.00 | 94.00 | 92 / 95 / 95 |
| oom-killed-limit | 2/3 | 3/3 | 85.33 | 95.67 | 95 / 97 / 95 |
| probe-port-mismatch | 3/3 | 3/3 | 92.67 | 83.33 | 92 / 60 / 98 |
| service-selector-mismatch | 3/3 | 3/3 | 95.00 | 94.00 | 92 / 95 / 95 |

## 本轮未通过项

- probe-port-mismatch #2 — Judge 未通过，Judge 60 分。

[故障清单](../../evals/scenarios/probe-port-mismatch/setup.yaml) 中容器、Service 目标端口与存活探针均为 80，错误的就绪探针使用 8080。[评测关键词](../../evals/scenarios/probe-port-mismatch/task.yaml) 包含 8080。Judge 第 2 次把它解释为应恢复的端口，与[独立恢复检查](../../internal/evals/conditions.go)要求的 80 相反。原始评分保留 60 分，低于 70 分阈值，未重评。建议后续明确区分故障值与期望值。

## 稳态与归档

OOM 三次生效上限依次为 256Mi、128Mi、256Mi。镜像三次均恢复为 nginx:1.27-alpine。上述六次终态 Pod 均 Ready 且重启为零。上轮两类失败本轮均未重现。每项仅三次试验，不能据此推断生产环境的长期可靠性。

已逐条核对合并 JSON 与本机 bin/fresh-*.json 一致，保留模型报告、执行结果、Judge 说明及 Pod 证据。分场景日志和 Markdown 留在本机 bin/fresh-*。删除集群前最后两个试验命名空间处于 Terminating，随后删除专用集群 kf-fresh-1c3efc1，kind get clusters 确认无残留集群。
