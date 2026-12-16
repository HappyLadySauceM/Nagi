import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { IntentConfig } from '../config'

vi.mock('@tanstack/react-router', () => ({
  Link: ({ to, children }: { to: string; children: ReactNode }) => <a href={to}>{children}</a>,
}))

vi.mock('../edit-guard', () => ({
  useEditGuard: () => undefined,
}))

vi.mock('../../accounts/account-context', () => ({
  useAccountContext: () => ({ selectedBotId: 998001 }),
}))

vi.mock('../../../lib/api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../../lib/api/client')>()
  return { ...actual, apiRequest: vi.fn() }
})

const { apiRequest } = await import('../../../lib/api/client')
const mockedRequest = vi.mocked(apiRequest)

function settingsView(overrides: Record<string, unknown> = {}) {
  const settings = {
    Role: { BotName: 'Nagi' },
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
      PermissionDefaults: {},
      WebSearch: { Providers: ['exa', 'keenable', 'parallel'], DeepSeekCredentialSet: false },
    },
  }
  return {
    Settings: settings,
    Defaults: settings,
    Version: 1,
    UpdatedAt: '2026-11-16T00:00:00Z',
    UpdatedBy: 'admin',
    Persisted: true,
    Credentials: { AI: true, Intent: true },
    Providers: ['builtin.reply'],
    ...overrides,
  }
}

function renderConfig() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <IntentConfig />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  mockedRequest.mockReset()
  vi.stubGlobal('ResizeObserver', class {
    observe = vi.fn()
    unobserve = vi.fn()
    disconnect = vi.fn()
  })
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('IntentConfig', () => {
  it('explains the scene engine switch and keeps only meaningful controls', async () => {
    mockedRequest.mockImplementation((path: string) => {
      if (path === '/api/v1/settings') return Promise.resolve(settingsView())
      throw new Error(`unexpected request: ${path}`)
    })
    renderConfig()

    expect(await screen.findByText(/群聊和私聊根据当前消息决定是否回复/)).toBeVisible()
    expect(await screen.findByRole('switch', { name: '回复决策流水线' })).toBeVisible()
    expect(screen.getByText('会话上下文')).toBeVisible()
    expect(screen.getByLabelText('回复上下文')).toHaveValue(262144)
    expect(screen.queryByText('群聊话题续接')).toBeNull()
    expect(screen.queryByLabelText('话题空闲到期')).toBeNull()
    expect(screen.queryByLabelText('群聊话题续接')).toBeNull()
  })

  it('saves context and round-trips the stored intent fields without a Role section', async () => {
    let patchBody: unknown
    mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
      if (path === '/api/v1/settings' && options?.method === 'PATCH') {
        patchBody = options.body
        return Promise.resolve(settingsView({ Version: 2 }))
      }
      if (path === '/api/v1/settings') return Promise.resolve(settingsView())
      throw new Error(`unexpected request: ${path}`)
    })
    renderConfig()

    fireEvent.change(await screen.findByLabelText('回复上下文'), { target: { value: '40960' } })
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))

    await waitFor(() => expect(patchBody).toBeDefined())
    const body = patchBody as { Version: number; Sections: Record<string, Record<string, unknown>> }
    expect(body.Version).toBe(1)
    expect(body.Sections).not.toHaveProperty('Role')
    expect(body.Sections.Context).toEqual({ IntentTokens: 32768, AgentTokens: 40960, CompressionEnabled: true, CompressionThresholdPercent: 70, CompressionTargetPercent: 35, RecentPercent: 45, SummaryPercent: 10, FactPercent: 15, StagePercent: 10, EpisodePercent: 10, PortraitPercent: 6, RelationPercent: 4, IntentHistoryPercent: 80, IntentFactPercent: 15, IntentStylePercent: 5, LearningPercent: 20 })
    expect(body.Sections.Intent).toMatchObject({
      Enabled: true,
    })
    expect(body.Sections.Intent).not.toHaveProperty('Provider')
    expect(body.Sections.Intent).not.toHaveProperty('Endpoint')
    expect(body.Sections.Intent).not.toHaveProperty('Model')
    expect(body.Sections.Intent).not.toHaveProperty('TimeoutSeconds')
    expect(body.Sections.Intent).not.toHaveProperty('ContinuationThreshold')
    expect(body.Sections.Intent).not.toHaveProperty('InterjectionThreshold')
    expect(body.Sections.Intent).not.toHaveProperty('AddressedOtherMax')
    expect(await screen.findByText('配置已保存')).toBeVisible()
  })

  it('blocks saving when the history limit is cleared', async () => {
    mockedRequest.mockImplementation((path: string) => {
      if (path === '/api/v1/settings') return Promise.resolve(settingsView())
      throw new Error(`unexpected request: ${path}`)
    })
    renderConfig()

    fireEvent.change(await screen.findByLabelText('回复上下文'), { target: { value: '' } })
    expect(await screen.findByText('请填写 1024–1048576 的整数')).toBeVisible()
    expect(screen.getByRole('button', { name: '保存配置' })).toBeDisabled()
    expect(mockedRequest.mock.calls.some(([, options]) => options?.method === 'PATCH')).toBe(false)
  })
})
