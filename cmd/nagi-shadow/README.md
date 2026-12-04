# 单群冻结决策重算

命令从标准输入读取一份已授权的冻结输入，使用当前群聊归属规则与快照内的引擎配置。输出是 `Decision`（`reply`、`defer`、`silent`）及 `ReasonCode`。分类、控制意图、策略、时间与元数据均由输入提供。对比不同版本时，把同一份适用于两版本的输入分别交给两个版本的二进制。

在仓库根目录执行以下合成样例。

```sh
go run ./cmd/nagi-shadow -enable -bot 1 -group 2 <<'JSON'
{"Snapshot":{"Version":"intent-decision-snapshot-v2","Input":{"Task":{"BotID":1,"Kind":"group","TargetID":2,"Message":{"SenderID":3}},"Now":"2026-01-01T00:00:00Z","Policy":{"Enabled":true},"GroupParticipation":true},"Classification":{"Available":true,"group_participation":{"status":"complete","relation":"directed_to_nagi","message_state":"complete"}}},"Metadata":{}}
JSON
```

预期输出为 `{"Decision":"reply","ReasonCode":"scene_directed"}`。输入上限为 4 MiB，命令会拒绝私聊、账号或群不匹配、快照版本过旧、声明缺失字段或缺少快照时间的样本。`Metadata` 是冻结时刻的 `domain.MetadataSignals`，旧快照外需另行提供。布尔值省略会按 `false` 解码，来源缺少某项事实时应标记样本不可比，避免把缺失当作否定。群范围匹配只能校验输入里的标识，授权、快照及元数据的真实性由提供方保障。

重算要求快照标明使用群聊归属策略。历史旁路输入可按下文查看当时保存的动作。`joint-synthetic` 输出中的封存 SystemOne 比分为历史粗类对照，现行摘要标为 `legacy_target_correct` 与 `legacy_target_complete_pairs`。具体收话人按当前窗口中的独立账号别名评分。

## 执行范围

每次调用只对一个指定账号和群生效，一份输入处理完即退出。命令只读取标准输入、在内存中求值并输出决策摘要。

生产意图参与由会话策略控制。若指定账号和群需要在归属不明确时使用独立模型复核，须配置已授权的复核目的地，将该账号与群加入 `SemanticV3Groups` 诊断白名单，并单独启用 `ContinuationAdjudication.ParticipationReview`。复核许可不影响主判定采用群聊归属策略。

## 管理端单群重算

受信决策审计启用后，管理员可携带现有 Bearer 凭据调用 `GET /api/v1/intent/shadow/next?enable=true&bot_id=1&group_id=2`。一次请求从已提交日志的当前位置开始，最多等待 8 秒，返回该群下一次已完成决策的 `DecisionID`、`Observed`、`Candidate` 与动作是否变化的 `Changed`。每个服务实例最多同时处理两次采样，超限返回 429，等待期内无样本返回 204。关闭请求即停止本次采样，再次调用从新的日志位置开始。

服务端使用生产 `Recalculate`，以已记录的语义分类、当前引擎配置和当前静默状态重新计算。缺少当前群聊归属分类的旧快照标记为不可比较，原决定可在管理端历史详情查看。每次读取都受账号、群策略及留存版本约束，重算前核对每条来源消息，返回前再次核对授权。来源无法完整验证的焦点或记忆样本返回 409，权限或留存变更同样结束本次采样。使用 `go test ./cmd/app/routes/intent -run TestShadowNext` 验证管理请求及撤销路径。

## 历史群聊旁路记录

历史旁路记录保留原生产动作、旁路候选动作和已核验的消息证据。管理端决策详情显示这两项动作。以下命令读取包含 `Snapshot` 和 `Observed` 的历史捕获文件。`Observed` 提供生产记录的原始 `Decision` 与 `ReasonCode`，候选动作和原因来自快照。两项结果均按原记录显示。

```sh
go run ./cmd/nagi-shadow -enable -bot 1 -group 2 -compare-participation < capture.json
```
