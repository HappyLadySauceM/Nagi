# 新话题、邀请与旁人引用回归集

本批 16 条合成决策点均标为 `synthetic/regression`。其中 10 条组成 5 对，分别改变邀请措辞、话题接收者、引用对象、发言人和原请求的继续意愿。其余 6 条用于检查此前文中出现的人名、直接新请求、材料未齐和台词转述。预测前已经冻结作者标签。

12 条的 `input.candidates` 含一个构造的候选。该行设定 `source_id` 是可见的原请求，`reply_id` 是 Nagi 随后对它发出的可见回复，两者都早于触发消息。候选是否与眼下这条消息有关仍由判读者决定。其余 4 条只提供群消息。其中一条有可见邀请，文本足以判断语义关系，候选归属仍缺证。所有引用均指向同一行中更早的可见消息。平台回执和线上发送状态均未采集。

各焦点关系样本数为 `other` 6、`invited_question` 3、`material` 2，`choice_answer`、`confirmation`、`closure`、`none`、`followup` 各 1。作者根据原请求和当前发言选定主要关系。例如先确认字数再附文案的复合发言，主标签取 `confirmation`。这批样本用于观察具体错误，各类支持数见上。

从仓库根目录复验完整输入与标签的冻结版本。实验时给分类器的内容是每条的 `input`。锁定预测后，再使用同一批的 `expectedOutput` 计分。

```sh
dir=cmd/nagi-eval/testdata/focus-regression-v2
go run ./cmd/nagi-eval freeze --check "$dir/manifest.json" < "$dir/dataset.jsonl"
python3 -B cmd/semantic-metrics/score.py --gold "$dir/dataset.jsonl" --predictions "$PREDICTIONS"
```

完整数据 SHA-256 为 `72da81928400f678bde9973a392e1747e815b69d90dbf70cf9da0fe5eb828075`。独立双标覆盖为 0。
