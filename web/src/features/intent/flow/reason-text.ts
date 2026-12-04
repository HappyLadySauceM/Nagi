export const REPLY_MODE_TEXT: Record<string, { label: string; hint: string }> = {
  mention_only: { label: '仅响应 @ 与引用', hint: '只有被 @ 或引用时才参与对话。' },
  intent_based: { label: '由意图判定是否插话', hint: '没有被点名时，由语义判定决定要不要插话。' },
  always_reply: { label: '每条消息都回复', hint: '对每条收到的消息都生成回复。' },
  observe_only: { label: '只记录不回复', hint: '只留下消息记录，不主动发言。' },
}

export const SCOPE_KIND_TEXT: Record<string, string> = {
  group: '群聊',
  private: '私聊',
}

export const SCORE_TEXT: Record<string, string> = {
  directed_to_bot: '是否在跟机器人说话',
  continues_bot_thread: '是否在追问机器人刚才的话',
  addressed_to_other: '是否主要在跟另一位真人说话',
  appropriate_to_join: '此时插话是否自然、有帮助',
  intent: '是否在告别或结束',
  intent_category: '聊天功能',
}

export const INTENT_CATEGORY_TEXT: Record<string, string> = {
  question: '求助或提问',
  chat: '闲聊或讨论',
  command: '要求执行动作',
  closing: '告别或结束',
  other: '其他',
}

export const RULE_ACTION_TEXT: Record<string, string> = {
  reply: '直接回复',
  silent: '保持沉默',
  require_semantic: '交给语义判定',
}

export const BRANCH_TEXT: Record<string, string> = {
  accepted: '事件有效',
  history_skipped: '历史窗口未读取',
  authorized: '已通过策略闸门',
  blocked: '被规则拦截',
  history_read: '已读取历史',
  history_denied: '未授权读取历史',
  degraded: '读取失败，已降级',
  explicit: '明确指向机器人',
  always_reply: '回复模式要求始终回复',
  semantic: '需要语义判定',
  rule_direct: '规则已直接给出结论',
  skipped: '未调用',
  available: '语义结果可用',
  reply: '回复',
  silent: '沉默',
  defer: '延后',
}

const REASON_TEXT: Record<string, string> = {
  // Scene engine codes (intent-flow-v2).
  // 场景引擎原因码（intent-flow-v2）。
  scene_directed: '场景分类为指向本机器人',
  open_group_reply: '群内有尚待回应的开放需求，机器人可以提供有效补充',
  participation_ambiguous: '对话归属未确定',
  group_participation_reclassification_required: '历史快照缺少当前群聊归属分类',
  group_participation_model_input_missing: '快照缺少可验证的群聊归属模型输入',
  wait_policy_changed: '旧群聊观察等待到期，已按当前策略结束',
  wait_reply_not_granted: '当前权限不允许在等待结束后回复',
  thread_continuation: '隐式延续与机器人的对话',
  score_reply: '回复必要性评分达到回复阈值',
  wait_score: '评分处于等待区间',
  wait_low_confidence: '对主动发言场景把握不足，先等待',
  name_reference_only: '仅提及机器人、致谢或告别',
  wait_merge: '消息未完整，等待合并',
  wait_timeout: '等待超时，取消本次回复',
  merged_into_request: '并入同一会话的未决等待请求',
  superseded_by_explicit: '新的明确召唤取代未决等待',
  low_score: '回复必要性评分不足',
  no_response_needed: '无需回复',
  proactive_disabled: '作用域未授权主动参与',
  proactive_rate_limited: '主动发言频控已到上限',
  silenced: '发送者被静默，定向互动被抑制',
  mute_requested: '已记录静默指令',
  unmute_requested: '已解除静默',
  stop_requested: '已取消待发送输出',
  invalid_event: '重复或无效事件',
  bot_sender: '机器人消息不触发回复',
  private_closing: '私聊确认或告别，保持安静',
  unknown_scene: '场景无法识别，保守沉默',
  resolved_by_others: '问题已被其他成员解决',
  reply: '等待请求以回复结束',
  observed: '等待请求以观察结束',
  source_recalled: '来源消息被撤回，等待已取消',
  stale_origin_job: '来源任务已终止，清理未决等待',
  explicit_mention: '明确 @ 或引用机器人',
  active_thread_continuation: '延续机器人最近的话题',
  interjection: '适合自然插话',
  directed_to_bot: '识别为对机器人发言',
  addressed_to_other: '正在与另一位真人对话，优先抑制',
  closing: '告别结束，保持安静',
  ambiguous: '语义结果不明确',
  no_decision_question: '没有决策问题，群聊保持安静',
  jev_unavailable: '语义服务不可用，群聊保持安静',
  private_semantic_unavailable: '私聊语义不可用，按一对一策略回复',
  private_normal: '私聊正常问候/提问/闲聊，按一对一策略回复',
  always_reply: '回复模式要求始终回复',
  policy_disabled: '作用域未启用',
  observe_only: '作用域处于仅观察模式',
  cooldown: '未达到最小回复间隔',
  rate_limited: '达到每小时回复上限',
  not_addressed: '仅明确指向模式且未被指向',
  rules_sufficient: '规则已给出结论，无需语义判定',
  semantic_unavailable: '语义服务不可用',
  rule_blocked: '规则明确拦截',
  force_reply: '版本化规则要求回复',
}

