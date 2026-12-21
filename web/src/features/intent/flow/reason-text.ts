import type { DialogueAction, IntentRun, ReplyPlan } from '../../../lib/api/contracts'
import { isRecord } from '../../../lib/api/adapters/guard'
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
  semantic_result_unknown: '中断，语义结果未知',
  claim_lost: '任务领取已失效',
  decision_cancelled: '判断取消',
  decision_failed: '判断失败',
  decision_persistence_failed: '决策记录写入失败',
  not_revisited: '其他规则结束判定，冷却未恢复',
  not_executed: '冷却未执行',
  passed: '间隔超过阈值，放行',
  input_missing: '间隔输入不可用',
  disabled: '冷却已关闭',
  equal: '间隔等于阈值，放行',
  restored: '恢复冷却并拦截',
  bypassed: '合格续接，绕过冷却',
  deferred: '候选话题暂缓',
  blocked: '直接拦截',
  // Scene engine codes (intent-flow-v2).
  // 场景引擎原因码（intent-flow-v2）。
  focus_confirmation_answer: '回答了机器人上一轮的确认请求',
  focus_choice_answer: '回答了机器人上一轮提供的选项',
  focus_requested_material: '补充了机器人索取的材料',
  focus_invited_question: '应机器人邀请提出问题',
  focus_followup: '同一位群友继续向机器人提问',
  focus_other_recipient: '判断这句话在问其他群友',
  target_other_recipient: '判断这句话在问其他群友',
  group_turn_closed: '发言者明确结束所选回合',
  focus_closed: '发送者已确认或结束本轮对话',
  retired_intent_policy: '旧版意图策略的记录仅供查看，无法比较回放',
  snapshot_legacy: '历史记录缺少决策快照',
  snapshot_partial: '决策快照部分缺失',
  replay_not_completed: '回放尚未完成',
  prompt_current: '回放使用当前提示词',
  background_destination_unavailable: '无法确认回放模型请求的目标',
  semantic_replay_budget_exhausted: '语义回放预算已用尽',
  intent_disabled: '语义识别未启用',
  semantic_call_failed: '语义模型调用失败',
  semantic_media_start: '模型请求因审计启动失败被拦截',
  semantic_dispatch_unknown: '语义请求是否发送无法确认',
  semantic_response_unusable: '语义模型响应无法使用',
  background_destination_changed: '语义回放的模型请求目标已变更',
  background_scope_denied: '当前会话未授权语义回放',
  background_history_denied: '当前会话未授权读取历史消息',
  background_disclosure_denied: '当前授权不允许向模型提供相关信息',
  background_role_unavailable: '缺少可用的发言者角色信息',
  background_impression_changed: '交流印象的依据已变化，未采用原判断',
  background_memory_unavailable: '相关记忆无法读取',
  background_evidence_missing: '缺少可用于语义回放的证据',
  frozen_replay: '重算沿用原决策的语义结果',
  simulation_rules_only: '模拟只执行规则',
  scene_directed: '当前发言指向本机器人',
  open_group_reply: '群内有尚待回应的开放需求，机器人可以提供有效补充',
  observe_human_answer: '先观察群友是否回答开放问题',
  wait_unanswered: '观察结束，群内仍有可补充的问题',
  wait_observation_elapsed: '观察期内没有新证据，沿用原判断',
  wait_observation_stale: '发送前观察证据已变化或失效，取消回复',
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
  proactive_disabled: '当前群聊未开启主动模式',
  proactive_rate_limited: '主动发言频控已到上限',
  silenced: '发送者被静默，定向互动被抑制',
  mute_requested: '已记录静默指令',
  unmute_requested: '已解除静默',
  stop_requested: '收到停止指令',
  invalid_event: '重复或无效事件',
  bot_sender: '机器人消息不触发回复',
  private_closing: '私聊确认或告别，保持安静',
  unknown_scene: '场景无法识别，保守沉默',
  resolved_by_others: '问题已被其他成员解决',
  reply: '等待请求以回复结束',
  observed: '等待请求以观察结束',
  source_recalled: '来源消息被撤回',
  reply_address_corrected: '发言者紧接着明确 @ 了其他人，已取消待发送回复',
  stale_origin_job: '来源任务已终止，清理未决等待',
  explicit_mention: '明确 @ 或引用机器人',
  active_thread_continuation: '延续机器人最近的话题',
  interjection: '适合自然插话',
  directed_to_bot: '识别为对机器人发言',
  addressed_to_other: '正在与另一位真人对话，优先抑制',
  closing: '告别结束，保持安静',
  ambiguous: '语义结果不明确',
  no_decision_question: '没有决策问题，群聊保持安静',
  systemone_unavailable: '语义服务不可用，群聊保持安静',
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
  required_need: '群聊存在明确的回应需求',
  partially_resolved: '问题已有部分答案',
  incremental_value: '回复能提供额外帮助',
  recent_activity_penalty: '近期发言频繁，降低回复优先级',
  low_scene_confidence: '对当前场景把握不足',
  scene_target_conflict: '场景与接收者判断不一致',
  explicit_address: '发言明确指向机器人',
  question_evidence: '消息中有明确提问',
  quoted_bot_turn: '引用了机器人上一轮发言',
  already_resolved_penalty: '问题已解决，降低回复优先级',
  wait_no_new_evidence: '等待期间没有新证据，结束等待',
  no_owned_request: '没有属于当前发送者的可取消请求',
  control_not_addressed: '控制指令未明确指向本机器人',
  semantic_direct_call: '语义确认呼叫本机器人',
  call_addressing_uncertain: '无法确认呼叫本机器人',
  awaiting_content: '等待同一位发送人补充内容',
  awaited_content_received: '已收到同一位发送人补充的内容',
  direct_name_call: '直接呼叫机器人名称',
  unanswered_call_followup: '同一人追问尚未回应的呼叫',
  topic_ambiguous: '无法可靠关联活跃话题',
  topic_personal_exit: '发言者退出，话题仍活跃',
  topic_close: '话题已结束',
  private_normal_legacy: '私聊正常问候/提问/闲聊，按一对一策略回复',
  model_media_audit_start_failed: '模型请求因审计启动失败被拦截',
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

