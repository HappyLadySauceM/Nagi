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

const stages: Record<string, string> = {
  'message.received': '收到消息',
  'message.recalled': '消息已撤回',
  'worker.started': '开始处理',
  'worker.completed': '处理完成',
  'decision.started': '正在理解意图',
  'memory.recall.started': '正在回忆',
  'memory.recall.completed': '已检索记忆',
  'generation.started': '正在组织回复',
  'generation.completed': '生成完成',
  'tool.started': '正在使用工具',
  'tool.completed': '工具执行完成',
  'memory.changed': '记忆已更新',
}
export function activityTitle(row: Activity) {
  if (row.State === 'failed') return '处理失败'
  switch (row.Event) {
    case 'decision.completed':
      return row.State === 'reply' ? '决定回复' : row.State === 'silent' ? '保持沉默' : '判断完成'
    case 'delivery.updated':
      return row.State === 'sent' ? '已送达 QQ' : row.State === 'sending' ? '正在发送' : '发送状态更新'
    case 'learning.updated':
      return row.State === 'processing' ? '正在学习' : row.State === 'pending' ? '等待学习' : '学习任务更新'
    default:
      return stages[row.Event] ?? '状态更新'
  }
}
