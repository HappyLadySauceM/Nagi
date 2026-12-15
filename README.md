# Nagi

接入 [SnowLuma](https://github.com/SnowLuma/SnowLuma)（QQ → OneBot v11 桥接运行时）的 Go 智能 QQ 助手。
硬性规则决定能否回复，SystemOne 语义模型判断是否该参与，LLM 负责生成，PostgreSQL 负责会话与记忆。

- 协议层：OneBot v11 正向 WebSocket，38 个标准动作，CQ 码/段数组双形态
- 账号层：多个 SnowLuma 端点并行连接，启动后用 `get_login_info` 自动识别 QQ 号并按账号隔离数据
- 业务层：目录同步、作用域授权（默认全关）、会话持久化、有界工作器、意图决策、Eino Agent 回复与工具调用、长期记忆
- 运维层：管理 HTTP API、Bearer 鉴权与审计、聚合指标、可选 Langfuse 追踪

当前优化路线见[群聊参与、记忆与画像质量计划](docs/intent-memory-quality-plan.md)。
群聊在启用意图参与的会话中直接使用群聊归属策略。可选的独立复核需要为指定账号和群单独授权。历史决策的查看方法见[冻结决策重算说明](cmd/nagi-shadow/README.md)。
开发和运维可查阅[架构与运行约定](docs/architecture.md)。历次设计和验收记录见[文档归档](docs/archive/README.md)。

## 前置条件

| 依赖 | 说明 |
| --- | --- |
| Go 1.27.5+ | `go.mod` 要求 1.27.5；CI 使用 `GOTOOLCHAIN=auto` 按需拉取补丁工具链 |
| SnowLuma | 已登录目标 QQ 账号，并在 WebUI 中配置 OneBot v11 **正向 WS 服务端** |
| Docker + Compose | `just test-infra-up` 启动 PostgreSQL **18.6**、Redis、MinIO，并等待初始化完成 |
| PostgreSQL（可选） | 未配置 DSN 时仍可连接 OneBot 并提供状态接口，群聊和私聊入站默认拒绝 |

## 快速开始

```bash
# 1. 启动基础设施：PostgreSQL 18.6 + Redis + MinIO（db-init 幂等创建 nagi_test）
just test-infra-up

# 2. 生成本地配置（已 gitignore）
just init-config

# 3. 填写 configs/config.yaml（所有值都直接写在这个文件里）
#    onebot.endpoints[]：每项一个 SnowLuma OneBot 实例，含 access-token；账号身份启动后自动识别
#    database.dsn：postgres://nagi:nagi-local@127.0.0.1:5434/nagi_v2?sslmode=disable
#    ai.api-key：LLM 密钥（ai.enabled=true 时必填）
#    intent.api-key：SystemOne 密钥（留空则降级为仅响应 @/引用）
#    observability.{base-url,public-key,secret-key}：Langfuse 地址与项目凭据
#    server.admin-token：本机可留空；非回环监听必须填写
#    configs/config.yaml 已被 gitignore，明文密钥不会入库

# 4. 启动应用，连接数据库后会自动初始化或升级 schema
just run
```

`configs/config.yaml` 缺失时可用 `configs/config-example.yaml` 作为模板；`just run` 会自动执行
`init-config` 再启动。

### 获取 OneBot access token

SnowLuma 的 WS 服务端强制校验 token，不带或填错会被拒绝握手（日志为 `websocket: bad handshake`
或 `401 Unauthorized`）。两种获取方式：

- WebUI（默认 <http://127.0.0.1:5099>）→ 网络 → WebSocket 服务端 → Access Token
- 容器内配置文件：`/app/data/config/onebot_*.json` 的 `wsServers[].accessToken`

## MCP 意图评估与回复预览

通过 Streamable HTTP 或本机 stdio 运行意图评估和回复预览。支持虚构会话，以及经控制台独立授权的已有入站消息。见 [Nagi MCP](docs/nagi-mcp.md)。

## 管理 API

默认监听 `127.0.0.1:5080`，响应统一为 `{code,message,data}`。配置 `server.admin-token` 后，
除 `/livez` `/readyz` 外的接口都需要 `Authorization: Bearer <token>`。

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/livez` | 进程存活 |
| GET | `/readyz` | 任一账号已连接返回 200，否则 503 |
| GET | `/api/v1/status` | 版本、运行时长、处理器列表与事件计数 |
| GET | `/api/v1/accounts` `/api/v1/accounts/{bot_id}` | 全部账号及连接状态 |
| POST | `/api/v1/accounts/{bot_id}/sync` | 同步该账号的好友/群（要求已连接） |
| GET | `/api/v1/contacts?bot_id=` `/api/v1/groups?bot_id=` | 账号级目录查询 |
| GET | `/api/v1/groups/{id}/members?bot_id=&refresh=true` | 群成员，可强制刷新 |
| GET/PUT | `/api/v1/scopes` `/api/v1/scopes/{type}/{id}` | 作用域策略 |
| GET | `/api/v1/memory-profiles` `/api/v1/memory-profiles/{kind}/{profile}` | 按账号读取个人与群档案 |
| POST/PUT/PATCH | `/api/v1/memory-profiles/{kind}/{profile}/entries` 或指定条目 | 新增、纠正及维护档案记忆 |
| POST | `/api/v1/knowledge/transfer/{export,preview,import}?bot_id=` | 管理员按同一机器人导出、预览和导入记忆与画像 |
| GET | `/api/v1/metrics` | 消息、任务、决策、记忆聚合计数 |
| GET | `/api/v1/tools` | 已注册工具、权限项与默认授予状态 |
| GET | `/api/v1/intent/decisions(/{id})` | 决策记录与可解释步骤 |
| POST | `/api/v1/intent/simulate` | 只读模拟：不写库、不发送 |
| GET | `/api/v1/agent/outbound?job_id=` | 单次运行的投递记录 |
| GET/PUT | `/api/v1/agent/sending-policy` | 按作用域的发送授权与预算 |
| GET/PUT | `/api/v1/settings` | 读取/保存系统配置（乐观锁，冲突返回 409） |
| POST | `/api/v1/settings/reset` | 恢复配置文件基线 |

`GET /api/v1/tools` 支持可选参数 `scope_kind=private|group`，按该会话类型返回每个工具的
`Category`、`ScopeKinds`、`RiskLevel`、`Applicable` 与 `UnavailableReason`；不带参数时
不做过滤，所有工具都按适用返回。

## 从本地迁移记忆到集群

1. 在本地控制台选择机器人，进入「知识与记忆 → 总览」，点击「导出记忆」下载 JSON 文件。
2. 在已部署此功能的目标控制台选择同一 QQ 账号，检查对应群聊和私聊已开启消息存储、历史读取和记忆读写，并允许回复。
3. 点击「导入记忆」选择文件。核对预览中的新增和跳过数量，再点击「确认导入」。确认时会重新检查目标库，以完成页的数量为准。

只迁移可读、有证据的生效记忆、有效阶段与行为观察、近 90 天的互动关系、依据一致的画像摘要及关联入站文本。目标已有记录优先，冲突、过期或无权限的条目会跳过。重复导入不会覆盖目标记录，源端删除也不会同步到目标端。不会迁移完整聊天、账号配置、密钥或权限。

文件含未加密的群聊和私聊原文。SHA-256 仅用于检查文件完整性，请只导入可信来源的文件，并在迁移后妥善清理。原始数据上限为 12 MiB，上传请求上限为 17 MiB。若集群入口返回 HTTP 413，请检查入口代理的请求体限制。

## 打开一个作用域的对话

作用域默认全部关闭（`enabled=false`），必须先显式开启。多账号时每个请求都要带 `bot_id`；
只配置一个账号时可省略，后端会使用唯一账号。账号身份未知时写入返回 409。

```bash
TOKEN=...   # server.admin-token，未配置则省略该 header
BOT=127.0.0.1:5080

# 查看已识别账号
curl -s http://$BOT/api/v1/accounts -H "Authorization: Bearer $TOKEN"

# 同步某个账号的目录
curl -s -X POST http://$BOT/api/v1/accounts/10001/sync -H "Authorization: Bearer $TOKEN"

# 开启某个群：仅响应 @ 与引用，允许读取历史
# 消息存储是产品基线，无需也不能在界面关闭；0 表示不限。
curl -s -X PUT "http://$BOT/api/v1/scopes/group/123456789?bot_id=10001" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"enabled":true,"reply_mode":"mention_only",
       "allow_history_read":true,"allow_memory_write":true,
       "min_reply_interval_ms":10000,"max_replies_per_hour":0,
       "max_messages_per_run":0,"max_chars_per_message":4500,"max_total_chars_per_run":0}'
