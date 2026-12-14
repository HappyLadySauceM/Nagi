# 群聊与私聊交谈评估

`nagi-eval experiment --variant E3` 使用当前群聊和私聊的交谈判定。首判与获授权的证据发生冲突时，同一 SystemOne 模型独立复核一次。复核结论须与可核验的当前收话人和回应义务一致。复核不可用或被否决时，根据首判与证据给出终判。运行使用内置合成输入或独立冻结的合成数据，计分时才读取人工标注。[内置合成输入](testdata/semantic-pilot/inputs.jsonl)

## 运行

用单独获准的实验端点与模型设置 `NAGI_EVAL_ENDPOINT`、`NAGI_EVAL_MODEL`。端点需要密钥时，通过环境设置 `NAGI_EVAL_MODEL_API_KEY`。E3 默认使用 SystemOne 原生端点，E2 默认使用 OpenAI 兼容服务。外部端点使用 HTTPS。本地模型可用回环 HTTP。生产账号、业务配置、数据库、QQ 发送和工具执行均在本实验范围之外。

```sh
set -eu
bin=$(mktemp -d)/nagi-eval
go build -buildvcs=true -o "$bin" ./cmd/nagi-eval
"$bin" experiment --variant E3 --mode model --endpoint "$NAGI_EVAL_ENDPOINT" \
  --model "$NAGI_EVAL_MODEL" --max-requests 24 > predictions.jsonl
python3 cmd/nagi-eval/testdata/semantic-pilot/compare.py \
  cmd/nagi-eval/testdata/semantic-pilot/gold.jsonl predictions.jsonl
```

使用回环 HTTP 替身时选 `--mode stub`，该模式只接受回环端点，发送请求时省略 Authorization。`mode` 记录操作者选择的执行环境。可直接运行 `go test -count=1 -run 'TestExperiment|TestPilotInput' ./cmd/nagi-eval` 核验本机 HTTP 边界和预算。

内嵌批次含 12 条输入。所有批次都受 `--max-requests` 的硬上限约束，首判和复核共用额度。E3 首判和复核的超时分别为 8 秒和 2 秒。E2 请求超时为 30 秒。OpenAI 兼容客户端默认请求最多 512 个输出 token。SystemOne 使用原生问题集。费用取决于实验端点的输入和输出单价，使用付费端点前需另行取得金额预算。网络超时仍计一次客户端分发，端点是否已计费需查供应商账单。

## 读结果

- 每行包含样本与运行 ID、整批共享的 UTC 开始时刻 `startedAt`、实验变体、来源和分区、输入文件 SHA-256、构建 revision 与工作树状态、Prompt 来源、模型、目的地 URL 摘要、策略、请求/输出预算。构建缺少 VCS 信息时显示 `unknown`。
- 实际请求另报适配器发出的完整 JSON 请求体 SHA-256、HTTP 状态、耗时和供应商返回的 token 数。摘要覆盖模型、Prompt 和可见消息。未提供用量时 token 为 `null`。
- `complete` 有有效分类和决定。`partial` 保留已解析的模型目标。`invalid_answer`、`request_failed`、`cancelled`、`budget_skipped` 逐项保留，缺失目标或动作输出 `unavailable`。有未完成行则进程返回 1，JSONL 仍可独立对照。全部完成返回 0，正确率由对照器计算。
- E3 使用合成授权及可用的主动额度。已冻结的回合输入可以按样本关闭主动参与。样本时间、引用和说话人映射为隔离的合成上下文。输出动作是回复或静默。

## E0、E2 与冻结外部输入

E0 原策略已退役，当前运行器只输出 `comparisonStatus=retired_policy`、零请求和不可用动作。有真实来源的输入另标 `missing_historical_decision_snapshot`。已有 E0 记录仍可按原版本读取。

E2 使用 `DecideV3` 执行 V3 协议诊断，记录 `semanticStatus`、校验后的 `semantic` 字段、`issues` 和 Prompt 摘要。退役策略的动作无法复现。V3 分类成功时标记 `status=policy_unavailable`，动作不可用。命令返回非零，仍会输出 JSONL。

对于取得历史使用和指定模型披露授权的输入，先按 [冻结协议](freeze.md) 建立 dataset 和 manifest。各行的 `input` 使用 pilot 消息格式，其中 `id` 与外层样本伪名相同，`sender` 为每个具体账号使用独立的局部假名，`Nagi` 为当前自身保留。可附 `candidates`，每项含 `id`、`source_id` 和 `reply_id`，由上游核实可见的已确认出站及其来源。每行只做一次判定，triggerId 位于窗口末尾。归并多群前应统一冻结这些群在本实验中使用的策略。每次执行仅读取一次数据文件，限制 64 MiB，校验全批后构建模型消息。标签、评审与分区元数据只在本地处理。

