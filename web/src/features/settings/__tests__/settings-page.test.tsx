import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../../lib/api/client'
import { McpAccessSection } from '../components/mcp-access-section'
import { LangfusePage, SettingsPage } from '../settings-page'

vi.mock('../../../lib/api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../../lib/api/client')>()
  return { ...actual, apiRequest: vi.fn() }
})

const { apiRequest } = await import('../../../lib/api/client')
const mockedRequest = vi.mocked(apiRequest)

function settingsView(overrides: Record<string, unknown> = {}) {
  const settings = {
    Role: {
      BotName: 'Nagi',
    },
    Context: {
      IntentTokens: 32768, AgentTokens: 262144, CompressionEnabled: true, CompressionThresholdPercent: 70, CompressionTargetPercent: 35, RecentPercent: 45, SummaryPercent: 10, FactPercent: 15, StagePercent: 10, EpisodePercent: 10, PortraitPercent: 6, RelationPercent: 4, IntentHistoryPercent: 80, IntentFactPercent: 15, IntentStylePercent: 5, LearningPercent: 20,
    },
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
    UpdatedAt: '2026-10-30T11:20:00Z',
    UpdatedBy: 'admin',
    Persisted: true,
    Credentials: { AI: true, Intent: true },
    Providers: ['builtin.reply', 'builtin.time'],
    ...overrides,
  }
}

const toolsCatalog = {
  Providers: ['builtin.reply', 'builtin.time'],
  Tools: [
    {
      ID: 'qq.send_current',
      Provider: 'builtin.reply',
      Description: '发送',
      Category: 'reply',
      ScopeKinds: ['group'],
      RiskLevel: 'write',
      ReadOnly: false,
      SideEffect: true,
      Permission: 'qq.reply.current',
      DefaultGranted: false,
      Applicable: true,
      UnavailableReason: '',
    },
  ],
  Permissions: [{ ID: 'qq.reply.current', Tools: ['qq.send_current'], DefaultGranted: false }],
}

function renderPage(client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  }), Page = SettingsPage) {
  return render(
    <QueryClientProvider client={client}>
      <Page />
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  mockedRequest.mockReset()
})

