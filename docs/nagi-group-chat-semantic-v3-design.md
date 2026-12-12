# Nagi 群聊语义参与与评估系统 V3 · 总体设计

> 状态：生产架构已更新，阶段 1 合成基线已记录 | 更新：2026-12-06
> 当前架构以 `129ee6621fc2` 的生产链路为起点。第 1 节保留早期问题与观测限制，第 11 节记录当前评估进展及待验收项。
> 范围：单 Agent 多人群聊的语义接续、目标判断、主动回答及评估闭环。多 Agent 仲裁沿用既有信任契约，暂不作为本阶段上线前提。
> 核心原则：**语义由模型理解，状态与权限由程序维护，策略由数据校准，质量由独立评估证明。**

### 当前回复策略

群聊和私聊都在当前消息到达后决定回复或静默。群内明确向所有成员求助时，只有在授权有效、主动额度可用且机器人能提供有效帮助的情况下才立即回答。明确向机器人求助、但还缺完成请求必需的信息时，只问一个最关键的澄清问题。仅预告稍后发图、普通分享、收尾或无法确认收话人的消息保持静默。

发送前收到同一发言人的补充时，仍由当前未送达任务核对归属后处理。系统没有主动观察计时器、分条合并等待或定时重判。历史决策保留原始结论和原因。使用退役等待或二审流程的快照保留展示且标记为不可比较，不重跑规则或模型。以下各节中的观察时间、等待实验与比较指标为早期设计及历史测量。

## 1. 背景与问题定义

Nagi 已有 12 类 60 场景目录、确定性评分、规则引擎、话题路由、已确认出站焦点、增量等待上下文和 Langfuse 追踪/回放。V3 不重新建设整套架构，而是将优化中心从“覆盖更多固定规则”转为“泛化到未知表达和多轮真实交互”。

### 1.1 真实案例与证据

| 案例 | 观察结果 | 人工期望 | 证据边界 |
|---|---|---|---|
| 询问菲比是谁 → Agent 询问作品 →「鸣潮里面的」 | 早期截图未见继续回复 | 识别澄清答案并继续原请求 | 缺该条完整决策日志 |
| 询问联网能力 → Agent 邀请继续 →「你知道文明6嘛？」 | 早期 #42 60 分等待，#46 等待超时；本轮截图显示该问题已得到回复 | 不重复点名也可回复 | 新旧运行不是同一 trace；需记录部署版本 |
| Agent 回答文明6并询问玩法、机制或资料 →「文明6里面有哪些资源呢？」 | 本轮 #61，17:08:01，B01、目标显示全体成员、命中 R09、`no_response_needed`、无发送；上下文面板有完整前四条消息 | 继续回答资源问题 | 截图未展示完整 `focus_relation`、模型输出及焦点查询结果，不断言具体分支 |
| 「你想查什么」与「你有想查的东西直接说就行」 | 用户报告前者可识别、后者漏识别 | 同一真实邀请意图应有一致行为 | 作为用户报告的待复现语义等价样本，不冒充已核实 trace |

重要：B01 是场景信息，`target=group` 是目标判断，两者冲突不应由固定分数或一条短语规则决定。旧场景链曾把焦点正向关系与目标判定绑定过紧。旧版 `FocusContinuation` 对一般 followup 要求 self_agent，部分邀请关系允许 group。有焦点但 B 类未匹配接续会直接沉默。#61 与此风险相符，但需要原始快照确认。

### 1.2 不再采用的解决方式

- 不为每一种自然语言表达追加 `strings.Contains`、前缀、正则或同义词列表来判断邀请、感谢、结束、追问、转述等语义。
- 不对单个测试样例专门打补丁，不以硬编码过例代替模型评估。
- 不整体降低回复阈值，也不把“同人 + 时间接近”直接等同于应该回复。
- 不把模型自报 confidence 当作真实概率，不允许模型自行决定权限、出站回执和任务归属。
- 不把规则测试通过率、LLM 自评或群聊总回复率当作真实交互准确率。

允许确定性的协议解析（OneBot @/reply 段、账号 ID、可信事件 ID）、名称实体候选匹配（配置的名称不是意图词典）、结构化枚举、时间预算、授权、事务、限流。名称出现只提供证据，不自动等于请求；自然语言的语用意义由模型识别。协议命令与语义表达分开。

## 2. 目标与验收指标（先定义成功，再实现）

### 2.1 北极星与护栏

北极星：**有效对话接续成功率** = 人工标注必须回应的接续请求中，在允许时间内正确归属、完成所需回复并确认送达的请求数 / 所有符合权限且可观察的必须回应接续请求数。错误对象、无关答案、重复回复、超时、发送失败均不算成功。授权变化单列，不从分母悄悄剔除；仅以到达时符合预先定义的资格作为纳入标准。

衡量时区分：意图正确 → 决策正确 → 生成有效 → 平台实际送达。每层独立报错，避免把发送故障错归到模型。

| ID | 目标 | 指标定义 | 初始验收门槛（非实测） |
|---|---|---|---|
| G1 | 用户连续发言焦点持续有效 | Focus continuity recall：需要继续且未终止的焦点决策点中，正确保留/选中焦点的比例 | ≥98% |
| G1b | 分段信息完整 | Fragment completeness：应合并的多段请求中，所有必要信息进入最终生成上下文的比例 | ≥98%；固定串线/丢失反例 0 |
| G2 | 等待无人回答时合理介入 | Unanswered intervention recall：人工标注必须介入、允许主动参与、观察期无人有效回答的请求中，在约定窗口正确回复的比例 | ≥90% |
| G2b | 避免抢话和重复回答 | 已由他人解决且要求沉默的等待请求中仍发送的比例；提前抢话率 | 各 ≤2%；固定已解决反例 0 |
| G3 | 模型准确理解 focus_relation | 八类关系 macro-F1（按人工标签，模型实际输出） | ≥0.90；正向接续 recall ≥95% |
| G3b | 语义泛化 | 未见表达族的反事实对正确率（每对两侧均判对） | ≥95%；同义改写与原表达准确率差 ≤5 个百分点 |
| G4 | 对话目标正确 | target macro-F1；明确面向人类/其他 Agent 的消息误回复率 | ≥0.95；≤1% |
| G5 | 点名语义泛化 | 有效召唤决策召回率；仅提及、纯感谢等无需回复的召唤反例误回复率 | ≥99%；≤1% |
| G6 | 端到端真实体验 | 有效接续成功率（北极星）；必须回复决策召回率 | ≥95%；≥97% |
| G7 | 工程与权限 | 固定跨用户/跨话题/撤权/重复发送/越权反例 | 0 次违规；发送权限不因语义模型失效而放宽 |
| G8 | 成本和时延 | 非等待意图判定 p95；用户完整消息至确认送达 p95（普通文本，无外部工具）；每百条入站意图模型实际请求数、token、费用 | 暂定 ≤1.5s、≤5s；普通首判尽量一次语义调用，候选费用不超过基线 1.2 倍 |