```sh
"$bin" experiment --mode model --variant E2 \
  --endpoint "$NAGI_EVAL_ENDPOINT" --model "$NAGI_EVAL_MODEL" \
  --dataset-file "$DATASET" --manifest "$MANIFEST" \
  --approved-dataset-sha256 "$APPROVED_SHA256" --max-requests "$BUDGET_PER_RUN" \
  > predictions-E2.jsonl
```

`APPROVED_SHA256` 来自此次获准披露的数据版本。HTTP 客户端将重定向作为本次失败返回。请求次数按客户端实际分发统计，服务端费用以账单为准。

## 合成图片分类

使用同一句“这个够了吗？”测试物品名与数量都可见、以及数量被裁掉的两个观察窗口。文件按 SHA-256 与冻结图片逐个核对。

```sh
"$bin" experiment --mode model --provider "$PROVIDER" --variant E2 \
  --endpoint "$NAGI_EVAL_ENDPOINT" --model "$NAGI_EVAL_MODEL" --max-requests 2 \
  --image-pair internal/intent/infrastructure/testdata/v3-image > image-predictions.jsonl
```

在经批准的 `.local` HTTP 实验网关上运行合成图片对时，额外指定 `--allow-internal-http`。输出中 `imageSHA256`、`requestShape`、`requests`、`httpStatus` 分别记录输入指纹、实际请求体中的图片形态、客户端分发次数和 HTTP 状态。`decision-model-preview` 生产适配器预检图片时返回 `unsupported_image`。

