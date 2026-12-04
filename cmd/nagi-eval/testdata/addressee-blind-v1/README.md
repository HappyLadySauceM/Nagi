# 具体收话人盲题

12 条合成题覆盖 11 个话题。助手和群内其他成员各占 3 条，开放群体、无人受话、对象不明各占 2 条。实验只把每行 `input` 投给分类器。待预测锁定后，按 ID 将预测对象与 `expectedOutput.expectedRecipient` 比较。具体成员使用该场景中的发言人别名，另三个取值为 `group`、`none`、`unknown`。`acceptableTargets` 同时支持按现有目标类别评分。一对题仅改变引用，考查两个不同成员间的区分能力。

可靠知识限于决定时刻之前可见的消息、发言者、顺序和引用。每行的 `observableBasis` 说明这几类线索如何支持标注，`uncertainty` 记录存在歧义的线索或窗口外的事实。`none` 表示作者将当前文本作为自用记录或草稿，`unknown` 表示当前话语有潜在听者，但可见信息不足以识别具体人。两名成员都曾提到同一物件时，私下借用关系值得核验。草稿中出现祈使句时，须区分稿中听众与这次发言的听众。这些是作者记录的潜在争议。每条仅有一份作者标注，双人独立复核数为 0。

从仓库根目录复验全批摘要。

```sh
dir=cmd/nagi-eval/testdata/addressee-blind-v1
go run ./cmd/nagi-eval freeze --check "$dir/manifest.json" < "$dir/dataset.jsonl"
```

评分时将独立锁定的 JSONL 交给 `python3 -B cmd/semantic-metrics/score.py --gold "$dir/dataset.jsonl" --predictions predictions.jsonl`。例如 `{"id":"样本代号","status":"complete","target":"human","recipient":"成员甲"}`。具体账号按完全相同的窗口别名判分。`target=human` 可得类别分，具体用户分和对应同文配对分还需要正确的别名。
