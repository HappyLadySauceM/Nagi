import { expect, it } from 'vitest'
import { activities, mergeActivity } from '../activity'

it('续传和新快照重叠时只保留一次，按提交位置截取最新记录', () => {
  const rows = activities.parse(
    Array.from({ length: 205 }, (_, i) => ({
      Position: i + 1,
      Conversation: 'test',
      Target: '100',
      Kind: 'group',
      Name: '测试',
      Message: String(i),
      Job: '',
      Resource: String(i),
      Event: 'message.received',
      State: 'received',
      At: '2026-01-01T12:00:00Z',
      Budget: null,
      rawText: 'hidden',
    })),
  )
  const merged = mergeActivity(rows, rows.slice(5))
  expect(merged).toHaveLength(200)
  expect(merged[0].Position).toBe(205)
  expect(merged[199].Position).toBe(6)
  expect(merged[0]).not.toHaveProperty('rawText')
  expect(activities.parse(null)).toEqual([])
})