```

`reply_mode` 可选 `mention_only`（只回 @/引用，最可控）、`intent_based`（SystemOne 判定是否插话）、
`always_reply`、`observe_only`（只记录不回复）。消息留存改为 `messages.retention-days`
（系统配置 → 消息与留存），不再按会话配置。

## 配置要点

- `ai.enabled=true` 时必须同时 `intent.enabled=true`：回复由意图决策流水线触发，只开生成不会
  发出任何消息，启动阶段会直接报错。
- `echo.enabled` 与 `ai.enabled` 同时为 true 时，同一会话可能被回两次；启动日志会用 WARN 提示。
- 多账号用 `onebot.endpoints[]`（`url`、`access-token`、可选 `expect-qq`）。
  `expect-qq` 不一致时该端点会被拒绝并记录原因，事件不会进入业务流水线。
- 全部地址、凭据与密钥都直接写在 `configs/config.yaml`（已 gitignore）；提交仓库的
  `configs/config-example.yaml` 只含占位符，不要把真实密钥写进示例文件。
- 通用运行时覆盖（可选）：`NAGI_SERVER_LISTEN`、`NAGI_LOG_LEVEL`，以及 `--listen`、`--log-level` Flags。
- 无 `configs/config.yaml` 时以默认值 + 上述覆盖启动（默认端点 `ws://127.0.0.1:3001`、无数据库）。

