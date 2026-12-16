import type {
  SettingsAgent,
  SettingsAI,
  SettingsContext,
  SettingsIntent,
  SettingsLangfuse,
  SettingsMessages,
  SettingsPromptVariable,
  SettingsRole,
  SettingsTools,
  SystemSettings,
  SystemSettingsView,
} from '../contracts'
import {
  asArray,
  asRecord,
  contractError,
  readBoolean,
  readNumber,
  readOptionalTime,
  readString,
} from './guard'

const SETTINGS_ENDPOINT = '/api/v1/settings'

/**
 * Parses the settings view. Every field is validated: a missing number would
 * otherwise silently become NaN in the form and be rejected only on save.
 * 解析配置视图。每个字段都会被校验：否则缺失的数字会在表单里变成 NaN，
 * 直到保存时才被后端拒绝。
 */
export function toSettingsView(raw: unknown): SystemSettingsView {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'view')
  const credentials = asRecord(record.Credentials, SETTINGS_ENDPOINT, 'Credentials')
  return {
    settings: toSettings(record.Settings),
    defaults: toSettings(record.Defaults),
    version: readNumber(record, 'Version', SETTINGS_ENDPOINT),
    updatedAt: readOptionalTime(record, 'UpdatedAt', SETTINGS_ENDPOINT),
    updatedBy: readString(record, 'UpdatedBy', SETTINGS_ENDPOINT, ''),
    persisted: readBoolean(record, 'Persisted', SETTINGS_ENDPOINT, false),
    credentials: {
      ai: readBoolean(credentials, 'AI', SETTINGS_ENDPOINT, false),
      intent: readBoolean(credentials, 'Intent', SETTINGS_ENDPOINT, false),
    },
    providers: asArray(record.Providers, SETTINGS_ENDPOINT, 'Providers').map((provider) => {
      if (typeof provider !== 'string') {
        throw contractError(SETTINGS_ENDPOINT, 'Providers 含非字符串项')
      }
      return provider
    }),
  }
}

/** Parses the whole settings model; shared by the current and default values. */
export function toSettings(raw: unknown): SystemSettings {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Settings')
  return {
    role: toRole(record.Role),
    context: toContext(record.Context),
    ai: toAI(record.AI),
    intent: toIntent(record.Intent),
    agent: toAgent(record.Agent),
    messages: toMessages(record.Messages),
    tools: toTools(record.Tools),
    ...(record.Langfuse == null ? {} : { langfuse: toLangfuse(record.Langfuse) }),
  }
}

function toPromptVariables(raw: unknown): SettingsPromptVariable[] {
  if (raw === undefined || raw === null) {
    return []
  }
  return asArray(raw, SETTINGS_ENDPOINT, 'Role.Variables').map((entry) => {
    const record = asRecord(entry, SETTINGS_ENDPOINT, 'Role.Variables item')
    return {
      name: readString(record, 'Name', SETTINGS_ENDPOINT),
      value: readString(record, 'Value', SETTINGS_ENDPOINT),
    }
  })
}

function toCallNames(raw: unknown): Record<string, string> {
  if (raw === undefined || raw === null) {
    return {}
  }
  const bindings = asRecord(raw, SETTINGS_ENDPOINT, 'Role.CallNames')
  return Object.fromEntries(Object.entries(bindings).map(([botID, name]) => {
    if (typeof name !== 'string') {
      throw contractError(SETTINGS_ENDPOINT, 'Role.CallNames 含无效绑定')
    }
    return [botID, name]
  }))
}

function toRole(raw: unknown): SettingsRole {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Role')
  return {
    botName: readString(record, 'BotName', SETTINGS_ENDPOINT, ''),
    callNames: toCallNames(record.CallNames),
    variables: toPromptVariables(record.Variables),
  }
}

export function contextPayload(context: SettingsContext) {
  return {
    IntentTokens: context.intentTokens,
    AgentTokens: context.agentTokens,
    CompressionEnabled: context.compressionEnabled,
    CompressionThresholdPercent: context.compressionThresholdPercent,
    CompressionTargetPercent: context.compressionTargetPercent,
    RecentPercent: context.recentPercent,
    SummaryPercent: context.summaryPercent,
    FactPercent: context.factPercent,
    StagePercent: context.stagePercent,
    EpisodePercent: context.episodePercent,
    PortraitPercent: context.portraitPercent,
    RelationPercent: context.relationPercent,
    IntentHistoryPercent: context.intentHistoryPercent,
    IntentFactPercent: context.intentFactPercent,
    IntentStylePercent: context.intentStylePercent,
    LearningPercent: context.learningPercent,
  }
}

