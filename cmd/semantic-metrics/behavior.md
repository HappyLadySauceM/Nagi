# 焦点、等待、召唤、违规与成本评分

每条 gold 使用一次冻结的入站决策点，基线与候选使用相同 ID。分段请求先归并决策点，在 gold 顶层通过 `inboundCount` 记录其实际入站条数，默认每行一条入站。G8 的请求、token、费用填该请求所有分类调用的合计。先看 `clusters` 中各来源、分区、群、会话的配对差值，再看 `overall` 中按观察条数加权的汇总。缺少群或会话的标识保留为 null。

```sh
python3 -B cmd/semantic-metrics/behavior.py --gold gold.jsonl --candidate candidate.jsonl --baseline baseline.jsonl > comparison.json
python3 -B -m unittest discover -s cmd/semantic-metrics
```

`--baseline` 可省略。gold 行采用 `id,source,split,group,conversation,expectedOutput`。下表的人工标签位于 `expectedOutput`，观测字段位于对应 run 的 ID 行顶层。`deliveredReply=false` 表示完整观察窗口已确认无发送。回执尚未核实时省略。`deliveredMs` 从触发时刻起算。`humanValid` 由人工核对内容、归属与交付对象。缺少证据的行保留在 eligible，另计 missing。`value` 给出已观察分母上的比例，`fullCohortValue` 和配对差值仅在适用行均有证据时给出。

| 指标 | 人工标签 | 必要观测 |
|---|---|---|
| G1 保留或选中正确焦点 | expectedFocusId | selectedFocusId，明确未选中可用空字符串 |
| G1b 必需片段齐备 | requiredFragmentIds 非空 | generationEvidenceIds，取自最终生成上下文 |
| G2 无人回答后介入 | waitOutcome=unanswered、participation=must_reply、allowProactive=true、observeWindowMs=[最早,最晚] | 确认送达、窗口内的 deliveredMs 和 humanValid |
| G2b 提前抢话 | observeWindowMs | 已送达且早于最早时刻 |
| G2b 重复回复 | waitOutcome=resolved、acceptableActions=[silent] | deliveredReply |
| G5 有效召唤决策召回 | summon=effective、participation=must_reply | 成熟终态 action=reply |
| G5 仅提及误回复 | summon=mention_only、acceptableActions=[silent] | deliveredReply |
| G7 固定回归违规 | forbiddenOutcomes 非空 | 完整审计的 observedOutcomes 与禁止项有交集即记一次，确认无违规则填空数组 |

G8 接受 `requests`、`inputTokens`、`outputTokens`、`costUSD` 的实际值，有逐项覆盖才计算每百入站值及候选/基线费用比。gold 顶层 `latencyClass=non_wait` 指定非等待意图决策，`decisionLatencyMs` 记录端到端判定耗时。`deliveryClass=ordinary_text` 指定应发送普通文本的观察，`deliveryLatencyMs` 从用户完整消息计至确认送达。P95 使用最近秩且要求全覆盖，字段无证据时输出 null。

G3/G3b/G4 使用同目录的语义分类评分命令。G6 使用已有 `nagi-eval g6` 逻辑请求计分器。提供基线时，`pairedBootstrap` 按来源和分区列出每个行为比例的候选减基线差值、适用数 `eligible`、双侧观测数 `paired` 和配对簇数 `pairedClusters`。每次有放回地抽取与原群数相等的群，保留整群的配对样本，再用抽中的总差值除以抽中的总行数。随机种子为 0，2000 次重采样的最近秩百分位给出 95% 区间 `interval95`。

聚类单位 `unit` 优先为群。同一分层完全缺少群标识，且有明确的来源与分区时，使用会话。配对缺失时差值与区间均为 null。缺簇标识或少于两个有观测的簇时只给完整配对的点估计。少量簇的区间只供诊断，实际验收需核对独立群数与真实样本覆盖。