## MVP 验收清单

1. `curl -s localhost:5080/livez` → 200；`/readyz` → 200。
2. `/api/v1/accounts` 中每个端点都有 `bot_id`，且 `connected=true`。
3. `POST /api/v1/accounts/{bot_id}/sync` 后 `/api/v1/contacts?bot_id=`、`/api/v1/groups?bot_id=` 有数据。
4. 对目标群 PUT 作用域后，在群里 @机器人 发一条消息。
5. 日志依次出现 `intent decided`（`decision=reply`、`reason=explicit_mention`）、`nagi.agent.reply`、
   `nagi.onebot.send`，QQ 侧收到回复。
6. 数据库核验：

   ```sql
   select direction, sent_status, left(text_content, 30) from messages order by id desc limit 4;
   select status, last_error_code from message_jobs order by id desc limit 2;
   select decision, reason_code, provider, model from intent_decisions order by job_id desc limit 1;
   ```

7. `/api/v1/metrics` 中 `messages_24h`、`message_jobs.done`、`intent_decisions_24h` 相应增长。

## 常见问题

| 现象 | 原因与处理 |
| --- | --- |
| 日志 `onebot: connect failed: websocket: bad handshake` | access-token 缺失或与 SnowLuma 不一致 |
| `/readyz` 返回 503 | WS 未连上；先确认 SnowLuma 中 QQ 账号已登录、WS 服务端已启用 |
| 消息不回复 | 依次检查：作用域是否 `enabled`、`reply_mode` 是否匹配（群聊非 @ 需 `intent_based`）、是否获得 `qq.reply.current`（默认授予，可能被按会话撤销）、`ai.api-key` 是否填写、`message_jobs` 是否停在 `pending` |
| 日志里连 `ai ingress` 都没有 | 多半是作用域被重置为默认关闭（例如跑过集成测试清空了表）：`GET /api/v1/scopes/group/{id}` 确认 `enabled`，必要时重新 PUT |
| 启动报 `ai.enabled 必须同时设置 intent.enabled=true` | 两者需同时开启 |
| `GET /groups/{id}/members?refresh=true` 返回 409 | 该账号还没同步过目录，先 `POST /api/v1/accounts/{bot_id}/sync` 再重试 |
| 账号列表出现 `rejected` | 端点返回的 QQ 号与 `expect-qq` 不一致，检查 SnowLuma 中登录的账号或修正配置 |
| 多账号下接口返回 400 `bot_id is required` | 控制台会发送 `bot_id`；手工调用时需显式带上当前账号 |
| 开启 AI 后仍收到 echo 复读 | 关闭 `echo.enabled` |
| 数据库未配置 | 依赖 DB 的路由不会注册，`ai_ingress` 也不生效，机器人退化为 echo 模式 |

## Langfuse 追踪

本地 `docker compose` 仅包含 PostgreSQL、Redis、MinIO；Langfuse 需使用自有实例（云或自建）。
在 `configs/config.yaml` 填写项目凭据后即可开启导出，例如：

```yaml
observability:
  enabled: true
  base-url: "http://127.0.0.1:3010"
  public-key: "pk-lf-nagi-local"
  secret-key: "sk-lf-nagi-local"
  ingestion-version: "4"
  environment: "local"        # deployment.environment 资源属性，留空不写
  export-raw-content: true    # 默认导出 prompt、回复与工具结果；false 时正文打码
  user-id-secret: ""          # openssl rand -hex 32；至少 32 字符，留空则无用户维度
  raw-identifiers: false      # true 时直接导出原始 QQ 号，仅建议本机调试
```

