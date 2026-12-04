# 单群冻结决策重算

命令从标准输入读取一份已授权的冻结输入，使用当前二进制的强制规则、评分逻辑与快照内的引擎配置。输出是 `Decision`（`reply`、`defer`、`silent`）及 `ReasonCode`。分类、控制意图、策略、时间与元数据均由输入提供。对比不同版本时，把同一份输入分别交给两个版本的二进制。

在仓库根目录执行以下合成样例。

```sh
go run ./cmd/nagi-shadow -enable -bot 1 -group 2 <<'JSON'
{"Snapshot":{"Version":"intent-decision-snapshot-v2","Input":{"Task":{"BotID":1,"Kind":"group","TargetID":2,"Message":{"SenderID":3}},"Now":"2026-01-01T00:00:00Z","Policy":{"Enabled":true}},"Classification":{"Available":true,"PrimaryScene":"A01","Target":"self_agent"}},"Metadata":{"Explicit":true}}
JSON
```

预期输出为 `{"Decision":"reply","ReasonCode":"scene_directed"}`。输入上限为 4 MiB，命令会拒绝私聊、账号或群不匹配、快照版本过旧、声明缺失字段或缺少快照时间的样本。`Metadata` 是冻结时刻的 `domain.MetadataSignals`，旧快照外需另行提供。布尔值省略会按 `false` 解码，来源缺少某项事实时应标记样本不可比，避免把缺失当作否定。群范围匹配只能校验输入里的标识，授权、快照及元数据的真实性由提供方保障。

旧快照中的 `other_agent` 读作 `human` 参与当前规则重算，仍无具体收话人信息。快照字节和历史摘要保留原样。`joint-synthetic` 输出中的封存 SystemOne 比分为历史粗类对照，现行摘要标为 `legacy_target_correct` 与 `legacy_target_complete_pairs`。具体收话人按当前窗口中的独立账号别名评分。

## 停止与恢复

每次调用只对一个指定账号和群生效，一份输入处理完即退出。停止调用或中断进程即可停止影子评估。恢复时以同一组 `-enable -bot -group` 参数重新执行。该命令的唯一路径是读取 stdin、内存求值、输出决策摘要，没有投递、工具、模型、数据库或业务记忆客户端。

## 管理端单群旁路

受信决策审计启用后，管理员可携带现有 Bearer 凭据调用 `GET /api/v1/intent/shadow/next?enable=true&bot_id=1&group_id=2`。一次请求从已提交日志的当前位置开始，最多等待 8 秒，返回该群下一次已完成决策的 `DecisionID`、`Observed`、`Candidate` 与动作是否变化的 `Changed`。每个服务实例最多同时处理两次采样，超限返回 429，等待期内无样本返回 204。关闭请求即停止本次采样，再次调用从新的日志位置开始。

服务端使用生产 `Recalculate`，以已记录的语义分类、当前引擎配置和当前静默状态重新计算。每次读取都受账号、群策略及留存版本约束，重算前核对每条来源消息，返回前再次核对授权。来源无法完整验证的焦点或记忆样本返回 409，权限或留存变更同样结束本次采样。使用 `go test ./cmd/app/routes/intent -run TestShadowNext` 验证管理请求及撤销路径。


## 群聊参与策略发布

管理员可用 `PATCH /api/v1/settings` 更新单个账号和群的 `GroupParticipation` 分区。请求包含当前设置版本 `Version` 与 `Sections`，例如：

```json
{"Version":12,"Sections":{"GroupParticipation":{"BotID":1,"GroupID":2,"Shadow":true}}}
```

`Shadow:true` 保留生产决策与投递，额外评估同一群消息的候选关系，并把候选动作与原因写进决策快照。设置 `Enabled:true` 开启该群策略，两个模式互斥。将分区值设为 `null` 可回滚。未配置时继续原策略。只有该账号和群同时满足已配置的独立复核模型、路由与授权，且候选不确定时，`IndependentReview:true` 才允许复核一次。

可把旁路决策的冻结快照和元数据交给以下命令，离线显示基线动作和实际运行的候选动作。命令不会调用模型或投递消息。

```sh
go run ./cmd/nagi-shadow -enable -bot 1 -group 2 -compare-participation < capture.json
```