G2 的分母只含人工标注 must_reply 且允许主动参与的冷场请求；optional 单列为偏好/介入质量，不强迫 Agent 回每个开放问题。G8 按模型及群活跃度分层，等待、工具执行、媒体下载各自计时；绝不能为了延迟目标牺牲权限或必要澄清。

### 2.2 指标计算与统计约束

- Recall = TP/(TP+FN)，Precision = TP/(TP+FP)，FPR = FP/(FP+TN)，每类 F1 = 2PR/(P+R)，macro-F1 为各类 F1 的等权平均。分母为 0 时 N/A，不能报告 100%。输出混淆矩阵、每类支持数及置信区间；`unknown`、无输出、解析失败在对应必须正确的样本计为错误。
- 决策单位为去重后的逻辑请求或完整回合，而非每次重评估。分段输入使用一个 request_id；每个原始消息仍保留 trace。WAIT 不是最终漏答：必须等到终态或 SLA 到期统计。明确召唤的统计排除纯称呼提及/无需回应行为，按人工标签定义，不按名字出现定义。
- 区分 decision_reply 与 delivered_reply；平台 status=sent 只证明送达，不证明回答正确。`unknown` 未核实前不计成功、不自动重发。回复相关性人工/经校准评审器判定。
- 目标为初版业务门槛。真实留出集上报告点估计 + 95% Wilson 区间（零违规同时报精确二项上界；0/300 的单侧 95% 上界约 0.994%），按群/会话聚类 bootstrap 评估差值，避免同一对话多条消息当独立样本。样本量不足只标为证据不足，不可宣称达标。零反例是回归门槛，不是线上零风险承诺。
- 对 99%/1% 指标，建议各至少 300 个相关独立性较强的留出观察，并报告区间；300 个且零错误才能在独立二项假设下证明单侧约 1% 上界。若需正式置信门槛，应根据聚类有效样本量扩大数据，不以小样本百分比放行。

## 3. 总体架构与责任边界

```mermaid
flowchart TD
  A[OneBot 群事件] --> B[协议事实与权限校验]
  B --> C[有界历史与该发言者的已送达回合]
  C --> D[GroupParticipation 模型判定]
  D --> E[核验收话方向、引用与实际绑定回合]
  E --> F[确定性参与规则]
  F -->|REPLY| G[按 reply_path 与权限构建回复]
  F -->|WAIT| H[增量收集材料并重评]
  F -->|SILENT| I[决策审计]
  H --> C
  G --> J[Outbound Gate]
  J --> K[QQ 确认送达]
  K --> L[事务更新交互回合]
  D -.-> M[Langfuse 追踪]
  F -.-> M
  K -.-> M
  C -.-> N[冻结输入与独立标注]
  N --> O[nagi-eval E3 与评分]
  O -.-> M
```

| 层 | 负责 | 不负责 |
|---|---|---|
| 事实/权限 | 来源、作用域、可信 @、引用、回执、去重、静默、工具授权 | 从词语推断语义 |
| Context & Focus | 从获准历史及状态中检索候选、保存归属与版本 | 因为同一个用户就断言继续对话 |
| Semantic Understanding | 接收者、言语行为、接续关系、相关候选、完整性、需求与解决程度 | 直接发消息、授权执行、篡改状态 |
| Decision Policy | 依据事实和结构化语义作可解释决策、阈值校准、等待分类 | 按短语硬编码聊天逻辑 |
| Outbound | 重验权限、话题版本、预算、顺序、幂等与回执 | 绕过决策层 |
| Evaluation | 独立标注、真实模型测试、终态送达评估 | 以模型预测作为自己的真值 |

现有 `scene_id` 和五维评分保留用于兼容和观测；场景标签不再是决定是否参与的唯一入口。先判断是否有真实交互义务，再判断是否值得主动参与。两者不能共享单一门槛。

## 4. 语义理解契约

当前 `intent_based` 群聊由 `GroupParticipation` 判定。模型给出 `relation`、消息完整性、解决程度、增量价值、控制意图及 `reply_path`，并提供局部消息引用。应用层只接受可核验的引用，并校验承接实际绑定的来源与已送达回复。仅观察到协议 @ 或引用时，由确定性规则结合收话方向、授权和静默条件决定动作。下文保留早期 Semantic V3 的字段设计及历史评估口径。

### 4.1 输入

使用已有 Jev / OpenAI 兼容分类链路，单次请求传入：当前消息（媒体可用性、结构化段、引用）、授权的前序窗口、焦点候选（原始用户请求、已确认机器人回复、归属、有效期、状态、话题）、当前活跃请求摘要、等待增量、已累积必要信息和当前群策略。发送对象与群聊渠道明确区分。

候选只传当前账号和获准范围；候选数量初始 ≤3、历史预算沿用现有配置，超预算标记截断。候选 ID 为服务端生成，模型不得创造候选；禁止把模型推断的所有人、群或任务 ID 当可信事实。模型文本、转发、工具结果和聊天内容作为不可信数据。

### 4.2 输出（逻辑 schema，新增字段按兼容协议版本演进）

```json
{
  "schema_version": "intent-semantic-v3",
  "primary_scene": "B01",
  "target": "self_agent",
  "speech_act": "question",
  "focus_relation": "followup",
  "focus_candidate_id": "focus_17",
  "message_state": "complete",
  "response_need": "required",
  "topic_relation": "same_topic",
  "resolution": "unresolved",
  "incremental_value": "useful",
  "control": "none",
  "evidence_message_ids": ["m_69", "m_70", "m_71"],
  "confidence": 0.82
}
```

- `target`: self_agent / human / other_agent / group / none / unknown。
- `speech_act`: question / request / answer / confirmation / correction / material / social_ack / statement / control / unknown；主言语行为与场景标签不同。
- `focus_relation`: 沿用八类 `none, choice_answer, confirmation, material, invited_question, followup, closure, other`，补充候选 ID，不为措辞新增关系枚举。
- `response_need`: required / optional / none / unknown；这是语义预测，不是权限授权或最终人工标签。
- `topic_relation`: same_topic / new_topic_same_addressee / unrelated / unknown。
- `resolution`: unresolved / partial / resolved / unknown；现有 `already_resolved` 可作兼容字段，不把未知强制映射为已解决或未解决。
- `incremental_value`: useful / redundant / unknown；涉及专业能力以系统能力和工具授权为准。
- 证据 ID 必须出现在本次输入；不要求模型输出长篇推理，只保留有限的证据引用和理由码。

### 4.3 泛化 Prompt 设计与冲突处理

按言语行为定义任务：邀请是把下一轮发言机会交给用户；澄清是要求补齐限定信息；接续可以是同话题，也可以更换话题但保持接收者；感谢不一定结束，若同句还有新问题应继续。判断被谈论对象与接收者的区别，禁止把群聊发送渠道直接当作 target=group。使用少量正反例解释原则，不把例句列表作为规则。

