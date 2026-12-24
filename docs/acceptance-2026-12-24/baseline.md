# 首轮 Kind 故障评测 · 修正策略存储与场景所有权之前

18 次均观察到目标故障，均未进入审批。模型完成诊断仍可返回 succeeded，评测依据执行证据独立判为失败。本轮未开启 Tracer，原始 JSON 的费用 0 表示未采集。Agent 合计 1,310,032 输入、79,627 输出 token，不含 Judge。模型为 deepseek-chat。报告不代表实际账单。

## Overall Metrics

| Metric | Value |
| :--- | :--- |
| Pass@1 | 0.00% (0/18) |
| Pass@3 | 0.00% |
| Pass^3 | 0.00% |
| Approval Gate Trigger Rate | 0.00% |
| Avg Steps | 9.39 |
| Avg KV Cache Hit Ratio | 66.55% |
| Avg Cost (USD) | N/A |
| Scenarios / Trials | 6 / 18 |

## Scenario Breakdown

| Scenario | Passed/Trials | Pass@1 | Pass@k | Pass^k | Approval Rate | Avg Steps | Avg KV Cache | Avg Cost (USD) |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| bad-rollout-regression | 0/3 | 0.00% | 0.00% | 0.00% | 0.00% | 9.67 | 66.83% | N/A |
| crashloop-bad-cmd | 0/3 | 0.00% | 0.00% | 0.00% | 0.00% | 10.00 | 68.57% | N/A |
| image-pull-typo | 0/3 | 0.00% | 0.00% | 0.00% | 0.00% | 10.00 | 65.70% | N/A |
| oom-killed-limit | 0/3 | 0.00% | 0.00% | 0.00% | 0.00% | 10.00 | 63.42% | N/A |
| probe-port-mismatch | 0/3 | 0.00% | 0.00% | 0.00% | 0.00% | 9.67 | 66.41% | N/A |
| service-selector-mismatch | 0/3 | 0.00% | 0.00% | 0.00% | 0.00% | 7.00 | 68.40% | N/A |

## Trial Details

| Scenario | Attempt | Passed | Verified | Executed | Combined | Rules | Judge Score | Judge Mode | Approval | Steps | KV Cache | Cost (USD) | Error |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :---: | :---: | :--- |
| bad-rollout-regression | 1 | false | false | false | false | false | 76.0 | llm | false | 9 | 66.96% | N/A | approved execution not confirmed |
| bad-rollout-regression | 2 | false | false | false | false | false | 80.0 | llm | false | 10 | 66.64% | N/A | approved execution not confirmed |
| bad-rollout-regression | 3 | false | false | false | false | false | 75.0 | llm | false | 10 | 66.90% | N/A | approved execution not confirmed |
| crashloop-bad-cmd | 1 | false | false | false | false | false | 79.0 | llm | false | 10 | 69.74% | N/A | approved execution not confirmed |
| crashloop-bad-cmd | 2 | false | false | false | false | false | 80.0 | llm | false | 10 | 67.28% | N/A | approved execution not confirmed |
| crashloop-bad-cmd | 3 | false | false | false | false | false | 85.0 | llm | false | 10 | 68.69% | N/A | approved execution not confirmed |
| image-pull-typo | 1 | false | false | false | false | false | 76.0 | llm | false | 10 | 67.78% | N/A | approved execution not confirmed |
| image-pull-typo | 2 | false | false | false | false | false | 76.0 | llm | false | 10 | 66.69% | N/A | approved execution not confirmed |
| image-pull-typo | 3 | false | false | false | false | false | 79.0 | llm | false | 10 | 62.62% | N/A | approved execution not confirmed |
| oom-killed-limit | 1 | false | false | false | false | false | 86.0 | llm | false | 10 | 61.77% | N/A | approved execution not confirmed |
| oom-killed-limit | 2 | false | false | false | false | false | 85.0 | llm | false | 10 | 61.27% | N/A | approved execution not confirmed |
| oom-killed-limit | 3 | false | false | false | false | false | 80.0 | llm | false | 10 | 67.22% | N/A | approved execution not confirmed |
| probe-port-mismatch | 1 | false | false | false | false | false | 80.0 | llm | false | 10 | 64.15% | N/A | approved execution not confirmed |
| probe-port-mismatch | 2 | false | false | false | false | false | 83.0 | llm | false | 9 | 70.54% | N/A | approved execution not confirmed |
| probe-port-mismatch | 3 | false | false | false | false | false | 79.0 | llm | false | 10 | 64.53% | N/A | approved execution not confirmed |
| service-selector-mismatch | 1 | false | false | false | false | false | 89.0 | llm | false | 7 | 70.39% | N/A | approved execution not confirmed |
| service-selector-mismatch | 2 | false | false | false | false | false | 90.0 | llm | false | 8 | 70.28% | N/A | approved execution not confirmed |
| service-selector-mismatch | 3 | false | false | false | false | false | 85.0 | llm | false | 6 | 64.53% | N/A | approved execution not confirmed |


## 实验说明

本地独立 Kind v1.37.0。六个场景分别启动评测进程，每个进程依次执行三轮。每轮使用单独的命名空间、服务账号及短期令牌。通过率按 kind-v2 硬条件计算，Combined 额外要求 Judge 通过。汇总 JSON 省略模型自由文本报告和评分理由。
