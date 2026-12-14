import type {
  ManagedPromptContent,
  ManagedPromptKind,
  ManagedPromptProvider,
  ManagedPromptScope,
  ManagedPromptSource,
  ManagedPromptStatus,
} from '../../lib/api/contracts'

export const PROMPT_KIND_LABELS: Record<ManagedPromptKind, string> = {
  chat_reply: '聊天回复',
  intent_participation: '意图判断',
  memory_extraction: '记忆抽取',
  memory_recall_rewrite: '同义检索改写',
}

export const PROMPT_KIND_IDS: Record<ManagedPromptKind, string> = {
  chat_reply: 'chat.reply',
  intent_participation: 'intent.participation',
  memory_extraction: 'memory.extraction',
  memory_recall_rewrite: 'memory.recall_rewrite',
}

export const PROMPT_KIND_FROM_ID: Record<string, ManagedPromptKind> = {
  'chat.reply': 'chat_reply',
  'intent.participation': 'intent_participation',
  'memory.extraction': 'memory_extraction',
  'memory.recall_rewrite': 'memory_recall_rewrite',
}

export const PROMPT_SCOPE_LABELS: Record<ManagedPromptScope, string> = {
  account: '账号默认',
  group: '群聊类型补充',
  private: '私聊类型补充',
}

export const PROMPT_SCOPE_HINTS: Record<ManagedPromptScope, string> = {
  account: '该账号所有会话的基础 Prompt；没有本地发布版本时使用内置版本。',
  group: '该账号所有群聊共用的追加文本，不按具体群号覆盖。',
  private: '该账号所有私聊共用的追加文本，不按具体用户覆盖。',
}

export const PROMPT_STATUS_LABELS: Record<ManagedPromptStatus, string> = {
  draft: '草稿',
  published: '已发布',
  archived: '已归档',
}

export const PROMPT_SOURCE_LABELS: Record<ManagedPromptSource | 'builtin', string> = {
  builtin: '内置',
  local: '本地',
  langfuse: 'Langfuse',
}

export const PROMPT_PROVIDER_LABELS: Record<ManagedPromptProvider, string> = {
  openai: 'OpenAI 协议',
  systemone: 'SystemOne 协议',
}

export function emptyPromptContent(kind: ManagedPromptKind, provider: ManagedPromptProvider): ManagedPromptContent {
  if (kind === 'intent_participation' && provider === 'systemone') {
    return { provider: 'systemone', systemOne: { questions: {} } }
  }
  return { provider: 'openai', openai: { systemPrompt: '' } }
}

/** Serialises the domain content to the PascalCase wire shape accepted by the management API.
 * 把领域内容序列化为管理 API 接受的 PascalCase wire 结构。
 */
export function promptContentToWire(content: ManagedPromptContent, scope: ManagedPromptScope = 'account'): Record<string, unknown> {
  const wire: Record<string, unknown> = { Provider: content.provider }
  const role = content.intentContext
  if (role) {
    const fields: Record<string, unknown> = {}
    if (scope === 'account') {
      if (role.identity) fields.identity = role.identity
      const responsibilities = role.responsibilities?.map((item) => item.trim()).filter(Boolean)
      if (responsibilities?.length) fields.responsibilities = responsibilities
    }
    if (scope === 'group') {
      const conventions = role.groupConventions?.map((item) => item.trim()).filter(Boolean)
      if (conventions?.length) fields.group_conventions = conventions
    }
    if (Object.keys(fields).length) wire.intent_context = fields
  }
  if (content.openai) {
    const openai: Record<string, unknown> = {}
    if (content.openai.systemPrompt !== undefined) openai.SystemPrompt = content.openai.systemPrompt
    if (content.openai.replyStyle !== undefined) openai.ReplyStyle = content.openai.replyStyle
    if (content.openai.userTemplate !== undefined) openai.UserTemplate = content.openai.userTemplate
    if (content.openai.responseShape !== undefined) openai.ResponseShape = content.openai.responseShape
    wire.OpenAI = openai
  }
  if (content.systemOne) {
    // Question sets are server-owned now; stored questions round-trip untouched
    // so historical versions keep their exact fields.
    // 问题集已由服务端固定；已存储的问题原样回传，保证历史版本字段不变。
    const questions: Record<string, unknown> = {}
    for (const [key, question] of Object.entries(content.systemOne.questions ?? {})) {
      const item: Record<string, unknown> = {
        Instructions: question.instructions,
      }
      if (scope === 'account') {
        item.Type = question.type
        if (question.role) item.Role = question.role
        if (question.criteria && Object.keys(question.criteria).length > 0) {
          item.Criteria = question.criteria
        }
        if (question.weight !== undefined) item.Weight = question.weight
      }
      questions[key] = item
    }
    wire.SystemOne = { Questions: questions }
  }
  return wire
}

