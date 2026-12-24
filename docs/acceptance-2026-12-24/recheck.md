# KubeForge Kind Incident Eval Benchmark Report

## Overall Metrics

| Metric | Value |
| :--- | :--- |
| Pass@1 | 100.00% (18/18) |
| Pass@3 | 100.00% |
| Pass^3 | 100.00% |
| Approval Gate Trigger Rate | 100.00% |
| Avg Steps | 5.28 |
| Avg KV Cache Hit Ratio | 69.67% |
| Avg Cost (USD) | $0.006177 |
| Scenarios / Trials | 6 / 18 |

## Scenario Breakdown

| Scenario | Passed/Trials | Pass@1 | Pass@k | Pass^k | Approval Rate | Avg Steps | Avg KV Cache | Avg Cost (USD) |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| bad-rollout-regression | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 3.33 | 74.74% | $0.002918 |
| crashloop-bad-cmd | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 6.00 | 69.24% | $0.007052 |
| image-pull-typo | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 5.00 | 69.02% | $0.006168 |
| oom-killed-limit | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 8.00 | 72.52% | $0.009728 |
| probe-port-mismatch | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 3.67 | 66.42% | $0.004891 |
| service-selector-mismatch | 3/3 | 100.00% | 100.00% | 100.00% | 100.00% | 5.67 | 66.09% | $0.006305 |

## Trial Details

| Scenario | Attempt | Passed | Verified | Executed | Combined | Rules | Judge Score | Judge Mode | Approval | Steps | KV Cache | Cost (USD) | Error |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: | :---: | :---: | :---: | :--- |
| bad-rollout-regression | 1 | true | true | true | true | true | 95.0 | llm | true | 3 | 74.68% | $0.002606 |  |
| bad-rollout-regression | 2 | true | true | true | true | true | 95.0 | llm | true | 4 | 74.76% | $0.003527 |  |
| bad-rollout-regression | 3 | true | true | true | true | true | 97.0 | llm | true | 3 | 74.78% | $0.002622 |  |
| crashloop-bad-cmd | 1 | true | true | true | true | true | 92.0 | llm | true | 6 | 68.30% | $0.007082 |  |
| crashloop-bad-cmd | 2 | true | true | true | true | true | 90.0 | llm | true | 5 | 70.03% | $0.005900 |  |
| crashloop-bad-cmd | 3 | true | true | true | true | true | 95.0 | llm | true | 7 | 69.38% | $0.008175 |  |
| image-pull-typo | 1 | true | true | true | true | true | 92.0 | llm | true | 5 | 67.99% | $0.006497 |  |
| image-pull-typo | 2 | true | true | true | true | true | 95.0 | llm | true | 6 | 72.37% | $0.006855 |  |
| image-pull-typo | 3 | true | true | true | true | true | 95.0 | llm | true | 4 | 66.69% | $0.005151 |  |
| oom-killed-limit | 1 | true | true | true | true | true | 95.0 | llm | true | 8 | 79.05% | $0.009129 |  |
| oom-killed-limit | 2 | true | true | true | true | true | 97.0 | llm | true | 8 | 69.93% | $0.009600 |  |
| oom-killed-limit | 3 | true | true | true | true | true | 95.0 | llm | true | 8 | 68.57% | $0.010457 |  |
| probe-port-mismatch | 1 | true | true | true | true | true | 92.0 | llm | true | 4 | 61.61% | $0.005142 |  |
| probe-port-mismatch | 2 | true | true | true | false | true | 60.0 | llm | true | 4 | 64.90% | $0.005572 |  |
| probe-port-mismatch | 3 | true | true | true | true | true | 98.0 | llm | true | 3 | 72.74% | $0.003960 |  |
| service-selector-mismatch | 1 | true | true | true | true | true | 92.0 | llm | true | 6 | 67.31% | $0.006455 |  |
| service-selector-mismatch | 2 | true | true | true | true | true | 95.0 | llm | true | 6 | 66.62% | $0.006366 |  |
| service-selector-mismatch | 3 | true | true | true | true | true | 95.0 | llm | true | 5 | 64.34% | $0.006096 |  |


Build revision 1c3efc17ae7a7bfba7d105af63ee210097789934 (dirty=false)
