import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { ContactHistory } from '../components/contact-history'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('群成员默认看当前群，切换私聊后重置对话筛选与分页', async () => {
  const requests: URL[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url)
    const data = url.pathname.endsWith('/conversations') ? [
      { id: 'private', kind: 'private', target_id: '42', name: '' },
      { id: 'group', kind: 'group', target_id: '23', name: '读书会' },
    ] : {
      items: [{
        id: '123', sender_id: '42', outgoing: false, name: '',
        text: url.pathname.includes('private') ? '仅私聊' : url.searchParams.has('before') ? '更早内容' : '群内消息',
        created_at: '2026-03-01T01:02:03Z',
      }], more: true,
    }
    return new Response(JSON.stringify({ code: 200, message: 'success', data }), {
      headers: { 'Content-Type': 'application/json' },
    })
  }))
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ContactHistory botId={12} kind="personal" id={42} groupId={23} />
    </QueryClientProvider>,
  )
  await screen.findByText('群内消息')
  fireEvent.click(screen.getByText('更早消息'))
  await screen.findByText('更早内容')
  expect(requests.at(-1)?.searchParams.get('before')).toBe('123')
  fireEvent.change(screen.getByLabelText('对话来源'), { target: { value: 'private' } })
  await screen.findByText('仅私聊')
  expect(requests.at(-1)?.searchParams.has('before')).toBe(false)
  expect(screen.queryByText('更早内容')).toBeNull()
  for (const url of requests) {
    expect(url.searchParams.get('bot_id')).toBe('12')
    expect(url.searchParams.get('user_id')).toBe('42')
  }
})
