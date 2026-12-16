import type { SystemSettings } from '../../lib/api/contracts'

/**
 * Field paths mirror the backend's validation keys, so a 400 response can be
 * rendered on exactly the same inputs the client already checked.
 * 字段路径与后端的校验键一致，400 响应因此能落在客户端已校验的同一批输入上。
 */
export type SettingsErrors = Record<string, string>

const RANGES = {
  'AI.MaxOutputTokens': [1, 32000, '取值范围 1-32000'],
  'AI.GenerationTimeoutSeconds': [1, 300, '取值范围 1-300 秒'],
  'Intent.TimeoutSeconds': [1, 120, '取值范围 1-120 秒'],
  'Agent.MaxSteps': [1, 50, '取值范围 1-50'],
  'Agent.MaxToolCalls': [1, 100, '取值范围 1-100'],
  'Agent.MaxRunDurationSeconds': [1, 600, '取值范围 1-600 秒'],
  'Tools.TimeoutSeconds': [1, 120, '取值范围 1-120 秒'],
  'Tools.MaxResultBytes': [256, 1048576, '取值范围 256-1048576'],
  'Messages.RetentionDays': [0, 3650, '取值范围 0-3650（0 为不清理）'],
} as const

function add(errors: SettingsErrors, field: string, message: string) {
  if (!errors[field]) {
    errors[field] = message
  }
}

function checkRange(errors: SettingsErrors, field: keyof typeof RANGES, value: number) {
  const [min, max, message] = RANGES[field]
  if (!Number.isFinite(value) || value < min || value > max) {
    add(errors, field, message)
  }
}

function isHttpURL(value: string): boolean {
  if (!/^https?:\/\//i.test(value)) {
    return false
  }
  return URL.canParse(value)
}

/**
 * Validates the draft before it is sent. The backend validates again; this copy
 * only exists to point at the input immediately instead of after a round trip.
 * Outbound budgets are no longer edited here, so they are not client-validated.
 * 发送前校验草稿。后端会再次校验；这里的副本只是让错误立刻落在输入框旁，
 * 而不是等一次往返。出站预算已不在此编辑，因此客户端不再校验。
 */
