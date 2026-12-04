# 独立语义评分

在仓库根目录运行。`predictions.jsonl` 使用 `nagi-eval experiment` 逐项输出。旧合成 pilot 的 gold 没有来源字段，需显式指定来源。

```sh
python3 cmd/semantic-metrics/score.py --gold cmd/nagi-eval/testdata/semantic-pilot/gold.jsonl \
  --default-source synthetic --predictions predictions.jsonl > report.json
python3 -B -m unittest discover -s cmd/semantic-metrics
```

gold 文件每行一个独立裁定的决策点，`id` 唯一。支持冻结行内的 `expectedOutput` 和 pilot 的扁平标签。`source` 可取 real、reconstructed、synthetic，`split` 可取 tuning、holdout、regression。未指定的层标为 unspecified。未标注维度保留空缺。

```json
{"id":"a","source":"synthetic","split":"regression","pairId":"P1","expectedOutput":{"acceptableFocusRelations":["followup"],"acceptableTargets":["self_agent"],"acceptableActions":["reply"]}}
```

新标注只使用五个 `target` 标签。`self_agent` 指当前 Nagi 本身。`human` 指面向任一具体非自身账号，同一窗口内不同账号各用独立别名。`group` 表示面向群体，`none` 表示本轮无收话对象，`unknown` 表示可见证据不足以判断。判断收话人身份的金标填写 `expectedRecipient`，取窗口中的具体发言者别名、当前 Nagi 的 `Nagi` 别名，或 `group`、`none`、`unknown`。预测端独立填写 `recipient`。生产语义模型只给目标类别时，具体收话人字段保持缺证。

历史标签兼容仅作用于读取。旧 gold 的 `other_agent` 在类别指标中计入 `human`，只保存粗类信息。旧预测的 `other_agent` 在现行口径计为 `unavailable`，不会增加 `human` 或 `unknown` 的命中。原始冻结文件与已发布摘要继续使用其原口径和摘要。`targetLabelVersion=nagi-target-v2` 标记当前重评分，新旧 macro-F1 需按各自固定类集解释。

预测文件每行给出相同 `id`、实验 `status` 和可用字段。`action` 取生产回放决策。`deliveredReply` 是可选的独立回执事实，只有完整观察窗口确认已发送或确认无发送才能填入布尔值，未知时省略。模型失败行仍可有独立送达证据。

```json
{"id":"a","status":"partial","target":"self_agent","focusRelation":"unavailable","action":"unavailable"}
```

- `overall` 汇总同批记录，`strata` 按 gold 的来源和分区分别计算。`rows[].scores` 供发布器按 ID 对接，取 `focus_correct`、`target_correct`、`action_correct` 的 0/1 set-match。有 `expectedRecipient` 的行另计 `recipient_correct`，要求类别和具体别名或对象状态都匹配。报告的 `recipient` 给出单独的分子和分母。根字段 `predictionsSHA256` 与 `goldSHA256` 绑定输入文件原始字节。输入应只含一次实验的预测。
- `matrix` 行为单一裁定真值，列为预测值。缺行、失败、跳过和无效字段进入 `unavailable` 列。partial 逐字段计分。E2 的 `policy_unavailable` 保留有效的 focus 和 target，动作计为不可用。明确 gold `unknown` 只有在有效目标预测也是 `unknown` 时命中。多项可接受标签只计入 `setMatch`，缺标注计入 `unlabelled`。
- `classes` 给出每类支持数、预测数、precision、recall 和 F1。目标类别的 `macro` 以五类等权计算，焦点 `macro` 的类集沿用原定义，任一类对应指标无分母时为 `null`。F1 直接用 `2TP/(预测数+支持数)` 计算。正向接续召回将 choice_answer、confirmation、material、invited_question、followup 合并成正类，具体子类错误仍在矩阵中显示。
- `pairs` 对恰有两条 gold、两侧有相同评分维度的 pair，每对只计一次。只有两侧所有已标维度都命中才成功。两个不同用户的盲判对需要两个分别匹配的别名。缺预测或失败算错。无法评分的 gold 对计入 `unscorablePairs`。分区和来源必须一致。G3b 的未见表达族结论还需冻结数据的隔离审查。
- `foreignDirected` 限定于明确指向具体非自身账号，且所有可接受动作均排除 reply 的样本。`predictedReply` 使用有决策观察的分母，`deliveredReply` 使用有送达观察的分母。缺失数分别列出。所有比例注明分子、分母和 Wilson 95% 区间。零次误送达另报单侧精确二项上界。
- focus 每类支持低于 30 或行为送达观察低于 300 会标出样本不足。区间按独立二项观察计算。发布验收另需冻结真实留出、群或会话聚类差值评估和观察覆盖。命令返回 0 表示报告生成成功，输入结构错误、重复 ID 或未匹配 gold 的预测返回非零。

## 每次发布的分区趋势

在仓库根目录指定同一冻结标签文件和多个实验预测文件。输出按开始时间排列，可用 `runId` 对照 Cloud v4 的 `publish --readback` 回执。每个 run 附代码版本、模型、策略及预测文件摘要。`strata` 按来源和分区报告标注分母、命中数、Wilson 区间、未标注数、预测状态、配对结果和送达证据覆盖。

```sh
python3 -B cmd/semantic-metrics/trends.py --gold dataset.jsonl E0.jsonl E2.jsonl E2-postfix.jsonl > trends.json
```

费用使用已有行为评分器的 `usage.costUSD`。`observedSum` 为已观察费用之和，`missing` 记录缺少费用的决策点数，完整覆盖后才产生 `per100`。语义评估以冻结决策点为单位，成熟逻辑请求的接续和送达门禁继续查 G6 报告。