export const SCENE_CLASS_TEXT: Record<string, string> = {
  A: '明确与机器人对话',
  B: '隐式延续机器人对话',
  C: '面向群体的开放式对话',
  D: '人类成员之间的定向对话',
  E: '非任务型聊天',
  F: '有主动介入价值',
  G: '任务型协作',
  H: '反馈与结束',
  I: '非标准消息与分享',
  J: '历史协作场景',
  K: '边界、权限与安全',
  L: '系统事件与时序',
  U: '未识别',
}

export const SCENE_TARGET_TEXT: Record<string, string> = {
  self_agent: '本机器人',
  other_agent: '其他参与者（旧标签）',
  human: '用户',
  group: '全体成员',
  unknown: '接收者不明',
  none: '无明确接收者',
}

export const SCENE_STATE_TEXT: Record<string, string> = {
  complete: '表达完整',
  incomplete: '尚未说完',
}

export const CONTROL_INTENT_TEXT: Record<string, string> = {
  none: '没有控制意图',
  mute_request: '要求保持安静',
  unmute_request: '要求解除静默',
  stop_task: '要求停止当前任务',
  overreach_request: '越权请求，拒绝执行',
}

export const CONTROL_TASK_TEXT: Record<string, string> = {
  cancel_request: '取消待发送输出',
  mute: '记录静默',
  unmute: '解除静默',
}

export const HARD_RULE_TEXT: Record<string, string> = {
  R01: '无效事件、机器人自身消息',
  R02: '原消息撤回或版本失效',
  R03: '停止或取消已启动任务',
  R04: '静默与解除静默指令',
  R05: '静默期间禁止发言',
  R06: '历史规则：请求已由其他参与者处理',
  R07: '人类之间定向交流',
  R08: '明确向本机器人提问或求助',
  R09: '属于机器人的追问、修正或任务信息',
  R10: '查询所属任务状态',
  R11: '已授权的任务通知与提醒',
  R12: '禁止无召唤的主动介入',
  R13: '无强制规则命中，进入评分',
}

/** Five-dimension reply-necessity scores of the scene engine (integers 0-100).
 * 场景引擎的五维回复必要性分数（0-100 整数）。 */
export const SCORE_V2_TEXT: Record<string, string> = {
  addressing: '指向性 A',
  intent: '回复需求 I',
  context: '上下文关联 C',
  value: '增量价值 V',
  penalty: '打扰成本 P',
  total: '总分 S',
}

/** Chinese fallback for old records whose backend reason text is absent. */
export function reasonText(code: string, fromBackend?: string): string {
  return fromBackend?.trim() || REASON_TEXT[code] || code || '未记录原因'
}