// Read-only variables injected from the live job context; never persisted.
// 由运行任务上下文注入的只读变量，不参与持久化。
export const RUNTIME_VARIABLES = [
  { name: 'bot_group_nickname', description: '运行时：机器人在本群的群名片昵称（仅群聊，私聊为空）' },
  { name: 'scope_type', description: '运行时：会话类型（群聊 / 私聊）' },
  { name: 'target_id', description: '运行时：会话号（群号 / QQ）' },
  { name: 'sender_id', description: '运行时：发送者 QQ' },
  { name: 'bot_id', description: '运行时：机器人 QQ' },
]
export const SYSTEM_PROMPT_VARIABLES = ['bot_name', ...RUNTIME_VARIABLES.map(({ name }) => name)]
const VARIABLE_PATTERN = /\{\{([a-zA-Z0-9_]+)\}\}/g

export function extractVariables(text: string): string[] {
  const matches: string[] = []
  for (const match of text.matchAll(VARIABLE_PATTERN)) {
    matches.push(match[1])
  }
  return matches
}

function occurrences(text: string, variable: string): number {
  return extractVariables(text).filter((item) => item === variable).length
}

function checkAllowedVariables(text: string, allowed: string[], label: string): string[] {
  const unknown = [...new Set(extractVariables(text).filter((item) => !allowed.includes(item)))]
  return unknown.map((item) => `${label}包含未识别变量 {{${item}}}`)
}

/** Validates editable content before submit; the server remains the final authority.
 * `extraVariables` are user-defined names allowed in System Prompt text.
 * 提交前校验可编辑内容；最终仍以服务端校验为准。
 * `extraVariables` 为 System Prompt 文本中允许的自定义变量名。
 */
export function validatePromptContent(
  kind: ManagedPromptKind,
  provider: ManagedPromptProvider,
  scope: ManagedPromptScope,
  content: ManagedPromptContent,
  extraVariables: string[] = [],
): string[] {
  const errors: string[] = []
  const account = scope === 'account'
  const systemPromptAllowed = [...SYSTEM_PROMPT_VARIABLES, ...extraVariables]
  if (kind === 'chat_reply' || (kind === 'intent_participation' && provider === 'openai') || kind === 'memory_extraction' || kind === 'memory_recall_rewrite') {
    const systemPrompt = content.openai?.systemPrompt ?? ''
    errors.push(...checkAllowedVariables(systemPrompt, systemPromptAllowed, 'System Prompt '))
    if (kind === 'chat_reply') {
      errors.push(...checkAllowedVariables(content.openai?.replyStyle ?? '', systemPromptAllowed, '回复风格 '))
    }
    if (kind === 'intent_participation' && provider === 'openai' && account) {
      const template = content.openai?.userTemplate ?? ''
      if (occurrences(template, 'state') !== 1) errors.push('UserTemplate 必须且只能包含一次 {{state}}')
      if (occurrences(template, 'question') !== 1) errors.push('UserTemplate 必须且只能包含一次 {{question}}')
      errors.push(...checkAllowedVariables(template, ['state', 'question'], 'UserTemplate '))
      if (content.openai?.responseShape !== 'single-letter') errors.push('ResponseShape 必须保持 single-letter')
    }
    if (kind === 'memory_extraction' && account) {
      const template = content.openai?.userTemplate ?? ''
      if (occurrences(template, 'messages_json') !== 1) {
        errors.push('UserTemplate 必须且只能包含一次 {{messages_json}}')
      }
      errors.push(...checkAllowedVariables(template, ['messages_json'], 'UserTemplate '))
    }
  }
  if (!account) {
    const forbidden = ['state', 'question', 'messages_json']
    const allText = [
      content.openai?.systemPrompt ?? '',
      ...Object.values(content.systemOne?.questions ?? {}).map((item) => item.instructions),
    ].join('\n')
    for (const variable of forbidden) {
      if (occurrences(allText, variable) > 0) {
        errors.push(`补充层不能使用 {{${variable}}}`)
      }
    }
  }
  return errors
}

/** Builds the editable content for a layer, keeping only fields that layer may own.
 * 构造某一层的可编辑内容，只保留该层允许拥有的字段。
 */
export function normaliseContentForScope(
  kind: ManagedPromptKind,
  provider: ManagedPromptProvider,
  scope: ManagedPromptScope,
  source?: ManagedPromptContent,
): ManagedPromptContent {
  const content: ManagedPromptContent = {
    provider,
    ...(provider === 'openai' ? { openai: { ...(source?.openai ?? {}) } } : {}),
    ...(kind === 'intent_participation' && provider === 'systemone'
      ? { systemOne: { questions: { ...(source?.systemOne?.questions ?? {}) } } }
      : {}),
  }
  if (kind === 'chat_reply' && source?.intentContext) {
    const role = source.intentContext
    if (scope === 'account') {
      content.intentContext = { identity: role.identity, responsibilities: [...(role.responsibilities ?? [])] }
    } else if (scope === 'group') {
      content.intentContext = { groupConventions: [...(role.groupConventions ?? [])] }
    }
  }
  if (scope !== 'account') {
    if (content.openai) {
      delete content.openai.userTemplate
      delete content.openai.responseShape
    }
    if (content.systemOne?.questions) {
      content.systemOne.questions = Object.fromEntries(
        Object.entries(content.systemOne.questions).map(([key, question]) => [
          key,
          { type: question.type, instructions: question.instructions, role: question.role },
        ]),
      )
    }
  }
  return content
}
