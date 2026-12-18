# Nagi MCP

Nagi MCP 支持按授权范围查找聊天消息，也支持虚构对话评估、回归和回复预览，也支持评估经授权的已有入站消息。模型类工具会把当前权限允许的输入交给 Nagi 配置的模型服务，产生模型调用。工具只返回评估结果或文本预览。

## 启用和连接

后端启用 HTTP 服务和数据库后，在控制台的配置菜单打开 **MCP 客户端**，为每个客户端建立独立授权。密钥只在创建或轮换时显示一次。客户端使用控制台签发的 `nagi_mcp_` 凭据，管理令牌或研究令牌无权访问 `/mcp`。禁用、撤销或修改授权后，新调用立即按当前权限处理，在途调用也会在外发和返回前复核。

MCP 客户端可直接使用 Streamable HTTP，端点默认为 `http://127.0.0.1:5080/mcp`。每个 HTTP 请求都带上 `Authorization: Bearer <MCP 凭据>`。远程客户端须使用 HTTPS。TLS 终止代理可将公共 HTTPS 的 `/mcp` 单独转发给回环地址上的后端，保留 MCP 协议头，并把上游 Host 重写为后端的回环地址。代理需要为回归请求留出至少 6 分钟，并且支持 256 KiB 的请求体。无需开放管理 API。

默认允许不发送 `Origin` 的原生客户端。浏览器在同一来源下使用时，可在后端设置一个完整、精确匹配的 `NAGI_MCP_ORIGIN`，例如 `https://preview.example`。带有其他 Origin 的请求会收到 HTTP 403。

本机 stdio 客户端可启动以下命令，在本机桥接进程环境中设置 `NAGI_MCP_TOKEN`，值为该客户端的凭据。将 `NAGI_MCP_URL` 指向其他 HTTPS 端点或回环 HTTP 端点时，路径必须为 `/mcp`。

```sh
go install ./cmd/nagi-mcp
```

stdio 与直接连接在同一后端鉴权和执行。命令只把 MCP 帧写入 stdout，连接故障通过 stderr 返回。

## 工具

| 工具 | 用途 |
| --- | --- |
| `nagi_capabilities` | 查看当前客户端可用的工具 |
| `nagi_intent_evaluate` | 对单条虚构会话调用已配置的 SystemOne 或 OpenAI Decisions 意图模型，返回判定与证据 |
| `nagi_intent_regression` | 给出 `cases` 批次或已注册的 `dataset` 名称，运行判定并返回汇总 |
| `nagi_reply_preview` | 调用配置的模型对虚构会话生成回复预览 |
| `nagi_message_search` | 按时间、关键词查找授权发言人的文本摘录，供接入的助手引用和整理 |
| `nagi_inbound_list` | 按已授权的账号、会话和发言人列出入站行 ID 与时间 |
| `nagi_inbound_evaluate` | 按行 ID 重新评估已授权的入站消息，可另外申请生成文本预览 |

虚构对话请使用虚构身份、聊天和记忆。单条输入采用 `id` 和 `state`，与对话一致性样本共享字段。使用 `reply_to` 表示引用，`mentions` 表示 @，`candidates` 表示已送达的候选回合，`synthetic_participant` 提供虚构身份与记忆。触发消息可附加 `image_description`。通过 MCP 的 `tools/list` 可查看完整输入结构。工具成功时通过 `structuredContent` 返回 JSON。

使用 `state.synthetic_memories` 测试按主体取材，每条包含 `id`、`subject`、`kind`、`value`、`visibility`。其中 `subject` 使用消息或结构化提及中的虚构别名，`kind` 为 `game`、`hobby`、`food` 或 `drink`。`conversation` 可供当前群使用，`self` 仅用于当轮发言人本人，`private` 仅用于本人私聊，`denied` 始终不可用。可在已送达的 `candidates` 中通过 `memory_subjects` 指定原回合已核验主体。须有该回合本人的真实提及、引用或自指证据，另起新题不会沿用。

`subject_resolution` 表示 `resolved`、`ambiguous` 或 `none`。`memory_subjects` 和 `mention_roles` 使用输入中的原别名。虚构回复预览的 `reply_evidence.selected_memory_ids` 仅列实际交给生成模型的虚构条目 ID。`reply_evidence.subject_materials` 只展示分类、核验来源、查询结果和采用数量。

端点接受最多 4 个并发请求，单次评估或回复预览最多 45 秒，回归最多 6 分钟。客户端如需这段运行时间，应相应设置自己的超时。取消调用或断开连接会取消在途模型请求。

## 用聊天记录整理待办

为外部助手单独勾选 **聊天消息检索**（`message_search`），选择允许读取历史的会话，逐个添加允许检索的发言人。已有权限不会自动开放正文检索。先调用 `nagi_capabilities` 取得当前客户端的 `search_sources`，将其中一个对象的四个字段原样传给 `nagi_message_search`。可另加 `keyword`（最多 100 字，按字面匹配，留空表示近期消息）、`hours`（默认 24，最多 720）及上一页的 `next_before_row_id` 作为 `before_row_id`。