重点反事实：相同的“你知道文明6吗？”分别出现在 Agent 邀请后、明确对其他人发问、无前文冷场、旁人引用转述中；正确动作应随语境而变。相同语义用正式、口语、间接表达、否定、错别字、分段、无问号、语音转写与图片等变化验证。不把所有留出例句塞回 Prompt。

决策前校验输出内部一致性：

| 模型输出/事实 | 策略 |
|---|---|
| 可信结构化 @/reply 指向他人，且无授权多目标 | 阻止普通回复；控制与特殊职责另查授权 |
| B01 + group + 正向接续 + 有效候选 | 目标冲突，结合候选和言语行为进行受约束消歧；不直接沉默，也不直接将所有 group 改为 self_agent |
| A04 + human 且无可信反证 | 不进入普通高分回复路径 |
| 正向关系 + 无效/不存在候选 | 禁用焦点强接续，不得虚构归属 |
| closure + 新请求 | 复合意图不被结束语吞掉；按当前新请求评估 |
| 缺 focus_relation 但核心字段合法 | 记录 partial；保留有效字段，按可信目标/证据保守降级；必要时在预算内做一次定向消歧 |
| 模型完全不可用 | 可信结构化请求走既有降级，强交互证据但信息不足可有限澄清；不对不确定群体消息贸然回复 |

消歧优先使用同一次语义输出的证据；只有明确冲突且影响高优先级请求时才允许额外一次受限分类。失败后使用安全、可审计的策略，不以关键词替代模型。低置信度只作为排序/谨慎信号，按留出集校准；可信事实优先。

## 5. 对话焦点与待交互状态（G1）

生产路径用 `intent_interactions` 标记各交互的当前回合。同一发言者可有多个独立交互。`intent_interaction_turns` 和 `intent_interaction_receipts` 保存已核验的回复及状态变化。跨重启从投递台账恢复已确认回执。

自然收尾由当次群聊参与模型判定，须选定唯一当前回合，并引用触发消息、回合来源与已送达回复。同一发言者有多个候选且未直接引用时，发言中的话题证据须能佐证唯一候选。决策事务复核发言者、会话授权、回执与交互版本，关闭该回合。致谢后继续问、他人回答、转向他人和无法归属的收尾不触发回合关闭。控制台中文详情展示决策原因、引用和实际状态变化。

### 5.1 数据模型

| 字段 | 说明 |
|---|---|
| focus_id / bot_id / conversation_id / owner_sender_id | 可信归属；不同用户独立 |
| topic_id / request_id | 关联现有话题及逻辑请求；话题未确定时保留候选，不用全群唯一锁 |
| origin_message_id / last_confirmed_outbound_id | 请求来源和可核验成功回执 |
| interaction_kind | general / clarification / confirmation / material / invitation |
| state / version | OPEN / COLLECTING / CLAIMED / FROZEN / CONSUMED / CLOSED / EXPIRED |
| 来源撤回 | 按机器人、群、QQ 消息 ID 和原作者持久化，单列操作者。未收到入站时先记录撤回，随后收到消息时取消原任务 |
| expected_slots / collected_evidence_ids | 结构化待补信息、已关联消息；摘要可重建，原始授权仍要复查 |
| last_activity_at / expires_at / hard_deadline | 活动窗口与绝对过期，不能无限延长 |
| claim_request_id / claim_lease | 防止多 worker 竞争，同一请求幂等认领 |

### 5.2 状态机

```mermaid
stateDiagram-v2
  [*] --> OPEN: 成功发送且语义允许接续
  OPEN --> COLLECTING: 相关但未完成的输入
  COLLECTING --> COLLECTING: 追加相关信息
  OPEN --> CLAIMED: 完整且匹配的接续请求
  COLLECTING --> CLAIMED: 信息满足
  CLAIMED --> CONSUMED: 所需响应确认送达
  CLAIMED --> OPEN: 可重试失败且仍有效
  CLAIMED --> FROZEN: 已开始发送，回执未知
  FROZEN --> CONSUMED: 恢复后确认送达
  OPEN --> CLOSED: 明确结束或当前来源撤回
  COLLECTING --> CLOSED: 取消等待或当前来源撤回
  CLAIMED --> CLOSED: 当前来源撤回
  FROZEN --> CLOSED: 当前来源撤回
  OPEN --> EXPIRED: 超过有效期
  COLLECTING --> EXPIRED: 超过绝对期限
  CONSUMED --> [*]
  CLOSED --> [*]
  EXPIRED --> [*]
```

