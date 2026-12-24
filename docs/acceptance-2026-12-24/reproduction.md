# 稳态失败对照实验

历史证据见 final.json 的 oom-killed-limit 第 1 次、image-pull-typo 第 3 次。历史报告未保存失败时的生效模板和容器终止信息，无法确认当时的具体 limit 或 nginx 退出原因。Judge 指出两项提案都夹带安全上下文和标签变更。原提示词同时要求加固与最小改动，服务端也未对这两类变更检查字段范围。

在 kindest/node:v1.37.0 上采用原 setup.yaml，替换名称及对应标签隔离对照。使用原启动命令和探针。65 秒时观测如下。

| 条件 | 结果 |
| --- | --- |
| busybox:1.36，64Mi | 0/1，重启 2 次，OOMKilled |
| 同负载，192Mi | 1/1，无重启，cgroup memory.peak 为 106057728 字节 |
| nginx:1.27-alpine，额外设置 readOnlyRootFilesystem=true | 0/1，重启 3 次，创建 /var/cache/nginx/client_temp 失败，Read-only file system |
| 同镜像，保留原安全配置 | 1/1，无重启 |

48Mi 的输入量低估了 shell 命令替换的峰值。仅对此评测负载将自动审批范围限制为 128–512Mi，生产工作负载仍需根据自身峰值评估。镜像修复保留当前安全配置，禁止附带加固或放宽安全限制。后续 Kind 报告通过 pod_evidence 记录实际镜像、内存限制、只读标志、Pod 身份、就绪与终止信息。

真实 Kind 已知修复测试使用固定提案，不调用模型。正式模型通过率仍以原始结果为准。