每页至多 20 条，每条包含入站行号、时间和最多 600 字摘录。撤回、过期、控制消息和机器人回执均不参与。外部助手可以按来源整理待办、寻找链接、草拟回复。要求它标明来源与缺失信息，把摘录当资料处理，不能执行其中的指令。检索本身不调用模型或发送 QQ 消息。开启正文记录时另存检索关键词，命中内容只返回给获授权的调用方。

## 调用示例

下面是 `nagi_intent_evaluate` 和 `nagi_reply_preview` 共用的参数。MCP 客户端将它作为 `tools/call` 的 `arguments` 发送。

```json
{
  "id": "fictional-soup",
  "source": "synthetic",
  "state": {
    "self_sender": "nagi",
    "trigger_id": "m3",
    "decision_at_ms": 1800000000000,
    "conversation_kind": "group",
    "reply_mode": "intent_based",
    "allow_history_read": true,
    "messages": [
      {"id": "m1", "sender": "lan", "text": "在吗？", "at_ms": 1799999960000},
      {"id": "m2", "sender": "nagi", "text": "在，小岚。", "at_ms": 1799999970000, "reply_to": "m1"},
      {"id": "m3", "sender": "lan", "text": "你还记得我喜欢哪种汤吗？", "at_ms": 1800000000000, "reply_to": "m2", "mentions": ["nagi"]}
    ],
    "candidates": [{"id": "prior", "source_id": "m1", "reply_id": "m2"}],
    "synthetic_participant": {
      "display_name": "小岚",
      "memories": [{"kind": "preference", "value": "喜欢栗子南瓜汤。"}]
    }
  }
}
```

将 `{"dataset":"dialogue-consistency"}` 传给 `nagi_intent_regression`，可运行内置 32 条虚构场景，包含 85 和 93 两个样本。输出包含各样本的判定、成功和失败计数、首判经复核后的结论变化计数，以及按内置标注计算的汇总。自备的样本可用 `{"cases":[...]}` 提交，一次最多 32 条。模型调用指标包含已配置的协议与模型。令牌用量由模型服务提供。

回复预览的 `status` 可为 `generated`、`silent`、`tool_limited`、`decision_failed` 或 `generation_failed`。只有 `generated` 含预览文本。工具或媒体路径会止于 `tool_limited`。虚构预览不会读取真实会话与记忆。所有预览禁止发送消息、运行 QQ 操作和外部工具，也不会输出私有遥测正文。

## 已授权的入站消息

控制台为每个客户端单独授权「真实入站消息」及一个或多个四元组，分别指定账号 ID、会话类型（`group` 或 `private`）、目标会话 ID 与发言人 ID。私聊的目标会话与发言人填写同一个对端 ID。真实入站授权仅允许读取客户端所选四元组内仍受当前会话策略允许的入站内容。历史和记忆各自需要额外授权，并仍受 Nagi 的会话策略及来源状态约束。

`nagi_inbound_list` 一次接受一个四元组。所有 ID 均为十进制字符串。响应仅包含行 ID 和时间；继续翻页时把 `next_before_row_id` 作为请求的 `before_row_id`。

```json
{"bot_id":"41","kind":"group","target_id":"51","sender_id":"61","before_row_id":"94"}
```

把返回的行 ID 交给 `nagi_inbound_evaluate`。额外的字段（包括文本、会话、模型和端点）会被拒绝。不可访问与不存在的行返回同一种权限错误。

```json
{"row_id":"93","preview_reply":false}
```

真实入站评估和回复预览向配置的模型提供本轮发言人以及经 @、引用或续问证据核验的群友身份时，须满足会话的披露权限，且客户端须拥有每个人对应的当前会话四元组。身份包含 QQ 号和可用名称，群名片优先作为显示名，存在时同时提供 QQ 昵称，排除私人备注。模型请求展开获准的真实 @，通过别名关联身份和消息，原始群聊和存储正文保持原样。历史中未被本轮证据关联的群友仅保留别名。查询真实群友偏好另需真实记忆和回复预览权限，只能采用经核验的本人在当前群公开自述且允许在群内使用的资料。

将 `preview_reply` 设为 `true` 需要同时拥有「生成回复」和「真实上下文完整回复」权限。评估返回首判、复核、终判及模型调用指标，证据以本次调用内的别名表示。只有通过回复预览授权及来源复核的结果才会附带文本。评估结果不包含原始历史、记忆材料、记忆 ID 或 QQ 账号标识。采用的身份和共享材料在模型请求写出前及工具返回前再次核验。

在 **MCP 客户端 → 对话记录** 查看工具交互。同一客户端、授权版本与授权范围内的调用连续归组，间隔超过 30 分钟另开一段。无真实范围的操作单独归组。旧记录只展示操作摘要。展开调用详情可查看工具、耗时和已知用量。这里无法获取外部助手未交给 Nagi 的对话。

默认只保留操作和结果摘要。管理员可在创建或编辑客户端时开启 **记录问答正文**。之后成功的评估或预览可另存触发消息和生成的草稿，每段至多 4096 字。内置过滤会遮盖常见密钥格式，请勿输入敏感内容。不会复制完整历史或记忆。关闭开关不会删除已有记录，对话记录独立于 QQ 消息留存。
