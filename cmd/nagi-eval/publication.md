# 发布合成语义实验结果

在仓库根目录用 `publish` 读取 experiment 的原始 JSONL 和独立评分器的 JSON 报告。两份文件须属于同一次实验。默认只校验并输出 run 名、item 数和适用 score 数。内置 synthetic/regression 试题使用六位代号，冻结数据使用 32 位伪名，正式运行要求干净的代码 SHA 和 E0/E2 实验。内置合成集可以记录 dirty=true 的诊断构建，运行名带 diagnostic 前缀。E2 另校验 Prompt SHA256。E0 绑定代码 SHA 和内置 Prompt 名。

```sh
go run ./cmd/nagi-eval publish --predictions predictions.jsonl --metrics metrics.json --dataset semantic-pilot
```

发布读取已冻结的 dataset item。项目管理员须保证 item ID 与试题代号一致，状态为 ACTIVE，metadata.datasetSHA256 为本批输入原始文件摘要。请在管理员控制的不可编辑数据集或受控项目中维护这些字段。运行 metadata 同时绑定标签和预测文件摘要、模型、目的地址摘要、策略、变体和实验开始时间。每个 item 对应一个实验 trace，只传结构化状态、耗时、用量和请求摘要。布尔分取自评分报告的 rows。不适用的维度省略。`decision.action_correct` 描述实验动作预测，平台送达及请求终态须另行取证。

## 自托管实例接入

本切片核对的是上游 **v3.100.0** 的 [dataset items](https://github.com/langfuse/langfuse/blob/v3.100.0/fern/apis/server/definition/dataset-items.yml)、[datasets/runs](https://github.com/langfuse/langfuse/blob/v3.100.0/fern/apis/server/definition/datasets.yml)、[ingestion](https://github.com/langfuse/langfuse/blob/v3.100.0/fern/apis/server/definition/ingestion.yml) 和 [run item 实现](https://github.com/langfuse/langfuse/blob/v3.100.0/web/src/pages/api/public/dataset-run-items.ts)。先核实部署版本、这些路由和鉴权权限，再用隔离项目的一个合成 item 确认 HTTP 207 每事件回执、关联读回和 score 最终可见。此版通过冻结文件摘要绑定数据，服务端历史版本时间戳查询须按部署版本另验。

授权后设置专用评估项目的 `NAGI_EVAL_PUBLIC_KEY` 和 `NAGI_EVAL_SECRET_KEY`，在上方命令追加 `--upload --base-url "$EVAL_ORIGIN" --ledger "$EVAL_LEDGER"`。每个项目使用独立持久目录，所有发布进程共享同一目录。测试允许回环 IP 的 HTTP，远程使用 HTTPS。

重试使用原始文件。每个事件和实体沿用同一 ID，已有的正确关联直接复用。run item 由服务端分配 ID，客户端在 POST 前原子创建本地标记。写入回执丢失时原样重跑，待服务端关联可见后可继续。若标记持续存在而服务端没有关联，仅在确认写入未成功且无在途任务后由管理员移除该条标记。删除整个目录或跨主机使用独立目录会破坏重复写保护。ingestion 回执表示接收，实验页最终可见性另行核对。

```sh
go test -run TestPublicationRetryAfterAmbiguousRunItem -v ./cmd/nagi-eval
```

## 冻结分区和运行级分数

以冻结数据作为独立评分器的 `--gold`；发布时追加 `--dataset-file frozen.jsonl --manifest manifest.json`。工具重算 freeze manifest，逐条核对来源、分区、完整覆盖、状态计数、预测和标签的 SHA256。`policy_unavailable`、`partial`、失败和预算跳过均保留原状态。动作预测和分类成熟度仅描述本次实验，终态接续和实际送达须用 G6 证据。

发布冻结数据还需 `--approval approved.json`。负责授权的人先核实数据对该项目的披露范围，再交付受控的本地 JSON。下例字段中的摘要、目的地、有效期和分区须换成本次批准值。`metricsSHA256` 针对原始评分报告字节，`publicKeySHA256` 针对专用项目 public key 的原始 UTF-8 字节。工具检查清单与文件的绑定。签发人身份和撤权由操作方核实。

```json
{"dataset":"intent-eval","baseURL":"https://evaluation.example.org","datasetSHA256":"<64 hex>","metricsSHA256":"<64 hex>","publicKeySHA256":"<64 hex>","expiresAt":"2030-01-01T00:00:00Z","strata":["real/tuning","real/holdout"]}
```

重试时从平台读回已关联的 trace，跳过已完成 item。所有关联均可读后，把独立评分报告中每个来源和分区的 focus macro-F1 写入该 run，分数 metadata 保留支持量不足标志、状态计数和文件摘要。若报告给出 NA，该分区跳过数值写入。运行级分数使用稳定 ID，适用的自托管实例须支持 ingestion `score-create` 的 `datasetRunId`。

## Cloud v4 发布与只读复查

JP Cloud 的旧版运行查询实测返回 HTTP 410。使用 `--api cloud-v4` 选择 OTLP 写入、批量评分和 experiment-items 读回。默认仍为自托管 `--api v3`。两种适配均从专用的 `NAGI_EVAL_PUBLIC_KEY` 和 `NAGI_EVAL_SECRET_KEY` 环境变量读取凭据。

```sh
set -- --api cloud-v4 --base-url https://jp.cloud.langfuse.com \
  --dataset nagi-semantic-pilot-b395600d --predictions E0.jsonl --metrics E0.metrics.json
go run ./cmd/nagi-eval publish "$@"            # 仅本地核验
go run ./cmd/nagi-eval publish "$@" --readback # 已有实验，只发送 GET
go run ./cmd/nagi-eval publish "$@" --upload   # 已获授权的新实验
```

Cloud 端须已有同名 dataset 和绑定冻结摘要的 ACTIVE item。`--upload` 按实验和 item 生成稳定的 trace、span 与逐项评分 ID。读回逐条核对实验、数据集、item、trace、布尔 score 的 ID、名称和值。核对通过后输出项目内实验链接。Cloud 索引有延迟时，使用同一对原始文件执行 `--readback`。每次重评分应分配独立 run ID，受控冻结分区沿用上面的授权参数。
