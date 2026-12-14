# Nagi MCP

Nagi MCP 用于检查虚构对话的意图、回归结果和回复。模型类工具会把本次输入交给 Nagi 配置的模型服务，产生模型调用。请使用虚构身份、聊天和记忆。图片只接受已有的文字说明。

## 启用和连接

后端启用 HTTP 服务时，在后端进程环境中设置 `NAGI_MCP_TOKEN`，重启后即可访问 `/mcp`。留空时端点关闭。使用 `openssl rand -hex 32` 生成独立凭据，并通过受控的环境变量传递给后端和客户端。该凭据与管理 API 和研究接口的凭据分别配置。

MCP 客户端可直接使用 Streamable HTTP，端点默认为 `http://127.0.0.1:5080/mcp`。每个 HTTP 请求都带上 `Authorization: Bearer <MCP 凭据>`。远程客户端须使用 HTTPS。TLS 终止代理可将公共 HTTPS 的 `/mcp` 单独转发给回环地址上的后端，保留 MCP 协议头，并把上游 Host 重写为后端的回环地址。代理需要为回归请求留出至少 6 分钟，并且支持 256 KiB 的请求体。无需开放管理 API。

默认允许不发送 `Origin` 的原生客户端。浏览器在同一来源下使用时，可在后端设置一个完整、精确匹配的 `NAGI_MCP_ORIGIN`，例如 `https://preview.example`。带有其他 Origin 的请求会收到 HTTP 403。

本机 stdio 客户端可启动以下命令，进程环境同样提供 `NAGI_MCP_TOKEN`。将 `NAGI_MCP_URL` 指向其他 HTTPS 端点或回环 HTTP 端点时，路径必须为 `/mcp`。

```sh
go install ./cmd/nagi-mcp
```

stdio 与直接连接在同一后端鉴权和执行。命令只把 MCP 帧写入 stdout，连接故障通过 stderr 返回。

## 工具

| 工具 | 用途 |
| --- | --- |
| `nagi_capabilities` | 查看虚构对话工具及能力 |
| `nagi_intent_evaluate` | 对单条虚构会话调用配置的意图模型，返回判定与证据 |
| `nagi_intent_regression` | 给出 `cases` 批次或已注册的 `dataset` 名称，运行判定并返回汇总 |
| `nagi_reply_preview` | 调用配置的模型对虚构会话生成回复预览 |

单条输入采用 `id` 和 `state`，与对话一致性样本共享字段。使用 `reply_to` 表示引用，`mentions` 表示 @，`candidates` 表示已送达的候选回合，`synthetic_participant` 提供虚构身份与记忆。触发消息可附加 `image_description`。通过 MCP 的 `tools/list` 可查看完整输入结构。工具成功时通过 `structuredContent` 返回 JSON。

端点接受最多 4 个并发请求，单次评估或回复预览最多 45 秒，回归最多 6 分钟。客户端如需这段运行时间，应相应设置自己的超时。取消调用或断开连接会取消在途模型请求。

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

将 `{"dataset":"dialogue-consistency"}` 传给 `nagi_intent_regression`，可运行内置 32 条虚构场景，包含 85 和 93 两个样本。输出包含各样本的判定、成功和失败计数、首判经复核后的结论变化计数，以及按内置标注计算的汇总。自备的样本可用 `{"cases":[...]}` 提交，一次最多 32 条。令牌用量由模型服务提供，未知值会省略。

回复预览的 `status` 可为 `generated`、`silent`、`tool_limited`、`decision_failed` 或 `generation_failed`。只有 `generated` 含预览文本。工具或媒体路径会止于 `tool_limited`。预览不发消息、不运行 QQ 或外部工具、不检索真实会话与记忆，也不输出私有遥测正文。