function toContext(raw: unknown): SettingsContext {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Context')
  return {
    intentTokens: readNumber(record, 'IntentTokens', SETTINGS_ENDPOINT),
    agentTokens: readNumber(record, 'AgentTokens', SETTINGS_ENDPOINT),
    compressionEnabled: readBoolean(record, 'CompressionEnabled', SETTINGS_ENDPOINT),
    compressionThresholdPercent: readNumber(record, 'CompressionThresholdPercent', SETTINGS_ENDPOINT),
    compressionTargetPercent: readNumber(record, 'CompressionTargetPercent', SETTINGS_ENDPOINT),
    recentPercent: readNumber(record, 'RecentPercent', SETTINGS_ENDPOINT),
    summaryPercent: readNumber(record, 'SummaryPercent', SETTINGS_ENDPOINT),
    factPercent: readNumber(record, 'FactPercent', SETTINGS_ENDPOINT),
    stagePercent: readNumber(record, 'StagePercent', SETTINGS_ENDPOINT),
    episodePercent: readNumber(record, 'EpisodePercent', SETTINGS_ENDPOINT),
    portraitPercent: readNumber(record, 'PortraitPercent', SETTINGS_ENDPOINT),
    relationPercent: readNumber(record, 'RelationPercent', SETTINGS_ENDPOINT),
    intentHistoryPercent: readNumber(record, 'IntentHistoryPercent', SETTINGS_ENDPOINT),
    intentFactPercent: readNumber(record, 'IntentFactPercent', SETTINGS_ENDPOINT),
    intentStylePercent: readNumber(record, 'IntentStylePercent', SETTINGS_ENDPOINT),
    learningPercent: readNumber(record, 'LearningPercent', SETTINGS_ENDPOINT),
  }
}

function toAI(raw: unknown): SettingsAI {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'AI')
  return {
    enabled: readBoolean(record, 'Enabled', SETTINGS_ENDPOINT),
    baseURL: readString(record, 'BaseURL', SETTINGS_ENDPOINT, ''),
    model: readString(record, 'Model', SETTINGS_ENDPOINT, ''),
    maxOutputTokens: readNumber(record, 'MaxOutputTokens', SETTINGS_ENDPOINT),
    generationTimeoutSeconds: readNumber(record, 'GenerationTimeoutSeconds', SETTINGS_ENDPOINT),
  }
}

function toIntent(raw: unknown): SettingsIntent {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Intent')
  const provider = readString(record, 'Provider', SETTINGS_ENDPOINT, '')
  return {
    enabled: readBoolean(record, 'Enabled', SETTINGS_ENDPOINT),
    provider:
      provider === 'systemone' || provider === 'openai' || provider === 'openai-decisions'
        ? provider
        : '',
    endpoint: readString(record, 'Endpoint', SETTINGS_ENDPOINT, ''),
    model: readString(record, 'Model', SETTINGS_ENDPOINT, ''),
    timeoutSeconds: readNumber(record, 'TimeoutSeconds', SETTINGS_ENDPOINT),
  }
}

function toAgent(raw: unknown): SettingsAgent {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Agent')
  const sending = asRecord(record.Sending, SETTINGS_ENDPOINT, 'Sending')
  return {
    maxSteps: readNumber(record, 'MaxSteps', SETTINGS_ENDPOINT),
    maxToolCalls: readNumber(record, 'MaxToolCalls', SETTINGS_ENDPOINT),
    maxRunDurationSeconds: readNumber(record, 'MaxRunDurationSeconds', SETTINGS_ENDPOINT),
    sending: {
      maxMessagesPerRun: readNumber(sending, 'MaxMessagesPerRun', SETTINGS_ENDPOINT),
      maxCharsPerMessage: readNumber(sending, 'MaxCharsPerMessage', SETTINGS_ENDPOINT),
      maxTotalCharsPerRun: readNumber(sending, 'MaxTotalCharsPerRun', SETTINGS_ENDPOINT),
    },
  }
}

function toLangfuse(raw: unknown): SettingsLangfuse {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Langfuse')
  return {
    enabled: readBoolean(record, 'Enabled', SETTINGS_ENDPOINT),
    baseURL: readString(record, 'BaseURL', SETTINGS_ENDPOINT, ''),
    publicKey: readString(record, 'PublicKey', SETTINGS_ENDPOINT, ''),
    exportRawContent: readBoolean(record, 'ExportRawContent', SETTINGS_ENDPOINT, false),
    secretKeyConfigured: readBoolean(record, 'SecretKeyConfigured', SETTINGS_ENDPOINT),
  }
}

function toMessages(raw: unknown): SettingsMessages {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Messages')
  return {
    retentionDays: readNumber(record, 'RetentionDays', SETTINGS_ENDPOINT),
  }
}

