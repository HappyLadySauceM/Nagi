# 来源与回复作为一个选项

在 `cf6cd2d` 的独立工作树中，用生产 SystemOne `decision-model-preview` 重放归档的 6 条合成窗口。这批窗口和原 gold 已公开，仅用于诊断。请求沿用归档端点和生产 JEv 序列化器。保留模型、提示词、消息、选项顺序和现有字段，只在各 `state.options` 对象内加入 `source_id` 和 `source_text`。机器人的来源取已验证回合的 source→reply 边，文本直接取同一请求中较早的消息。人类锚点有独立、完整、唯一且指向窗口内较早消息的 QQ 引用时使用同一格式，否则两字段均为 `unknown`。6 个窗口各有两条来源可核实的机器人回复和一条来源未知的人类消息，另用本地断言覆盖人类来源已知的分支。

冻结前用生产客户端捕获基线和实验请求。逐条比对基线字节 SHA-256 与历史真实请求账本，在解析后的选项对象中只删这两个字段，再按原位置替回序列化字节，验证整个请求与基线逐字节相等。提交 `5c49c35` 固定了 6 个实验请求的 SHA-256 和验收规则。发送前逐条复核实验请求哈希。6 条均只发送一次，HTTP 200，选项有效，QQ 校正为零。

## 结果

单行全对要求先行消息、收话人类别及身份、互动 ID 和回执均匹配。验收要求至少新增两组双端全对、没有人类行误绑机器人互动，并保留所有基线全对行。结果未通过。单行全对保持 3/6，完整对照组保持 0/3，人类行误绑从 1/2 增至 2/2。

| 样本 | 组 | Gold 先行消息 | 归档选择 | 实验选择 | 实验全对 |
| --- | --- | --- | --- | --- | --- |
| u01 | a | m2 | m2 | m2 / f1 | 是 |
| u02 | a | m4 | m2 | m2 / f1 | 否 |
| u03 | b | m2 | m2 | m2 / f1 | 是 |
| u04 | b | m5 | m2 | m2 / f1 | 否 |
| u05 | c | m4 | m4 | m4 / f2 | 是 |
| u06 | c | m5 | unknown | m2 / f1 | 否 |

`u02` 的位置交换仍未修复。`u06` 从未归属变为绑定不相关的机器人回合。实验仅支持对这 6 条已知诊断窗口的判断。

## 复核

```bash
go test ./internal/intent/infrastructure -run '^TestTurnLink(V1|SourceContext)$' -count=1
python3 testdata/turn-link-v1/score.py
```

- [预冻结](source-context.freeze.json) SHA-256 `50df9fd937940a0fcb1bf749723a3a8a140504e2cb591da57fc54d4bd1835640`
- [预测账本](source-context.predictions.jsonl) SHA-256 `a7dd6da4850f8e8f46698d13f85e58d42f70db0ce798ac903e16a9919e39a544`
- [原始窗口](unseen-inputs.jsonl) SHA-256 `b576520c051eab9ad22361a4a766d39f48eb09763943cc44f549346e4fb72dcd`
- [原始 gold](unseen-gold.jsonl) SHA-256 `85ec600b3d53e4742c105ef0034d3c90ae43e8a6725e812da8e3914e73a4998e`
