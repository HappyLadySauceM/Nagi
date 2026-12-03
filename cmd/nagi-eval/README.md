# Nagi 入站决策评估

从当前有历史读取和留存授权的会话中选一段连续入站，用消息 ID 闭区间固定样本。先干跑确认数量，再加 `--upload` 发布到配置指定的 Langfuse 项目。

```sh
go run ./cmd/nagi-eval --config configs/config.yaml --dataset nagi-intent-baseline \
  --bot 10001 --conversation 11111111-2222-3333-4444-555555555555 \
  --first 25 --last 77 --split tuning --baseline-release 4802b44 \
  --nagi-url https://nagi.example.org
```

`NAGI_EVAL_READ_DSN` 可指向只读数据源。`NAGI_EVAL_HMAC_KEY` 可提供独立的假名密钥，默认使用配置里的观测假名密钥。重跑同一数据集需沿用原密钥。已有样本会保留原始输入和人工标签。参与人和话题使用稳定假名，正文隐藏常见凭证、链接、CQ 段和长数字，附件内容通过授权的 Nagi 详情获取。

同一会话内整段话题用同一个 `--split`，首批样本用 `tuning`。将其他完整会话导出为 `holdout`，供候选选择后的验收。元数据的 `missing` 表示有未保存的决策输入或无法取回的附件。标注可以查看这些样本，评分时按可用字段计算覆盖率。

## 在 Langfuse 标注

在 Dataset 的每个 Item 中编辑 Expected Output。至少填写 `participation`，确定对象或话题时再填相应字段。可以为人数较多或上下文不充分的场景保留多个可接受动作。

```json
{
  "participation": "must_reply",
  "acceptableActions": ["continue", "open"],
  "acceptableTopicIds": [],
  "acceptableTargetMessageIds": []
}
```

`participation` 可选 `must_reply`（应回）、`optional`（可回可不回）和 `must_be_silent`（应沉默）。动作使用 `continue`、`open`、`close`、`wait` 或 `silent`。对象和话题 ID 取自样本输入中的假名。先保存预期，再查看线上 Trace 的实际行为，方便复核分歧。

## 离线校准

`go run ./cmd/nagi-eval score < labeled.jsonl` 从标准输入逐条读样本，独立于数据库、模型和上传服务。将人工填写的 Expected Output 和同一条入站的各策略实际输出放在一起，每条入站一行。下面是一条合成样本。

```json
{"id":"sample-a","metadata":{"group":"group-a","conversation":"session-a","sourceMessage":1,"split":"holdout","replyMode":"balanced"},"expectedOutput":{"participation":"must_reply","cases":["summon"],"groupPreference":"reply"},"observations":{"baseline":{"replied":false},"candidate":{"replied":true}}}
```

- 人工按上下文标 `summon`（有效召唤）和 `continuation`（应接续），两项分别计算回复数 / 对应标注数，目标 ≥99%、≥95%。`human_directed` 是明确面向人且机器人应沉默的样本，误回数 / 对应标注数须 ≤1%。每条样本在每项指标只计一次。
- 将固定反例标为 `fixed_cross_topic`。应沉默时，任何回复均计一次错误。其他情况填写 `acceptableTopicIds` 或 `acceptableTargetMessageIds`，每项回复提供相应的 `topicId` 或 `targetMessageId`。任一标注字段不符计一次，目标是有样本且错误为零。
- `groupPreference` 仅填来源于人工反馈的 `reply` 或 `silent`。报告按群、原始 `replyMode` 以及会话列出各候选的偏好一致率。所有指标单列分子、分母，分母为零显示 `N/A`。缺少 `expectedOutput` 的条目不计入指标。
- 不同候选须覆盖同一组入站。整群及其会话只能归入 `tuning` 或 `holdout` 之一，在同一批输入中检查隔离。候选选择看 `tuning`，最终验收看 `holdout`。沿用同一假名密钥，旧导出缺少 `metadata.group` 时须补上稳定群假名。
