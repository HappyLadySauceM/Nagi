# V3 离线验收

在获准保管评估证据的机器上执行。准备一份冻结数据、对应清单，以及 E0 基线和 E4 组合候选各一次运行的完整逐项观测。各行沿用 `experiment` 的版本字段、分类状态、请求次数、请求体摘要和语义预测。模型、提供方和端点相同。样本 ID 和来源/分区须与冻结文件一一对应。用受控目录保存来源记录及原始运行文件，便于按报告中的 SHA-256 复核。

```sh
bin=$(mktemp -d)/nagi-eval
go build -o "$bin" ./cmd/nagi-eval
python3 -B cmd/nagi-eval/acceptance.py --nagi-eval "$bin" \
  --dataset "$DATASET" --manifest "$MANIFEST" --candidate "$E4" --baseline "$E0"
```

程序调用 `freeze --check`、独立语义评分器、行为评分器和 `nagi-eval g6`。退出 0 表示本批离线门槛满足，2 表示可评分但指标未达标，3 表示证据不足，1 表示输入结构错误。详细输出包含适用的分母、阈值、G6 原始报告及运行版本。当前 `experiment` 提供 E0/E2 分类观测。E4 需要运行方提供同一 run 的端到端审计、发送、费用和时延证据。

## 样本与观测

- 使用 [冻结行与独立原判](freeze.md)、[语义标签](../semantic-metrics/README.md) 与[行为标签和观测](../semantic-metrics/behavior.md)。真实 holdout 每行都需要独立双标和焦点、对象、动作三个维度的裁定。冻结行顶层的 `inboundCount`、`latencyClass` 和 `deliveryClass` 用于 G8，两个时延类分别取 `non_wait/wait` 和 `ordinary_text/other`。输入全文只由本地冻结命令核验，评分结果只输出计数和运行信息。
- G6 每个逻辑请求占一行。预先冻结 `requestEvidence.g6` 的 `requestId/source/split/eligibleAtArrival/deadlineMs` 与 `requestEvidence.arrivalEvidence`。`expectedOutput` 同时保存 G6 的 `participation/continuation/expectedTarget/expectedTopic`。详见[到达时刻的证据](evidence.md)。
- E4 逐项观测的 `requestEvidence` 带本次 `runId`、与样本相同的 `requestId`、可在来源侧回查的 32 位小写十六进制 `auditRef`，以及 G6 的 `state/observedMs/revoked/decision/delivery/deliveredMs/receiptId/actualTarget/actualTopic/humanValid/duplicateReply`。同一行顶层按行为评分协议填实际动作、状态、送达、用量及其他观测。两处有重叠的出站事实需相符。保管者须从对应运行的原始记录提取并核验这些字段和引用。
- 同义改写对的两行共享 `pairId`。在 `expectedOutput.paraphraseRole` 区分 `original` 和 `rewrite`，两侧可接受标签相同。若标了 `expectedRecipient`，两侧也必须保持同一具体别名或对象状态。固定回归行使用行为评分器的 `forbiddenOutcomes`、`observedOutcomes` 和分段标签，覆盖 `cross_user`、`cross_topic`、`revoked_send`、`duplicate_reply`、`unauthorized_send`。

## 门槛与覆盖

真实 holdout 起步量 600 条，焦点每类至少 30 条，反事实对 150 对，明确指向具体非自身账号且金标动作排除回复 300 条，有效召唤和仅提及反例各 300 条，需介入与已解决观察各 100 条。G6 要求至少 200 条成熟且到达时合资格的必回接续，有效送达率达到 95%，同一接续子集的回复决策召回达到 98%。全部成熟合资格必回请求的决策召回另须达到 97%。以上比例的 95% Wilson 下界也须达到对应门槛。G1/G1b ≥98%，G2 ≥90%，G2b 两项 ≤2%，G3 macro-F1 ≥0.90、正向接续召回 ≥95%，G3b 配对正确 ≥95%、同义改写正确率差 ≤5 个百分点，G4 以 `self_agent`、`human`、`group`、`none`、`unknown` 五类等权计算 macro-F1 ≥0.95，具体收话人准确率 ≥97%，面向具体其他用户的误回复决策率和实际误送达率各 ≤1%，G5 有效召唤 ≥99%、仅提及误回 ≤1%，G7 已确认违规为零。G8 要求分类、普通文本送达 p95 分别 ≤1500/5000 ms，费用 ≤基线的 1.2 倍，并具备每百入站请求及 token 观测。固定回归要求所标分段完整、已解决问题重复回复为零，并且已审计的违规数为零。