HY4 Flash 图片诊断可以加 `--hy4-no-think`，在请求中设置 `chat_template_kwargs.reasoning_effort=no_think`。`--max-output-tokens` 设置本次 OpenAI 兼容请求的输出上限。报告的 `responseShape` 给出结束原因、正文与推理字段的字节数以及正文 JSON 解析结果。[腾讯 HY4 Flash 接口示例](https://huggingface.co/tencent/Hy4-flash#openai-compatible-api)

图片分类的无效输出沿用 `status=invalid_answer`。当实际响应同时满足 `finish_reason=length`、最终正文长度为零、`reasoning_content` 非空时，报告增列 `failureReason=reasoning_only_at_output_limit`。可按这个字段统计预算耗尽的空回答。


## E3 交谈判定

E3 复用生产的有界窗口、SystemOne 适配器、复核计划、证据校验和回复规则。`--turn-inputs` 接受与获准 SHA-256 一致的合成回合 JSONL，保留协议引用、@、候选来源与已确认的前序回复。`state.conversation_kind` 可选 `group` 或 `private`，默认群聊。`state.allow_history_read: false` 模拟历史读取关闭。`state.synthetic_participant` 将虚构昵称 `display_name` 和由 `kind`、`value` 组成的虚构记忆 `memories` 绑定至当前说话人的别名。真实或重构样本缺少完整生产快照时跳过，原始输入和现有记录仍可读取。

`firstRequest` 与 `reviewRequest` 分别记录实际分发数、发送状态、请求体和提示词摘要、已知 HTTP 状态及用量。没有 HTTP 响应的已分发请求标记 `unknown`。请求未分发时按情况标记 `not_called`、`not_dispatched` 或 `budget_skipped`。输出保留经过结构校验的首判、复核、终判、冲突理由、复核否决和决策来源。`firstAction`、`firstAddressee` 和 `firstReplyPath` 用首判响应和原首判规则离线重算，零额外模型调用。终判时间从开始构建窗口计至最终规则完成。首判及复核时间为各自独立语义调用的耗时。QQ 回执须用同一次真实运行的独立审计文件通过 `--deliveries` 导入。

旧策略的复核结果计入 `legacyNotComparable`，新指标以 `dialogue.2` 为口径。评分按来源、分区及可选的 `scenarioGroup` 报告首判和终判的动作、收话人、路径和联合准确率，以及漏回、误回、P50/P95 和 Token 用量。联合准确率要求所有已标注的动作、收话人和路径字段均正确。未知单列并计入适用标签的准确率分母。复核触发率以首判有效为分母，分发率以触发复核为分母，采用率以实际分发为分母。已分发复核的动作、收话人及路径改对率和改错率分别以首判错误及正确且两阶段可比较的样本为分母，另按最终决策来源列出。

### 普通已送达回合

合成批次包含 32 个独立场景及单独冻结的金标。第 85、93 条保留相对时钟和机器人回复对来源消息的协议引用。两条都是 `general` 回合，第 93 条使用虚构昵称和偏好。其他场景覆盖同人换题、插话、改向人类、未确认送达、过期、反问、转述、收尾和私聊。输入和金标可独立导入，输入文件不包括预期动作、收话人或路径。[合成输入](../../internal/intent/syntheticdata/inputs.jsonl) · [金标](../../internal/intent/syntheticdata/gold.jsonl)。在 E3 命令中用 `--turn-inputs dialogue-consistency` 选择此内置批次。

```bash
go test -count=1 -run '^TestDialogueGeneralE3Offline$' ./cmd/nagi-eval
```

### #85 离线回归

以下命令用本机回环 SystemOne 替身执行 12 条合成输入，首判与复核最多共分发 19 次。`set -o pipefail` 让测试失败时命令报错。[合成输入](testdata/dialogue-85/inputs.jsonl)

```bash
set -euo pipefail
dir=cmd/nagi-eval/testdata/dialogue-85
predictions=$(mktemp)
go test -count=1 -run '^TestDialogue85E3Offline$' -v ./cmd/nagi-eval |
  sed -n 's/^.* E3_OBSERVATION //p' > "$predictions"
python3 -B cmd/semantic-metrics/participation.py \
  --inputs "$dir/inputs.jsonl" --gold "$dir/gold.jsonl" \
  --approved-gold-sha256 "$(sha256sum "$dir/gold.jsonl" | cut -d' ' -f1)" \
  --predictions "$predictions"
rm -f "$predictions"
```

替身固定返回分类，覆盖正常纠正、复核失败或无效、否决缺乏依据的负向复核、换题、插话、明确转向、发言人变化、私聊、历史禁读和复核预算耗尽。真人质量以独立真实留出评估为准。

## 真人自然对话路由验收

对照两个历史版本及候选时，分别运行以下评分。三次评分沿用同一份独立冻结的输入、标注及其摘要。历史固定观测填 `observationKind: historical_fixed`，实际模型重跑填 `observationKind: model_rerun`。模型重跑须走各版本的生产提示和决策。固定观测的代码版本取事件产生时的版本。

```sh
python3 -B cmd/semantic-metrics/participation.py --natural-routing \
  --inputs "$DATASET" --approved-inputs-sha256 "$INPUT_SHA256" \
  --gold "$GOLD" --approved-gold-sha256 "$GOLD_SHA256" \
  --predictions "$PREDICTIONS"
```

在输入行提供 `id`、`source`、`split`、`group`、`segment`、`speaker`、`message`。群、完整对话段、说话人和原消息使用稳定假名。说话人假名在同一评估批次跨群一致，以便统计实际人数。完整对话段统一划分，已知故障个案用 `incident`，合成或重构场景分别用 `synthetic` 和 `reconstructed`。正式留出使用 `real/holdout`。每个原始入站只归入一次。确认来源授权、样本代表性和对话段完整性后再冻结。

标注在 `expectedOutput` 填 `cases` 与 `participation`。应接续用 `continuation`、有效召唤用 `summon`，两者对应 `must_reply`。明确面向人用 `human_directed`，对应 `must_be_silent`。已审阅无适用分类时用空的 `cases`。尚未标注的输入不附标签，在覆盖率单列。预测使用 `runId`、`revision`、`datasetSHA256`、`action`，可附 `classificationFailure`、`reason`、`reviewReason`、`reviewOutcome`、`firstDecisionLatencyMs` 与 `decisionLatencyMs`。最终动作仍处于等待时按决策缺测计。

报告按来源及划分打印样本、群、说话人、对话段和缺证数量，给出接续召回、有效召唤召回和面向人的误回比例及 95% Wilson 区间。正式点估计门槛分别为 ≥98%、≥99%、≤1%，各需至少 100 条已标注且有终态判定的真人留出入站。Wilson 区间未按群聚类。拆分或重复同一来源不能增加分母。

首判、含复核终判及首 QQ 回执时间使用最近秩计算 P50、P95，缺测列出。QQ 回执另以 `--deliveries` 导入同一运行的审计 JSONL，经独立核验后提供 `firstReceiptLatencyMs`。模型回放不发送 QQ 消息，因此该运行的回执时间缺测。
