# 历史群聊分类对照实验

`nagi-eval experiment` 内嵌 [12 条合成输入](testdata/semantic-pilot/inputs.jsonl)，用于复现历史场景分类和 V3 策略。`target` 来自模型，`action` 来自对应历史规则的重放。目标与收话人使用[五类评分口径](../semantic-metrics/README.md)。实验只报告模型返回的目标类别。需要测具体账号时，另锁定带 `recipient` 的独立预测。此命令输出预测 JSONL，人工标注只在后续对照时读取。

## 运行

用单独获准的实验端点与模型设置 `NAGI_EVAL_ENDPOINT`、`NAGI_EVAL_MODEL`。端点需要密钥时，通过环境设置 `NAGI_EVAL_MODEL_API_KEY`。阿里云 SystemOne 原生端点使用 `--provider jev`，OpenAI 兼容服务使用默认 provider。外部端点使用 HTTPS。本地模型可用回环 HTTP。生产账号、业务配置、数据库、QQ 发送和工具执行均在本实验范围之外。

```sh
set -eu
bin=$(mktemp -d)/nagi-eval
go build -buildvcs=true -o "$bin" ./cmd/nagi-eval
"$bin" experiment --mode model --endpoint "$NAGI_EVAL_ENDPOINT" \
  --model "$NAGI_EVAL_MODEL" --max-requests 12 > predictions.jsonl
python3 cmd/nagi-eval/testdata/semantic-pilot/compare.py \
  cmd/nagi-eval/testdata/semantic-pilot/gold.jsonl predictions.jsonl
```

使用回环 HTTP 替身时选 `--mode stub`，该模式只接受回环端点，发送请求时省略 Authorization。`mode` 记录操作者选择的执行环境。可直接运行 `go test -count=1 -run 'TestExperiment|TestPilotInput' ./cmd/nagi-eval` 核验本机 HTTP 边界和预算。

内嵌批次按输入顺序最多请求 12 次。所有批次都受 `--max-requests` 的硬上限约束。每次请求超时 30 秒。OpenAI 兼容客户端默认请求最多 512 个输出 token。Jev 使用原生问题集。费用取决于实验端点的输入和输出单价，使用付费端点前需另行取得金额预算。网络超时仍计一次客户端分发，端点是否已计费需查供应商账单。

## 读结果

- 每行包含样本与运行 ID、整批共享的 UTC 开始时刻 `startedAt`、实验变体、来源和分区、输入文件 SHA-256、构建 revision 与工作树状态、Prompt 来源、模型、目的地 URL 摘要、策略、请求/输出预算。构建缺少 VCS 信息时显示 `unknown`。
- 实际请求另报适配器发出的完整 JSON 请求体 SHA-256、HTTP 状态、耗时和供应商返回的 token 数。摘要覆盖模型、Prompt 和可见消息。未提供用量时 token 为 `null`。
- `complete` 有有效分类和决定。`partial` 保留已解析的模型目标。`invalid_answer`、`request_failed`、`cancelled`、`budget_skipped` 逐项保留，缺失目标或动作输出 `unavailable`。有未完成行则进程返回 1，JSONL 仍可独立对照。全部完成返回 0，正确率由对照器计算。
- 策略固定为允许主动参与的 intent_based 群聊、balanced 阈值。样本时间、引用与说话人映射为隔离的合成上下文。样本缺少生产焦点归属、等待记录和收据，实验只覆盖单次分类与规则回放。历史 Prompt 的时间粒度也限制了 1 毫秒边界的可见性。

## E0、E2 与冻结外部输入

`source=real` 的 E0 基线需要决策发生时的账号与群身份、有效策略、引擎配置、Prompt、可见历史和运行版本。当前 pilot 窗口只携带可见发言、时刻与引用。因此 E0 对这类行输出 `status=skipped`、`skipReason=missing_historical_decision_snapshot`、零请求和不可用动作，整体返回 1。正式验收时由来源侧提供与同一冻结请求绑定的实际 E0 观测及其版本。`source=real` 的 E2 是固定实验策略下的新分类运行。

