import type { ReactNode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { DecisionHistoryPage, IntentPage } from '../intent-page'
import { ApiError } from '../../../lib/api/client'

const fixture = vi.hoisted(() => ({ live: vi.fn(), account: vi.fn() }))

const settingsFixture = vi.hoisted(() => {
  const settings = {
    Role: { BotName: 'Nagi' },
    Context: { IntentTokens: 32768, AgentTokens: 262144, CompressionEnabled: true, CompressionThresholdPercent: 70, CompressionTargetPercent: 35, RecentPercent: 45, SummaryPercent: 10, FactPercent: 15, StagePercent: 10, EpisodePercent: 10, PortraitPercent: 6, RelationPercent: 4, IntentHistoryPercent: 80, IntentFactPercent: 15, IntentStylePercent: 5, LearningPercent: 20 },
    AI: { Enabled: true, BaseURL: 'https://llm.example/v1', Model: 'test-model', MaxOutputTokens: 400, GenerationTimeoutSeconds: 25 },
    Intent: {
      Enabled: true, Provider: 'systemone', Endpoint: 'https://api.example/v1/systemone', Model: 'decision-model-preview', TimeoutSeconds: 3,
    },
    Agent: { MaxSteps: 6, MaxToolCalls: 5, MaxRunDurationSeconds: 30, Sending: { MaxMessagesPerRun: 0, MaxCharsPerMessage: 4500, MaxTotalCharsPerRun: 0 } },
    Messages: { RetentionDays: 30 },
    Tools: { TimeoutSeconds: 5, MaxResultBytes: 8192, PermissionDefaults: {}, WebSearch: { Providers: ['exa', 'keenable', 'parallel'], DeepSeekCredentialSet: false } },
  }
  return { Settings: settings, Defaults: settings, Version: 1, UpdatedBy: 'admin', Persisted: true, Credentials: { AI: true, Intent: true }, Providers: [] }
})

vi.mock('../use-live-decisions', () => ({ useLiveDecisions: fixture.live }))

vi.mock('@tanstack/react-router', () => ({
  Link: ({ to, children }: { to: string; children: ReactNode }) => <a href={to}>{children}</a>,
  useNavigate: () => vi.fn(),
  useRouter: () => undefined,
}))

vi.mock('../../accounts/account-context', () => ({
  useAccountContext: fixture.account,
}))

vi.mock('../../settings/models', () => ({
  useModels: () => ({ data: undefined }),
  modelReady: () => false,
}))

vi.mock('../../../lib/api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../../lib/api/client')>()
  return {
    ...actual,
    apiRequest: vi.fn(async (path: string) => {
      if (path === '/api/v1/settings') return settingsFixture
      return { Total: 0, SemanticCalls: 0, SemanticSuccess: 0, Degraded: 0, Replies: 0, Silent: 0, AverageLatencyMS: 0 }
    }),
  }
})

vi.mock('../flow/flow-workbench', () => ({ FlowWorkbench: () => <div>流程工作台</div> }))

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class {
    observe = vi.fn()
    unobserve = vi.fn()
    disconnect = vi.fn()
  })
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  fixture.live.mockReset()
  fixture.account.mockReset()
})

function arrange(view: { rows: ReturnType<typeof row>[]; history: null; next: string } | null, error?: Error) {
  const reset = vi.fn()
  fixture.account.mockReturnValue({ selectedBotId: 1, dbConfigured: true })
  fixture.live.mockReturnValue({ view, error, paging: false, reset, older: vi.fn() })
  return reset
}

function row(id: number, day: number, decision = 'silent') {
  return {
    runId: `run-${id}`, decisionId: id, conversationId: `fixture-group-${id}`,
    startedAt: `2026-11-${day}T08:00:00Z`, state: id ? 'completed' : 'running', decision,
    reason: decision === 'silent' ? 'observe_only' : 'explicit_mention', events: [],
  }
}