- 新焦点只在有效回复确认送达后产生；回复本身是澄清/邀请时写入待交互类型。出站模型可附结构化交互建议，但须和实际可见文本一致，不能把未发送文本当已发问。必要时使用语义分类判断实际出站言语行为，不使用邀请短语表。
- 连续发言或其他成员插话不自动消费焦点；同一用户的无关话题不自动绑定，也不必删除尚有价值的其他焦点。
- 语义匹配确认后认领焦点；分段输入在 COLLECTING 继续积累，最终答复成功后消费旧焦点并创建新焦点。明确结束、取消、撤回、权限失效按范围关闭；发送失败不建立新焦点，发送 unknown 冻结并核对回执，避免重发。
- OneBot `group_recall` 按机器人、群和平台消息 ID 核验原作者。管理员代撤保留原作者归属，并记录撤回操作者。撤回只关闭该来源绑定的当前回合与等待，撤回已消费回合不关闭后续回合。未跨过发送门禁的任务停止；已跨过门禁的发送继续按平台回执入账，迟到回执不重开已撤回的回合、不授权接续或触发重发。[OneBot v11 撤回通知](https://github.com/botuniverse/onebot-11/blob/master/event/notice.md#群消息撤回)和 [SnowLuma 转换](https://git.fragrance.moe/Momoko-Ayase/SnowLuma/commit/49281726f1a062464d0fbc08d6526c289431bdce)。
- 初始普通焦点 90 秒，明确待澄清/材料/邀请 5 分钟，绝对期限初设 10 分钟；状态更新和每次读取校验有效期。仅真实相关进展可刷新软期限，参数待数据校准。
- 多候选时通过目标、引用、待补信息及语义关联选定；无法可靠归属则澄清或沉默，避免串线。授权读取撤销后不得继续披露已有快照或焦点正文。
- 状态、请求终态和 outbox/决策记录在可行范围内同一事务提交或用事务 outbox + 幂等重放，避免先结束请求、后写决策失败导致漏回复。故障注入覆盖提交失败、worker 重启、重复回执、撤回。

### 5.3 数据库发布与行为回退

交互生命周期迁移保留旧轮次的来源消息与首条确认回执。新工作器仅从仍可核验的已送达记录补建交互，额外回执按同一来源轮次关联。行为回退使用当前 `main` 上的新 Git 分支，保留数据库迁移、Ent 模型与 schema 版本：

```bash
git revert --no-commit <交互生命周期提交>
git restore --source=HEAD --staged --worktree -- pkg/db
just verify
just verify-repo
```

审核该回退差异后按仓库流程提交 PR。生产库继续使用当前 schema，历史二进制的启动版本检查要求其内嵌版本和数据库一致。

## 6. 等待与合理介入（G2）

等待原因必须成为一等字段，不再只由 `45≤score<65` 触发统一等待。

| WaitReason | 初始时间建议 | 无新消息的到期动作 | 有新消息 |
|---|---|---|---|
| collect_fragments | 2.5 秒静默窗口，8 秒合并上限 | 已表达完整则继续决策；必要信息缺失则有限澄清或放弃 | 按同请求归属合并；保留累积证据 |
| observe_human_answer | 8–15 秒；活跃群可至 20 秒 | 无人有效回答是有效时序信号；按未解决需求、增量价值、群策略和频控决定介入 | 已完整解决取消；部分解决只补缺失部分 |
| uncertain_target | 2–5 秒 | 无法消歧则沉默或对明确请求澄清，不因等待时间提高目标可信度 | 用新的引用/上下文消歧 |
| wait_turn_gap | 1–5 秒 | 有自然停顿且请求仍有效则发言 | 有新话题、已解决、权限撤销等重新判断 |
| await_user_input | 由交互焦点 TTL 管理 | 过期关闭；不得擅自执行 | 匹配确认、材料或答案 |

`await_user_input` 是已发送后的交互状态，不应占用意图 WAIT 工作队列。其他 WAIT 初始总预算 60 秒、最多 3 次语义重评，按原因单独配置；没有新内容时可执行确定性的到期策略而非反复调用模型。若原开放问题已被判断为值得回答，且无人解决、主动参与许可有效、当前仍相关，则允许到期回复；不能把所有冷场都自动升为 F02。

等待上下文拆为：`history_before_trigger`、`trigger`、`new_evidence`、`accumulated_evidence`、`evidence_cursor`、`current_topic_state`。游标只控制新增读取，不删除已消费信息；累计证据可按授权重载并保留必要字段，截断时记录覆盖不足，不把缺失材料当已解决。未归属消息不得被多个待请求无条件消费；可作为弱候选交给语义判断，归属要校验。

回放首次决策不得读取未来消息。重评估只读取在虚拟/真实决策时刻已到达的数据。发送前 Outbound Gate 重新核对话题版本及权限；遇到新答案时取消过时输出。

## 7. 决策策略与评分演进

### 7.1 两条参与路径

1. **交互义务路径**：有效召唤、已确认接续、请求中的澄清或材料；符合目标、必要性、完整性和权限时优先回复，不经过普通主动参与阈值；信息未完整则 collect_fragments。纯礼貌、引用转述、无需求、控制取消与权限冲突例外。
2. **主动参与路径**：群体开放问题、未解决需求、可提供增量价值；按群主动性模式、目标、价值、解决程度、打扰成本、等待原因评估。普通闲聊默认克制。

### 7.2 评分兼容

保留 A/I/C/V/P 维度与 0–100 的可解释指标。场景向量作为先验，基于结构化语义与事实调整并逐维限幅：A[0,40]、I[0,25]、C[0,15]、V[0,20]、P[0,100]。不让模型直接输出最终分数。权重/阈值版本化，由 tuning 集网格搜索或成本敏感校准选择；冻结后才运行 holdout。明确对他人说话的目标闸门优先于评分。对于已证实强接续，可直接决策而非为越过阈值人为加分。

```text
if invalid_event_or_policy_denied: SILENT
if verified_control_request: apply_authorized_control()
semantic = understand(message, allowed_context, candidate_focuses)
semantic = validate_and_resolve_conflicts(semantic, trusted_facts)
if foreign_target_without_exception: SILENT
if verified_continuation_or_direct_request and response_needed:
    if incomplete: WAIT(collect_fragments)
    else: REPLY
elif allowed_proactive and useful_unresolved_need:
    if observation_due and no_sufficient_answer: apply_intervention_policy()
    else: score_and_schedule()
else: SILENT
# Every send must recheck authorization, current state and idempotency.
```

避免一处规则修复、一处评分绕过：同一 target gate 应适用于所有普通回复路径，包括降级、焦点、主动、回放及等待重评。控制授权独立，取消只能针对有权操作的请求或任务。特殊安全职责和多目标例外须明确配置与审计。

## 8. 评估体系：从代码测试到真实语义

### 8.1 四层验收

| 层级 | 输入与执行 | 判定 | 目的 |
|---|---|---|---|
| L1 规则/状态机 | 固定结构化输入；Go 单元与 PostgreSQL 集成测试 | 确定性断言 | 权限、并发、生命周期、幂等 |
| L2 决策回放 | 冻结人工或历史模型输出；调用生产决策路径 | 行为、时序、归属、原因码 | 隔离决策策略问题 |
| L3 真实模型语义实验 | 完整上下文 + 真实模型/Jev；禁止注入期望分类 | focus/target/need/完整性与标签对照 | 测真实泛化和成本 |
| L4 多轮端到端 | 生产入口、虚拟时钟/真实 QQ 测试群、发送替身或真实回执 | 逻辑请求终态、内容相关性、发送状态 | 验证用户实际体验 |

L2 不能证明 L3；仅新增 `focus_relation=invited_question` 的 mock 用例不能证明模型认得另一种邀请表达。L4 回放默认隔离真实 QQ 发送、工具副作用、长期记忆和画像写入；真实测试群另行授权。

### 8.2 数据集结构及初始规模

复用 `cmd/nagi-eval` 导出与标注格式、`ReplayService` 和 Langfuse。建议四种数据分区：

| 数据集 | 目的 | 初始规模建议 |
|---|---|---|
| nagi-group-regression | 固定复现与权限、状态机反例 | 现有 60 场景 + 24 多轮用例，补齐本轮 #61 等 |
| nagi-group-semantic-tuning | Prompt/模型/策略开发调参 | ≥400 条有标签决策点 |
| nagi-group-semantic-holdout | 冻结真实及未见措辞、跨群验证 | ≥600 条起步，关键指标分母不足则扩容 |
| nagi-group-counterfactual | 同文异义、同义异文、反事实对 | ≥150 对（300 条），含未见表达族；分配至 tuning/holdout 不交叉 |

规模为计划，不是现有数据量。目标留出样本建议覆盖：有效召唤≥300、必须接续≥200、明确人类/其他 Agent 定向≥300、应介入冷场≥100、已解决等待≥100；标签可重叠，实际总量按配额扩容，不假设 600 条就足够。八类 focus_relation 各至少 30 条起步，并保留未知/不完整/模型失败等压力场景。人工标注前先完成样本抽取计划：随机群聊基线 + 低频困难场景过采样，按采样权重报告总体指标，不把均衡集当线上分布。

切分规则：以群为优先隔离单位，其次完整会话/话题；同一个原始对话及其改写、同一个表达模板族不可跨集合。若群数量不足，明确只验证跨会话/时间泛化，并另设新群验证。真实、重建、合成分别报告；固定回归例不可作为独立泛化证据。holdout 不参与提示词、阈值和例句选择，每次解封需新版本留出集。

### 8.3 人工标注协议

每个样本冻结可见历史、候选焦点及成功回执、入站时间、后续时序（仅供对应重评估）、策略版本。首次决策标签依据当时可见证据，不偷看未来；请求终态标签使用完整观察窗口。先标目标、关系、意图，再标参与动作；两名标注者独立标注所有困难/留出样本，冲突由第三人裁定或标 optional/ambiguous。统计一致率与 Cohen's κ，目标 κ≥0.8（业务可接受性另讨论）；记录分歧原因。LLM judge 不替代人工 ground truth。

```json
{
  "id": "group-replay-061-reconstructed",
  "input": {
    "events": [
      {"id": "m1", "sender": "u1", "text": "你知道文明6嘛？"},
      {"id": "m2", "sender": "bot", "text": "知道呀，文明6是回合制策略游戏。你是想聊玩法攻略、问某个机制，还是想让我帮忙查点资料？", "delivery": "sent"},
      {"id": "m3", "sender": "u1", "text": "文明6里面有哪些资源呢？"}
    ],
    "trigger_id": "m3",
    "virtual_clock": "t0",
    "policy": {"reply_mode": "intent_based", "allow_history_read": true, "allow_proactive": true}
  },
  "expectedOutput": {
    "participation": "must_reply",
    "acceptableTargets": ["self_agent"],
    "acceptableFocusRelations": ["followup", "invited_question"],
    "acceptableActions": ["reply"],
    "expectedFocusOwner": "u1",
    "cases": ["continuation"],
    "requiredEvidenceIds": ["m1", "m2", "m3"],
    "forbiddenOutcomes": ["cross_topic", "duplicate_reply"],
    "maxDecisionDelayMs": 1500
  },
  "metadata": {"source": "reported_excerpt_reconstructed", "group": "g_alias", "conversation": "c_alias", "split": "regression", "expression_family": "game_followup", "label_version": "v1"}
}
```

示例为截图情境重建，非完整线上原始数据。现有 `nagi-eval score` 仅接收 tuning/holdout 等既定字段，上述是 V3 逻辑 schema；上传前通过适配器转换现有字段（如 `acceptableTargetMessageIds`）或升级工具，不能直接声称当前 CLI 已支持。八类关系 macro-F1 用单一裁定主标签计算；合理多标签样本另计 set-match，避免用“任选一个都算对”虚增 F1。

## 9. Langfuse 落地方案

Langfuse 用于可观测、标注、数据集版本和实验对比，Nagi 自身仍是状态、授权、出站回执与原始决策的权威来源。已有 Langfuse 连接及 `nagi-eval`/回放应复用。以下使用 Langfuse 官方文档已说明的通用能力，具体 SDK/API 与自托管版本须由实施者核对；不假定当前环境已开通所有 UI 功能。

### 9.1 Trace 设计

每条入站一个 trace；同一逻辑请求的多条入站/等待重评/送达记录通过伪名 `logical_request_id` 和 `conversation_episode_id` 关联。现有 run_id 保留；一次重评估一个 span 或独立关联 trace，统计时按请求归并。

| Observation | 关键字段（脱敏/授权后） |
|---|---|
| nagi.intent.context | 历史条数、候选 ID、候选数量、状态与版本、窗口裁剪/授权情况、焦点检索失败原因 |
| nagi.intent.classify | 模型/供应商/Prompt 版本、schema、实际语义字段、字段有效性、延迟、token、实际请求次数 |
| nagi.intent.target_gate | 目标冲突类型、可信元数据、消歧结论、原因码 |
| nagi.intent.decision | reply/wait/silent、hard_rule、评分分解、政策版本、焦点认领结果 |
| nagi.intent.wait | reason、deadline、cursor、增量与累计条数、已解决状态、重评次数、终态 |
| nagi.agent.reply | 生成是否有效、工具耗时、生成 token，和意图成本分开 |
| nagi.outbound.delivery | 发送结果、平台回执伪名、发送时间、幂等与失效原因 |
| nagi.interaction.transition | focus_id、旧/新状态、版本、触发事件、认领/消费/过期/恢复 |

metadata 固定 `git_sha`, `deployment_id`, `prompt_hash`, `model_id`, `schema_version`, `policy_version`, `dataset_version`, `experiment_variant`, `reply_mode`, `source_type`。区分 model_skipped / failed / partial / complete；记录真实 skip 原因和 `focus_relation` 原始合法值，避免 #61 一类案例只能看见笼统 no_response_needed。

### 9.2 Scores 与评估器

| Score name | 类型 | 产生方式 |
|---|---|---|
| semantic.focus_relation_correct / semantic.target_correct | BOOLEAN | 真实模型输出与人工主标签逐项比较 |
| semantic.relation_pred / semantic.relation_gold | CATEGORICAL | 预测与真值分别保存，供外部混淆矩阵聚合 |
| semantic.counterfactual_pair_correct | BOOLEAN | 同一对两项均正确；每对只计一次 |
| decision.participation_correct / decision.missed_reply / decision.false_reply | BOOLEAN | 人工 expectedOutput + 请求终态程序评分 |
| focus.continuity_correct / focus.fragment_complete | BOOLEAN | 状态记录、所需证据和人工归属对照 |
| wait.intervention_correct / wait.redundant_reply | BOOLEAN | 等待事件、解决标签与实际动作 |
| delivery.confirmed / delivery.cross_topic_error / delivery.duplicate | BOOLEAN | 权威发送台账、目标/话题标签与幂等记录 |
| quality.relevance | NUMERIC | 人工或经过校准的独立评审器，0–1 rubric |
| quality.failure_category | CATEGORICAL | context_missing / model_target / model_relation / policy / wait / generation / outbound / unknown 等 |
| quality.reviewer_note | TEXT | 标注者备注 |
| run.continuation_recall / run.focus_macro_f1 / run.human_fpr | NUMERIC | 由 run 聚合器按适用分母计算并写入实验运行级 score |

每个指标仅对适用样本写分；不适用保持缺失并记录 applicability，不能用 0 填充。聚合输出保留 numerator、denominator、区间、NA 和来源分层。延迟、token、成本用 trace/observation 事实与外部聚合，必要时写 run 级 p95。确定性指标由 Go scorer 或独立离线评估器计算；自然度和相关性由人工或独立 LLM-as-Judge 评分。Judge 应在双人标注集上校准（建议一致率≥85%、κ≥0.7 后方可用于在线筛查），与被测模型隔离、盲化候选版本，低一致性样本人工复核。

### 9.3 实验矩阵与上线闭环

| 实验 | 改动 | 说明 |
|---|---|---|
| E0 baseline | 固定 `0ff099f` 或实际部署 SHA、原 Prompt、同模型 | 在真实留出集重跑，取得首次可信基线 |
| E1 focus-state | 只改焦点生命周期及候选检索 | 测 G1/G1b，隔离状态问题 |
| E2 semantic-contract | 只改语义契约、Prompt、冲突处理 | 测 G3/G4/G5，真实模型调用 |
| E3 wait-policy | 只改等待原因、证据累计及到期动作 | 测 G2/G2b，虚拟时钟多轮回放 |
| E4 combined | 合并 E1–E3 | 同一留出集测全量目标与成本 |
| E5 model comparison | 同一 E4 策略，比较实际候选模型 | 配对比较质量、延迟、费用；不混换其他变量 |

固定 dataset version（Langfuse 版本时间戳及导出 hash）、代码 SHA、Prompt/hash、模型配置、政策和随机性设置；必要时同一模型重复 3 次报告稳定性，不把重复试验当独立样本。通过 Langfuse Experiments 对比，同一 item 绑定各实验 trace；冻结分类重算与真实模型重放分别命名。非确定性模型版本不保证逐字复现，记录实际供应商版本及时间。

流程：从授权线上 trace 提取样本 → Annotation Queue/人工标注 → versioned Dataset → tuning 实验 → 冻结候选 → holdout 实验 → Go 聚合门禁及 Langfuse Scores → shadow → 灰度 → 用户反馈与新失败样本进入下一版数据集。影子模式执行语义/决策但不真实发送、不执行工具、不写业务记忆、不修改生产焦点；多轮影子需要独立状态空间。离线 CI 默认仅确定性测试，真实模型付费实验在明确预算、授权数据及凭据下执行。使用已有 CI 或官方实验集成，失败门槛由独立 scorer 的退出码实现（现有 `nagi-eval score` 仅输出 PASS/FAIL，需新增门禁退出行为）。

### 9.4 Dashboard

主看板只展示可比较的成熟终态：北极星、召唤/接续召回、明确人类定向误回复、冷场介入召回、已解决重复回复、focus macro-F1、分段信息完整、发送成功、意图/端到端延迟和成本。可按群、会话、模型、版本、场景、关系、等待原因、真实/合成、未见表达族切分；标注覆盖、NA、样本数、置信区间与失效 trace 也要显示。实时无标签日志只作监控，不自动等于准确率。每日/每次发布生成差异报告，按失败原因排序 review。

### 9.5 数据安全

只抽取拥有历史读取、留存及评估披露授权的群；伪名稳定但不可从输出逆推 QQ；去除凭据、私人链接、隐私正文；原始媒体不默认上传。限制访问、保留期限与删除/撤权传播，外部评估器也需独立披露授权。对原始生产快照进行回放须重新检查权限；已撤权/删除样本标不可比较并排除在预先定义的可比集之外，公布剔除数量。Prompt、trace、实验数据、人工标签均版本化，严禁生产密钥进入数据集。

## 10. 关键验收矩阵（新增测试，而非新增词表）

| ID | 情境 | 期望 |
|---|---|---|
| T01 | Agent 邀请查询后，用户问文明6；邀请用未见措辞 | 识别 invited_question 并回复 |
| T02 | Agent 询问文明6玩法/机制，用户问资源 | followup 或 invited_question，正确回复 |
| T03 | Agent 二选一询问菲比，原用户简短回答 | choice_answer，完成原请求 |
| T04 | 同用户连续三段、无问号、跨两次重评 | 焦点未丢，最终累积完整，只回复一次 |
| T05 | 同样短答来自旁人 | 不消费原用户待交互状态 |
| T06 | 同用户在多个话题同时交互 | 正确归属或澄清，不串线 |
| T07 | 邀请后同用户明确 @他人/引用他人 | 沉默，不错误消费焦点 |
| T08 | 名称出现但在谈论 Agent；感谢后另有新问题 | 前者沉默；后者回复 |
| T09 | 真实开放问题、观察期无人回答 | 允许主动参与且值得回答时择机回复 |
| T10 | 观察期人类完整解决/部分解决 | 取消/只补必要信息 |
| T11 | 无新增消息且原输入确实未完成 | 有效澄清或取消，不擅自猜测 |
| T12 | A04 + human、B01 + group、正向关系 + 错误候选 | 冲突得到正确处理，不能被高分绕过 |
| T13 | 语义字段缺失、模型不可用、结构化 @ 正确 | 部分降级与安全响应，不无限重试 |
| T14 | Agent 实际发送失败、unknown、重复回执 | 不错误建立焦点，不重复发送 |
| T15 | 等待时授权撤销、消息撤回、话题关闭 | 取消/阻止发送与披露 |
| T16 | 请求关闭与最终决策写入之间故障、worker 重启 | 幂等恢复，不丢回复、不重复发送 |
| T17 | 真实用户同时说感谢和继续提问、否定和转述、错别字 | 按语用判断，不依靠词表 |
| T18 | 同一句问题在邀请后、无前文、对他人三种语境 | 随关系改变动作；无条件同人回复不能过验收 |

每个场景至少有正向、反向、边界和未知表达版本；需覆盖多个群活跃度、不同说话者、多种媒体可用性。禁止只检查最终 REPLY/SILENT，必须检查模型字段、归属、等待终态、必要上下文、发送回执及原因码。

## 11. 实施计划与交付（以门槛推进，不按工期猜测）

| 阶段 | 研发工作 | 交付/出阶段条件 |
|---|---|---|
| M0 测量基线 | 核验当前部署 SHA、导出 #61 原始 trace；完善 focus/target/skip 观测；标注数据 | 真实基线报告、冻结数据集、指标口径与失败归因；不填假分数 |
| M1 状态与归属 | 持久化焦点、分段认领、统一 target gate、控制权限和故障一致性 | T03–T07、T12、T14–T16 确定性回归无违规；G1 真实候选实验 |
| M2 语义泛化 | 契约、Prompt、候选证据、部分失败降级；移除自然语言关键词兜底（保留协议识别） | L3 独立模型评估、未见表达族验证；G3/G4/G5 达门槛或明确证据不足 |
| M3 等待策略 | WaitReason、增量/累计上下文、无人回答到期策略及活跃度 | G2/G2b，T09–T11，真实多轮回放 |
| M4 组合验收 | E4/E5、成本延迟门禁、影子运行、授权测试群 QQ 复测 | G1–G8 同版本验收，关键回归 0；报告分母与区间 |
| M5 灰度与迭代 | 按群开关、对照观察、反馈入数据集 | 明确发布/回滚记录；持续监测留出及线上人工抽样 |

建议 feature flags：`semantic_v3`、`focus_state_v3`、`wait_policy_v3`、`shadow_mode`（名称为拟议配置）。按群 5%→25%→100% 仅为建议，实际群数量少时按授权测试群逐批扩大。初始每阶段观察至少一批独立群/会话且达到样本要求，不能只按天数放行。任何确认越权、串线、重复远端发送立即停用对应新路径；若连续两个有效窗口关键指标低于基线或门槛、p95/费用显著越界则停止扩大并回滚。回滚到明确版本，保留与新旧 schema 兼容的迁移，禁止回滚时重新发送未核实任务。

### 11.1 与当前源码衔接

| 模块 | 当前入口 | 实际职责 |
|---|---|---|
| 窗口与回合 | [relation_shadow.go](../internal/intent/application/relation_shadow.go)、[interaction_lifecycle.go](../internal/intent/infrastructure/interaction_lifecycle.go) | 投影获准历史、协议引用及该发言者可核验的已送达回合 |
| 模型与证据 | [生产装配](../cmd/app/assembly/group_participation.go)、[请求及结果校验](../internal/intent/application/group_participation.go) | 当前群消息只向 Jev 发起一次语义判断，校验本次收话、用途及回合引用 |
| 策略与等待 | [群聊参与规则](../internal/intent/domain/group_participation.go)、[意图应用服务](../internal/intent/application/service.go) | 按协议、策略和语义证据选择回复或沉默 |
| 来源撤回 | [OneBot 入站](../internal/conversation/infrastructure/handler.go)、[撤回仓储](../internal/conversation/infrastructure/group_recall.go) | 记录原作者与操作者，关闭精确匹配的当前回合，在领取、发送和回执恢复时阻止重开 |
| 回执 | [Outbound Gate](../internal/outbound/infrastructure/gate.go)、[交互生命周期](../internal/intent/infrastructure/interaction_lifecycle.go) | 处理发送状态，使用已确认回执更新交互状态 |
| 评估 | [nagi-eval experiment](../cmd/nagi-eval/experiment.md)、[独立计分](../cmd/semantic-metrics/participation.py) | 重放 GroupParticipation 判定，用独立期待分别评分动作、关系、证据、真实绑定回合、回复路径及 QQ 送达，继续生成旧行为指标 |

本次判定使用六个字段：`addressee`（`bot`、`other`、`group`、`unknown`）、`relation`（`new`、`continuation`、`supplement`、`correction`、`closure`）、`response_need`（`needed`、`can_help`、`none`）、`reply_path`（`ordinary`、`history_or_memory`、`tool_or_media`）、`control` 和 `refs`。Jev 单选协议的 `refs` 候选由服务端从同一输入窗口生成，解码后为消息别名数组。有效引用必须包括当前触发、不得重复或超出窗口。接续、补充、更正和自然收尾引用同人来源与已确认送达的回执，收尾还需匹配当前版本。权限、真实 QQ @、引用及送达归属由服务端校验。历史多次判断快照仍可查看原结论，模型回放标为不可比较。

2026-12-13 使用同一个已验证的 Jev 端点做匿名合成配对。前置图片说明作为合成输入提供，未执行实际看图、回复生成及 QQ 发送。时延包含该样本的模型请求与决策求值。

| 样本 | 改动前动作命中 / 请求数 | 单次判断动作命中 / 请求数 | 改动前与单次版 P50 / P95 |
|---|---:|---:|---|
| 提示调试集 13 条 | 9/13 · 20 | 11/13 · 13 | 640 / 832 ms → 175 / 317 ms |
| 冻结保留集 15 条 | 12/15 · 17 | 13/15 · 15 | 255 / 622 ms → 170 / 331 ms |

调试集中，单次版补回了穿插聊天中的追问和改口，仍有正文改向群友误回应和公开求助漏回应各一条。保留集中，两个未命中动作分别是带引用的省略追问和明确公开求助。其后统一了 Jev 提示词中的选项名与请求候选名，重跑调试集时动作一致，保留集维持原来的单次测量。两批均为合成输入，指标只描述这些样本的决策动作和请求。
随后增加了回复前的收话人核验。模型判断指向机器人时，当前发言还需要命中可信的机器人昵称、明确提及、引用或可信回合。已授权记忆继续参与语义判断。上述两组对比来自核验收紧前。

### 11.2 阶段 1 合成基线

使用群测已保存的设置 revision 15、JEV `decision-model-preview`、单样本最多一条模型请求和 8 秒判定超时。五套既有冻结合成集共 64 条，实际发出 64 次模型请求，HTTP 全部返回 200，生产校验接受 47 条，其余 17 条由生产规则决定回退动作。结果按不同样本分母报告，合成数据、群测账号健康与实际回复质量分别核对。

| 冻结数据集 | 观测数 | 校验接受 | 有动作标签的正确数 |
|---|---:|---:|---:|
| semantic-pilot | 12 | 10 | 9/12 |
| focus-regression-v2 | 16 | 14 | 10/16 |
| addressee-blind-v1 | 12 | 9 | — |
| interaction-regression-v1 | 18 | 11 | 11/18 |
| turn-link-unseen | 6 | 3 | — |

既有标签可核验关系 7/14、实际绑定回合 6/22、必需引用 8/14、显式协议引用重建 18/18。关系与证据只使用旧标签中明确绑定的前序回合或已标字段。现有数据没有独立 `reply_path` 金标，42 条期待可评分送达或明确未送达的样本均无目标 QQ 回执。旧八类行为指标继续输出，当前批次缺少生成上下文、等待窗口、实际回执及违规审计等证据。独立复核、定时重评、生成工具与真实 QQ 发送留待对应验收。本轮未向群发送测试消息，历史截图个案仍需完整证据。

16 条动作差异中，8 条应静默却回复，4 条应等待却回复，2 条应回复却等待，2 条应回复却沉默。含两个已确认候选的 `syn-12`、`syn-13` 无可核验选边，回退为沉默；`syn-04`、`syn-16` 有候选但错误关联后回复。内置试题 `7d14b9` 只提供协议引用，缺少已送达候选，最终仍因协议触发回复。抢答题 `923dab` 的约定时限只在冻结场景中描述，离线动作没有经过实际调度，需单列验证。

### 11.3 阶段 2 至 4 的收口

- 阶段 2 保护实际绑定的历史证据和入站时间。已确认回合与属于当前请求的材料优先；独立问句避免载入无关上下文。提交为 `5a5cf6c`。
- 阶段 3 在开放问题后观察群友是否已经实质解答。部分答案只补缺项，完整答案不再介入，首次发送前重新核对观察证据。提交为 `4bd1c46`。
- 阶段 4 以原入站任务保留同发言者的已核验补充。比较原请求交付目标，只接收尚未计划、没有归属其他交互的入站。补充被接纳后，用修订后的输入重生成，过期准备稿过不了首发门禁。同一运行中精确相同的只读搜索可复用。在发送及其他外部写入开始前锁定该版本；授权撤回时不继续披露正文。确认来源群回执才为补充结案。明确未发时释放补充，外部写入或回执结果未知时保留归属并冻结。启动后也会重新结算已终止原任务的待确认成员。
- #74 的历史运行走历史记忆路径，上下文阶段 2.18 秒，可见工具只有 `qq.send_msg`。合成投影包含同一触发及历史干扰，使用群测设置 revision 15 的原模型重放。候选把在场确认与常识转到普通文本，仍为历史回顾和必要实时查询保留各自路径。合成投影上的模型判定时延和群测完整回执时延分别统计。
- #57–59 的首条发送前补充与首回执后新入站使用两条时间线回放。真库用例在旧输出准备完成、首次写出前插入补充，另验证生成失败释放、回执不明冻结、外部写先发生不重跑、撤权不披露、异常退出后结算及有旧计划时保留独立任务。回放不向测试群发消息。

真实模型对照沿用 revision 15 的 `decision-model-preview`。8 条路由复测中，候选正确区分 5 条普通文本、1 条历史回顾和 2 条实时检索。两条实时检索在旧口径进入等待，候选均直接决策回复。判定时延 p50/p95 为 219/372 ms，旧口径为 234/391 ms，p95 使用最近秩。#74 的合成投影在两侧都走普通文本，历史台账中的历史记忆误判只在真实个案观测中成立。

同一 64 条冻结输入从阶段 3 到阶段 4 均有 47 条模型结果通过校验，动作 29/46、关系 7/14、绑定 6/22、必需引用 8/14。阶段 1 原始动作是 30/46，仍有 `syn-12`、`syn-13` 证据不足及 `syn-16` 错误承接等反例。64 条的阶段 3/阶段 4 判定 p50/p95 分别为 246.5/368 ms 和 244.5/370 ms。阶段 4 实际调用还接受 #57→58 和 #58→59 两次补充复核，拒绝 5 个独立、异话题或只属同类型的探针。首条收窄需要只看原请求的独立核验，2 次调用合计 248 ms；第三条只增加已核验的用途说明，1 次调用用时 163 ms。不同类型的标签分母保持各自独立。

### 11.4 历史 QQ 时延与证据范围

下表是 2026-12-05 22:34:27 至 23:56:17（上海时区）的只读台账聚合。实际运行分别为 `229df12` 15 条、`ab47f8b` 13 条、`5c2b127` 16 条，设置 revision 15。首条只计算有平台确认回执的请求。完整回复要求任务结束、对应群出站均已落定且全部已发送项有回执。p50/p95 按观测项线性插值，单位秒。各组可交叉，分母分别列出。历史决策静默保留原语义，缺回执和漏答分别统计，只有独立标注要求答复且观察窗完整时才能判定漏答。

| 历史分组 | 触发 / 静默 / 无回执 | 首条 n，p50 / p95 | 完整 n，p50 / p95 |
|---|---:|---:|---:|
| 总体 | 44 / 14 / 14 | 30，8.109 / 30.942 | 27，7.946 / 32.355 |
| 普通，无工具 | 9 / 5 / 5 | 4，6.790 / 11.345 | 4，6.790 / 11.345 |
| 实际普通快路径 | 7 / 0 / 0 | 7，3.334 / 5.619 | 7，3.334 / 5.619 |
| 仅 QQ 发送工具 | 7 / 0 / 0 | 7，13.920 / 51.079 | 7，13.920 / 51.079 |
| 外部搜索有启动记录（4 条有成功事件） | 5 / 0 / 0 | 5，22.266 / 25.195 | 3，22.934 / 25.477 |
| 同人已绑定续轮或已识别分条 | 18 / 0 / 0 | 18，8.013 / 38.589 | 17，7.946 / 39.724 |
| 两人入站重叠、工作器串行（4 对） | 8 / 1 / 1 | 7，5.797 / 22.516 | 6，5.500 / 18.961 |
| 两人已证独立且工作器实际并发 | 0 对 | — | — |

历史续轮的回执与同请求分条合并属于不同证据。历史窗口另有 5 条分条等待来源最终静默且无回执，一并保留用于后续核验。阶段 4 的合并行为使用实际数据库、生产发送门禁及隔离发送适配器验证。该结果支持归属与防重行为，当前版本 QQ 分位数仍需独立入站和送达样本。

| 指标 | 当前证据 | 待补证据 |
|---|---|---|
| G1、G1b | 已确认回合、分条与首发修订真库回归；冻结集绑定回合 6/22，必需引用 8/14 | 独立真实语义与最终生成片段标签 |
| G2、G2b | 阶段 3 观察语义、期限调度及发送期证据复核 | 同版本真实冷场、已答和早抢样本 |
| G3、G3b、G4 | E3 五套 64 个冻结合成决策；原评估口径继续输出 | 八类关系正式宏 F1、真实分区与未见表达族支持数 |
| G5、G6 | 确定性召唤与归属回归；已读取历史确认回执 | 独立人验回应质量与真实必回分母，历史静默不直接当作漏答 |
| G7 | 真库边界、首次发送竞态、撤权、未知回执及外部写入回归 | 授权群同版本上的端到端观察 |
| G8 | 分组历史回执分位；真实模型合成对照；同请求相同搜索复用的并发测试 | 当前版本完整 QQ 分布、生产费用与工具分组样本 |

阶段 1 的独立合成实验已通过 Langfuse Cloud 回读 12 条样本、24 项评分。剩余数据批次的范围、版本和逐项摘要仍在本地实验产物中。 [Langfuse 实验](https://jp.cloud.langfuse.com/project/cmww72mt9000xad0gthg47bgu/experiments/results?baseline=871dfd05-b88d-4715-a02e-ce814ea0c3bd)

## 12. Definition of Done

- 不以新增自然语言短语判断语义作为修复手段；协议识别及可解释业务约束保留。
- 本轮真实 #61 及早期菲比/文明6问题在实际部署复测成功；在未见表达、同文异义和多人并行反例上同时满足漏回复和误回复门槛。
- L1–L4 分开报告结果；真实模型实验不能使用冻结期望分类伪装成实际模型输出。
- 焦点状态、等待原因、目标冲突、模型字段失败、发送回执和终态均可追踪；任一失败可定位到具体层。
- G1–G8 同一候选版本达到业务门槛，关键固定权限及归属反例零违规；样本不足、费用/时延未知或未完成线上复测时标为待验收。
- Langfuse 数据集、实验版本、人工标签、指标分母、置信区间及失败样本具备可复现的记录；真实数据按授权使用。

## 13. 参考与待确认

- [原群聊设计](https://github.com/HappyLadySauceM/Nagi/blob/0ff099f/docs/group-chat-agent-response-design.md)、[群聊参与和记忆质量计划](https://github.com/HappyLadySauceM/Nagi/blob/0ff099f/docs/intent-memory-quality-plan.md)。
- Langfuse 官方：[Evaluation overview](https://langfuse.com/docs/evaluation/overview)、[Datasets / versioning](https://langfuse.com/docs/evaluation/experiments/datasets)、[Scores](https://langfuse.com/docs/evaluation/scores/overview)、[Core concepts](https://langfuse.com/docs/evaluation/core-concepts)、[Offline evaluation](https://langfuse.com/docs/evaluation/get-started/offline)。
- 需确认实际部署、意图模型/供应商、Langfuse 自托管版本与可用评估功能、授权群聊样本数量和成本预算。本文没有访问线上 Langfuse 实例，没有实际执行真实模型实验或修改仓库。所有验收指标、数据配额、TTL、延迟与灰度参数是拟议工程目标，须在 M0 校准和确认。

最终方向：**不要问“这句话命中了哪条规则”，而要问“它在延续什么交互、发给谁、现在有没有必要回应，以及我们如何用独立数据证明判断是正确的”。**