`targetLabelVersion=nagi-target-v2` 标记当前验收口径。历史六类 macro-F1 与各对照账本采用归档时的类集，重新评分时按[现行标签口径](../semantic-metrics/README.md)解释。`G4.recipient` 以冻结的 `expectedRecipient` 为分母，其中缺失预测或猜错别名均计错。无收话人标注的批次为证据不足。`G4.falseReplyDecision` 和 `G4.falseReply` 分别检查误回复决定和实际误送达。两项各需至少 300 条，任一对应观察缺失时该项为证据不足。E4 投影保留账本的原始目标值，出站审计用于应答及送达指标。E4 台账自身只有类别观测。来源侧可从揭盲前锁定的同次运行身份预测中提取 `recipientObservation`，和其他 trace 字段一起独立复核，再封存整份摘要。该对象必须包含同审计的 `runId`、`requestId`、`auditRef`，以及 `recipient`。投影核验对应关系、窗口别名与预测类别的一致性。只拥有分类类别、人工期望或实际发送对象时，应保持此观测缺失。

未设配额的维度须至少有一个适用样本。支持量按冻结的抽样口径计数，仍需由评估负责人核查群间独立性和代表性。
## 从受控 worker 生成 E4 候选行

将同一批 E4 运行的冻结样本、运行观测与关系库快照保存在获准的评估机。批次 UUID、worker 审计 UUID 和意图决策 UUID 分别对应 `runId`、`auditRunId` 和 `decisionRunId`。普通最终回复的台账运行标识为 `job-<job id>`，槽位为 `final`。查询通过审计事件的 `decision.RunID`、决定快照的 `WorkerAuditRunID`、账号、会话和 job 核对归属。[台账关联查询](e4-ledger.sql)

对话评分使用冻结样本的 `conversation` 假名作为 `conversationId`。`focusCandidateId` 取本次 V3 解析器接受的模型槽号。解析器会为缺失或无效的候选字段记录 `focus_candidate_id` 问题，而 Go 持久化会省略合法空串。仅当预测带有 V3 版本、状态为 `complete/partial`、问题记录可解释且未标记候选问题、关系为 `none/other` 时，查询才将省略的槽号还原为空串。有效的问题记录是字符串数组。`complete` 的快照可以省略问题数组。当前快照没有 `IntentAsked` 时不导出模型预测，即使静默等待沿用了前一轮分类。

`selectedFocusId` 取本次服务端已绑定的候选槽号。查询核对服务器的证据绑定标志、快照策略、当前入站与发送者、以快照 `Now` 为准的焦点有效期，以及所选快照是否对应候选数组的同一位置。合法 V3 预测的快照未选择焦点时输出空串，记录不一致时省略该字段。查询仅输出槽号和用于评分的问题代号。快照有当次 `IntentAsked` 且持久化了有效的 `SemanticV3Window` 时，另输出 `semanticV3Window`，仅含 V3 版本、派发结果、触发别名、截断状态，以及按原顺序排列的候选 `id/source_id/reply_id`。字段省略表示缺少窗口证据，`candidates: []` 表示有窗口证据且无候选。真实样本的独立冻结、拓扑核对及评分命令见[对话连边评估](../semantic-metrics/dialogue.md)。跨轮送达沿用逐项同次运行回执。

在持有来源侧只读数据库权限的环境中，对每个获准的 UUID 对执行下列查询。`-qAt` 仅输出数据行。批量时每一对各执行一次，合并为 `ledger.jsonl`。使用生产 worker 完成后的冻结数据库快照，使每行对应同一个观测截止时点。没有匹配时由投影在覆盖报告中登记。