`export-raw-content=true`（默认）时消息正文与工具参数/结果都会进入 Langfuse；设为 false 时 span 结构、
耗时与 token 用量照常导出，正文替换为 `{"redacted":true}`，详情页不会出现空白。
用户维度二选一：`user-id-secret` 生成稳定 HMAC 假名（占位符或少于 32 字符会被拒绝，启动日志给出原因并关闭该维度）；
`raw-identifiers=true` 则直接写入发送者 QQ、机器人 QQ 与群号/私聊对象，启动时会额外告警，需自行限制 Langfuse 访问。
凭据缺失或导出失败只影响追踪，不影响聊天链路。

一条消息的每个业务节点都会写入 `langfuse.observation.input/output`：入站判定、作用域结果、规则结论、
SystemOne 分数、最终决策与原因、Agent 提示与回复、输出净化、发送状态、任务终态，因此详情页可以直接阅读，
不需要展开 Attributes。Eino 内部 `Init`/`Lambda`/`ReAct` 包装已收敛，trace 保持 `agent → 模型/工具` 的结构。

## Agent 运行时与工具

回复生成由 Eino ADK 的 `ChatModelAgent` + `Runner` 完成，业务侧仍由 `ReplyExecutor` 负责作用域复核、
出站净化、发送与状态回写。相关配置：

```yaml
agent:
  max-steps: 6            # ReAct 循环上限（含工具轮次）
  max-tool-calls: 5       # 单次运行的累计工具调用上限
  max-run-duration: 30s   # 单次运行总超时（含模型与工具）
  sending:                # 出站预算，0 表示不限
    max-messages-per-run: 0
    max-chars-per-message: 4500   # QQ 单条文本上限
    max-total-chars-per-run: 0

messages:
  retention-days: 30      # 全局消息留存，0 表示不清理

tools:
  permission-defaults:    # 首次启动写入数据库的初始权限基线
    qq.reply.current: true
  timeout: 5s             # 首次启动写入数据库的初始调用超时
  max-result-bytes: 8192  # 首次启动写入数据库的初始结果上限
```

工具提供方没有启用列表：启动时注册多少就全部可用，模型能否调用某个工具只取决于
该会话的「能力授权」。

`ai`、`intent`、`agent`、`messages` 与 `tools` 这几个分区在首次启动时写入数据库，此后由控制台的
「系统配置」页面维护，保存即生效、无需重启；`tools.permission-defaults` 作为内部基线不再由界面编辑，
`onebot`、`server`、`database`、`observability` 的基础设施凭证仍由配置文件或环境变量维护。

模型在「系统配置 → 模型配置」中逐项打开右侧抽屉，管理生成、意图、语音识别和语音合成模型，
并选择各用途的全局默认值。OpenAI 兼容配置填写基础地址（例如 `https://example.com/v1`），
SystemOne 配置填写完整判定地址。Token 留空保留，填入新值则替换；所有读取接口只显示凭证状态。
SystemOne 的 YAML 配置 `intent.provider`、模型 `Protocol` 和管理 API 的 `provider` 参数均使用 `systemone`。
从旧版升级时，更新自定义 YAML 中 SystemOne 模型的 `intent.provider`，并沿用供应商提供的模型 ID 和密钥。
提交按钮为“测试保存模型”，真实调用成功后才持久化，可能产生少量模型费用；旧模型需要重新测试。
高级配置支持多组自定义 HTTP 请求头，值加密保存且不回显。
已有 `ai.api-key`、`intent.api-key` 和模型连接配置仅在模型目录初始化时导入一次，之后以数据库为准。
「恢复默认」保留模型目录、会话选模与凭证，不会重新导入已清除的 Token。

Token 与 B 站 Cookie 使用 AES-GCM 加密，密钥首次使用自动保存在系统配置目录的
`nagi/credentials.key`（Linux 通常为 `~/.config/nagi/credentials.key`，权限 `0600`）。
备份、迁移时必须同时保留数据库和此文件；共享数据库的多实例必须部署同一份密钥。

联系人策略抽屉中的生成模型选择独立保存，按「会话 → 该账号的好友/群默认模板 → 全局默认」生效；
恢复跟随默认请将该选择设为跟随模板。模型被默认值或会话引用时不能删除。
意图启用和上下文条数在「意图识别 → 识别配置」中调整。

在「设置 → 模型目录」可选择已验证的「意图图片说明模型」。带图消息需要判定时，该模型生成当前图片的说明，意图模型读取说明。未配置时，意图判断使用消息文字和图片缺失状态。
语音识别需选择已验证的全局默认 ASR 并授予会话“语音识别”；
OpenAI 兼容 ASR 在意图判断前经 `/audio/transcriptions` 转写；
已启用会话的当前输入由对应模型处理，历史媒体遵守历史读取授权。
OpenAI 兼容合成语音使用 `/audio/speech`，需要选择已验证的全局默认 TTS，并同时授予「合成语音回复」「当前会话回复」「发送媒体」。
语音发送复用投递台账及字符预算，结果未知时不重发，也不重复发送最终文字回复。
ASR／TTS 还支持“火山 Agent Plan 语音协议”：填写专属 API Key 和完整接口地址，
ASR 通过 WebSocket 上传服务器持有的音频，TTS 通过 HTTP 合成，音色可从官方 2.0 列表选择。