describe('SettingsPage', () => {
  it('sets and clears the optional intent image model without changing other defaults', async () => {
    const candidate = {
      ID: 'image', Name: '图片模型', Usage: 'generation', Protocol: 'openai', Images: true,
      Version: 3, VerifiedVersion: 3, VerifiedAt: '2026-12-01T00:00:00Z',
    }
    const profiles = [
      candidate,
      { ...candidate, ID: 'text', Name: '文本模型', Images: false },
      { ...candidate, ID: 'stale', Name: '待验证模型', VerifiedVersion: 2 },
      { ...candidate, ID: 'invalid-protocol', Name: '非兼容模型', Protocol: 'systemone' },
      { ...candidate, ID: 'intent', Name: '判断模型', Usage: 'intent' },
    ]
    const original = { generation: 'text', intent: 'intent' }
    let defaults: Record<string, string> = original
    let version = 5
    const writes: unknown[] = []
    mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
      if (path === '/api/v1/models') {
        if (options?.method === 'PATCH') {
          writes.push(options.body)
          const { Defaults } = options.body as { Defaults: Record<string, string> }
          defaults = { ...defaults, ...Defaults }
          version++
        }
        return Promise.resolve({
          Catalog: { Profiles: profiles, Defaults: defaults, Selections: {}, HasBilibiliCredential: false },
          Version: version,
        })
      }
      if (path.startsWith('/api/v1/tools')) return Promise.resolve(toolsCatalog)
      return Promise.resolve(settingsView())
    })
    renderPage()

    const control = await screen.findByRole('combobox', { name: '意图图片说明模型' })
    expect(control).toHaveValue('')
    expect(within(control).getAllByRole('option').map((option) => option.textContent)).toEqual(['未配置', '图片模型'])
    fireEvent.change(control, { target: { value: 'image' } })
    await waitFor(() => expect(control).toHaveValue('image'))
    fireEvent.change(control, { target: { value: '' } })
    await waitFor(() => expect(control).toHaveValue(''))
    expect(writes).toEqual([
      { Defaults: { intent_image: 'image' }, Version: 5 },
      { Defaults: { intent_image: '' }, Version: 6 },
    ])
    expect(screen.getByRole('combobox', { name: '默认意图模型' })).toHaveValue('intent')
    expect(screen.getByRole('combobox', { name: '默认生成模型' })).toHaveValue('text')
  })

  it('renders every section and counts unsaved changes', async () => {
    // 渲染三个分区，并统计未保存的改动。
    mockedRequest.mockImplementation((path: string) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      return Promise.resolve(settingsView())
    })
    renderPage()

    expect((await screen.findAllByText('模型配置')).length).toBeGreaterThan(0)
    // The label appears in both the section nav and the card title.
    // 该文案同时出现在分区导航与卡片标题中。
    expect(screen.getAllByText('消息与留存').length).toBeGreaterThan(0)
    expect(screen.getAllByText('工具与能力').length).toBeGreaterThan(0)
    // The permission defaults card was removed from the console.
    // 权限默认值卡片已从控制台移除。
    expect(screen.queryByText('权限默认值')).toBeNull()
    expect(screen.getByText('已是最新配置')).toBeInTheDocument()

    fireEvent.change(await screen.findByLabelText('最大推理步数'),{target:{value:'7'}})
    expect(await screen.findByText('有 1 项未保存')).toBeInTheDocument()
  })

  it('saves the draft and adopts the stored revision', async () => {
    // 保存后采用服务端修订号，未保存提示消失。
    let putBody: unknown
    mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      if (options?.method === 'PUT') {
        putBody = options.body
        return Promise.resolve(settingsView({ Version: 2 }))
      }
      return Promise.resolve(settingsView())
    })
    renderPage()

    fireEvent.change(await screen.findByLabelText('最大推理步数'),{target:{value:'7'}})
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))

    await waitFor(() => expect(screen.getByText('配置已保存，立即生效')).toBeInTheDocument())
    expect(putBody).toMatchObject({ Version: 1 })
    expect(screen.getByText('已是最新配置')).toBeInTheDocument()
  })

  it('preserves API-managed call names through unrelated edits and saves', async () => {
    const initial = settingsView()
    const callNames = { '1': '\uFEFF', '10': '墨团' }
    let stored = { ...initial, Settings: { ...initial.Settings, Role: { ...initial.Settings.Role, CallNames: callNames } } }
    const puts: unknown[] = []
    mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
      if (path === '/api/v1/models') {
        return Promise.resolve({ Catalog: { Profiles: [], Defaults: {}, Selections: {}, HasBilibiliCredential: false }, Version: 1 })
      }
      if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      if (options?.method === 'PUT') {
        const body = options.body as { Settings: typeof stored.Settings; Version: number }
        puts.push(body)
        stored = { ...stored, Settings: body.Settings, Version: body.Version + 1 }
      }
      return Promise.resolve(stored)
    })
    renderPage()

    for (const [index, steps] of [7, 8].entries()) {
      fireEvent.change(await screen.findByLabelText('最大推理步数'), { target: { value: String(steps) } })
      fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
      await waitFor(() => expect(screen.getByText('已是最新配置')).toBeInTheDocument())
      expect(puts[index]).toMatchObject({ Version: index + 1, Settings: {
        Role: { CallNames: callNames }, Agent: { MaxSteps: steps },
      } })
    }
  })

  it('shows a conflict without discarding the draft', async () => {
    // 版本冲突提示刷新，草稿保持不变。
    mockedRequest.mockImplementation((path: string, options?: { method?: string }) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      if (options?.method === 'PUT') {
        return Promise.reject(
          new ApiError({ kind: 'conflict', endpoint: '/api/v1/settings', message: '配置已被其他页面修改' }),
        )
      }
      return Promise.resolve(settingsView())
    })
    renderPage()

    fireEvent.change(await screen.findByLabelText('最大推理步数'),{target:{value:'7'}})
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))

    expect(
      await screen.findByText('配置已被其他页面修改，请刷新后重试'),
    ).toBeInTheDocument()
    expect(screen.getByText('有 1 项未保存')).toBeInTheDocument()
  })

  it('blocks saving while a field is invalid', async () => {
    // 非法输入立即标红，保存按钮保持禁用。
    mockedRequest.mockImplementation((path: string) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      return Promise.resolve(settingsView())
    })
    renderPage()

    const steps = await screen.findByLabelText('最大推理步数')
    fireEvent.change(steps, { target: { value: '' } })

    expect(await screen.findByText('取值范围 1-50')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '保存配置' })).toBeDisabled()
  })

  it('does not list registered tool providers on the settings page', async () => {
    mockedRequest.mockImplementation((path: string) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      return Promise.resolve(settingsView())
    })
    renderPage()

    expect(await screen.findByRole('switch', { name: 'Exa' })).toBeChecked()
    expect(screen.queryByText('已注册的提供方')).toBeNull()
    expect(screen.queryByText('builtin.reply')).toBeNull()
  })

  it('blames an old binary, not the database, when the route is missing', async () => {
    // 404 未注册表示旧二进制/未重启，页面不能再说「需要数据库」。
    mockedRequest.mockImplementation((path: string) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      return Promise.reject(
        new ApiError({
          kind: 'not-found',
          endpoint: '/api/v1/settings',
          status: 404,
          message: '该接口未注册',
          detail: 'unregistered',
        }),
      )
    })
    renderPage()

    expect(await screen.findByText('后端没有 /api/v1/settings 接口')).toBeInTheDocument()
    expect(screen.getByText(/旧版本二进制/)).toBeInTheDocument()
    expect(screen.queryByText(/系统配置需要数据库/)).toBeNull()
  })

  it('asks for a database only when the endpoint reports 503', async () => {
    // 503 才提示填写 database.dsn。
    mockedRequest.mockImplementation((path: string) => {
      if (path==='/api/v1/models') return Promise.resolve({Catalog:{Profiles:[],Defaults:{},Selections:{},HasBilibiliCredential:false},Version:1})
 if (path.startsWith('/api/v1/tools')) {
        return Promise.resolve(toolsCatalog)
      }
      return Promise.reject(
        new ApiError({
          kind: 'unavailable',
          endpoint: '/api/v1/settings',
          status: 503,
          message: 'database not configured',
        }),
      )
    })
    renderPage()

    expect(await screen.findByText('系统配置需要数据库')).toBeInTheDocument()
    expect(screen.getByText(/database\.dsn/)).toBeInTheDocument()
  })
})