function toTools(raw: unknown): SettingsTools {
  const record = asRecord(raw, SETTINGS_ENDPOINT, 'Tools')
  const defaults = asRecord(record.PermissionDefaults, SETTINGS_ENDPOINT, 'PermissionDefaults')
  const permissionDefaults: Record<string, boolean> = {}
  for (const [key, value] of Object.entries(defaults)) {
    if (typeof value !== 'boolean') {
      throw contractError(SETTINGS_ENDPOINT, `PermissionDefaults.${key} 不是布尔值`)
    }
    permissionDefaults[key] = value
  }
  const webSearch = asRecord(record.WebSearch, SETTINGS_ENDPOINT, 'Tools.WebSearch')
  return {
    timeoutSeconds: readNumber(record, 'TimeoutSeconds', SETTINGS_ENDPOINT),
    maxResultBytes: readNumber(record, 'MaxResultBytes', SETTINGS_ENDPOINT),
    permissionDefaults,
    webSearch: {
      providers: asArray(webSearch.Providers, SETTINGS_ENDPOINT, 'Tools.WebSearch.Providers').map((provider) => {
        if (typeof provider !== 'string') {
          throw contractError(SETTINGS_ENDPOINT, 'Tools.WebSearch.Providers 含非字符串项')
        }
        return provider
      }),
      deepSeekCredentialSet: readBoolean(webSearch, 'DeepSeekCredentialSet', SETTINGS_ENDPOINT),
      searxngBaseURL: readString(webSearch, 'SearXNGBaseURL', SETTINGS_ENDPOINT, ''),
    },
  }
}

/**
 * Serialises the draft back to the backend's PascalCase shape, including the
 * revision the edit was based on so a concurrent save returns 409.
 * 把草稿序列化回后端的 PascalCase 结构，并带上编辑所基于的修订号，
 * 并发保存因此会返回 409。
 */
export function toSettingsPutBody(
  settings: SystemSettings,
  version: number,
  credential?: string | null,
  langfuseSecret?: string | null,
): unknown {
  return {
    Version: version,
    ...(credential === null ? { ClearWebSearchCredential: true } : credential ? { WebSearchCredential: credential } : {}),
    ...(langfuseSecret === null ? { ClearLangfuseSecretKey: true }
      : langfuseSecret ? { LangfuseSecretKey: langfuseSecret } : {}),
    Settings: {
      ...(settings.langfuse ? {
        Langfuse: {
          Enabled: settings.langfuse.enabled,
          ExportRawContent: settings.langfuse.exportRawContent,
          BaseURL: settings.langfuse.baseURL.trim(),
          PublicKey: settings.langfuse.publicKey.trim(),
        },
      } : {}),
      Role: {
        BotName: settings.role.botName,
        ...(Object.keys(settings.role.callNames).length > 0 ? { CallNames: settings.role.callNames } : {}),
        Variables: settings.role.variables.map((variable) => ({
          Name: variable.name,
          Value: variable.value,
        })),
      },
      Context: contextPayload(settings.context),
      AI: {
        Enabled: settings.ai.enabled,
        BaseURL: settings.ai.baseURL,
        Model: settings.ai.model,
        MaxOutputTokens: settings.ai.maxOutputTokens,
        GenerationTimeoutSeconds: settings.ai.generationTimeoutSeconds,
      },
      Intent: {
        Enabled: settings.intent.enabled,
        Provider: settings.intent.provider,
        Endpoint: settings.intent.endpoint,
        Model: settings.intent.model,
        TimeoutSeconds: settings.intent.timeoutSeconds,
      },
      Agent: {
        MaxSteps: settings.agent.maxSteps,
        MaxToolCalls: settings.agent.maxToolCalls,
        MaxRunDurationSeconds: settings.agent.maxRunDurationSeconds,
        Sending: {
          MaxMessagesPerRun: settings.agent.sending.maxMessagesPerRun,
          MaxCharsPerMessage: settings.agent.sending.maxCharsPerMessage,
          MaxTotalCharsPerRun: settings.agent.sending.maxTotalCharsPerRun,
        },
      },
      Messages: {
        RetentionDays: settings.messages.retentionDays,
      },
      Tools: {
        TimeoutSeconds: settings.tools.timeoutSeconds,
        MaxResultBytes: settings.tools.maxResultBytes,
        PermissionDefaults: settings.tools.permissionDefaults,
        WebSearch: {
          Providers: settings.tools.webSearch.providers,
          DeepSeekCredentialSet: settings.tools.webSearch.deepSeekCredentialSet,
          SearXNGBaseURL: settings.tools.webSearch.searxngBaseURL,
        },
      },
    },
  }
}
