# 架构与运行约定

本项目是接入 [SnowLuma](https://github.com/SnowLuma/SnowLuma)（QQ → OneBot v11 桥接运行时）的
Golang QQ 机器人框架，分层风格参照 Knowledge-Core 的 DDD 约定。

## 依赖方向

```mermaid
flowchart LR
  main[cmd/main.go 信号与退出码] --> app[cmd/app 生命周期与组合根]
  app --> cfg[pkg/config logging version]
  app --> svcCtx[svc.ServiceContext]
  app --> router[Router + middleware]
  router --> routes[routes/system 健康与状态]
  app --> asm[cmd/app/assembly 装配]
  asm --> botctx[internal/bot application]
  asm --> obinfra[internal/onebot infrastructure]
  botctx -->|contracts| obapp[internal/onebot application]
  obapp --> obdom[internal/onebot domain 纯模型]
  echo[internal/echo 示例上下文] -->|contracts| obapp
  echo -->|contracts| botctx
  obinfra -.实现端口.-> obapp
  obinfra --> ws[(SnowLuma OneBot v11 正向 WS)]
```

## 分层规则

| 包 | 可以出现 | 不应出现 |
| --- | --- | --- |
| domain | 命名类型、校验构造、业务方法、纯策略 | JSON/binding 标签、传输细节、第三方库 |
| application | 类型化 Command/Result、端口（Transport、EventSource）、echo 匹配用例 | WebSocket 拨号、JSON 标签编解码细节 |
| contracts | 稳定接口、只读快照 DTO | 领域别名、传输连接类型 |
| infrastructure | JSON wire 模型、WS 拨号、重连退避、帧解复用 | 其他上下文内部对象 |
| HTTP（cmd/app/routes） | 格式解析、应用调用、响应转换 | 业务规则、领域对象构造 |

- `onebot/domain` 是 OneBot v11 协议的“已发布语言”（published language）；业务上下文经
  `onebot/contracts` 引用协议值类型属于允许的例外。
- `pkg` 放通用技术组件（config/logging/version），不导入 `internal` 或 `cmd`。
- `cmd/app/assembly` 是精确的装配例外：只把端口绑定到具体适配器，不含业务规则。

## 运行链路

1. `cmd/main.go` 以 `signal.NotifyContext` 捕获 SIGINT/SIGTERM，只负责退出码。
2. `cmd/app/initialize.go` 装载配置（优先级：默认值 → YAML → 通用环境变量覆盖 → Flags）、
   初始化 slog JSON 日志，并经 `assembly.Assemble` 为每个 `onebot.endpoints[]` 端点装配一套运行时：
   - `onebot/infrastructure.Transport`：正向 WebSocket 拨号（`Authorization: Bearer <token>`）、
     断线指数退避重连（1s → 30s 抖动）、单写互斥、心跳看门狗
     （`onebot.heartbeat-timeout` 窗口内没有任何入站帧即断开重连，≤0 关闭）。
   - `onebot/application.ClientService`：帧解复用后的动作响应按 echo 匹配回调用方；
     事件进入带缓冲通道并记录 self_id 与最近心跳；提供 OneBot v11 规范全集
     （38 个标准动作）的类型化方法与响应解码，经 `contracts` 按能力分组发布
     （Messenger / GroupAdmin / InfoReader / RequestApprover / Maintenance，聚合为 API）。
     每条连接的身份首次写入后不可改写：后续 `self_id` 不一致的事件会被丢弃并告警。
   - `bot/application.Dispatcher`：消费本连接的事件流，经纯策略 `bot/domain.Select` 匹配处理器，
     并把本连接账号作为 `botID` 传给 `Handle`；单个处理器 panic 被恢复，不影响连接。
   - `cmd/app/svc.Accounts`：账号注册表，按 `bot_id` 路由发送与查询，提供唯一账号时的默认规则。
   - `initialize.go` 的 `identifyAccount`：连接就绪后调用 `get_login_info` 绑定身份；
     与 `expect-qq` 不一致时拒绝该端点（`rejected`），不进入业务流水线。
   - `internal/echo`：示例业务上下文（`ping` → `pong`、`/echo <text>` 复读），
     演示新增上下文的标准路径。
3. 管理 HTTP API（默认 `127.0.0.1:5080`，仅监听本机）：
   - `GET /livez`：进程存活，不检查外部依赖。
   - `GET /readyz`：OneBot 连接就绪返回 200，否则 503。
   - `GET /api/v1/status`：版本、运行时长、处理器列表与事件计数（连接状态见 `/api/v1/accounts`）。
   - 响应统一 `{code,message,data}` 信封，`code` 与 HTTP 状态码一致。
4. 退出顺序：WS 关闭 → HTTP 优雅停机 → 等待在途协程结束。

## 可靠性约定

- 写帧互斥（gorilla 不允许并发写），写超时与调用超时取较早者。
- 心跳看门狗：读期限按 `onebot.heartbeat-timeout` 刷新，窗口内没有入站帧即断开并
  由既有退避重连接管；超时错误明确标记 heartbeat timeout；≤0 关闭。
- echo 匹配表带超时清理；动作调用受 `onebot.call-timeout` 与 ctx 双重约束；
  retcode=1（异步提交）时响应 data 为 null，类型化解码容错为零值。
- 事件 `message` 字段兼容段数组与 CQ 字符串两种形式：数组走 `domain.SegmentsFromWire`
  统一解码，字符串走 `domain.ParseCQ`（转义反转义、畸形降级为字面文本，永不失败）。
- 合并转发节点（`domain.CustomNode`）的 content 以线上形状 JSON 文本内嵌，
  发送时由 `encodeSegments` 还原为真实数组。
- 事件通道有界（256），满时丢弃并告警，绝不阻塞读泵。
- 日志只记录事件类型与 ID，不记录 token 与完整消息体。

## 配置

见 `configs/config-example.yaml`。端点列表 `onebot.endpoints[]`（`url`、`access-token`、
可选 `expect-qq`）是唯一的连接配置形态；未显式配置时使用默认端点
`ws://127.0.0.1:3001`，显式配置为空列表会在启动时报错。
端点 token、`database.dsn`、`observability.{base-url,public-key,secret-key}`
与 `observability.user-id-secret` 都直接写在配置文件中；提交仓库的示例文件只含占位符，真实值只存在于
gitignored 的 `configs/config.yaml`。假名密钥必须自行生成（`openssl rand -hex 32`，至少 32 字符），
示例占位符或过短的值会被启动检查拒绝并关闭用户维度。`observability.raw-identifiers=true` 是可回退的
调试开关，开启后 trace 直接写原始 QQ 号。
通用运行时覆盖：`NAGI_SERVER_LISTEN`、`NAGI_LOG_LEVEL`、`NAGI_OBSERVABILITY_USER_ID_SECRET`、
`NAGI_OBSERVABILITY_RAW_IDENTIFIERS`，以及 `--config`、`--listen`、`--log-level` Flags，优先级高于 YAML。
`onebot.heartbeat-timeout` 默认 60s，仅经 YAML 或默认值提供。

`agent.sending`（`max-messages-per-run` / `max-chars-per-message` / `max-total-chars-per-run`，
默认 3 / 500 / 1500）限定单次运行的出站消息条数与字符预算；字符数按 Unicode 字符计。
三者必须为正，且 `max-chars-per-message` 不得大于 `max-total-chars-per-run`，矛盾配置在启动阶段报错。

`ai.enabled=true` 要求 `intent.enabled=true`：AI 回复由意图决策流水线触发，只开生成不会发出任何
消息，配置矛盾在启动阶段直接报错。`echo.enabled` 与 `ai.enabled` 同开时，同一会话可能被回两次，
启动日志会给出 WARN 而不阻断启动。

## 业务上下文（智能助手 MVP）

- `internal/directory`：经账号注册表按 `bot_id` 取对应 `InfoReader` 同步好友/群/成员
  （upsert + last_seen），所有同步与查询都显式携带 `bot_id`，不存在“最近同步账号”兜底。
- `internal/scope`：作用域策略（群/私聊）。默认拒绝（全部关闭），写穿缓存即时生效；
  `scope/contracts.Authorizer` 是唯一授权入口。`tool_permissions` 保存该作用域的工具权限显式覆盖
  （Ent schema），只记录与默认基线不同的项，调整默认值不会改写已存行。
- `internal/conversation`：`AIIngress` Handler（`bot/contracts.Handler`）只做作用域检查与
  事务入库（消息 + `message_jobs` 同事务、平台事件去重）即返回，绝不在 Dispatcher 内等待
  LLM/SystemOne；有界 worker 以 `FOR UPDATE SKIP LOCKED` 原子认领任务（`processing` 状态），
  以会话行锁保证跨进程同会话串行，任务持有 2 分钟租约，每 30 秒续租；只恢复过期
  processing 任务。发送落定与消息历史写入在同一事务完成，携带平台消息 ID 与投递记录 ID。失败重试与重启恢复都先看投递台账：
  已有 `sent`/`unknown`（或仍在 `sending`）记录的任务不再重排，直接 `failed` +
  `last_error_code='partial'`，`sending` 记录在恢复时改为 `unknown`。
- `internal/outbound`：出站投递台账（Ent schema）。`Coordinator.Reserve` 在单个事务内
  `SELECT ... FOR UPDATE` 锁住任务行，串行分配 `sequence`、校验单条/总字符/总条数预算并累加
  `agent_run_budgets`；超预算返回带维度的 `BudgetError` 且不落记录。发送前 `MarkSending`
  把记录推进为 `sending`，发送后 `Settle` 落定 `sent`/`failed`/`unknown`，
  `HasDelivered` 阻止重试后的重复发送，`RecoverStale` 把遗留 `sending` 改为 `unknown`。
  预算字符数按 Unicode 字符计，阈值来自 `agent.sending`。
- `internal/intent` 统一处理群聊和私聊意图。入站消息经预处理、上下文、语义判断和规则校验后立即回复或静默。
  V4.1 的 `dialogue.6` 在同一请求中联合判断交谈动作、旧任务处置、资料和能力需求、提及角色与证据。
  服务端从已核验的消息、主体别名和角色派生个人记忆主体及解析状态。真实提及或引用可指向讨论对象，
  已答完的招呼只保留听者。只有同一发言者的已送达任务可保留原任务和主体，明确改向真人后保留旧任务但不抢答。
  SystemOne 和 OpenAI Decisions 遇到有实质影响的证据冲突时使用同一档案复核一次，首判最多 8 秒，
  复核最多 2 秒。复核只能修正有冲突的判断，不能覆盖已经核验的真人收话证据。图片说明单独计数并在两阶段复用。
  群 @、主动回应、历史和记忆授权、控制及写入门禁仍由服务端决定。首次写入前的补充通过同一套动作判断。
  授权撤回、目的地变化或不明写入中止使用模型结果。普通模型故障由会话规则保守处理。
  `intent_decisions` 和 `intent_decision_snapshots` 保留首判、复核、最后采用的动作、冲突证据和请求计数。
  历史场景评分和等待结论仍可查询，回放标记为不可比较。新版流程见[群聊和私聊意图判定](nagi-group-chat-semantic-v3-design.md)。
- `internal/agent`：`contracts.Runtime` 业务端口；`infrastructure/eino` 用 ADK
  `ChatModelAgent` + `Runner` 实现生成，事件迭代器消费到终态，`agent.max-steps`、
  `agent.max-tool-calls` 与 `agent.max-run-duration` 限定循环、工具调用次数与总时长；
  请求级 `MaxOutputTokens` 按预算选用模型（默认预算复用共享模型，其余按值缓存）。
  `application/replier.go` 保留上下文构建（系统提示 + 授权历史）、输出净化（长度上限、@全体去除、
  出站链接关闭式拒绝）、发送前二次作用域复核与出站回写；工具运行摘要经 `Request.OnToolRun`
  回传到 `Result.ToolRuns`，写入 `nagi.agent.tools_exposed`/`tool_calls`/`tool_summary`。
  发送超时按 unknown 记录（结果未知不盲目重发），其余失败按 failed 记录。
- `internal/plugins`：`contracts` 定义 `Manifest`/`ToolDescriptor`/`ToolProvider`；
  `application` 提供启动注册（ID 冲突检测、失败回滚、启用列表、不可变快照）、权限解析
  （作用域覆盖 > 配置默认 > 描述符兜底）与服务端守卫（权限、账号/目标绑定、超时、结果大小）。
  未授权的工具不会进入模型工具列表，执行前 Guard 用同一份授予集合再校验，并上报 `ToolRun`。
  `infrastructure` 提供内置工具与 Eino 工具适配。工具调用产生的 `nagi.tool` span 记录
  `tool_id`/`tool_status`/`tool_bytes`，结果按不可信数据处理，不进入系统提示。
  注册表在启动时加载全部提供方，没有启用列表；可用性完全由会话的权限授予决定。
  模型统一使用 `qq.send_msg` 发送文本或消息段，省略目标时发送到当前会话，返回发送序号与投递状态。
  `qq.reply.current` 统一控制工具发送、自动回复和语音回复，默认开启，显式关闭后禁止发送。
  不再单独暴露当前会话、私聊、群聊发送工具及图片／语音支持探测；底层 OneBot API 保留。
  `builtin.qq.public` 注册 34 项业务工具；合并后的上述基础工具目录共 35 项（不含媒体等其他提供方）。
  群管动作按 OneBot action 去重（`set_group_kick` / `set_group_ban` / `set_group_leave` 只保留一套工具与权限），
  旧 `qq.api.set_group_*` 覆盖在读写时映射到 `qq.group.admin.*`；群管工具声明 `RequiresGroupRole`，
  保存策略时校验机器人是 owner/admin，执行前再校验一次，角色不满足时返回/拒绝 `bot_not_group_admin`。
  其他新增 action 权限 `qq.api.<action>` 默认关闭，既有工具沿用原权限。
  跨会话发送同时需要 `qq.reply.current` 与 `qq.cross_conversation`，允许跨私聊／群聊类型。
  `qq.cross_conversation` 仅由来源会话授予，账号固定为来源机器人；跨会话发送仍按目标会话
  自己的状态把关：目标必须已启用且不是仅观察模式，否则拒绝发送。
  发送内容分别受 `qq.content.links`、`qq.content.at_all`、`qq.content.media` 控制，默认关闭。
  实际执行凭证工具的运行关闭模型及工具原始正文追踪，并丢弃该次运行的自动回复；仅被授予
  凭证工具不影响正常回复。凭证仍可能被模型写入它主动调用的发送工具参数，因此凭证类权限
  只应授予受信会话。
  标准发送工具与当前会话发送共用任务预算、租约和投递台账；台账保留来源会话，另存实际目标、
  action、规范化载荷和字符消耗，出站历史写入实际目标会话。异步接受与结果未知不作为确认送达，
  不自动重发。合并转发查询使用字符串资源 `id` 和标准 `message` 节点数组。
- `internal/settings`：运行时可编辑配置。单行 `system_settings` 表保存 `AI`/`Intent`/`Agent`/`Tools`
  等分区与版本号，`application.Provider` 以原子快照供每次运行读取，保存后立即替换、
  多副本每 30s 轮询版本；`domain` 负责范围、URL 与跨字段校验。`Models` 分区保存模型目录、默认值、
  会话选模和加密凭证，管理视图移除密文，凭证只通过写入操作替换或清除。
  `GET/PUT /api/v1/settings` 与 `POST /api/v1/settings/reset` 提供读取、乐观锁保存与恢复默认；
  工具解析器、发送预算、意图开关与模型客户端都按快照取值，因此控制台改动无需重启。
  提供方清单在接口中只读展示，模型可调用哪些工具由会话的「能力授权」决定。
- `internal/models/contracts`：发布模型配置快照、解析和凭证加密端口；`infrastructure` 提供
  AES-GCM 与系统配置目录下的持久化密钥。`/api/v1/models` 管理目录，模型变更与普通设置共享
  乐观锁版本；凭证首次导入后不再读取 YAML 作为运行时兜底。
- `internal/media`：按来源账号获取图片/语音，图片内容经生成契约传给 Eino，成功转写在任务租约内
  写回消息文本。B 站/QQ 视频工具获取受限媒体并用 FFmpeg 抽帧，结构化结果经 Eino 增强工具接口
  进入下一次模型请求。工具图片被放在完整工具回执批次之后的用户消息，维持调用配对。
  语音发送绑定当前会话并复用投递台账；二进制不写入追踪。模型密钥及 B 站 Cookie 始终留在服务端。
- `internal/memory`：个人档案与长期记忆共用 `memories`，证据关联使用 `memory_fact_sources`。
  条目独立记录主体、来源会话、分类和状态。后台学习从消息批次提取开放分类和逐字证据，
  用来源会话、账号、实际发送人和授权代际校验后写入。个人明确提议由独立归属审核参考同期及紧邻的本人消息，
  标准短值与自然语言说明分别保存。证据充分的群体事实直接生效，证据不足的保留为观察。
  在来源会话已授权时，本人明确的长期自述经证据核验后即可用于该会话。明确记忆请求单独记录对应的原文来源，
  观察和推断候选不自动参与召回。同一主体的不同长期事实可以并存。本人以原文明确否定或替换旧事实时，
  核验唯一目标后保留替代关系。未解决的冲突暂停召回争议条目。已校验的记忆请求和纠错优先进入同一后台抽取队列。当前主体、来源撤回、授权代际与留存期限参与召回校验。
  跨群默认关闭，开启后仅对本人确认的具体事实版本和目标会话生效，发送前再次校验。
  普通成员可以纠正本人在当前会话中的记忆，归档、恢复和删除由受信控制台管理。
  已归档条目可在保留期及来源仍具备授权时恢复。
  普通回复加载当前会话的个人、群体和关系核心快照，限制为 50ms。快照缓存按账号、会话和当前发言人隔离，
  命中时检查实时租约、授权、来源证据和条目版本。其他回复的字面召回限制为 300ms，Agent 可按需搜索，
  再读取详情或在具有历史权限时追溯原始消息。后台学习工具只接收当前已授权且由有效租约处理的真实发言。
- `internal/observability`：OTel 全局 tracer + 可选 Langfuse OTLP/HTTP 导出（Basic Auth、
  v4 ingestion header、默认关闭、凭据缺失保持 no-op）；`GET /api/v1/metrics` 提供聚合计数。
  `RecordObservation` 为每个业务 span 写入 `langfuse.observation.input/output`，内容受
  `export-raw-content`（默认 true）控制；关闭时写入 `{"redacted":true}`，结构与指标照常导出。
  会话维度用 conversation id，用户维度默认是 HMAC 假名（无可用密钥则不写），
  `raw-identifiers=true` 时改为原始 QQ 号。入站消息的 W3C traceparent 随 `message_jobs` 落库，
  上下文有效时，工作器的消费 span 以入库生产 span 为父级，沿用接收 trace。缺少有效上下文的任务开启独立 trace。
  正文导出开启时，接收 span 记录通过作用域授权并首次成功入库的消息文本。
  意图、生成和发送记录在处理链路，Eino 回调复用同一 `TracerProvider`。

### 管理 API（全部经 `{code,message,data}` 信封）

- `POST /api/v1/directory/sync`、`GET /api/v1/accounts`
- `GET /api/v1/contacts`、`GET /api/v1/groups`、`GET /api/v1/groups/{id}/members?refresh=`
- `GET/PUT /api/v1/scopes(/{type}/{id})`
- `GET /api/v1/memory-profiles?bot_id=&kind=personal|group`、
  `GET /api/v1/memory-profiles/{kind}/{profile}?bot_id=`、
  `POST /api/v1/memory-profiles/{kind}/{profile}/entries?bot_id=`、
  `PUT/PATCH /api/v1/memory-profiles/{kind}/{profile}/entries/{entry}?bot_id=`。
  档案搜索、计数与正文按条目来源的当前授权裁剪。证据正文还需历史读取授权。
  新增及纠正绑定会话 ID、内部来源消息 ID 和当前许可。纠正需提交条目版本并记录替代关系。
  访问身份沿用受信控制台管理员或本机管理模式。QQ群管理员角色只在 OneBot 群管理动作中生效。
- `GET /api/v1/memories/{id}` 读取当前会话可用的记忆详情。
- `GET /api/v1/metrics`
- `GET /api/v1/tools?scope_kind=private|group`（返回 `Category`、`ScopeKinds`、
  `RiskLevel`、`Applicable`/`UnavailableReason`，权限项的 `Requires` 声明必需的前置能力；
  授权界面确认后联动开启前置能力或关闭依赖能力。缺省时不做过滤、全部按适用返回）

配置 `server.admin-token` 后，以上接口需要
`Authorization: Bearer <token>`；变更类请求写入 `admin_audit_logs`。数据库未配置时，
依赖数据库的路由不注册，机器人仍以 OneBot + echo 模式运行。

### 本地基础设施

`just test-infra-up`（或 `docker compose up -d`）启动 **PostgreSQL 18.6**（`127.0.0.1:5434`，
库 `nagi_v2`）、Redis、MinIO；`db-init` 幂等创建集成测试库 `nagi_test`。CI 通过 secret
`NAGI_CI_TEST_DSN` 连接 `postgresql-rw.dev-cnpg.svc:5432` 的 `nagi_test`，不在 workflow 内起 PG。

`pkg/db/schema/nagi` 定义业务表；Ent client 与 repository 原子 SQL 共享有界 pgx 连接池。
`pkg/db/atlas.hcl` 绑定 `nagi` schema 与 golang-migrate 迁移目录。
SQL-only 清单为 `pkg/db/sql-only.json`。

应用启动时先在持有 PostgreSQL advisory lock 的事务内执行待应用的 up 迁移，再校验 schema 版本。生成与校验见 `pkg/db/tooling/database.py`。
详细命令见 README「数据库迁移」。集成测试只用 `nagi_test`；迁移往返会删表。

## 验证

- **Fast Tier**：`just verify`（`go test ./...` 不含 integration tag，不连库）。
- **Repository Tier**：`just verify-repo`（本地 `test-infra-up` + `nagi_test`；CI 用 `NAGI_CI_TEST_DSN`）。
- **Live Tier**（可选）：`just verify-integration`（FFmpeg、Ark、真实模型）。
- 并发改动可追加 `just verify-race`。

详见 [testing.md](../.agents/skills/coding/references/testing.md#测试金字塔nagi-版)。