`--variant E0` 为默认，使用原场景模型。`--variant E2` 使用 `DecideV3`，报告 `semanticStatus`、受校验的原始 `semantic` 字段、`issues` 和 V3 Prompt 摘要。完整预测通过同一套回放规则计算动作。`resolution` 的 unresolved、partial、resolved 对应旧规则的 0、0.5、1，unknown 时报告 `policy_unavailable`。其他字段保留作独立评估。`focusRelation` 取实际解析到的模型字段。

对于取得历史使用和指定模型披露授权的输入，先按 [冻结协议](freeze.md) 建立 dataset 和 manifest。各行的 `input` 使用 pilot 消息格式，其中 `id` 与外层样本伪名相同，`sender` 为每个具体账号使用独立的局部假名，`Nagi` 为当前自身保留。可附 `candidates`，每项含 `id`、`source_id` 和 `reply_id`，由上游核实可见的已确认出站及其来源。首次判定的 triggerId 位于窗口末尾。重评输入另设 `reevaluation:true`，保持原 `triggerId`，按时间排列截至 `decisionAtMs` 的可见消息。`newEvidenceIds` 按到达先后引用原触发后的本轮增量，空数组表示本轮没有新消息。E2 将原触发、可见窗口与本轮增量交给模型，重评规则使用本轮增量。E0 对重评行输出 `reevaluation_unsupported`，请求数为 0。归并多群前应统一冻结这些群在本实验中使用的策略。每次执行仅读取一次数据文件，限制 64 MiB，校验全批后构建模型消息。标签、评审与分区元数据只在本地处理。

```sh
for variant in E0 E2; do
  "$bin" experiment --mode model --variant "$variant" \
    --endpoint "$NAGI_EVAL_ENDPOINT" --model "$NAGI_EVAL_MODEL" \
    --dataset-file "$DATASET" --manifest "$MANIFEST" \
    --approved-dataset-sha256 "$APPROVED_SHA256" --max-requests "$BUDGET_PER_RUN" \
    > "predictions-$variant.jsonl"
done
```

`APPROVED_SHA256` 来自此次获准披露的数据版本。两次运行单独计入请求预算。HTTP 客户端将重定向作为本次失败返回。请求次数按客户端实际分发统计，服务端费用以账单为准。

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


## E3 群聊参与判定

E3 调用与生产相同的有界群聊窗口构建、JEV 或 OpenAI 兼容适配器、引用与回合校验及动作策略。输入可用内置 12 条、既有带 manifest 的合成数据，或使用 `--turn-inputs` 加已批准 SHA-256 的历史合成回合文件。后者保留协议引用、@、候选的来源和前序已送达回复。回放根据窗口内的冻结消息构造合成交互，产出的前序回合不视为本次测试的 QQ 回执。带真实来源的 E3 样本暂跳过，当前回放缺少完整的历史决策窗口。

```sh
nagi-eval experiment --variant E3 --mode model --provider jev \
  --endpoint "$NAGI_EVAL_ENDPOINT" --model "$NAGI_EVAL_MODEL" \
  --settings-revision 15 --max-requests 12 > E3.jsonl
dir=cmd/nagi-eval/testdata/semantic-pilot
python3 -B cmd/semantic-metrics/participation.py \
  --inputs "$dir/inputs.jsonl" --gold "$dir/gold.jsonl" \
  --approved-gold-sha256 305911a52639bdc9c93e803035355a982deab9740c72a38ae51567e18d643a59 \
  --predictions E3.jsonl > E3.scores.json
nagi-eval publish --api cloud-v4 --dataset nagi-semantic-pilot-b395600d \
  --predictions E3.jsonl --metrics E3.scores.json
```

`experiment` 即使遇到模型答案不可用也保留决策行，报告已完成调度的动作与回退原因，任何样本模型判定未完成则返回非零。结果记录源代码版本、模型、配置修订号（如已提供）、请求和窗口摘要、实际绑定的来源与回复 ID、校验后的引用及动作。计分只使用冻结输入和独立标签，缺证行留在分母。旧八类行为指标和成本沿用 `behavior.py`。同一次真实运行的已审计 QQ 回执可通过 `--deliveries` 附加，此文件独立于预测并按运行、请求及去重后的回执关联。运行器不会执行回复，不调度实际等待或二次复核。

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