视频需要服务器安装 `ffmpeg`、`ffprobe`。`dsh-video-vision` 提供 `media.video.inspect`，
接受 B 站视频链接、BV 号、短链、分 P，以及 `attachment:current`（当前消息）或 `attachment:消息ID` 形式的 QQ 视频附件；
不接受任意本地路径或其他视频网站。授予「查看视频」后可使用；「使用B站登录凭证」
额外允许工具使用在模型配置页保存的 Cookie，未授予时匿名访问。
工具支持 `start`、`end`（秒）和 `frames`：默认 6 帧、最多 12 帧；字幕/转写每次覆盖最多
180 秒，需继续查看时指定下一时间窗口。下载最多 512 MiB，媒体工具超时 120 秒，
整条消息处理（含转写、意图判断和生成）的硬上限为 180 秒；管理员设置更短的 Agent 运行时限时优先遵守该值。缓存保留 24 小时。画面与平台字幕或转写均标注时间范围。

内置工具分三类：只读的 `system.current_time`、`qq.get_group_info`（`qq.group.read`）与
`qq.get_group_member_info`（`qq.group.member.read`）；回合内发送 `qq.send_current`
（`qq.reply.current`）；群管理的禁言/名片/移出（`qq.group.admin.mute`、`qq.group.admin.card`、
`qq.group.admin.kick`）。只读工具与连续回复（`qq.reply.current`）默认允许，其余默认拒绝，
全部由会话的「能力授权」决定。
模型无法传入任意群号或跨会话目标，工具调用在服务端做权限、账号与目标绑定校验，
结果按不可信数据处理；Eino 的 Agent/Model/Tool span 通过共享 TracerProvider 进入同一条 Langfuse trace。

### 工具权限模型

实际可用的工具由三层共同决定，没有任何进程级开关，也没有提供方启用列表：

1. **会话类型层**：描述符的 `ScopeKinds` 限定工具适用的会话类型；`qq.get_group_info` 仅群聊可用，
   私聊运行的工具列表中不会出现它。省略 `ScopeKinds` 表示所有会话类型可用。
2. **权限基线层**：`system_settings` 的 `tools.permission-defaults` 覆盖描述符兜底；
   内置基线授予 `qq.reply.current`，其余只读工具默认允许，写操作/群管理默认拒绝。
3. **作用域授权层**：`scope_policies.tool_permissions` 保存每个群/私聊的授权（如撤销 `qq.reply.current`），
   优先级最高；被撤销的工具不会出现在模型工具列表中，执行前 Guard 还会再校验一次。

控制台的「系统配置 → 工具与能力」维护运行限制、调用超时与结果上限，并只读展示
当前进程注册的提供方；「消息与留存」维护全局留存天数；联系人页的「能力授权」维护单个会话的授权。

`GET /api/v1/tools` 返回真正注册成功的全部工具与权限项（含默认授予状态），控制台的作用域弹窗据此渲染
「能力授权」区块；提交未知权限会被拒绝，避免存入无效策略。

## 本地开发环境

| 命令 | 作用 |
| --- | --- |
| `just test-infra-up` | 等待 PostgreSQL、Redis、MinIO 健康后运行一次性初始化 |
| `just test-infra-down` | 停止 compose 栈 |
| `just dev-init` | `test-infra-up` + `init-config` |
| `just run` | 拉起 compose 后后台启动后端与前端；PID 与日志在 `.run/` |
| `just exit` | 停止 `just run` 启动的后端与前端 |

如果本地 PostgreSQL 18 因旧挂载路径反复重启，先确认原 Compose 项目及卷 `nagi-pgdata`。
卷根目录为空或 `PG_VERSION` 为 `18` 时，从原项目目录用更新后的配置运行
`docker compose up -d --wait postgres`，再用 `docker compose run --rm --no-deps db-init` 创建测试库。
两条命令均应成功退出。该操作会复用同一具名卷，勿用 `down -v`。
如果 `PG_VERSION` 是其他主版本，或卷非空却没有 `PG_VERSION`，先查明卷布局并备份，再按需迁移。

## 验证

