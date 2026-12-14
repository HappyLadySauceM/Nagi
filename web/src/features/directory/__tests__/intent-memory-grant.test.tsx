import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { IntentMemoryGrant } from '../components/intent-memory-grant'

const endpoint = '/api/v1/settings/intent-memory/123/456'
const scopeEndpoint = '/api/v1/scopes/group/456?bot_id=123'
const grant = {
  Allow: false,
  HasGrant: false,
  IntentEnabled: true,
  Destination: 'opaque-first-destination',
  DestinationName: '测试意图模型',
  Version: 4,
}
const policy = {
  ScopeType: 'group', ScopeID: 456, Source: 'independent', Version: 3,
  Enabled: true, ReplyMode: 'intent_based', StoreMessages: true, AllowHistoryRead: false,
  AllowMemoryRead: true, AllowMemoryWrite: false, MinReplyIntervalMS: 10000,
  MaxRepliesPerHour: 20, ToolPermissions: {},
}
const response = (data: unknown, status = 200) => new Response(JSON.stringify({
  code: status,
  message: status === 409 ? '配置已变化' : 'success',
  data,
}), { status, headers: { 'Content-Type': 'application/json' } })

const switchControl = () => screen.getByRole('switch', { name: '允许当前意图模型读取授权记忆' })

function setup(resolve: (path: string, init?: RequestInit) => Response) {
  vi.stubGlobal('fetch', vi.fn((path: string, init?: RequestInit) => Promise.resolve(resolve(path, init))))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={client}>
      <IntentMemoryGrant botId={123} groupId={456} groupName="测试群" />
    </QueryClientProvider>,
  )
  return { ...view, client }
}

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('authorizes only the selected group and model after confirmation and reads back the result', async () => {
  const writes: unknown[] = []
  let current = grant
  const { client } = setup((path, init) => {
    if (path === scopeEndpoint) {
      expect(init?.method).toBe('GET')
      return response(policy)
    }
    expect(path).toBe(endpoint)
    if (init?.method === 'PUT') {
      writes.push(JSON.parse(String(init.body)))
      current = { ...grant, Allow: true, HasGrant: true, Version: 5 }
    }
    return response(current)
  })

  await waitFor(() => expect(switchControl()).toBeEnabled())
  expect(switchControl()).not.toBeChecked()
  fireEvent.click(switchControl())
  expect(screen.getByRole('alertdialog')).toHaveTextContent('测试意图模型')
  expect(screen.getByRole('alertdialog')).toHaveTextContent('测试群')
  expect(screen.getByRole('alertdialog')).toHaveTextContent('首判和冲突复核')
  expect(screen.getByRole('alertdialog')).toHaveTextContent('当前发言人以及本轮经 @、引用或续问证据核验的相关群友的 QQ 号、群名片和 QQ 昵称')
  expect(screen.getByRole('alertdialog')).toHaveTextContent('已经获准读取的相关长期记忆')
  expect(screen.queryByText(grant.Destination)).not.toBeInTheDocument()
  expect(writes).toHaveLength(0)
  fireEvent.click(screen.getByRole('button', { name: '确认授权' }))
  await waitFor(() => expect(switchControl()).toBeChecked())
  expect(writes).toEqual([{ Allow: true, Destination: grant.Destination, Version: 4 }])
  expect(screen.getByText('已授权')).toBeVisible()
  client.clear()
})

it('refreshes a version conflict and requires confirmation for the new destination', async () => {
  const writes: unknown[] = []
  let current = grant
  const { client } = setup((path, init) => {
    if (path === scopeEndpoint) return response(policy)
    expect(path).toBe(endpoint)
    if (init?.method === 'PUT') {
      writes.push(JSON.parse(String(init.body)))
      if (writes.length === 1) {
        current = { ...grant, HasGrant: true, Destination: 'opaque-second-destination', DestinationName: '新意图模型', Version: 5 }
        return response(undefined, 409)
      }
      current = { ...current, Allow: true, Version: 6 }
    }
    return response(current)
  })

  await waitFor(() => expect(switchControl()).toBeEnabled())
  fireEvent.click(switchControl())
  fireEvent.click(screen.getByRole('button', { name: '确认授权' }))
  expect(await screen.findByText('授权状态或模型配置已变化。请核对刷新后的状态，再确认操作。')).toBeVisible()
  expect(screen.getByText('新意图模型')).toBeVisible()
  expect(switchControl()).not.toBeChecked()
  expect(writes).toHaveLength(1)
  fireEvent.click(switchControl())
  expect(screen.getByRole('alertdialog')).toHaveTextContent('新意图模型')
  fireEvent.click(screen.getByRole('button', { name: '确认授权' }))
  await waitFor(() => expect(switchControl()).toBeChecked())
  expect(writes[1]).toEqual({ Allow: true, Destination: 'opaque-second-destination', Version: 5 })
  client.clear()
})

it('allows revoking an old grant with no active model or memory read authorization', async () => {
  const writes: unknown[] = []
  let current = { ...grant, HasGrant: true, Destination: '', DestinationName: '', Version: 7 }
  const { client } = setup((path, init) => {
    if (path === scopeEndpoint) return response({ ...policy, AllowMemoryRead: false })
    expect(path).toBe(endpoint)
    if (init?.method === 'PUT') {
      writes.push(JSON.parse(String(init.body)))
      current = { ...current, HasGrant: false, Version: 8 }
    }
    return response(current)
  })

  expect(await screen.findByText('请先在本群的数据权限中允许读取长期记忆。')).toBeVisible()
  expect(switchControl()).toBeDisabled()
  expect(screen.getByText('旧授权待处理')).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: '撤销旧授权' }))
  fireEvent.click(screen.getByRole('button', { name: '确认撤销' }))
  expect(await screen.findByText('本群的意图记忆授权已撤销。')).toBeVisible()
  expect(writes).toEqual([{ Allow: false, Destination: '', Version: 7 }])
  expect(screen.queryByRole('button', { name: '撤销旧授权' })).not.toBeInTheDocument()
  client.clear()
})
