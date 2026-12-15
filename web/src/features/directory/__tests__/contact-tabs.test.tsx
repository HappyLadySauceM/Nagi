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

it('只有交流印象时可查看证据与关系，切换用户后清空旧画像', async () => {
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
  fireEvent.click(screen.getByText('行为证据（1）'))
  expect(screen.getByText('定位对话')).toBeVisible()
  fireEvent.click(screen.getByText(/互动关系/))
  expect(screen.getByText(/42 ↔ 助手/)).toBeVisible()
  rerender(view(43))
  await screen.findByText('暂无用户画像')
  expect(screen.queryByText('对方常主动帮忙。')).toBeNull()
})
