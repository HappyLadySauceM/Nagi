# 在来源侧准备 G6 逻辑请求证据

数据管理员先按已获准的群、会话、时间窗锁定整批入站，再用原始台账在本地归并。每个逻辑请求一行。正文、媒体和人工核验凭据留在授权环境。`evidence prepare` 读取标准输入，将私有引用转为 HMAC 假名，将观察和送达时间换算为自请求到达起的毫秒。输出兼容 `freeze`。用于 G6 的 `input` 只有起始入站假名。标注员在获准的来源侧阅读当时可见的上下文。

## 一行需要什么

- `authorized` 由管理员核验历史读取、留存和本次评估披露授权后填写。`source` 按记录来源填 `real`、`reconstructed` 或 `synthetic`。`split`、`expressionFamily`、`pairId`、`labelVersion` 使用本批冻结约定。族与对的代号会原样输出，须使用专用于评估的公开代号。
- `botId`、`group`、`conversation` 取稳定来源标识。`request` 使用能覆盖即时回复、沉默和历史 defer 的统一请求键，如 `origin:<起始入站库内ID>`。`messages` 按到达顺序列入本请求所有入站的库内 ID，第一项为起始消息。同一原请求下已核验补充由 `message_jobs.reply_input_state` 确认归属。逐条核对原任务和补充成员，同一入站重复归属会使整批失败。[补充归属](../../internal/intent/infrastructure/reply_inputs.go)
- `arrivedAt` 和 `observedAt` 用带时区的 RFC 3339 时间。`deadlineMs` 来自预先约定的 SLA。`observedAt` 或 `deadlineMs` 缺证可省略，表示成熟窗口未知。`state` 取 `pending`、`terminal`，历史样本仍可用 `wait`。结案包括已知的出站终态，单独的 job 完成时间不足以判定。
- `eligibleAtArrival` 表示按采样协议，到达时是否有权限且可观察。确有针对该到达时刻和对象的历史记录时，填布尔值，并以 `arrivalEvidence` 指向凭据。缺证填 `null`。`revoked` 单独记录到达后完成前撤权，缺证同样填 `null`。当前导出器检查读取时授权，worker 在处理任务时另行解析策略，快照保存决定时策略。这三个来源各有自己的时间点。推断到达资格须有覆盖到达时刻的独立历史证据。[导出器](dataset.go) · [任务处理](../../internal/intent/application/service.go) · [决定快照](../../internal/intent/domain/snapshot.go)
- `decision` 取已持久化的 `reply/wait/silent`，缺证填 `unknown`。`delivery` 取 `sent/failed/none/unknown`。`actualTarget` 与 `actualTopic` 取实际发出回复的归属。完整送达有证时，填写 `deliveredAt` 与 `receipt`，后者使用来源侧可回查的复合身份（平台、发送账号、目标、有效平台消息 ID）。工具只对这份引用去标识。多段发送的完整性和重复情况由管理员核对整套出站记录。[发送结算](../../internal/outbound/infrastructure/pg.go)
- `reviews` 保存标注员各自锁定的 `{reviewer,label}`。每个 `label` 含 `participation`、`continuation`，可补 `expectedTarget`、`expectedTopic`。对象和话题与实际出站使用同一来源命名空间。先独立判参与和归属，再按完整观察窗裁定 `humanValid`、`duplicateReply`。`expectedOutput` 用同一结构存最终裁定，待裁定时省略。

## 合成烟测

从仓库根目录运行。密钥设置在来源侧环境的 `NAGI_EVAL_HMAC_KEY`，至少 32 字节。同一批和后续核验沿用同一密钥。下面在临时子 shell 中生成一次性的合成演示密钥。

```sh
(
  set -eu
  umask 077
  work=$(mktemp -d)
  export NAGI_EVAL_HMAC_KEY=$(openssl rand -hex 32)
  go build -o "$work/nagi-eval" ./cmd/nagi-eval
  "$work/nagi-eval" evidence prepare demo-v1 > "$work/requests.jsonl" <<'JSONL'
{"authorized":true,"botId":1,"request":"origin:1","group":"demo-group","conversation":"demo-conversation","messages":["1"],"source":"synthetic","split":"regression","expressionFamily":"demo","labelVersion":"demo-v1","arrivedAt":"2026-01-01T00:00:00Z","observedAt":"2026-01-01T00:00:01Z","deadlineMs":1000,"eligibleAtArrival":true,"arrivalEvidence":"synthetic-arrival-1","revoked":false,"state":"pending","decision":"reply","delivery":"none","expectedOutput":{"participation":"must_reply","continuation":true}}
JSONL
  "$work/nagi-eval" freeze < "$work/requests.jsonl" > "$work/manifest.json"
  "$work/nagi-eval" freeze --check "$work/manifest.json" < "$work/requests.jsonl"
  "$work/nagi-eval" evidence g6 < "$work/requests.jsonl" > "$work/g6.jsonl"
  "$work/nagi-eval" g6 < "$work/g6.jsonl" || test "$?" = 3
)
```

本例在 SLA 当刻已判回复，尚无送达回执。合成接续分母为 1、分子为 0。只要有请求的到达资格、撤权、窗口或最终参加标签未知，`evidence g6` 会列出缺证条数，整批返回 1，已冻结的数据仍可供补证。合资格且已成熟但缺送达结果的请求交给 G6 按未命中计。
## 拼接 E0 和 E4 共用的冻结样本

每个逻辑请求需要两份来源侧记录。第一份沿用上述 `evidence prepare` 输出。第二份是获准的语义输入和独立标注，采用 [freeze 行格式](freeze.md)，使用第一份输出的 `id/group/conversation/source/split/expressionFamily/pairId/aliasVersion/labelVersion`。按来源台账核对归属后，填入 [experiment 的消息窗口](experiment.md)。窗口的 `input.id` 等于逻辑请求 `id`，`triggerId` 以及对应的 `messages[].id` 使用第一份的 `requestEvidence.members[0]`。其余消息引用使用同一窗口内可校验的假名。已有入站导出采用每条消息的 item ID 与平台消息假名，需要保管者按起始入站库内 ID、账号、会话对齐这两个命名空间。

在第二份的 `expectedOutput` 中保存人工裁定，包括 `participation/continuation`、语义与行为标签和适用的 `expectedTarget/expectedTopic`。两名标注者的独立原判放入 `reviews`。如果第一份已有裁定或原判，第二份须包含该审阅人对应的原值。`latencyClass`、`deliveryClass` 等分母信息也由第二份提供。命令根据成员数计算 `inboundCount`，核对两边所有 ID、资格和归属，拒绝重复或有冲突的记录。历史决定与送达结果留在来源侧，生成的 `requestEvidence.g6` 只包含到达时已知的资格、预定时限及请求身份。

```sh
umask 077
"$bin" evidence cohort prepared.jsonl labeled.jsonl cohort-v1.jsonl
"$bin" freeze < cohort-v1.jsonl > manifest-v1.json
"$bin" freeze --check manifest-v1.json < cohort-v1.jsonl
```

选用新文件名保存每一版，`evidence cohort` 独占创建输出。E0 的实验执行器只解析其中 `input` 的公开字段。E4 通过同一批数据摘要和逻辑请求识别对应的 worker 决策与台账。
