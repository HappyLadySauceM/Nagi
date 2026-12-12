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

G6 的管理员可先用[来源侧证据整理](evidence.md)归并逻辑请求、去标识并保存独立原判。

本地数据集可在校准前检查划分隔离，冻结文件摘要和人工标注版本。见[冻结与复验](freeze.md)。

## 离线校准

`go run ./cmd/nagi-eval score < labeled.jsonl` 从标准输入逐条读样本，独立于数据库、模型和上传服务。将人工填写的 Expected Output 和同一条入站的各策略实际输出放在一起，每条入站一行。下面是一条合成样本。

```json
{"id":"sample-a","metadata":{"group":"group-a","conversation":"session-a","sourceMessage":1,"split":"holdout","replyMode":"balanced"},"expectedOutput":{"participation":"must_reply","cases":["summon"],"groupPreference":"reply"},"observations":{"baseline":{"replied":false},"candidate":{"replied":true}}}
```

- 人工按上下文标 `summon`（有效召唤）和 `continuation`（应接续），两项分别计算回复数 / 对应标注数，目标 ≥99%、≥95%。`human_directed` 是明确面向人且机器人应沉默的样本，误回数 / 对应标注数须 ≤1%。每条样本在每项指标只计一次。
- 将固定反例标为 `fixed_cross_topic`。应沉默时，任何回复均计一次错误。其他情况填写 `acceptableTopicIds` 或 `acceptableTargetMessageIds`，每项回复提供相应的 `topicId` 或 `targetMessageId`。任一标注字段不符计一次，目标是有样本且错误为零。
- `groupPreference` 仅填来源于人工反馈的 `reply` 或 `silent`。报告按群、原始 `replyMode` 以及会话列出各候选的偏好一致率。所有指标单列分子、分母，分母为零显示 `N/A`。缺少 `expectedOutput` 的条目不计入指标。
- 不同候选须覆盖同一组入站。整群及其会话只能归入 `tuning` 或 `holdout` 之一，在同一批输入中检查隔离。候选选择看 `tuning`，最终验收看 `holdout`。沿用同一假名密钥，旧导出缺少 `metadata.group` 时须补上稳定群假名。

组合候选的 G1–G8 验收命令、证据格式和退出码见[V3 离线验收](acceptance.md)。

## 离线 G6 逻辑请求评分

从仓库根目录运行下面的合成烟测。在编译后的程序上检查退出码，`go run` 会包装非零退出码。

```sh
bin=$(mktemp -d)/nagi-eval
go build -o "$bin" ./cmd/nagi-eval
"$bin" g6 < cmd/nagi-eval/testdata/g6-synthetic.jsonl
printf 'exit=%s\n' "$?"
```

样例预期 `synthetic/regression` 有效接续 1/1、全部必回决策召回 1/2、接续决策召回 1/1，`real/holdout` 三项均为 0/0、`N/A`，退出 3。样例只验证程序。

每次输入同一冻结数据版本、策略和候选的一批 JSONL。上游先将同一原请求、已确认补充、发送与回执按稳定的伪名 `requestId` 归并，每个逻辑请求交一行。重复 ID 或输入错误使整批退出 1。只提供结构化标签和伪名，不传正文。G6 仅读取标准输入。

| 字段 | 口径 |
| --- | --- |
| `source`, `split` | `real` / `reconstructed` / `synthetic` 和 `holdout` / `tuning` / `regression`。上游冻结留出集并核验群、会话隔离及来源。 |
| `eligibleAtArrival`, `participation`, `continuation` | 显式提供到达时有权限且可观察的资格、人工标签 `must_reply` / `optional` / `must_be_silent` 及是否接续。 |
| `state`, `observedMs`, `deadlineMs`, `revoked` | `terminal` 表示整次请求已结案，含可得的出站终态；`pending` 包括已决定但出站仍在途，`wait` 仅供已冻结的旧版样本使用。两个时间是从到达起算的观察截止和预设 SLA。未结案且未到 SLA 的请求单列 pending；到期（含等于）进分母。`revoked` 指到达后、完成前撤权，立即按成熟处理，保留在原分母并单列。 |
| `decision` | 持久化的实际决策 `reply` / `silent` / `unknown`，历史 defer 在数据集中可读为 `wait`。决策召回分母含所有成熟、到达合资格的必须回复请求；`reply` 即命中，不要求送达。 |
| `delivery`, `receiptId`, `deliveredMs` | `sent` / `failed` / `unknown` / `none`。`sent` 须有本请求本对象已确认平台回执的非空伪名，`deliveredMs` 为完整回复确认送达的相对毫秒数。上游用平台、发送账号、目标和有效平台消息 ID 生成稳定回执伪名。同一冻结批次及来源内，一份已确认回执只能归属于一个逻辑请求，跨 split 同样检查，冲突时整批退出 1。决策、任务完成或禁止重试均不能代替回执。 |
| `expectedTarget`, `actualTarget`, `expectedTopic`, `actualTopic` | 人工期望和实际已发回复的对象、话题伪名，两组都须非空且匹配。 |
| `humanValid`, `duplicateReply` | 人工确认回答有效，且核对发送台账后确认没有重复作答。分包和同一回执反复入账先行归并。 |

有效接续率只取上述决策分母中的接续请求。成功须已结案、未在完成前撤权、有回复决策、完整回复在 SLA 内确认送达，且对象、话题、人工有效性及无重复全部有证据。缺失结果证据在成熟请求上计未命中；缺少分母资格、标注或观察窗口则整批报输入错误。报告按来源和 split 给出分子、分母、比例及双侧 95% Wilson 区间（单位 0–1）。`coverage` 说明分母流向，`revoked` 是合资格必须回复请求中的子集，`issue` 是成熟接续请求可重叠的未命中原因。

仅 `real/holdout` 用于 G6 离线筛查。尚有待成熟请求或成熟接续少于 200 条时退出 3（证据不足）。达到支持量后，检查有效接续率 ≥95%、全部必回决策召回 ≥97%、必回接续决策召回 ≥98%。任何一项点估计低于门槛时退出 2。点估计均达标且任一 Wilson 下界不足时退出 3，三项下界均达标时退出 0。支持量取自 V3 建议，Wilson 下界是本工具的保守筛查口径。解释结果须另行核验样本独立性、代表性、权限和版本；此切片未计算跨群聚类置信区间。

## Memory V2

记忆质量基线、真实样本留出、配对回复和发布门禁见 [Memory V2 评估](memory.md)。
