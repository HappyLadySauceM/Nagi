# 对话连边评估

从仓库根目录运行，每次选择一种模型变体。三个输入均为按 `id` 对齐的 JSONL。

```sh
python3 -B cmd/semantic-metrics/dialogue.py --inputs inputs.jsonl --gold gold.jsonl --predictions predictions.jsonl > links.json
```

输入行的 `state` 是生产 `SemanticV3Input` 的决策时刻窗口。`candidates[].reply_id` 应由数据制作者从决策前已确认送达的出站记录提供。评分器按消息顺序和身份验证候选链。`source_id` 应指向触发者之前的发言，来源与触发者必须是同一个非自身账号。`reply_id` 应指向此后由 `self_sender` 发出的回复，两条消息均须早于本轮触发。身份按账号别名判断，历史 `bot` 标志不参与账号角色分类。协议引用来自触发消息的 `reply_to`，只用于核对 gold 的 `explicitReplyTo` 以及分层。语义连边使用单独预测的 `focusCandidateId`。

正式真实评分须在输入或 gold 行标记 `source: real`，由获准的数据保管者独立冻结实际分类器输入 JSONL，并在评分前独立记录其逐字节 SHA-256。运行上面的命令时加入 `--frozen-inputs-sha256 "$FROZEN_INPUTS_SHA256"`。从受控来源取得完整输入窗口，保持原有的请求内别名。E4 台账导出只用于核对触发别名、截断状态和按序候选三元组。拓扑不一致时拒绝整批评分。真实 E4 缺少窗口导出或派发结果为 `dispatch_unknown` 时，标签按缺证计入分母。`answered` 且 `candidates: []` 可用于判断明确无边。`classifierWindowCoverage` 单列 `answered`、`dispatch_unknown` 和真实 E4 的 `missing` 计数。历史合成实验可继续使用原命令。

Gold 给出 `conversationId`、`explicitReplyTo`、`topicSwitch`、`target`、`focusCandidateId` 和 `focusRelation`。目标类别、旧标签兼容与身份标注沿用[语义评分口径](README.md)。可选 `expectedRecipient` 需要预测端对应的 `recipient` 以及正确类别。空候选 ID 表示明确无边。预测端的 `unavailable`、缺失字段及失败状态表示缺证。`partial` 中每个合法且无对应 issue 的字段仍可计分。截断窗口中，若应选回复不可见或 gold 为无边，连边成功无法核实。

- `edge.protocol` 和 `edge.inferred` 分别统计带协议引用和无协议引用的候选选择正确率，两组均含 gold 明确无边的判断。
- `sameTextPairs` 要求同一 `pairId` 的两个不同 ID 有完全相同的触发文本，且两侧的目标、候选、关系均正确。可选 `pairArm` 给出独立侧标识。重复侧或多于两侧使输入校验失败，只有一侧的 pair 计缺证。
- `topicSwitch` 统计 `topicSwitch=true` 的换题样本中三项同时正确的比例。
- `semanticInconsistency` 在目标、关系、候选均可见的完整窗口中，统计正向延续却无候选、选中无效候选、选中候选却判定面向他人或无关系的比例，并列出缺证数。
- `multiTurnSessions` 统计具有至少两条 `requiredTurn=true` 记录的完整会话。每个必要轮次须三项正确且 `deliveredReply=true`。送达还需 `requestEvidence` 的 `requestId` 对应本行、`runId` 对应该运行、`auditRef` 为可回查的 32 位十六进制假名、`delivery=sent` 且 `receiptId` 非空。缺回执计缺证，重复使用同一回执或混用运行会使校验失败。冻结 gold 需收齐各会话所有必要轮次。

各成功率以适用的全体为分母，缺证行保留且不给成功分。分母为零时比例和区间为 null。输出含分子、分母、95% Wilson 区间、缺证数及三个输入的逐字节 SHA-256。

## 应答与误回

`responseMetrics` 按全体和 `source` / `split` 分层报告。两侧分属不同层的同文对，以及分属不同层的会话轮次，分别计分。`referenceCounts` 列出应答、明确面向具体非自身账号且不应答、前序证据类别和观测状态计数。

- `requiredReplies` 以 gold 的 `expectedAction=reply` 为准。旧数据缺该字段时，沿用 `requiredTurn=true`。有 gold 连边的必回行进入 `requiredContinuations`。
- `requiredContinuationsWithoutInvitation` 要求 gold 指向可核验的前序普通答复。使用 gold 的 `invitationType` 和该金标候选的 `interaction_kind`，`general` / `none` 表示普通答复，`invitation` / `clarification` / `confirmation` / `material` / `choice` 表示有邀请或待办要求。两类证据矛盾、未标注类型或无法核验前序回复时归为 `unknown`。gold 明确无边且窗口未截断的必回行进入 `requiredStandaloneNoEdge`。
- `requiredTopicSwitch` 统计换题的必回行。`topicSwitchSemantic` 统计全部换题行的语义正确率。
- `semantic`、`decision`、`delivered` 分别表示语义正确、记录了应答决定、确认送达。送达指标使用同请求的审计和回执，只证明送达。缺失和超时留在成功率分母中。
- `foreignFalseReply` 分别报告可观测决定和确认送达的误回率，同时报告适用数和缺证数。任何缺证都会使 `fullCohortValue` 为 null。没有观测时，误回率和区间均为 null。

## 关系影子输出

同一命令也支持 `cmd/nagi-shadow` 的 JSONL 输出。该模式按 gold 的 `relation`、`recipient`、`topic`、`anchor` 和 `action` 评分，可用 `--synthetic-turns synthetic-turns.jsonl` 提供已冻结的合成前序回执。评分器核对每个结果行的输入、gold 和可选前序回执行摘要，不采用运行器产生的汇总。对该运行器生成的单交互窗口，交互路径要求命中交互别名及其 gold 前序回复和来源消息的引用。显式锚点路径要求锚点匹配并在引用中出现。

`shadow_action` 是影子应答决定。`UNCERTAIN`、失败和超时保留为缺证。影子输出不带送达证据，适用行的送达始终记为缺证。合成回执仅用于核验触发前的已确认答复。

影子 `recipient` 使用当前窗口的具体账号别名；开放群体用 `group`，兼容旧影子输出的 `all`。合法 `NO_SUPPORT` 的空收话人表示 `none`。单有历史 `other_agent` 标签没有身份依据，在影子身份与配对项保持缺证，也不进入要求具体别名的误回分母。