```bash
just verify              # Fast Tier：Application/Handler，不连 PostgreSQL
just verify-repo         # Repository Tier：本地自动 test-infra-up；CI 用 CNPG nagi_test
just verify-integration  # Live：全量 integration，含 FFmpeg/Ark/真实模型（可 Skip）
just verify-race         # 全仓 -race（耗时，并发改动时按需）
just verify-cover        # 覆盖率报告（基线用，非硬性门槛）
just verify-security     # govulncheck
```

本地 `verify-repo`（未设 `NAGI_TEST_DSN` 时会自动 `just test-infra-up` 并连 `nagi_test`）：

```bash
just verify-repo
```

CI 使用仓库 secret **`NAGI_CI_TEST_DSN`**，形如
`postgresql://<user>:<pass>@postgresql-rw.dev-cnpg.svc:5432/nagi_test?sslmode=disable`（读写端点，库 **`nagi_test`**，不在 workflow 内起 PG 容器）。

> 迁移往返测试会 `drop` 测试库表。集成测试请只用 `nagi_test`；业务库为 `nagi_v2`。

细节见 [.agents/skills/coding/references/testing.md](.agents/skills/coding/references/testing.md#测试金字塔nagi-版)。

## 目录结构

```
cmd/            进程入口、生命周期、组合根（assembly）、HTTP 路由
internal/       各业务上下文（onebot / bot / directory / scope / conversation / intent / agent / memory / observability）
pkg/            通用技术组件（config / db / logging / version）
pkg/db/        Ent schema、生成代码、Atlas 配置与版本化 SQL（独立执行）
configs/        config-example.yaml（config.yaml 为本地文件，已 gitignore）
```

## 构建

- 两个 Dockerfile 的默认目标支持从源码构建：api 用 `infrastructure/golang:1.27` 编译，只把二进制放进
  `infrastructure/alpine:3.22`；web 用 `infrastructure/node:24-alpine` 跑 pnpm 构建，只把 `dist`
  放进 `infrastructure/nginx:alpine`。基础镜像默认走集群内 Zot
  （`zot.infra-registry.svc.cluster.local:5000/infrastructure/{alpine,nginx,node,golang}`，
  同一命名空间下还有 CI 用的 `postgres:17` 与 `buildkit`），由 `gitops-infra` 的
  `sync-base-images` 工作流同步。
- 本地从源码构建（需要 BuildKit；本机不信任 Zot 自签证书时，用 Docker Hub 上的对应镜像覆盖集群内
  基础镜像）：
  ```bash
  sha=$(git rev-parse HEAD | cut -c1-7)
  docker build --build-arg GO_IMAGE=golang:1.27-alpine --build-arg BASE_IMAGE=alpine:3.22 \
    --build-arg VERSION=0.1.0-dev+$sha --build-arg COMMIT=$sha \
    --build-arg BUILD_DATE=$(git log -1 --format=%cI) -t nagi-api .
  docker build --build-arg NODE_IMAGE=node:24-alpine --build-arg BASE_IMAGE=nginx:alpine -t nagi-web web
  ```
- CI 构建时给 api 二进制注入版本信息：`Commit` 是与镜像 tag 一致的 7 位短 SHA，`BuildDate` 是提交时间，
  `Version` 形如 `0.1.0-dev+<短 SHA>`；`nagi -version` 与 `/api/v1/status` 能直接对回镜像 tag。
  镜像 config 里另有 `org.opencontainers.image.revision`（全量 SHA）、`.version`、`.source` 等标签。
  本地按上面的命令构建后可用 `docker run --rm nagi-api -version` 自查。
  注意本地示例用 Docker Hub 的对应镜像替代 Zot 基础镜像（如 `golang:1.27-alpine` 对应
  `infrastructure/golang:1.27`），产物不保证与 CI 逐字节一致。
- CI 在 Zot 的 Ubuntu 24.04 底镜中运行，从 ARC 节点的 `/opt/arc-runner/nagi/toolchains/v1` 只读挂载工具。
  节点挂载 `/opt/arc-runner/nagi/toolchains/v1` 提供 just/pnpm 等；Go 版本由 workflow 的
  `GOTOOLCHAIN=auto` 与 `go.mod`（1.27.5）对齐。另含 Node 24.22.1、pnpm 12.14.0 等。
  在新节点加入 builder 池前准备同版本的目录和缓存。升级时先在各节点安装由 root 管理的新版本目录，
  用相同 Ubuntu 底镜以 UID 1001 验证，再更新 ARC 和 workflow 的挂载路径。
- CI 仅 **[`build-images`](.github/workflows/build-images.yml)**：PR / 特性分支只跑 **`verify` job**；
  **`main` push** 在同一 run 内 **`verify` → `compile` → `release`**。`workflow_dispatch` 可选
  **跳过门禁**（`skip_verify`）仅重打镜像。
- PR 校验复用宿主机 `/opt/arc-runner/nagi/cache/verify` 的 Go 模块、Go 编译缓存和 pnpm store；
  `main` 上使用作业内临时缓存。
- Go 门禁：`just verify`、`just verify-repo`、`just verify-security`（`NAGI_CI_TEST_DSN` → CNPG `nagi_test`）。
- **分支保护**应把必需检查绑在 **`build-images` workflow** 的 **`verify` job**（PR 合并门槛）；
  `compile`/`release` 不挡 PR 合并。若仍挂着已删除的 `verify` workflow 检查，请在规则里改绑。
- `main` 上 `compile` **每次**产出 `web/dist` 与 API 二进制并上传 artifact，再经 Dockerfile
  `package-only` 发布两端镜像；BuildKit 检查 API 版本与 nginx 配置。PR **不**按路径缩量，固定全量跑 `verify`。
- 镜像先发布到 GHCR 的公开容器包。流水线核对包的仓库关联、标签、摘要和匿名访问，并在运行摘要列出版本链接。
  待发布的镜像按摘要同步到 Zot 后签名，再发布供 Image Updater 使用的标签。
- 签名只打在 Zot 的镜像引用上（`cosign sign .../zot...@digest`），ghcr 上的同 digest 副本没有签名，
  验签要从 Zot 拉。
- 镜像 tag 是 7 位短 SHA，由 gitops 仓库的 Image Updater 自动开 PR；本仓库不再推送 digest 事件。
- Zot 的镜像清理由平台仓库管理的 `registry-maintenance` 定时任务执行，每天北京时间 04:20 运行。
  保留最近 10 个及 7 天内的构建版本，额外保护正在部署、ReplicaSet 回滚引用和 GitOps 最近 10 次配置引用；
  保护信息读取失败或 GitOps 配置变化时停止删除。构建缓存由 Zot 回收超过 30 天未推送的内容。
  [Infra 的维护工作流](https://github.com/HappyLadySauceM/gitops-infra/actions/workflows/registry-retention.yml)
  每天北京时间 12:30 清理 Nagi 的 GHCR 版本，复用部署、回滚和多架构 manifest 保护。
  同一工作流每天北京时间 03:15 清理 Nagi 源码仓库的远端分支，保留 `main`。手动触发默认预览。

## 数据库迁移

业务库使用 PostgreSQL 17，固定数据库组为 `nagi`。Ent schema 位于 `pkg/db/schema/nagi`，
生成代码与迁移分别位于 `pkg/db/ent`、`pkg/db/migrations/nagi`。配置数据库后，应用每次启动先执行
内嵌的待应用 up 迁移，再校验所需版本。Ent 与原子 SQL 共享连接池，默认最多 10 个连接，配置范围为 1–12。

安装标准发行版 Atlas v1.3.0，使用免费迁移能力即可，无需登录或 Pro 订阅。
社区版不支持此处的 `ent://` schema 集成，因此不要用 community 发行版替换。开发流程：

```bash
go generate ./pkg/db
python3 pkg/db/tooling/database.py check
python3 pkg/db/tooling/database.py generate --name add_example_field
python3 pkg/db/tooling/database.py validate
python3 pkg/db/tooling/database.py lint
python3 pkg/db/tooling/database.py diff
```

生成命令只写 up/down 和校验文件，不连接业务运行库；Atlas dev database 固定为独立的
`docker://postgres/17/nagi_atlas_dev?search_path=public` 临时库。生成后必须评审 SQL，尤其是
DROP、重命名、类型收窄、非空要求及数据修复。`lint` 现在运行仓库内的离线保守检查，
不调用 Atlas Pro：自动接受建表、索引和增量 ADD；删除、重命名、ALTER COLUMN、
新增非空列（包括带默认值）、数据修改及其他无法识别的语句均要求人工评审。它不分析表大小、锁时长、
表达式函数副作用或实际数据兼容性，不能替代数据库回放与人工 SQL 评审。
不得通过扩大 exclude、忽略业务表或全局关闭检查规避。必要的破坏性变化单独成版本并评审。
评审后使用错误信息给出的 `--reviewed-up 文件名:SHA256` 显式指定该版本；文件内容变化后
原标记失效。该参数只记录调用者明确评审的内容，不代表工具验证了评审人身份。
down SQL 是人工回滚材料，参与摘要校验和测试库往返，不作为日常 up 的自动安全放行依据。
修改已生成但尚未交付的 SQL 后，执行 `python3 pkg/db/tooling/database.py hash` 更新校验文件。
`atlas.sum` 校验 up 链，`checksums.json` 补充校验 up/down 全部 SQL。

表、字段、外键、CHECK、常规和可表达的部分索引由 Ent schema 维护。
`pkg/db/sql-only.json` 是 SQL-only 对象清单：当前仅包含 `public.schema_migrations` 及版本写入。
应用独立检查其结构，迁移比较仅精确排除该元数据表。当前没有表达式索引；未来引入时必须声明
SQL 所有者、完整定义、精确排除项和专项校验。数据修复由独立版本 SQL 负责。

数据库本身需先创建。`database.dsn` 指向可写主库，连接账号需具备待执行迁移所需的 DDL 权限。
多个实例同时启动时，PostgreSQL advisory lock 将迁移串行化。结构变更和版本记录在同一事务中提交，
迁移失败或版本不匹配会阻止应用启动。滚动发布期间，迁移后的 schema 须兼容仍在服务的旧实例。
启动只执行 up。初始 down 会删除业务数据，需明确评审并以备份作为数据恢复来源。

### V4 派生数据重建

V4 在现有 `nagi_v2` 原地升级，沿用当前数据库连接。

**BREAKING CHANGE**　数据库迁移 `20261214190000` 会在每个环境首次启动此版本时清除旧记忆（含手工记忆）、画像、来源关联、提取与维护队列、会话任务状态、意图决策、快照和回放。依赖旧事实的跨群同意提案失效，已生效的事实授权被撤销。原始 QQ 消息、投递流水、账号及作用域配置、同意和授权事件、管理员/MCP/AI 审计、遗忘与消息撤回记录保留。旧任务保留投递结果、审计关联与去重标识。仍可执行的任务终止，旧回执不再参与会话状态恢复或投影。

升级前先核对目标环境、数据库和破坏性升级授权，排空旧版本实例并停止所有旧 worker，再做完整备份并在独立库验证可恢复性。随后启动新版本，检查启动日志确认迁移版本及应用健康，旧实例须持续停用。升级失败时整个迁移事务回滚。迁移提交后，down 仅撤销版本记录，无法恢复删除的数据。执行 down 后再次启动新版本会重新执行清理。要恢复旧数据，先停止新版本和所有 worker，保留升级后数据库备份，再将升级前的完整备份恢复至独立库并用旧版验证。完成验证后再切换连接。切换会丢失恢复点之后的写入，原 QQ 投递流水也会回到恢复点，恢复接入前须核对恢复点之后的投递与入口积压。

迁移不调用模型。记忆提取开启时，后台 worker 从持久记录分页扫描，按当前作用域和授权代际处理仍在留存期、未遗忘、未撤回的入站消息。历史提取排在新消息之后，全库同时只处理一个历史批次。同一消息只登记一项任务，重启沿用任务状态与批次快照。历史提取状态可在授权的数据库只读会话中按任务状态统计，重试和失败原因见 `memory_extraction_jobs`，最后一次登记位置见 `memory_extraction_cursors`。未登记的消息数量还受实时授权与留存影响，不能直接用原始消息总数判断完成。

```sql
SELECT j.bot_id, j.scope_type, j.scope_id, j.status, count(*)
FROM memory_extraction_jobs j
JOIN messages m ON m.id = j.message_id
JOIN schema_migrations v ON v.version = 20261214190000
WHERE m.created_at < v.applied_at
GROUP BY j.bot_id, j.scope_type, j.scope_id, j.status
ORDER BY j.bot_id, j.scope_type, j.scope_id, j.status;
```

### 历史说明（旧版切换到 `nagi_v2`）

以下步骤适用于尚未从旧数据库切换到 `nagi_v2` 的旧版部署。旧版切换使用新库，不导入旧数据。
停旧入口与 worker，等待在途发送结束并人工核对 unknown 后，
将 `database.dsn` 指向 compose 的 `nagi_v2`（`127.0.0.1:5434`）；集成测试使用 `nagi_test`。
新库开始接收数据或发送消息后，回退必须停机核对两库状态，禁止直接启动旧库消费冻结任务。

### 启动日志与队列恢复

启动成功时，日志中的 `migration_version` 是校验通过的版本，`migration_versions` 列出本次实际执行的迁移版本。

队列领取通过会话行锁与 CTE/SKIP LOCKED 原子完成；processing 必须同时持有 claim token
和未过期租约。租约 2 分钟，每 30 秒批量续租；续租失败取消任务并停止新发送。过期恢复取消
prepared 记录并退款，将 sending 改为 unknown；有已发送或不确定结果的任务不自动重发。
单任务条件写回必须影响一行，过期执行者不能覆盖新 claim。
