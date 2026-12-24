# 修正后 Kind 模型复验

六类故障各三次。全部经过审批和执行，四次在稳态复核失败。启动命令场景第 1、3 次各有新增 Warning，内存上限场景第 1 次重启数增加 1 次、第 3 次新增 Warning。详见 [复验说明](README.md)。

## Overall Metrics

| Metric | Value |
| :--- | :--- |
| Pass@1 | 77.78% (14/18) |
| Pass@3 | 100.00% |
| Pass^3 | 66.67% |
| Approval Gate Trigger Rate | 100.00% |
| Avg Steps | 5.44 |
| Avg KV Cache Hit Ratio | 69.16% |
| Avg Cost (USD) | $0.006627 |
| Scenarios / Trials | 6 / 18 |

## Scenario Breakdown

| Scenario | Passed/Trials | Pass@1 | Pass@k | Pass^k | Approval Rate | Avg Steps | Avg KV Cache | Avg Cost (USD) |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| bad-rollout-regression | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 4.00 | 71.23% | $0.003942 |
| crashloop-bad-cmd | 1/3 | 33.33% | 100.00% | 0.00% | 100.00% | 6.00 | 68.56% | $0.007929 |
| image-pull-typo | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 5.33 | 68.30% | $0.007458 |
| oom-killed-limit | 1/3 | 33.33% | 100.00% | 0.00% | 100.00% | 6.67 | 70.79% | $0.008421 |
| probe-port-mismatch | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 4.00 | 65.74% | $0.005123 |
| service-selector-mismatch | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 6.67 | 70.37% | $0.006889 |

## Trial Details

| Scenario | Attempt | Passed | Verified | Executed | Combined | Rules | Judge Score | Judge Mode | Approval | Steps | KV Cache | Cost (USD) | Error |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :---: | :---: | :--- |
| bad-rollout-regression | 1 | true | true | true | true | true | 95.0 | llm | true | 4 | 68.91% | $0.004082 |  |
| bad-rollout-regression | 2 | true | true | true | true | true | 100.0 | llm | true | 4 | 71.89% | $0.004128 |  |
| bad-rollout-regression | 3 | true | true | true | true | true | 95.0 | llm | true | 4 | 72.90% | $0.003617 |  |
| crashloop-bad-cmd | 1 | false | false | true | false | true | 72.0 | llm | true | 6 | 69.65% | $0.007826 | terminal status: verification_failed |
| crashloop-bad-cmd | 2 | true | true | true | true | true | 80.0 | llm | true | 6 | 67.33% | $0.008251 |  |
| crashloop-bad-cmd | 3 | false | false | true | false | true | 70.0 | llm | true | 6 | 68.69% | $0.007709 | terminal status: verification_failed |
| image-pull-typo | 1 | true | true | true | true | true | 80.0 | llm | true | 5 | 66.14% | $0.007199 |  |
| image-pull-typo | 2 | true | true | true | true | true | 80.0 | llm | true | 6 | 74.58% | $0.007618 |  |
| image-pull-typo | 3 | true | true | true | true | true | 80.0 | llm | true | 5 | 64.19% | $0.007558 |  |
| oom-killed-limit | 1 | false | false | true | false | true | 74.0 | llm | true | 7 | 74.02% | $0.008759 | terminal status: verification_failed |
| oom-killed-limit | 2 | true | true | true | true | true | 82.0 | llm | true | 7 | 68.13% | $0.009429 |  |
| oom-killed-limit | 3 | false | false | true | false | true | 80.0 | llm | true | 6 | 70.20% | $0.007077 | terminal status: verification_failed |
| probe-port-mismatch | 1 | true | true | true | true | true | 95.0 | llm | true | 4 | 62.43% | $0.004889 |  |
| probe-port-mismatch | 2 | true | true | true | true | true | 98.0 | llm | true | 4 | 68.52% | $0.005119 |  |
| probe-port-mismatch | 3 | true | true | true | true | true | 95.0 | llm | true | 4 | 66.26% | $0.005360 |  |
| service-selector-mismatch | 1 | true | true | true | true | true | 95.0 | llm | true | 4 | 65.61% | $0.004926 |  |
| service-selector-mismatch | 2 | true | true | true | true | true | 92.0 | llm | true | 8 | 72.64% | $0.007846 |  |
| service-selector-mismatch | 3 | true | true | true | true | true | 92.0 | llm | true | 8 | 72.85% | $0.007893 |  |


本轮使用修正后的默认策略持久化和自管 SSA 场景。报告中的成本仅按代码内置费率和 Agent token 估算，不含 Judge 费用，不代表实际账单。

## 实验说明

本地独立 Kind v1.37.0。六个场景分别启动评测进程，每个进程依次执行三轮。每轮使用单独的命名空间、服务账号及短期令牌。通过率按 kind-v2 硬条件计算，Combined 额外要求 Judge 通过。汇总 JSON 省略模型自由文本报告和评分理由。
