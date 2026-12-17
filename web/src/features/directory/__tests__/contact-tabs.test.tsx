import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { ContactTabs } from '../components/contact-tabs'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('只读取 Agent 已生成的画像，切换群聊后不会展示前一个用户的结果', async () => {
  const fetcher = vi.fn(async (url: string) => new Response(JSON.stringify({
    code: 200, message: 'success',
    data: {
      active: 1, archived: 0, total: 1, capacity: 30, items: [],
      portrait: url.includes('/personal/') ? { summary: '喜爱阅读。', count: 1 } : { summary: '', count: 0 },
    },
  }), { headers: { 'Content-Type': 'application/json' } }))
  vi.stubGlobal('fetch', fetcher)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = (kind: 'group' | 'personal') => (
    <QueryClientProvider client={client}>
      <ContactTabs key={kind} botId={12} id={42} kind={kind}><p>资料</p></ContactTabs>
    </QueryClientProvider>
  )
  const { rerender } = render(view('personal'))
  expect(fetcher).not.toHaveBeenCalled()
  fireEvent.click(screen.getByText('用户画像'))
  await screen.findByText('喜爱阅读。')
  expect(screen.queryByText('生成画像')).toBeNull()
  rerender(view('group'))
  fireEvent.click(screen.getByText('群聊画像'))
  await screen.findByText('暂无群聊画像')
  expect(screen.queryByText('喜爱阅读。')).toBeNull()
  expect(fetcher).toHaveBeenCalledTimes(2)
})

it('画像只展示交流印象和关系，切换用户后清空旧画像', async () => {
  const fetcher = vi.fn(async (url: string) => new Response(JSON.stringify({
    code: 200, message: 'success',
    data: {
      active: 0, archived: 0, total: 0, capacity: 0, items: [],
      social: url.includes('/42?') ? {
        summary: '对方常主动帮忙。', guidance: '可以邀请对方补充经验',
        observations: [{ id: 'abc', user: '42', conversation: 'conv', target: '300', kind: 'group', message: '4',
          at: '2026-12-01T12:00:00Z', trait: '主动帮忙', detail: '', revision: 1 }],
        relationships: [{ user: '42', peer: '12', group: '300', level: '经常互动', days: 3, sent: 5, received: 6,
          conversation: 'conv', message: '4', last: '2026-12-01T12:00:00Z' }],
      } : undefined,
    },
  }), { headers: { 'Content-Type': 'application/json' } }))
  vi.stubGlobal('fetch', fetcher)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = (id: number) => (
    <QueryClientProvider client={client}>
      <ContactTabs botId={12} id={id} kind="personal"><p>资料</p></ContactTabs>
    </QueryClientProvider>
  )
  const { rerender } = render(view(42))
  fireEvent.click(screen.getByText('用户画像'))
  await screen.findByText('对方常主动帮忙。')
  expect(screen.queryByText(/行为证据|近期变化|纠正为/)).toBeNull()
  expect(screen.getByText('11 次互动 · 3 天 · 1 个群')).toBeVisible()
  expect(screen.getByText('查看互动 · 群 300')).toBeVisible()
  expect(screen.getByText(/42 ↔ 助手/)).toBeVisible()
  rerender(view(43))
  await screen.findByText('暂无用户画像')
  expect(screen.queryByText('对方常主动帮忙。')).toBeNull()
})

it('画像不展示记忆，历史归档记忆按需读取，关闭抽屉后保留当前记忆', async () => {
  const fetcher = vi.fn(async (url: string) => {
    const archived = url.includes('view=archived')
    const data = {
      active: 1, archived: 1, total: 1, capacity: 30, portrait: { summary: '爱玩游戏', count: 1 },
      items: [{
        id: 'entry', content: archived ? '旧设备' : '游戏偏好原文', category: '兴趣', source_kind: 'group',
        source_id: '300', source_conversation_id: 'conv', evidence_kind: 'self_report', evidence: [],
        portable: false, editable: false, protected: false, pinned: false, archived, archive_reason: '',
        archive_previous_status: '', restorable: false, purge_after: null, updated_at: '2026-12-01T12:00:00Z',
      }],
    }
    return new Response(JSON.stringify({ code: 200, message: 'success', data }), { headers: { 'Content-Type': 'application/json' } })
  })
  vi.stubGlobal('fetch', fetcher)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><ContactTabs botId={12} id={42} kind="personal" /></QueryClientProvider>)
  await screen.findByText('爱玩游戏')
  expect(screen.queryByText(/游戏偏好原文|历史归档记忆|演进历史/)).toBeNull()
  fireEvent.click(screen.getByText('记忆条目'))
  await screen.findByText('游戏偏好原文')
  expect(fetcher.mock.calls.some(([url]) => url.includes('view=archived'))).toBe(false)
  fireEvent.click(screen.getByText(/历史归档记忆/))
  await screen.findByText('旧设备')
  expect(screen.getByRole('dialog', { name: '历史归档记忆' }).contains(screen.getByText('旧设备'))).toBe(true)
  expect(screen.getByText('游戏偏好原文')).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: '关闭详情' }))
  await screen.findByText('游戏偏好原文')
  expect(screen.queryByText('旧设备')).toBeNull()
})

it('共同经历按原问题分组，原文过期后保留摘要并隐藏定位入口', async () => {
  const step = { user: '42', conversation: 'conv', target: '300', kind: 'group', dimension: '情景记忆', revision: 1 }
  const observations = [
    { ...step, id: 'b', message: '2', at: '2026-12-02T12:00:00Z', trait: '游戏：供电：建议：a', detail: '可以试试涡轮', user: '43' },
    { ...step, id: 'a', message: '', at: '2026-12-01T12:00:00Z', trait: '游戏：供电：问题', detail: '曾遇到困难' },
  ]
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({
    code: 200, message: 'success',
    data: { active: 0, archived: 0, total: 0, capacity: 48, items: [], social: { summary: '', guidance: '', observations } },
  }), { headers: { 'Content-Type': 'application/json' } })))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><ContactTabs botId={12} id={42} kind="personal" /></QueryClientProvider>)
  fireEvent.click(screen.getByText('记忆条目'))
  const timeline = await screen.findByRole('region', { name: '共同经历' })
  expect(timeline.querySelectorAll('article')).toHaveLength(1)
  expect(timeline.textContent).toMatch(/曾遇到困难.*可以试试涡轮/)
  expect(screen.getAllByText('定位对话')).toHaveLength(1)
  expect(screen.queryByText('暂无当前记忆')).toBeNull()
})

it('群聊时间线将跨批消息按根节点合并并按发生顺序展示', async () => {
  const entry = { root: '11', title: '基地供电', sender: '9', kind: 'group', target: '42', conversation: 'c', at: '2026-12-17T00:00:00Z' }
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({
    code: 200, message: 'success', data: {
      active: 0, archived: 0, total: 0, capacity: 30, items: [],
      social: { summary: '', guidance: '', topics: [
        { ...entry, message: '14', text: '换完就好了' },
        { ...entry, message: '11', text: '供电不足' },
      ] },
    },
  }), { headers: { 'Content-Type': 'application/json' } })))
  render(<QueryClientProvider client={new QueryClient()}><ContactTabs botId={12} id={42} kind="group" /></QueryClientProvider>)
  fireEvent.click(screen.getByText('话题时间线'))
  fireEvent.click(await screen.findByText('基地供电'))
  expect(screen.getAllByRole('listitem')[0]).toHaveTextContent('供电不足')
  expect(screen.getAllByRole('listitem')[1]).toHaveTextContent('换完就好了')
  expect(screen.queryByText('新增记忆')).toBeNull()
})
