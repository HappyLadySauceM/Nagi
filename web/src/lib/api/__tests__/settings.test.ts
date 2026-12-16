import { describe, expect, it } from 'vitest'
import { ApiError } from '../client'
import { toSettings, toSettingsPutBody } from '../adapters/settings'

const SETTINGS = {
  Role: { BotName: 'Nagi', CallNames: { '9007199254740993': '雪团' }, Variables: [{ Name: 'user_name', Value: '小明' }] },
  Context: { IntentTokens: 32768, AgentTokens: 262144, CompressionEnabled: true, CompressionThresholdPercent: 70, CompressionTargetPercent: 35, RecentPercent: 45, SummaryPercent: 10, FactPercent: 15, StagePercent: 10, EpisodePercent: 10, PortraitPercent: 6, RelationPercent: 4, IntentHistoryPercent: 80, IntentFactPercent: 15, IntentStylePercent: 5, LearningPercent: 20 },
  AI: {
    Enabled: true,
    BaseURL: 'https://llm.example/v1',
    Model: 'test-model',
    MaxOutputTokens: 400,
    GenerationTimeoutSeconds: 25,
  },
  Intent: {
    Enabled: true,
    Provider: 'systemone',
    Endpoint: 'https://api.example/v1/systemone',
    Model: 'decision-model-preview',
    TimeoutSeconds: 3,
    BotName: 'legacy-name',
    HistoryLimit: 45,
  },
  Agent: {
    MaxSteps: 6,
    MaxToolCalls: 5,
    MaxRunDurationSeconds: 30,
    Sending: { MaxMessagesPerRun: 0, MaxCharsPerMessage: 4500, MaxTotalCharsPerRun: 0 },
  },
  Messages: { RetentionDays: 30 },
  Tools: {
    TimeoutSeconds: 5,
    MaxResultBytes: 8192,
    PermissionDefaults: { 'qq.reply.current': false },
    WebSearch: { Providers: ['exa', 'keenable', 'parallel'], DeepSeekCredentialSet: false },
  },
}

describe('settings adapter', () => {
  it('reads Role and Context and ignores legacy Intent fields', () => {
    const settings = toSettings(SETTINGS)
    expect(settings.role).toEqual({ botName: 'Nagi', callNames: { '9007199254740993': '雪团' }, variables: [{ name: 'user_name', value: '小明' }] })
    expect(settings.context).toEqual({ intentTokens: 32768, agentTokens: 262144, compressionEnabled: true, compressionThresholdPercent: 70, compressionTargetPercent: 35, recentPercent: 45, summaryPercent: 10, factPercent: 15, stagePercent: 10, episodePercent: 10, portraitPercent: 6, relationPercent: 4, intentHistoryPercent: 80, intentFactPercent: 15, intentStylePercent: 5, learningPercent: 20 })
    expect(settings.intent).not.toHaveProperty('botName')
    expect(settings.intent).not.toHaveProperty('historyLimit')
  })

  it('defaults Variables to an empty list when the section omits them', () => {
    const settings = toSettings({ ...SETTINGS, Role: { BotName: 'Nagi' } })
    expect(settings.role.variables).toEqual([])
    expect(settings.role.callNames).toEqual({})
    expect(toSettingsPutBody(settings, 7)).not.toHaveProperty('Settings.Role.CallNames')
  })

  it('sends Role and Context without legacy Intent fields', () => {
    const body = toSettingsPutBody(toSettings(SETTINGS), 7) as {
      Version: number
      Settings: Record<string, Record<string, unknown>>
    }
    expect(body.Version).toBe(7)
    expect(body.Settings.Role).toEqual({
      BotName: 'Nagi',
      CallNames: { '9007199254740993': '雪团' },
      Variables: [{ Name: 'user_name', Value: '小明' }],
    })
    expect(body.Settings.Context).toEqual({ IntentTokens: 32768, AgentTokens: 262144, CompressionEnabled: true, CompressionThresholdPercent: 70, CompressionTargetPercent: 35, RecentPercent: 45, SummaryPercent: 10, FactPercent: 15, StagePercent: 10, EpisodePercent: 10, PortraitPercent: 6, RelationPercent: 4, IntentHistoryPercent: 80, IntentFactPercent: 15, IntentStylePercent: 5, LearningPercent: 20 })
    expect(body.Settings.Intent).not.toHaveProperty('BotName')
    expect(body.Settings.Intent).not.toHaveProperty('HistoryLimit')
  })

  it('round-trips the native Decisions protocol in intent settings', () => {
    const intent = {
      Enabled: true,
      Provider: 'openai-decisions',
      Endpoint: 'https://api.openai.com/v1/decisions',
      Model: 'gpt-6-luna',
      TimeoutSeconds: 3,
    }
    const settings = toSettings({ ...SETTINGS, Intent: intent })
    expect(settings.intent.provider).toBe('openai-decisions')
    expect(toSettingsPutBody(settings, 7)).toHaveProperty('Settings.Intent', intent)
  })

  it('rejects a variable whose name or value is not a string', () => {
    const broken = {
      ...SETTINGS,
      Role: { BotName: 'Nagi', Variables: [{ Name: 'user_name', Value: 42 }] },
    }
    expect(() => toSettings(broken)).toThrowError(ApiError)
  })

  it('rejects a payload without the Role section', () => {
    const { Role: _role, ...withoutRole } = SETTINGS
    expect(() => toSettings(withoutRole)).toThrowError(ApiError)
  })
})