it('preserves unsaved settings when an independent model credential is saved', async () => {
  let version = 1
  let savedSettingsVersion: unknown
  mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
    if (path === '/api/v1/models') {
      if (options?.method === 'PATCH') version = 2
      return Promise.resolve({ Catalog: { Profiles: [], Defaults: {}, Selections: {}, HasBilibiliCredential: version === 2 }, Version: version })
    }
    if (path.startsWith('/api/v1/tools')) return Promise.resolve(toolsCatalog)
    if (options?.method === 'PUT') {
      savedSettingsVersion = (options.body as { Version: number }).Version
      return Promise.reject(new ApiError({ kind: 'conflict', endpoint: path, message: 'configuration changed' }))
    }
    return Promise.resolve(settingsView({ Version: version }))
  })
  renderPage()
  const enabled = await screen.findByLabelText('最大推理步数')
  fireEvent.change(enabled,{target:{value:'7'}})
  fireEvent.change(screen.getByLabelText('B站 Cookie'), { target: { value: 'test-cookie' } })
  fireEvent.click(screen.getByRole('button', { name: '保存站点凭证' }))
  await screen.findByText('B 站登录凭证 · 已配置')
  expect(enabled).toHaveValue(7)
  expect(screen.getByText('有 1 项未保存')).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
  await screen.findByText('配置已被其他页面修改，请刷新后重试')
  expect(savedSettingsVersion).toBe(1)
  expect(enabled).toHaveValue(7)
})