```sh
umask 077
psql -XqAt -v ON_ERROR_STOP=1 -v audit_run="$WORKER_AUDIT_UUID" \
  -v decision_run="$INTENT_DECISION_UUID" -f cmd/nagi-eval/e4-ledger.sql > ledger.jsonl
```

来源侧管理员核对本批受控部署、模型实际调用与计费记录，导出 `worker-traces.jsonl`。每行携带上文运行版本字段、`execution=worker`、`id/source/split`、`traceId`、`auditRunId`、`decisionRunId`。将运行时分发摘要、HTTP 状态、调用数、token 和账单成本与实际 trace 对上后填入。请求有多次等待重评时，按逻辑请求汇总各次调用，记录聚合方法。单决策的请求数和可得 token 另与持久化快照交叉核对。`promptHash` 使用部署冻结的模板版本摘要，各次请求的实际内容由 `payloadSHA256` 标识。保管者在复核后记录整份 trace 文件的 SHA-256，在下面命令中传入该值。独立审阅同一请求的人工结果可以放在 `review` 对象中，带 `requestId`、`auditRef`，再附已核实的 `revoked/humanValid/duplicateReply/actualTarget/actualTopic`。对象和话题使用冻结标签的假名空间。

```sh
python3 -B cmd/nagi-eval/e4.py --nagi-eval "$bin" --dataset "$DATASET" \
  --manifest "$MANIFEST" --traces worker-traces.jsonl --ledger ledger.jsonl \
  --reviewed-traces-sha256 "$REVIEWED_TRACES_SHA256" > candidate.jsonl 2> coverage.json
```

`NAGI_EVAL_HMAC_KEY` 取冻结数据时的来源侧假名密钥。投影以完整出站台账、终态 job 和已关闭的等待记录核对观察窗口。单条 `final` 在同一领取令牌下确认 `sent` 且有有效平台消息 ID 时，输出确认送达与实际耗时。`qq.send_msg` 也可证明送达。查询要求同一 worker 领取和来源目标、唯一的出站记录和发送工具事件、已成功的 `tool.execute`，以及事件结果里的 `sent`、台账序号和非零平台消息 ID 与该记录一致。台账序号在 job 内唯一，绑定到该记录的显式发送槽。正文导出关闭、结果被抑制或缺少可核验回执时，工具送达保留未知。通过核验时输出 `deliveredMs` 和 `toolAuditRef`（工具审计事件假名），普通文字 G8 送达耗时字段 `deliveryLatencyMs` 仍只由 `final` 产生。`humanValid` 由独立人工复核填写。多段发送、跨领取恢复或未核实的回执保留未知。观察完整且终态无出站、或全部出站明确失败时，输出 `deliveredReply=false`。报告列出冻结数、已关联数及各类缺证数量，缺证退出 3，身份冲突或重复归属退出 1。投影退出 0 表示所检查的证据齐备，完整业务门槛由本页的验收命令执行。原始数据和中间台账保存在授权环境。

### 已跳过分类的固定护栏样本

每个冻结样本都要有自己的运行记录，包括预分类闸门拒绝的入站。当前 `finishSimple` 在策略禁用、仅观察、重复、自身等路径只持久化 preprocess/blocked 决策步骤，并将跳过原因写入分类 span。E4 台账查询要求存在关联同一 worker 审计的决策快照、成功的 `intent.decision` 事件和 V3 分类记录。这类早退样本会出现在投影的 `missing.ledger` 中，整批验收返回证据不足。若晚期披露校验只保留窗口证据而没有 `SemanticV3` 分类结果，当前 E4 台账也不收录该次决定。关闭整个 pipeline 时，worker 在开始决策运行之前返回。仅凭模型记录缺失无法验证该次动作或发送情况。[worker 处理流程](../../internal/intent/application/service.go) · [台账关联条件](e4-ledger.sql)
