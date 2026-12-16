import { z } from 'zod'

const activity = z.object({
  Position: z.number().int().positive(),
  Conversation: z.string(),
  Target: z.string(),
  Kind: z.string(),
  Name: z.string(),
  Message: z.string(),
  Job: z.string(),
  Resource: z.string(),
  Event: z.string(),
  State: z.string(),
  At: z.string(),
  Budget: z.record(z.string(), z.number()).nullable(),
})
export type Activity = z.infer<typeof activity>
export const activities = z
  .array(activity)
  .nullish()
  .transform((list) => list ?? [])

export function mergeActivity(previous: Activity[], next: Activity[]) {
  const rows = new Map(previous.map((row) => [row.Position, row]))
  for (const item of next) rows.set(item.Position, item)
  return [...rows.values()].sort((a, b) => b.Position - a.Position).slice(0, 200)
}

export function conversationName(row: Activity) {
  return row.Name || (row.Kind === 'group' ? '群聊 ' : '私聊 ') + row.Target
}