function mockSearchSettings(credentialSet = false) {
  const initial = settingsView()
  let stored = {
    ...initial,
    Settings: {
      ...initial.Settings,
      Tools: { ...initial.Settings.Tools, WebSearch: { ...initial.Settings.Tools.WebSearch, DeepSeekCredentialSet: credentialSet } },
    },
  }
  const puts: Array<{ Version: number; Settings: typeof stored.Settings; WebSearchCredential?: string; ClearWebSearchCredential?: true }> = []
  mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
    if (path === '/api/v1/models') {
      return Promise.resolve({ Catalog: { Profiles: [], Defaults: {}, Selections: {}, HasBilibiliCredential: false }, Version: 1 })
    }
    if (path.endsWith('/reset')) {
      credentialSet = stored.Settings.Tools.WebSearch.DeepSeekCredentialSet
      stored = {
        ...initial,
        Settings: {
          ...initial.Settings,
          Tools: { ...initial.Settings.Tools, WebSearch: { ...initial.Settings.Tools.WebSearch, DeepSeekCredentialSet: credentialSet } },
        },
        Version: stored.Version + 1,
      }
    }
    if (options?.method === 'PUT') {
      const body = options.body as (typeof puts)[number]
      puts.push(body)
      const search = body.Settings.Tools.WebSearch
      stored = {
        ...stored,
        Version: body.Version + 1,
        Settings: {
          ...body.Settings,
          Tools: {
            ...body.Settings.Tools,
            WebSearch: {
              ...search,
              DeepSeekCredentialSet: !body.ClearWebSearchCredential
                && (Boolean(body.WebSearchCredential) || stored.Settings.Tools.WebSearch.DeepSeekCredentialSet),
            },
          },
        },
      }
    }
    return Promise.resolve(stored)
  })
  return puts
}

it('preserves search priority through a reorder-only save and blocks an empty route', async () => {
  const puts = mockSearchSettings()
  renderPage()
  const services = within(await screen.findByRole('group', { name: '联网搜索服务' }))
  const save = screen.getByRole('button', { name: '保存配置' })
  expect(services.getByRole('switch', { name: 'DeepSeek' })).not.toBeChecked()
  expect(services.getByText(/按次收费/)).toBeVisible()
  expect(services.getByText(/检索词会发送/)).toBeVisible()
  fireEvent.click(services.getByRole('button', { name: '上移 Parallel' }))
  expect(screen.getByText('有 1 项未保存')).toBeVisible()
  fireEvent.click(save)
  await screen.findByText('已是最新配置')
  expect(puts[0].Settings.Tools.WebSearch.Providers).toEqual(['exa', 'parallel', 'keenable'])
  expect(puts[0]).not.toHaveProperty('WebSearchCredential')
  expect(puts[0]).not.toHaveProperty('ClearWebSearchCredential')

  for (const name of ['Exa', 'Parallel', 'Keenable']) fireEvent.click(services.getByRole('switch', { name }))
  expect(services.getByRole('alert')).toHaveTextContent('至少启用一个搜索服务')
  expect(save).toBeDisabled()
  fireEvent.click(services.getByRole('switch', { name: 'Keenable' }))
  fireEvent.click(save)
  await screen.findByText('已是最新配置')
  expect(puts[1].Settings.Tools.WebSearch.Providers).toEqual(['keenable'])
})

it('requires a key when opting into DeepSeek and sends the write-only key outside settings', async () => {
  const puts = mockSearchSettings()
  const client = new QueryClient()
  renderPage(client)
  const key = await screen.findByLabelText('DeepSeek API 密钥')
  const service = screen.getByRole('switch', { name: 'DeepSeek' })
  const save = screen.getByRole('button', { name: '保存配置' })
  expect(key).toHaveAttribute('type', 'password')
  expect(key).toHaveValue('')
  fireEvent.click(service)
  expect(screen.getByText('启用 DeepSeek 前请填写 API 密钥')).toBeVisible()
  expect(save).toBeDisabled()
  fireEvent.change(key, { target: { value: ' test-search-key ' } })
  fireEvent.click(save)
  await screen.findByText('密钥已保存，留空会保留现有密钥。')
  expect(key).toHaveValue('')
  expect(puts[0]).toMatchObject({
    WebSearchCredential: 'test-search-key',
    Settings: { Tools: { WebSearch: { Providers: ['exa', 'keenable', 'parallel', 'deepseek'] } } },
  })
  expect(puts[0]).not.toHaveProperty('ClearWebSearchCredential')
  expect(JSON.stringify(client.getMutationCache().getAll()[0].state.variables)).not.toContain('test-search-key')
  expect(JSON.stringify(client.getQueryCache().getAll().map((query) => query.state.data))).not.toContain('test-search-key')

  fireEvent.click(service)
  fireEvent.click(save)
  await screen.findByText('已是最新配置')
  expect(puts[1]).not.toHaveProperty('WebSearchCredential')
  expect(puts[1]).not.toHaveProperty('ClearWebSearchCredential')
  expect(screen.getByText('密钥已保存，留空会保留现有密钥。')).toBeVisible()
})