export const GROUP_RELATIONS: Record<string, string> = {
  same_speaker_continuation: '同一发言者接续与智能体的对话',
  directed_to_nagi: '本轮发言指向机器人',
  directed_to_other: '本轮发言指向其他群友',
  open_group: '对全群开放',
  no_response: '无需参与',
  unknown: '归属待确认',
}

export const GROUP_STATUSES: Record<string, string> = {
  complete: '判定完成',
  failed: '判定失败',
  skipped: '跳过判定',
  unavailable: '归属未确认',
}

export const PARTICIPATION_ADDRESSEES: Record<string, string> = {
  bot: '本机器人', nagi: '本机器人', other: '其他群友', group: '全群', unknown: '待确认',
}

export const PARTICIPATION_RELATIONS: Record<string, string> = {
  new: '新发言', continuation: '接续', supplement: '补充', correction: '更正', closure: '收尾',
}

export const PARTICIPATION_RESPONSE_NEEDS: Record<string, string> = {
  needed: '需要回应', can_help: '可以提供帮助', none: '无需回应',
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

export function reasonText(code: string, fromBackend?: string, botName?: string): string {
  const text = fromBackend?.trim() ?? ''
  if (code === 'focus_followup') {
    const name = botName?.trim() || '机器人'
    return `同一位群友继续向 ${name} 提问`
  }
  if (code === 'focus_other_recipient' || code === 'target_other_recipient') return REASON_TEXT[code]
  if (text && text !== code && !/^(?:回放不可比较：)?[a-z0-9_.:-]+$/i.test(text)) return text
  if (Object.hasOwn(REASON_TEXT, code)) return REASON_TEXT[code]
  if (Object.hasOwn(REASON_TEXT, text)) return REASON_TEXT[text]
  return '暂未提供原因说明'
}

export const ADDRESS_REASONS: Record<string, string> = {
  direct_name: '正文直接称呼机器人',
  reference: '正文在转述或讨论机器人',
  redirect: '正文改向其他群友发话',
  mention: '消息中的 @ 指明收话人',
  quote: '消息中的引用指明收话人',
}
export const PARTICIPATION_REPLY_PATHS: Record<string, string> = {
  ordinary: '直接回复', history_or_memory: '需要历史或记忆', tool_or_media: '需要工具或媒体',
}
export const PARTICIPATION_CONTROLS: Record<string, string> = {
  none: '无控制意图',
  mute_request: '静默请求', unmute_request: '解除静默请求', stop_task: '停止任务', overreach_request: '越权请求',
}


const DIALOGUE_ACTIONS: Record<string, string> = {
  answer: '回答追问', revise: '订正当前任务', follow_up: '继续同一任务', social_return: '接续交谈',
  new_to_bot: '向机器人提出新请求', direct_social: '向机器人打招呼或闲聊',
  to_other: '转向其他人', to_group: '面向全群', ack: '确认或收尾', uncertain: '语义不明确',
}
const DIALOGUE_PARTICIPATION: Record<string, string> = {
  required: '应当回应', optional: '可以回应', silent: '保持安静',
}
const DIALOGUE_EFFECTS: Record<string, string> = {
  keep: '保留旧任务', pause: '暂停旧任务', complete: '完成旧任务', cancel: '取消旧任务', transfer: '转交旧任务',
}
const DIALOGUE_NEEDS: Record<string, string> = {
  task_context: '当前任务材料', history: '聊天历史', personal_memory: '个人记忆',
  group_memory: '群聊记忆', tool: '工具', media: '多媒体',
}
const DIALOGUE_SOCIAL_INTENTS: Record<string, string> = {
  greeting: '问候', listen: '倾听', celebrate: '庆祝', comfort: '安慰', playful: '玩笑',
  invitation: '邀请', open_help: '公开求助', open_help_partial: '补充群友的回答',
  listen_continuation: '让发言人继续讲',
}
const DIALOGUE_MEMORY_ACTIONS: Record<string, string> = {
  recall: '查询资料（旧版群聊或私聊）', remember: '记住信息', correct: '更正记忆',
}

const REPLY_STYLES: Record<string, string> = {
  complete_task: '完成任务', clarify: '询问关键条件', answer_question: '回答问题', acknowledge: '简短确认',
  listen: '倾听', empathize: '安慰', casual_chat: '闲聊', admit_unknown: '说明缺少依据',
}

export function replyPlanRows(plan: ReplyPlan): [string, string][] {
  return [
    ['参与方式', DIALOGUE_PARTICIPATION[plan.participation ?? ''] ?? '未记录'],
    ['回复方式', REPLY_STYLES[plan.replyStyle ?? ''] ?? '未记录'],
    ['所需信息', plan.informationNeeds.map(need => DIALOGUE_NEEDS[need]).filter(Boolean).join('、') || '无额外取材需求'],
    ['所需能力', plan.capabilityNeeds.map(need => DIALOGUE_NEEDS[need]).filter(Boolean).join('、') || '无额外能力需求'],
    ['任务材料', plan.taskBound ? `已核对 ${plan.taskMaterialCount} 条` : '无已绑定材料'],
  ]
}

export function dialogueActionRows(action?: DialogueAction, includeReplyNeeds = true): [string, string][] {
  if (!action) return []
  const rows: [string, string | undefined][] = [
    ['对话动作', DIALOGUE_ACTIONS[action.action]],
    ['参与方式', includeReplyNeeds ? DIALOGUE_PARTICIPATION[action.participation ?? ''] : undefined],
    ['对旧任务的影响', DIALOGUE_EFFECTS[action.previousTaskEffect ?? '']],
    ['旧任务定位', action.taskEffectTargetBound ? '已核对' : undefined],
    ['所需信息', includeReplyNeeds ? action.informationNeeds.map(need => DIALOGUE_NEEDS[need]).filter(Boolean).join('、') : undefined],
    ['所需能力', includeReplyNeeds ? action.capabilityNeeds.map(need => DIALOGUE_NEEDS[need]).filter(Boolean).join('、') : undefined],
    ['社交意图', DIALOGUE_SOCIAL_INTENTS[action.socialIntent ?? '']],
    ['记忆操作', DIALOGUE_MEMORY_ACTIONS[action.memoryAction ?? '']],
  ]
  return rows.filter((row): row is [string, string] => Boolean(row[1]))
}

export const SUBJECT_CATEGORIES: Readonly<Record<string, string>> = {
  game: '游戏', hobby: '兴趣', food: '食物', drink: '饮品', leisure: '休闲偏好', general: '一般偏好',
}

export const SUBJECT_EVIDENCE: Readonly<Record<string, string>> = {
  mention: '消息中的 @', quote: '引用的发言', continuation: '延续同一任务', self: '当前发言人',
}

const SUBJECT_RESOLUTION: Readonly<Record<string, string>> = {
  resolved: '已确认', ambiguous: '主体不清', none: '无需按人查找',
}

const MENTION_ROLES: Readonly<Record<string, string>> = {
  addressee: '收话人', referent: '讨论对象', both: '收话人兼讨论对象', uncertain: '角色待确认',
}

export function decisionSubjectLabels(run?: IntentRun) {
  return run?.nodes.find(node => node.nodeId === 'decision')?.detail?.SubjectLabels
}

export function subjectAliasLabel(value: unknown, labels?: unknown): string | undefined {
  const alias = value === 'self' ? 'speaker' : value
  if (typeof alias !== 'string' || (alias !== 'speaker' && !/^member_\d+$/.test(alias))) return undefined
  const label = isRecord(labels) ? labels[alias] : undefined
  if (typeof label === 'string' && label.trim()) return label
  return alias === 'speaker' ? '当前发言人' : '身份未确认'
}

export function subjectCodeLabel(labels: Readonly<Record<string, string>>, value: unknown): string | undefined {
  return typeof value === 'string' && Object.hasOwn(labels, value) ? labels[value] : undefined
}

export function subjectDiagnosticRows(judgment: unknown, sources?: unknown, labels?: unknown): [string, string][] {
  if (!isRecord(judgment)) return [['提及与查询主体', '快照未记录']]
  const resolution = subjectCodeLabel(SUBJECT_RESOLUTION, judgment.subject_resolution)
  if (!resolution) {
    const addressee = subjectCodeLabel(PARTICIPATION_ADDRESSEES, judgment.addressee)
    return [
      ...(addressee ? [['收话人', addressee] as [string, string]] : []),
      ['提及与查询主体', '快照未记录'],
    ]
  }
  const mentions = isRecord(judgment.mention_roles) ? Object.entries(judgment.mention_roles).flatMap(([alias, role]) => {
    const label = subjectAliasLabel(alias, labels)
    const description = subjectCodeLabel(MENTION_ROLES, role)
    return label && description ? [{ label, role, description }] : []
  }) : []
  const recipients = mentions.filter(({ role }) => role === 'addressee' || role === 'both').map(({ label }) => label)
  const referents = mentions.filter(({ role }) => role === 'referent' || role === 'both').map(({ label }) => label)
  const target = judgment.addressee === 'other' && recipients.length > 0
    ? recipients.join('、')
    : subjectCodeLabel(PARTICIPATION_ADDRESSEES, judgment.addressee) ?? '待确认'
  const subjects = judgment.subject_resolution === 'resolved' && Array.isArray(judgment.memory_subjects)
    ? judgment.memory_subjects.flatMap(alias => {
      const label = subjectAliasLabel(alias, labels)
      if (!label) return []
      const proof = typeof alias === 'string' && isRecord(sources) && isRecord(sources[alias]) ? sources[alias] : undefined
      const source = subjectCodeLabel(SUBJECT_EVIDENCE, proof?.kind)
      const original = proof?.kind === 'continuation' ? subjectCodeLabel(SUBJECT_EVIDENCE, proof.original_kind) : undefined
      const category = subjectCodeLabel(SUBJECT_CATEGORIES, proof?.category ?? judgment.memory_category)
      const details = [category, source, original && `原始依据 ${original}`].filter(Boolean).join(' · ')
      return [details ? `${label} · ${details}` : label]
    }) : []
  return [
    ['发言指向', `${subjectAliasLabel('speaker', labels)} → ${target}`],
    ['提及角色', mentions.map(({ label, description }) => `${label} · ${description}`).join('、') || '未识别角色'],
    ['讨论对象', referents.join('、') || '未识别对象'],
    ['查询主体', subjects.join('、') || resolution],
  ]
}
