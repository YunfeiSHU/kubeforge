# KubeForge Kind Incident Eval Benchmark Report

## Overall Metrics

| Metric | Value |
| :--- | :--- |
| Pass@1 | 88.89% (16/18) |
| Pass@3 | 100.00% |
| Pass^3 | 66.67% |
| Approval Gate Trigger Rate | 100.00% |
| Avg Steps | 5.44 |
| Avg KV Cache Hit Ratio | 69.63% |
| Avg Cost (USD) | $0.006734 |
| Scenarios / Trials | 6 / 18 |

## Scenario Breakdown

| Scenario | Passed/Trials | Pass@1 | Pass@k | Pass^k | Approval Rate | Avg Steps | Avg KV Cache | Avg Cost (USD) |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| bad-rollout-regression | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 4.33 | 70.80% | $0.004262 |
| crashloop-bad-cmd | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 6.00 | 70.19% | $0.007701 |
| image-pull-typo | 2/3 | 66.67% | 100.00% | 0.00% | 100.00% | 6.33 | 71.26% | $0.008967 |
| oom-killed-limit | 2/3 | 66.67% | 100.00% | 0.00% | 100.00% | 6.67 | 71.71% | $0.008214 |
| probe-port-mismatch | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 4.00 | 69.14% | $0.005093 |
| service-selector-mismatch | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 5.33 | 64.71% | $0.006169 |

## Trial Details

| Scenario | Attempt | Passed | Verified | Executed | Combined | Rules | Judge Score | Judge Mode | Approval | Steps | KV Cache | Cost (USD) | Error |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :---: | :---: | :--- |
| bad-rollout-regression | 1 | true | true | true | true | true | 95.0 | llm | true | 4 | 70.14% | $0.004116 |  |
| bad-rollout-regression | 2 | true | true | true | true | true | 97.0 | llm | true | 4 | 70.66% | $0.003903 |  |
| bad-rollout-regression | 3 | true | true | true | true | true | 95.0 | llm | true | 5 | 71.60% | $0.004768 |  |
| crashloop-bad-cmd | 1 | true | true | true | true | true | 80.0 | llm | true | 6 | 68.93% | $0.007862 |  |
| crashloop-bad-cmd | 2 | true | true | true | true | true | 80.0 | llm | true | 6 | 72.76% | $0.007295 |  |
| crashloop-bad-cmd | 3 | true | true | true | true | true | 80.0 | llm | true | 6 | 68.88% | $0.007947 |  |
| image-pull-typo | 1 | true | true | true | true | true | 80.0 | llm | true | 6 | 74.13% | $0.007931 |  |
| image-pull-typo | 2 | true | true | true | true | true | 70.0 | llm | true | 6 | 68.69% | $0.009514 |  |
| image-pull-typo | 3 | false | false | true | false | false | 75.0 | llm | true | 7 | 70.95% | $0.009455 | verification failed: rollout did not reach steady state: readyReplicas (0) != replicas (1) |
| oom-killed-limit | 1 | false | false | true | false | false | 74.0 | llm | true | 6 | 67.06% | $0.008135 | verification failed: observed 1 new Warning event(s) during steady-state window |
| oom-killed-limit | 2 | true | true | true | true | true | 89.0 | llm | true | 7 | 68.86% | $0.009186 |  |
| oom-killed-limit | 3 | true | true | true | true | true | 93.0 | llm | true | 7 | 79.21% | $0.007323 |  |
| probe-port-mismatch | 1 | true | true | true | true | true | 98.0 | llm | true | 4 | 70.20% | $0.004865 |  |
| probe-port-mismatch | 2 | true | true | true | true | true | 85.0 | llm | true | 4 | 72.44% | $0.004764 |  |
| probe-port-mismatch | 3 | true | true | true | true | true | 95.0 | llm | true | 4 | 64.77% | $0.005649 |  |
| service-selector-mismatch | 1 | true | true | true | true | true | 95.0 | llm | true | 6 | 65.56% | $0.006683 |  |
| service-selector-mismatch | 2 | true | true | true | true | true | 95.0 | llm | true | 4 | 62.97% | $0.005110 |  |
| service-selector-mismatch | 3 | true | true | true | true | true | 95.0 | llm | true | 6 | 65.58% | $0.006713 |  |


Build revision 640692459bc42115c1015cf22d987d6514ca2866 (dirty=false)