it('uses a saved key, forgets unsaved replacements, and removes the key only when explicitly requested', async () => {
  const puts = mockSearchSettings(true)
  renderPage()
  const key = await screen.findByLabelText('DeepSeek API 密钥')
  const service = screen.getByRole('switch', { name: 'DeepSeek' })
  const save = screen.getByRole('button', { name: '保存配置' })
  const remove = () => screen.getByRole('button', { name: '移除 DeepSeek 密钥' })
  expect(key).toHaveValue('')
  fireEvent.click(service)
  expect(remove()).toBeDisabled()
  expect(save).toBeEnabled()
  fireEvent.click(screen.getByRole('button', { name: '放弃修改' }))

  fireEvent.change(key, { target: { value: 'discard-this-key' } })
  expect(screen.getByText('有 1 项未保存')).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: '放弃修改' }))
  expect(key).toHaveValue('')

  fireEvent.change(key, { target: { value: 'reset-this-key' } })
  fireEvent.click(screen.getByRole('button', { name: '恢复默认' }))
  const dialog = await screen.findByRole('alertdialog')
  fireEvent.click(within(dialog).getByRole('button', { name: '恢复默认' }))
  await screen.findByText('已恢复配置文件默认值')
  expect(key).toHaveValue('')
  expect(puts).toHaveLength(0)

  fireEvent.click(remove())
  expect(key).toBeDisabled()
  fireEvent.click(service)
  expect(save).toBeDisabled()
  fireEvent.click(service)
  fireEvent.click(save)
  await screen.findByText('尚未保存密钥。')
  expect(puts[0]).toMatchObject({ ClearWebSearchCredential: true })
  expect(puts[0].Settings.Tools.WebSearch.Providers).not.toContain('deepseek')
  expect(puts[0]).not.toHaveProperty('WebSearchCredential')
  expect(key).toHaveValue('')
})


it('preserves inherited tracing during unrelated saves', async () => {
  const puts = mockSearchSettings()
  renderPage()
  await screen.findByLabelText('最大推理步数')
  expect(screen.queryByRole('switch', { name: '启用 Langfuse 追踪' })).toBeNull()
  expect(screen.queryByText('新建客户端')).toBeNull()
  expect(screen.queryByText('沿用服务端配置')).toBeNull()
  expect(screen.queryByRole('button', { name: '停用继承的追踪' })).toBeNull()
  fireEvent.change(screen.getByLabelText('最大推理步数'), { target: { value: '7' } })
  fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
  await screen.findByText('已是最新配置')
  expect(puts[0].Settings).not.toHaveProperty('Langfuse')
})

it('keeps raw tracing off for older settings and reloads an explicitly saved opt-in', async () => {
  const initial = settingsView()
  const tracing = { Enabled: true, BaseURL: 'https://tracing.example.org', PublicKey: 'fixture-public', SecretKeyConfigured: true }
  let stored = settingsView({ Settings: { ...initial.Settings, Langfuse: tracing } })
  mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
    if (path === '/api/v1/models') {
      return Promise.resolve({ Catalog: { Profiles: [], Defaults: {}, Selections: {} }, Version: 1 })
    }
    if (options?.method === 'PUT') {
      expect(options.body).toMatchObject({ Version: 1, Settings: { Langfuse: { ExportRawContent: true, Environment: 'dev-nagi' } } })
      const body = options.body as { Settings: typeof initial.Settings & { Langfuse: { ExportRawContent: boolean } } }
      stored = settingsView({ Version: 2, Settings: { ...body.Settings, Langfuse: { ...tracing, ...body.Settings.Langfuse } } })
    }
    return Promise.resolve(stored)
  })
  const rendered = renderPage(undefined, LangfusePage)
  const optIn = await screen.findByRole('switch', { name: '上传消息和工具调用正文' })
  const save = screen.getByRole('button', { name: '保存配置' })
  expect(optIn).not.toBeChecked()
  expect(save).toBeDisabled()
  fireEvent.change(screen.getByLabelText('追踪环境'), { target: { value: 'dev-nagi' } })
  fireEvent.click(optIn)
  fireEvent.click(save)
  expect(await screen.findByText('配置已保存，立即生效')).toBeVisible()
  rendered.unmount()
  renderPage(undefined, LangfusePage)
  expect(await screen.findByRole('switch', { name: '上传消息和工具调用正文' })).toBeChecked()
  expect(screen.getByLabelText('追踪环境')).toHaveValue('dev-nagi')
  expect(screen.getByRole('button', { name: '保存配置' })).toBeDisabled()
})

