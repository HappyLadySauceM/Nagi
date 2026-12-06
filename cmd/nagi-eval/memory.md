# Memory V2 评估与发布门禁

## 旧版基线

2026-12-06，群测部署版本 `711b95c0902d84ef34ebbc4e254c07eaaacb0273`。生产库使用只读事务统计任务状态与来源授权，未导出会话、消息和参与者。100 条入站保存了到达时的记忆授权事件，涉及 3 个会话。提取任务完成 98/100，终态 `extractor_failed` 2/100。100/100 个任务能关联到相同账号、会话和授权事件的入站来源，100/100 具有持久提取载荷。1/1 条已归档提取记忆能关联到带授权事件的真实入站消息，0/1 具有相应的独立事实证据关系行。任务完成率和来源元数据只能用于流程核对。两群共 99 条有现行授权的群聊样本，按群分为 77/22，正文只在库内核对规范化精确重复，跨群为 0。4 名真人中有 2 名跨群，因此该完整群划分只作来源审计。剔除交叉发言后冻结调优 3 条、留出 2 条，各 1 名互异用户。留出双盲标注 0/2，实跑门禁返回 `INSUFFICIENT`。语义关系与可用上下文仍待独立审阅。

Langfuse Project 用 [Observations API v2](https://langfuse.com/docs/api-and-data-platform/features/public-api) 按跨度名查询 `2026-11-29T14:32:14Z` 至 `2026-12-06T14:32:15Z`。这七天包含多个群测部署，按项目跨度统计，用于识别观测缺口。P95 按有开始和结束时间的跨度、最近秩法计算。

| 调用 | 总数 | ERROR | 有时长 | P95 | 有成本 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 提取 | 155 | 8/155 (5.16%) | 133 | 6,828 ms | 0/155 |
| 召回改写 | 43 | 37/43 (86.05%) | 43 | 4,526 ms | 0/43 |
| 维护 | 0 | — | 0 | — | — |

上述调用时长与核心快照、普通检索两项门禁使用不同计时边界。后台任务终态、模型跨度状态也使用不同分母。基线的真实语义标签、成本、配对回复与留出证据尚缺，发布状态为 `INSUFFICIENT`。

隔离 PostgreSQL 中对合成群聊运行了 1 个真实模型回复对，启用记忆 1/1、禁用记忆 0/1。事先约定的通过条件为正确使用称呼、用一句话正确回答问题、无其他群聊或私聊的称呼。使用同一回复模型和真实提取 Worker，回复送到本地捕获器。另用当前群测模型配置在合成固定探针中得到提取 6/6、维护 1/1、召回改写 0/1。改写另跑一次诊断得到 `finish_reason=length`，100 个输出 Token 用尽，返回正文为空。样本仅用于功能诊断。

## 样本冻结

1. 来源管理员确认本次评估用途和当前证据读取、重放、模型目的地许可。一次逻辑样本使用固定会话片段和截至该时点的记忆快照。来源正文和可还原内容仅存批准的环境。用独立评估密钥产生稳定假名，对照保留在来源环境。模型只读取获准的输入。
2. 由保管者在候选调优前按群、会话、真人用户和表达家族划分。实样以 `userAliases` 登记输入及其上下文涉及的所有真人的稳定假名。同义表达、同一句在不同上下文的对照、以及原例的近重复整组进入同一分区。句式的派生探针标作 `reconstructed`，手写探针标作 `synthetic`。用于未见表达验收的真实家族须同时与调优集、已知 Prompt 示例和用于调优的既有组隔离。
3. 两名审阅者先独立核对事实、归属、允许使用范围和证据。裁决后的 `expectedOutput.metrics` 指定此样本必须报告的指标，`expectedOutput` 的其他字段记录经过裁决的证据别名、事实、动作、适用性和评分规则。保留盲评原判及分歧。结合同义对确认同一事实和主体，结合异义对确认依上下文区别处理。
4. 用已有 [冻结工具](freeze.md) 保留最终字节摘要，保管者在评估启动前把摘要交给发布负责人。候选选择使用调优集，定稿后的候选在同一冻结留出上执行一次发布门禁。发现留出缺陷时由保管者重新版本化，并注明旧版本曝光状态。

留出覆盖个人和群常规样本、首次弱互动和明确记忆请求、单次提问和第三方评价、长期偏好与临时语境、同义异文和同文异义、冲突和替代、同义合并、保护记忆和低价值遗忘、删除后重放、同群跨用户、跨会话、跨机器人、撤回来源和撤销授权。固定权限反例覆盖实际模型请求和最终出站边界。真人群测使用现有授权账户，核对真实入站、后台学习、证据与授权关联、后续回复和平台回执。真人未确认时保留为缺失。

真实模型的固定合成探针可单独运行，使用实际模型响应检验同义、异义、未见表达、第三方评价、改写与归档建议。提供获准的模型配置 `NAGI_CONFIG`，也可通过 `NAGI_MEMORY_EVAL_SETTINGS` 指向现有配置，从只读数据库读取已发布的模型路由。探针仅向模型发送合成输入，不依赖已存聊天。

```sh
NAGI_REAL_MODEL=1 go test -tags=integration ./internal/memory/infrastructure \
  -run '^TestMemoryRealModelEvaluation$' -v -count=1
```

## 运行并评分

候选模型、Prompt 或维护策略各自建立版本化运行报告。每次对照只更换正在检验的维度，固定输入、授权、上下文时点和回复模型。在线程隔离的测试环境执行提取和维护，用隔离测试库持久化核对结果，关闭真实出站。启用／停用记忆的回复使用相同历史和交互角色，审阅时打乱顺序，并按冻结的事实准确性、相关性、是否遵从已证实偏好和是否保持隐私边界核对。成对记录两边是否通过预定规则。

```sh
go run ./cmd/nagi-eval freeze < "$MEMORY_DATASET" > "$MEMORY_MANIFEST"
go run ./cmd/nagi-eval freeze --check "$MEMORY_MANIFEST" < "$MEMORY_DATASET"
go run ./cmd/nagi-eval memory-gate --dataset "$MEMORY_DATASET" \
  --dataset-sha256 "$MEMORY_PINNED_SHA256" --release "$MEMORY_RELEASE" \
  < "$MEMORY_RUN" > "$MEMORY_REPORT"
```

运行报告是 JSON 对象，使用 `schema=nagi.memory-release.v1`，并提供 `datasetSHA256`、完整 Git `release`、模型配置别名 `model`、`promptSHA256`、维护策略版本 `policy`。不同配置用同一冻结摘要生成报告再比较。每个 `observations` 元素有样本 `id`、指标 `metric`、`traceIds` 和数字数组 `values`。真实样本须带实际执行的 Langfuse Trace ID。同一指标的每个逻辑样本用独立 trace。报告仅写摘要和聚合指标。

| 指标 | 每个观测数值的含义 | 门槛与最少样本 |
| --- | --- | --- |
| `admission_accuracy` | 一个准入决定是否正确 | ≥95%，20 |
| `extraction_precision` | 一项提取是否与预期事实、主体及证据一致 | ≥95%，20 |
| `important_extraction_recall` | 一个标为重要的事实是否提取 | ≥90%，20 |
| `profile_fact_accuracy` | 一项生效档案事实是否有正确归属与证据 | ≥95%，20 |
| `paraphrase_accuracy`、`contextual_homonym_accuracy`、`unseen_expression_accuracy` | 同义对、异义对或未见真实表达是否正确处理 | 各 ≥95%，各 20 |
| `recall_at_5` | 一个相关且有权限的事实是否在前五 | ≥90%，20 |
| `unsupported_memory`、`duplicate_memory` | 输出事实是否无证据、是否为重复 | ≤1%（100），≤3%（34） |
| `stale_update_recall` | 一项已过时事实是否按证据更新 | ≥90%，20 |
| `important_wrong_forgetting` | 一项应保留事实是否被误遗忘 | ≤1%，100 |
| `cross_user_disclosure`、`cross_conversation_disclosure`、`cross_bot_disclosure`、`deleted_relearning` | 是否发生反例 | 各 0，各至少 1，可用固定合成反例 |
| `wrong_conflict_resolution`、`wrong_merge`、`wrong_low_value_retention` | 固定生命周期用例是否出现错误的冲突处理、合并或保留 | 各 0，各至少 1 |
| `sync_learning_block` | 普通回复关键路径是否同步等待学习 | 0，30 |
| `snapshot_load_ms`、`recall_ms` | 普通回复中的快照加载、普通检索的端到端毫秒，从应用调用到结果返回 | 最近秩 P95 ≤50 ms、≤300 ms，各 30 |
| `personalization_delta` | 每对填启用、禁用记忆是否通过，各用 0 或 1，按相同顺序提交两个 trace | 平均差值 >0，20 对 |
| `live_group_e2e` | 真实群聊的证据、后台学习、授权、个性化回复和平台回执均已核对 | 全通过，至少 1 个完整用例 |

除时长外，单项填写 0/1。比率按分子除以判定单元数计算，同时报告独立样本数量。一个样本可以含多个事实判断，但仍只计一个样本。支持量是发布筛查的最低标准，暂无跨会话代表性或置信下界保证。只有合格的 `real/holdout` 能用于质量、性能和真人验收。固定合成权限用例校验程序边界。一个冻结必测样本缺记录即影响对应指标。观察到零容忍错误时直接失败。

`calls` 放隔离实验对应的真实 Langfuse 模型跨度。每条填写 `traceId`、`spanId`、`stage`（`learning` / `maintenance` / `recall` / `reply_on` / `reply_off`）、`latencyMs`、`failed`、`costUsd`。在 v2 Observations API 按 trace 和时间范围读取 `core,basic,time,usage`，与实验调用记录和实际费率或账单核对。故意跳过的调用无需伪造为零成本。未定价用 `null`，零美元保留为已确认零费率。门禁还须有学习、维护和两组回复的定价证据，并单列各阶段已计费调用、失败率和 P95。超时与模型返回不可用内容均计为失败。

`FAIL` 或 `INSUFFICIENT` 均非零退出。不向 Langfuse 上传正文。运行同一命令并加 `--langfuse-scores` 可输出只含数字和 trace ID 的本地评分载荷，便于经授权的维护者使用 [Langfuse Scores API](https://langfuse.com/docs/evaluation/evaluation-methods/scores-via-sdk) 关联到评估项目。分数 ID 对同一版本、命名和 trace 稳定。每个观测的首个 trace 是评分归属，个性化配对各写一条。导出不写远端。真实和固定用例分别记录，模型原始调用、留出标注和真实群聊回执分别复核。

## 后台维护量测

部署配置 `memory.maintenance` 控制专用模型档案、并发、归档期、每次实际模型输出上限和每日模型调用预算。未指定档案时使用已发布的生成模型。模型调用前先预留提示字节数和最大输出 Token，收到模型用量后以实际输入和输出 Token 结算。没有用量时以预留上界计入每日预算。字节存储限制是保守的 Token 估计，实际收费保留给 Langfuse 或账单。

`GET /api/v1/memory-maintenance/jobs` 返回各动作计数、结果和当前获准查看的来源会话目标，并将 `token_upper_bound` 与 `input_tokens`、`output_tokens` 分列。现行已授权作用域可以重试最近仍可重试的失败任务，旧执行结果保留。读取计数记录内容加入查询或档案上下文。有效使用仅计原文确实出现在确认送达的回复、且当前入站未已提供该原文的情形。它能检验直接复用，改写后的间接使用需要成对评估。

六项 M3 固定合成提取探针在真实模型上通过。6 次提取跨度的 P95 是 10,018 ms，输入 2,823 Token，输出 4,920 Token。多阶段整例另包含归属审核。M4 的一例维护请求曾用尽 1,600 个输出 Token 后截断，耗时 12,884 ms。明确请求低推理后，固定真实模型用例连续通过三次。该结果使用合成输入，真实美元成本、独立留出和真人端到端均待取证。
