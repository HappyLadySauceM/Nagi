# E0 群聊接续基线取证记录

截至 2026-12-03，冻结分类结果的工程回放已通过。真实留出集的有效接续成功率和必须回复决策召回率均待测。要得到首份真实基线，需要把请求到达时的资格、最后决策、平台回执和人工裁定对到同一个逻辑请求上。

## 复现工程回放

V3 设计评审的源码锚点是 `0ff099fdadd389ee58cba726bf826c8d9396a68a`。本次复测使用 `16bb70e4525613cdf831fb4084228583c726fee6`，两者之间只有 CI 工作流改动。从仓库根目录执行：

```sh
git rev-parse HEAD
sha256sum internal/intent/application/testdata/conversation-replay/cases.jsonl
go test -count=1 ./internal/intent/application -run '^(TestSceneSpeechMatrix|TestConversationReplay)$'
```

场景矩阵和多轮回放均通过。多轮样本文件 SHA-256 为 `42449a4365cd68a5bb2a078dc5dbe2b921926af4f0291270bc8c885a4a771a35`，共 24 段，其中 22 段合成、2 段据用户摘句重建。运行器将冻结的分类输出交给生产决策流程，分类网络和发送使用替身。这批样本用于确定性回归。[回放说明](../internal/intent/application/testdata/conversation-replay/README.md) · [运行器](../internal/intent/application/conversation_replay_test.go#L101)

## 第一份真实证据由谁提供

1. **部署方定位历史案例。** 提供环境、事件时间及其时区、当时运行的 API 镜像 digest 和对应完整 revision、Prompt hash、模型及策略版本。构建流程为镜像写入 `org.opencontainers.image.revision`，可用部署记录核验历史版本。[状态字段](../cmd/app/svc/servicecontext.go#L225) · [构建标签](../.github/workflows/build-images.yml#L306)
2. **由获准管理员在来源侧关联证据。** 先核对留存、历史读取、评估用途与披露授权。冻结允许采样的群/会话、入站区间、时间窗及撤权处理。按稳定伪名记录原始入站、job、各次决策/run、WAIT 请求及合并成员、出站台账与平台回执。对该案例 另取有无焦点、分类是否调用及跳过/失败原因、实际 `target` 与 `focus_relation`、规则、最终动作、投递状态。截图只支持 B01、group、R09、`no_response_needed` 和界面未见发送，具体故障层待核。[决策及快照](../internal/intent/infrastructure/pg.go#L135) · [等待归并](../internal/intent/infrastructure/requests.go#L198) · [投递结算](../internal/outbound/infrastructure/pg.go#L551)
3. **标注者先独立裁定，再看候选结果。** 根据到达时可见的授权上下文标记 `must_reply`、是否接续、预期对象/话题与 SLA。根据完整观察窗另标归属、回答是否相关且完成、是否重复。困难与留出样本由两人独立标注，冲突交第三人或标歧义。评分文件只需脱敏标识、结构化标签、状态、时间及覆盖信息，原文与凭据留在授权环境内。
4. **评估负责人冻结留出清单。** 记录数据集版本及导出 hash、标签版本、观察截止时间、来源、群/会话和表达族，确保跨划分隔离。历史样本的授权、留存和可评分请求数待确认。现有导出器会读消息和快照，即使 dry-run 也只输出数量。`--baseline-release` 是调用方填写的版本。[历史观测](intent-memory-quality-plan.md#L7) · [导出授权条件](../cmd/nagi-eval/dataset.go#L110) · [导出入口](../cmd/nagi-eval/main.go#L59)

## G6 在什么条件下计数

| 指标 | 分母，每个成熟逻辑请求计一次 | 分子 | 真实留出集 |
|---|---|---|---|
| 必须回复决策召回率，目标 ≥97% | 到达时符合预定权限与可观察条件、人工标记 `must_reply` | 持久化的最终决策为回复 | 待测 |
| 有效接续成功率，目标 ≥95% | 上一行请求中人工标记为接续的请求 | 正确归属，在 SLA 内完成相关且无重复的答复，有匹配目标的 `sent` 台账和非零平台回执 | 待测 |

WAIT 重评、分段补充归并至原请求。未结束且未到 SLA 的请求单列待观察，到期仍未完成则进入分母。到达后撤权保留原始资格并单列。请求已结束后还可能发生最终决策写入或投递失败，应分别核对。`HasDelivered` 为抑制重复重试会同时匹配 `sent` 和 `unknown`，只有确认回执才能记送达。按不同投递标识区分合法分包、重复作答及同一回执的重复记录。[请求结束与决策写入](../internal/intent/application/service.go#L678) · [异步回执与超时处理](../internal/outbound/application/delivery.go#L69) · [重试判定](../internal/outbound/infrastructure/pg.go#L625)

每项报告分子、分母、95% Wilson 区间与样本来源，同时列出未成熟、证据缺失、撤权和适用资格不明的数量。已知合资格且成熟但缺证的请求保留在相应分母中，分母为零显示 N/A。按实际断点归因到上下文、模型、策略/等待、生成或投递，证据无法区分时记 `unknown`。独立真实样本与覆盖不足时仅报告观测结果，验收保持待定。