it('writes the tracing secret once and keeps it out of the caches and displayed values', async () => {
  const initial = settingsView()
  const puts: unknown[] = []
  const client = new QueryClient()
  let stored = initial
  mockedRequest.mockImplementation((path: string, options?: { method?: string; body?: unknown }) => {
    if (path === '/api/v1/models') {
      return Promise.resolve({ Catalog: { Profiles: [], Defaults: {}, Selections: {} }, Version: 1 })
    }
    if (options?.method === 'PUT') {
      puts.push(options.body)
      const body = options.body as { Version: number; Settings: typeof initial.Settings & { Langfuse: { Enabled: boolean; BaseURL: string; PublicKey: string } }; ClearLangfuseSecretKey?: boolean }
      stored = settingsView({
        Version: body.Version + 1,
        Settings: {
          ...body.Settings,
          Langfuse: { ...body.Settings.Langfuse, SecretKeyConfigured: !body.ClearLangfuseSecretKey, SecretKey: 'example-write-only-value' },
        },
      })
    }
    return Promise.resolve(stored)
  })
  renderPage(client, LangfusePage)
  const section = within(await screen.findByRole('group', { name: 'Langfuse 配置' }))
  const secret = section.getByLabelText('Langfuse 密钥')
  const save = screen.getByRole('button', { name: '保存配置' })
  const enabled = section.getByRole('switch', { name: '启用 Langfuse 追踪' })
  expect(secret).toHaveAttribute('type', 'password')
  expect(secret).toHaveValue('')
  fireEvent.click(enabled)
  fireEvent.change(section.getByLabelText('Langfuse 站点地址'), { target: { value: 'https://tracing.example.org' } })
  fireEvent.change(section.getByLabelText('Langfuse 公钥'), { target: { value: 'example-public-key' } })
  expect(save).toBeDisabled()
  fireEvent.change(secret, { target: { value: ' example-write-only-value ' } })
  fireEvent.click(save)
  expect(await section.findByText('已启用 · 已配置密钥')).toBeVisible()
  expect(screen.getByText('配置已保存，立即生效')).toBeVisible()
  expect(secret).toHaveValue('')
  expect(puts[0]).toMatchObject({
    Version: 1,
    LangfuseSecretKey: 'example-write-only-value',
    Settings: { Langfuse: { Enabled: true, BaseURL: 'https://tracing.example.org', PublicKey: 'example-public-key' } },
  })
  expect(puts[0]).not.toHaveProperty('Settings.Langfuse.SecretKeyConfigured')
  expect(JSON.stringify(client.getMutationCache().getAll().map((mutation) => mutation.state))).not.toContain('example-write-only-value')
  expect(JSON.stringify(client.getQueryCache().getAll().map((query) => query.state.data))).not.toContain('example-write-only-value')

  fireEvent.click(enabled)
  fireEvent.click(save)
  await section.findByText('已停用 · 已配置密钥')
  expect(puts[1]).toMatchObject({ Version: 2, Settings: { Langfuse: { Enabled: false } } })
  expect(puts[1]).not.toHaveProperty('LangfuseSecretKey')
  expect(puts[1]).not.toHaveProperty('ClearLangfuseSecretKey')
  expect(secret).toHaveAttribute('placeholder', '留空可保留已配置的密钥')
  expect(section.queryByText('留空可保留已配置的密钥。')).toBeNull()
  expect(section.queryByRole('button', { name: '移除 Langfuse 密钥' })).toBeNull()
})

