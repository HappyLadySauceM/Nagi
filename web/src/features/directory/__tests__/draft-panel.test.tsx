import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { DraftPanel } from '../components/draft-panel'

class Source extends EventTarget {
  static current: Source
  close = vi.fn()
  constructor(public url: string) {
    super()
    Source.current = this
  }
  emit(name: string, data: unknown) {
    act(() => {
      this.dispatchEvent(new MessageEvent(name, { data: JSON.stringify(data) }))
    })
  }
}
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
it('草稿按尝试独立更新，断线后不拼接旧正文，退出会话关闭连接', () => {
  vi.stubGlobal('EventSource', Source)
  const view = render(<DraftPanel bot={11} conversation="c" generating />)
  const s = Source.current
  expect(s.url).toBe('/api/v1/conversations/c/drafts/stream?bot_id=11')
  const frame = { id: 'a', source: '31', job: '88', text: '还在' }
  s.emit('snapshot', frame)
  s.emit('delta', { ...frame, text: '生成' })
  s.emit('snapshot', { ...frame, id: 'b', text: '其他任务' })
  expect(screen.getByText('还在生成')).toBeVisible()
  s.emit('clear', 'a')
  expect(screen.queryByText('还在生成')).toBeNull()
  expect(screen.getByText('其他任务')).toBeVisible()
  s.emit('reset', null)
  expect(screen.queryByText('其他任务')).toBeNull()
  view.unmount()
  expect(s.close).toHaveBeenCalled()
})
