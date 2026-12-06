# 冻结本地评估数据

从仓库根目录运行。下面的单行合成样本可用于检查创建与复验流程。

```sh
work=$(mktemp -d)
cat > "$work/dataset.jsonl" <<'JSONL'
{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","source":"synthetic","split":"regression","group":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","conversation":"cccccccccccccccccccccccccccccccc","expressionFamily":"booklet-fold","aliasVersion":"demo-alias-v1","labelVersion":"pilot-v1","input":{"speaker":"u1","text":"Nagi，封底和封面印在同一面吗？"},"expectedOutput":{"acceptableTargets":["self_agent"],"acceptableActions":["reply"]}}
JSONL
go run ./cmd/nagi-eval freeze < "$work/dataset.jsonl" > "$work/manifest.json"
go run ./cmd/nagi-eval freeze --check "$work/manifest.json" < "$work/dataset.jsonl"
```

`freeze` 逐行验证本地 UTF-8 JSONL，每行上限 4 MiB，验证完成后才向标准输出写入清单。退出 0 表示成功，1 表示输入、复验或读写失败。把清单与当批样本、标注协议一同归档。`--check` 会重算并与原始清单逐字节比对。样本顺序、换行、文字、人工标签或归属信息改变，都会改变 `datasetSHA256`。

## 如何准备一行

- `id`、`group`、`conversation` 沿用导出器的 32 位小写十六进制 HMAC 假名。整批使用同一密钥和稳定命名空间，`aliasVersion` 是该假名方案与密钥版本的公开代号。组合不同来源时仍须对齐假名。工具检查格式与版本一致性，数据提供方负责核验实际身份映射。
- `source` 按取得方式填写。`real` 需有获准使用的原始记录，`reconstructed` 用于根据片段或回忆重建，`synthetic` 用于虚构数据。`split` 取 `tuning`、`holdout`、`regression`。把要比较的所有来源和划分一起送入一次冻结，才能检查彼此的隔离。
- `userAliases` 可登记样本及上下文的真人假名。登记后同一真人不能跨分区。Memory 门禁要求实样显式登记，机器人不计入该数组。
- `expressionFamily` 是跨划分统一分配的表达模板族。同群、同会话、同族或同 `pairId` 的记录均须落在同一划分。会话归属一个群。反事实对的两行共享 `pairId`，普通样本省略。工具还会检查去除 JSON 空白后完全相同的 `input` 是否跨划分。改写、同义词以及改了对象键顺序的副本仍依赖正确的归组。
- `input` 只放决定时刻内已获准使用的上下文。原导出中的 `input`、`id`、`metadata.group`、`metadata.conversation`、`metadata.split` 可直接映射。策展人在本地补齐来源、族和版本，删除无关元数据。`expressionFamily`、`pairId`、`aliasVersion`、`labelVersion` 均使用 1–64 个 ASCII 字母、数字、点、短横线或下划线，以字母或数字开头。
- `labelVersion` 是本批采用的统一标注协议或修订版。已裁定结果放 `expectedOutput`，待标样本省略。目标与收话人标注见[现行评分口径](../semantic-metrics/README.md)。独立原判可在 `reviews` 里保留，每项含 `reviewer`（标注员稳定假名，与 `id` 同格式）和 `label`（非空对象）。同一行每位标注员只能出现一次。用 `input` 和中性样本代号准备盲判材料，揭盲后再合并原判与裁定结果。

清单按 `source/split` 分列样本数、已裁定数和至少有两位不同标注员原判的样本数。原判人数用于审查覆盖率。标注独立性、同义归族、标签内容与来源授权由人工核验。