it('starts an MCP client with no grants and keeps its issued credential out of the query and mutation caches', async () => {
  const query = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const token = 'nagi_mcp_secret_for_test'
  const clients: unknown[] = []
  mockedRequest.mockImplementation(async (path, request) => {
    if (!path.startsWith('/api/v1/mcp/clients')) return settingsView()
    if (request?.method !== 'POST') return clients
    expect(request.body).toEqual({ name: '验收客户端', record_content: false, permissions: [], scopes: [] })
    const client = {
      name: '验收客户端', permissions: [], scopes: [], id: '9007199254740993', version: 1,
      status: 'active', token_prefix: 'nagi_mcp_prefix', updated_at: '2026-12-04T00:00:00Z',
    }
    clients.push(client)
    return { client, token }
  })

  renderPage(query, McpAccessSection)
  const create = await screen.findByRole('button', { name: '新建客户端' })
  await waitFor(() => expect(create).toBeEnabled())
  fireEvent.click(create)
  const editor = within(screen.getByRole('dialog'))
  expect(within(editor.getByRole('group', { name: '调用权限' })).getAllByRole('checkbox')).toHaveLength(8)
  expect(editor.getByRole('checkbox', { name: /记录问答正文/ })).not.toBeChecked()
  expect(editor.queryAllByRole('checkbox', { checked: true })).toHaveLength(0)
  fireEvent.change(editor.getByLabelText('客户端名称'), { target: { value: '验收客户端' } })
  fireEvent.click(editor.getByRole('button', { name: '创建客户端' }))

  const credential = await screen.findByRole('textbox', { name: 'MCP 客户端凭据' })
  expect(credential).toHaveValue(token)
  fireEvent.click(screen.getByRole('button', { name: '关闭凭据' }))
  expect(screen.queryByRole('textbox', { name: 'MCP 客户端凭据' })).toBeNull()
  expect(await screen.findByRole('heading', { name: '验收客户端' })).toBeInTheDocument()
  const cachedStates = [...query.getQueryCache().getAll(), ...query.getMutationCache().getAll()]
    .map((entry) => entry.state)
  expect(JSON.stringify(cachedStates)).not.toContain(token)
})

it('opens a conversation chronologically and distinguishes summaries from opted-in content', async () => {
  mockedRequest.mockImplementation(async (path: string) => {
    if (path.startsWith('/api/v1/mcp/clients')) return [{ id: '2', version: 1, name: '阅读助手', scopes: [], permissions: [], status: 'revoked', updated_at: '', token_prefix: '' }]
    if (path.startsWith('/api/v1/mcp/conversations')) return [{
      id: '19', name: '阅读助手', client_id: '2', client_version: 1, turns: 3, issues: 0, requests: 1, last_at: '2026-12-04T00:00:00Z',
    }]
    expect(path).toContain('conversation_id=19')
    const base = { client_id: '2', client_version: 1, tool: 'nagi_reply_preview', outcome: 'succeeded', started_at: '2026-12-04T00:00:00Z', duration_ms: 20, usage: { requests: 1 } }
    return [
      { ...base, id: '21' },
      { ...base, id: '20', dialogue: { question: '预览', answer: '完成', input: '明天有空吗', output: '下午有空' } },
      { ...base, id: '19', dialogue: { question: '判断', answer: '建议回复' } },
    ]
  })
  renderPage(undefined, McpAccessSection)
  await screen.findByRole('heading', { name: '对话记录' })
  await screen.findByText('下午有空')
  const turns = within(screen.getByRole('list', { name: '对话轮次' })).getAllByRole('listitem')
  expect(turns[0]).toHaveTextContent('问答摘要')
  expect(turns[1]).toHaveTextContent('明天有空吗')
  expect(turns[2]).toHaveTextContent('预览回复')
  expect(turns[2]).not.toHaveTextContent('本轮未记录返回内容')
  fireEvent.click(within(turns[2]).getByText('预览回复'))
  expect(within(turns[2]).getByText(/仅保存操作摘要/)).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: '删除' }))
  expect(await screen.findByText(/将永久删除此客户端/)).toBeVisible()
})

it('does not reserve the split view when there are no MCP clients', async () => {
  mockedRequest.mockResolvedValue([])
  renderPage(undefined, McpAccessSection)
  await screen.findByText('暂无 MCP 客户端')
  expect(screen.queryByRole('complementary')).toBeNull()
  expect(screen.getByRole('button', { name: '新建客户端' })).toBeEnabled()
})