export function validateSettings(
  draft: SystemSettings,
  hasWebSearchCredential = draft.tools.webSearch.deepSeekCredentialSet,
  hasLangfuseSecret = draft.langfuse?.secretKeyConfigured === true,
): SettingsErrors {
  const errors: SettingsErrors = {}

  if (draft.ai.enabled) {
    if (!draft.intent.enabled) {
      add(errors, 'AI.Enabled', '启用生成模型前必须启用意图流水线')
    }
    if (!isHttpURL(draft.ai.baseURL)) {
      add(errors, 'AI.BaseURL', '需要以 http:// 或 https:// 开头的地址')
    }
    if (!draft.ai.model.trim()) {
      add(errors, 'AI.Model', '模型名不能为空')
    }
  }
  checkRange(errors, 'AI.MaxOutputTokens', draft.ai.maxOutputTokens)
  checkRange(errors, 'AI.GenerationTimeoutSeconds', draft.ai.generationTimeoutSeconds)
  Object.assign(errors, contextErrors(draft.context))

  if (
    draft.intent.provider !== 'systemone' &&
    draft.intent.provider !== 'openai' &&
    draft.intent.provider !== 'openai-decisions'
  ) {
    add(errors, 'Intent.Provider', '仅支持 SystemOne、OpenAI 兼容接口或 OpenAI Decisions')
  }
  if (draft.intent.provider === 'openai-decisions') {
    if (draft.intent.endpoint !== 'https://api.openai.com/v1/decisions') {
      add(errors, 'Intent.Endpoint', 'OpenAI Decisions 需要官方 /v1/decisions 接口地址')
    }
    if (draft.intent.model !== 'gpt-6-luna') {
      add(errors, 'Intent.Model', 'OpenAI Decisions 需要 gpt-6-luna')
    }
  }
  if (draft.intent.enabled) {
    if (!isHttpURL(draft.intent.endpoint)) {
      add(errors, 'Intent.Endpoint', '需要以 http:// 或 https:// 开头的地址')
    }
    if (!draft.intent.model.trim()) {
      add(errors, 'Intent.Model', '模型名不能为空')
    }
    checkRange(errors, 'Intent.TimeoutSeconds', draft.intent.timeoutSeconds)
  }

  checkRange(errors, 'Agent.MaxSteps', draft.agent.maxSteps)
  checkRange(errors, 'Agent.MaxToolCalls', draft.agent.maxToolCalls)
  checkRange(errors, 'Agent.MaxRunDurationSeconds', draft.agent.maxRunDurationSeconds)

  checkRange(errors, 'Tools.TimeoutSeconds', draft.tools.timeoutSeconds)
  checkRange(errors, 'Tools.MaxResultBytes', draft.tools.maxResultBytes)
  const searchProviders = draft.tools.webSearch.providers
  if (searchProviders.length === 0) {
    add(errors, 'Tools.WebSearch.Providers', '至少启用一个搜索服务')
  } else if (searchProviders.includes('deepseek') && !hasWebSearchCredential) {
    add(errors, 'Tools.WebSearch.Providers', '启用 DeepSeek 前请填写 API 密钥')
  }
  const searxngURL = draft.tools.webSearch.searxngBaseURL.trim()
  if (searxngURL || searchProviders.includes('searxng')) {
    const parsed = isHttpURL(searxngURL) ? new URL(searxngURL) : null
    if (!parsed || parsed.username || parsed.password || /[?#]/.test(searxngURL)) {
      add(errors, 'Tools.WebSearch.SearXNGBaseURL', '请输入不含凭据、查询参数或片段的 HTTP(S) 站点地址')
    }
  }
  checkRange(errors, 'Messages.RetentionDays', draft.messages.retentionDays)

  if (draft.langfuse?.enabled) {
    if (!draft.langfuse.baseURL.trim()) add(errors, 'Langfuse.BaseURL', '启用追踪前请填写站点地址')
    if (!draft.langfuse.publicKey.trim()) add(errors, 'Langfuse.PublicKey', '启用追踪前请填写公钥')
    if (!hasLangfuseSecret) add(errors, 'LangfuseSecretKey', '启用追踪前请填写密钥')
  }
  return errors
}

/** Counts differing leaf fields between the stored revision and the draft. */
export function countChanges(current: SystemSettings, draft: SystemSettings): number {
  const before = new Map(flatten(current))
  let total = 0
  for (const [path, value] of flatten(draft)) {
    if (before.get(path) !== value) {
      total += 1
    }
  }
  return total
}

/** Structural equality used for the dirty flag. */
export function sameSettings(left: SystemSettings, right: SystemSettings): boolean {
  return countChanges(left, right) === 0
}

/** Flattens nested objects into `path -> primitive` pairs. */
export function flatten(settings: SystemSettings): Array<[string, string | number | boolean]> {
  const out: Array<[string, string | number | boolean]> = []
  const walk = (value: unknown, prefix: string) => {
    if (Array.isArray(value)) {
      out.push([prefix, prefix === 'tools.webSearch.providers' ? value.join(',') : [...value].sort().join(',')])
      return
    }
    if (typeof value === 'object' && value !== null) {
      for (const [key, child] of Object.entries(value)) {
        walk(child, prefix ? `${prefix}.${key}` : key)
      }
      return
    }
    out.push([prefix, value as string | number | boolean])
  }
  walk(settings, '')
  return out
}

export function contextErrors(context: SystemSettings['context']) {
  const errors: SettingsErrors = {}
  for (const key of ['intentTokens','agentTokens'] as const) {
    const value = context[key]
    if (!Number.isInteger(value) || value < 1024 || value > 1048576) errors[key] = '请填写 1024–1048576 的整数'
  }
  for (const group of [['recentPercent', 'summaryPercent', 'factPercent', 'stagePercent', 'episodePercent', 'portraitPercent', 'relationPercent'], ['intentHistoryPercent', 'intentFactPercent', 'intentStylePercent']] as const) {
    const total = group.map(key => context[key]).reduce((a,b) => a+b,0)
    for (const key of group) {
      if (!Number.isInteger(context[key]) || context[key]<0 || context[key]>100) errors[key]='请输入 0–100 的整数'
      else if (total !== 100) errors[group[0]]='此组比例合计应为 100%，当前为 '+total+'%'
    }
  }
  if (!Number.isInteger(context.learningPercent)||context.learningPercent<1||context.learningPercent>100) errors.learningPercent='请输入 1–100 的整数'
  const {compressionTargetPercent: target, compressionThresholdPercent: threshold} = context
  if (!Number.isInteger(threshold) || threshold < 2 || threshold > 95) errors.compressionThresholdPercent = '请输入 2–95 的整数'
  if (!Number.isInteger(target) || target < 1 || target >= threshold) errors.compressionTargetPercent = '目标比例必须为正整数且低于触发比例'
  return errors
}