it('keeps overview and config tabs after the ruleset workbench was removed', async () => {
  arrange(null)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><IntentPage /></QueryClientProvider>)
  const tabs = screen.getAllByRole('tab')
  expect(tabs.map((tab) => tab.textContent)).toEqual(['运行概览', '识别配置'])
  expect(screen.queryByRole('tab', { name: '参与判断' })).toBeNull()
  expect(screen.queryByRole('tab', { name: '规则管理' })).toBeNull()
  expect(screen.queryByRole('tab', { name: '模拟验证' })).toBeNull()
  expect(screen.queryByRole('tab', { name: '意图提示词' })).toBeNull()
  fireEvent.click(screen.getByRole('tab', { name: '识别配置' }))
  expect(await screen.findByRole('switch', { name: '回复决策流水线' })).toBeVisible()
  client.clear()
})

it('shows recent formal decisions newest first and keeps distinct loading, empty and retry states', async () => {
  arrange(null)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const page = () => <QueryClientProvider client={client}><IntentPage /></QueryClientProvider>
  const { rerender } = render(page())
  expect(screen.getByText('正在读取最近决策…')).toBeVisible()
  const reset = arrange(null, new Error('fixture temporarily unavailable'))
  rerender(page())
  const recent = screen.getByRole('region', { name: '最近决策' })
  expect(within(recent).getByRole('alert')).toHaveTextContent('暂无法读取最近决策')
  fireEvent.click(within(recent).getByRole('button', { name: '重试' }))
  expect(reset).toHaveBeenCalledOnce()
  arrange(null, new ApiError({ kind: 'not-found', endpoint: '/api/v1/intent/live', status: 404, message: 'decision history unavailable' }))
  rerender(page())
  const summary = screen.getByRole('region', { name: '决策摘要' })
  expect(within(summary).getByRole('status')).toHaveTextContent('还没有决策摘要')
  expect(within(summary).getByText('开启决策审计后，完成的判断会汇总在这里。')).toBeVisible()
  expect(within(summary).queryByRole('alert')).toBeNull()
  expect(within(recent).getByRole('status')).toHaveTextContent('还没有决策记录')
  expect(within(recent).queryByRole('alert')).toBeNull()
  arrange({ rows: [], history: null, next: '' })
  rerender(page())
  expect(within(recent).getByText('还没有决策记录')).toBeVisible()
  arrange({ rows: [row(1, 22), row(0, 24, ''), row(2, 23, 'reply')], history: null, next: '' })
  rerender(page())
  const rows = within(recent).getAllByRole('row')
  expect(rows).toHaveLength(3)
  expect(rows[1]).toHaveTextContent('fixture-group-2')
  expect(rows[1]).toHaveTextContent('明确 @ 或引用机器人')
  expect(rows[1]).toHaveTextContent('回复')
  expect(rows[1].querySelector('time')).toHaveAttribute('datetime', '2026-11-23T08:00:00Z')
  expect(rows[2]).toHaveTextContent('fixture-group-1')
  expect(within(recent).getByRole('link', { name: '查看全部' })).toHaveAttribute('href', '/decisions/history')
})

it.each([IntentPage, DecisionHistoryPage])('opens the selected drawer from a row and clears it when authorization is lost', async (Page) => {
  const first = row(1, 22)
  arrange({ rows: [first], history: null, next: '' })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const page = () => <QueryClientProvider client={client}><Page /></QueryClientProvider>
  const { rerender } = render(page())
  const button = screen.getByRole('button', { name: /查看决策 1/ })
  fireEvent.click(within(button.closest('tr')!).getByText('沉默'))
  expect(screen.getByRole('dialog')).toHaveTextContent('决策 #1 · fixture-group-1')
  arrange({ rows: [row(2, 24), first], history: null, next: '' })
  rerender(page())
  expect(screen.getByRole('dialog')).toHaveTextContent('决策 #1 · fixture-group-1')
  arrange({ rows: [], history: null, next: '' })
  rerender(page())
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  expect(screen.queryByText(/fixture-group-1/)).toBeNull()
  client.clear()
})
