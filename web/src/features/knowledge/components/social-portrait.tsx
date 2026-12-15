import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { Button } from '../../../components/ui/button'
import { Select } from '../../../components/ui/select'
import { apiRequest } from '../../../lib/api/client'
import { toQueryString } from '../../../lib/api/query-string'
import { describeError } from '../../../lib/errors'
import { formatDateTime } from '../../../lib/format'
import type { SocialView } from './social-view'

type Observation = SocialView['observations'][number]
type Change = { row: Observation, action: 'ignore' | 'correct' | 'delete', trait?: string }
const actions = { learned: '新增', ignore: '忽略', correct: '纠正', delete: '删除' }
const choices = ['表达简短', '展开解释', '直接提问', '委婉表达', '接梗', '自嘲', '调侃', '反讽', '使用表情',
  '希望先给结论', '希望详细说明', '希望给出步骤', '不喜欢玩笑', '主动帮忙', '分享经验', '组织讨论', '向助手求助', '与助手闲聊']

export function SocialPortrait({ data, botId, path, onLocate }: {
  data: SocialView
  botId: number
  path: string
  onLocate?: (conversation: string, message: string) => void
}) {
  const client = useQueryClient()
  const [limit, setLimit] = useState(10)
  const [pending, setPending] = useState<Change>()
  const change = useMutation({
    mutationFn: ({ row, action, trait }: Change) => apiRequest(
      `${path}/observations/${row.id}` + toQueryString({ bot_id: botId }),
      { method: 'PATCH', body: { revision: row.revision, action, trait } },
    ),
    onSuccess: () => toast.success('观察已更新'),
    onError: error => toast.error("观察更新失败", { description: describeError(error).description }),
    onSettled: async () => {
      setPending(undefined)
      await client.invalidateQueries({ queryKey: ['memory-profiles', botId] })
    },
  })
  const stages = data.observations.filter(row => row.trait.split('：').length === 3)
  return (
    <section className="min-w-0 space-y-3 break-words text-sm" aria-label="交流印象">
      {stages.length > 0 && <div className="space-y-2 rounded-lg border p-3">
        <h3 className="font-medium">当前阶段</h3>
        <p className="text-meta text-muted-foreground">按来源会话使用，14 天无新证据自动失效。</p>
        {stages.map(s => <p key={s.id}>{s.trait} · {s.detail} <span className="text-meta text-muted-foreground">{s.target} · {formatDateTime(s.at)}</span></p>)}
      </div>}
      <h3 className="font-medium">交流印象</h3>
      <p>{data.summary || '暂未形成稳定判断，单次观察不会用于回复。'}</p>
      {data.guidance && <p className="text-muted-foreground">交流建议 · {data.guidance}</p>}
      {data.traits.length > 0 && (
        <div className="grid max-h-64 gap-2 overflow-auto sm:grid-cols-2">
          {data.traits.map(t => (
            <div className="rounded-lg border p-3" key={t.label}>
              <p>{t.label} · {t.level}</p>
              <p className="text-meta text-muted-foreground">{t.dimension} · {t.count} 次独立讨论 · 近 7 天 {t.recent} 次</p>
            </div>
          ))}
        </div>
      )}
      <details>
        <summary className="cursor-pointer">互动关系 · 近 90 天（{data.relationships.length}）</summary>
        <p className="py-2 text-meta text-muted-foreground">仅根据明确提及、引用和已送达的助手回复估计互动频率。</p>
        <ul className="max-h-80 divide-y overflow-auto">
          {data.relationships.map(r => (
            <li key={[r.group, r.user, r.peer].join('-')} className="py-2">
              <p>{r.user} ↔ {r.peer === String(botId) ? '助手' : r.peer} · {r.level}</p>
              <p className="text-meta text-muted-foreground">群 {r.group} · 发起 {r.sent} 次 · 收到 {r.received} 次 · {r.days} 天 · {formatDateTime(r.last)}</p>
              {(r.help > 0 || r.humor > 0) && <p className="text-meta">主动帮忙 {r.help} 次 · 玩笑互动 {r.humor} 次</p>}
              {onLocate && <Button size="sm" variant="ghost" onClick={() => onLocate(r.conversation, r.message)}>查看互动</Button>}
            </li>
          ))}
        </ul>
      </details>
      <details>
        <summary className="cursor-pointer">行为证据（{data.observations.length}）</summary>
        <ul className="max-h-96 divide-y overflow-auto">
          {data.observations.slice(0, limit).map(row => (
            <li className="space-y-2 py-3" key={row.id}>
              <p>{row.trait} {row.detail} · {row.user}</p>
              <p className="text-meta text-muted-foreground">{row.kind === 'group' ? '群' : '私聊'} {row.target} · {formatDateTime(row.at)} · #{row.id.slice(0, 8)}</p>
              <div className="flex flex-wrap items-center gap-1">
                {onLocate && <Button variant="ghost" size="sm" onClick={() => onLocate(row.conversation, row.message)}>定位对话</Button>}
                <Select aria-label="纠正观察" containerClassName="w-36" value="" onChange={e => setPending({ row, action: 'correct', trait: e.target.value })}>
                  <option value="" disabled>纠正为…</option>
                  {choices.filter(t => t !== row.trait).map(t => <option key={t}>{t}</option>)}
                </Select>
                <Button size="sm" variant="ghost" onClick={() => setPending({ row, action: 'ignore' })}>忽略</Button>
                <Button size="sm" variant="ghost" onClick={() => setPending({ row, action: 'delete' })}>删除</Button>
              </div>
            </li>
          ))}
        </ul>
        {data.observations.length > limit && <Button variant="ghost" size="sm" onClick={() => setLimit(limit + 20)}>显示更多</Button>}
      </details>
      <details>
        <summary className="cursor-pointer">近期变化（{data.revisions.length}）</summary>
        <ul className="max-h-60 space-y-2 overflow-auto py-2 text-meta text-muted-foreground">
          {data.revisions.map(r => (
            <li key={r.at + r.id}>{formatDateTime(r.at)} · {actions[r.action as keyof typeof actions]}观察 #{r.id.slice(0, 8)}</li>
          ))}
        </ul>
      </details>
      <ConfirmDialog open={!!pending} onOpenChange={open => { if (!open) setPending(undefined) }}
        title={pending ? actions[pending.action] + '这条观察？' : ''}
        description={pending?.trait ? `将「${pending.row.trait}」改为「${pending.trait}」。` : '这条观察将不再用于画像和回复，原始对话会保留。'}
        destructive={pending?.action === 'delete'} pending={change.isPending}
        onConfirm={() => { if (pending) change.mutate(pending) }} />
    </section>
  )
}
