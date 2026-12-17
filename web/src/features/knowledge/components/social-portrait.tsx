import { RelationMap } from './relation-map'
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

export function SocialPortrait({ data, botId, group, onLocate }: {
  data: SocialView
  botId: number
  group: boolean
  onLocate?: (conversation: string, message: string) => void
}) {

  const name = (id: string) => id === String(botId) ? '助手' : id
  const stages = data.observations
    .filter(row => row.dimension === '阶段状态')
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
    .filter((row, index, rows) => rows.findIndex(other =>
      other.user === row.user && other.trait.toLowerCase() === row.trait.toLowerCase()) === index)
  return (
    <section className="min-w-0 space-y-3 break-words text-sm" aria-label="交流印象">
      {stages.length > 0 && <div className="space-y-2 rounded-lg border p-3">
        <h3 className="font-medium">当前阶段</h3>
        <p className="text-meta text-muted-foreground">同一机器人按人物和话题合并私聊与群聊进度，14 天无新证据自动失效。</p>
        {stages.map(s => (
          <div key={s.id} className="flex flex-wrap items-center justify-between gap-2 border-t pt-2">
            <div className="min-w-0">
              <p className="font-medium">{s.trait.split('：').join(' · ')}</p>
              <p className="my-1">{s.detail}</p>
              <p className="text-meta text-muted-foreground">{group && name(s.user) + ' · '}{s.kind === 'group' ? '群' : '私聊'} {s.target} · {formatDateTime(s.at)}</p>
            </div>
            {onLocate && s.message && <Button variant="outline" size="sm" onClick={() => onLocate(s.conversation, s.message)}>定位对话</Button>}
          </div>
        ))}
      </div>}
      <h3 className="font-medium">交流印象</h3>
      <p>{data.summary || '暂未形成稳定判断，单次观察不会用于回复。'}</p>
      {data.guidance && <p className="text-muted-foreground">交流建议 · {data.guidance}</p>}
      {data.traits.length > 0 && (
        <div className="grid gap-2 sm:grid-cols-2">
          {data.traits.map(t => (
            <div className="rounded-lg border p-3" key={t.label}>
              <p>{t.label} · {t.level}</p>
              <p className="text-meta text-muted-foreground">{t.dimension} · {t.count} 次独立讨论 · 近 7 天 {t.recent} 次</p>
            </div>
          ))}
        </div>
      )}
      <RelationMap rows={data.relationships} botId={botId} group={group} onLocate={onLocate} />
    </section>
  )
}

export function ObservationManager({ data, botId, path }: { data: SocialView, botId: number, path: string }) {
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
  return (
    <section className="space-y-2 text-sm">
      <h3 className="font-medium">行为与阶段来源（{data.observations.length}）</h3>
      <ul className="divide-y">
          {data.observations.slice(0, limit).map(row => (
            <li className="space-y-2 py-3" key={row.id}>
              <p className="font-medium">{row.trait} {row.detail}</p>
              <blockquote className="break-words border-l-2 pl-3">{row.excerpt || '暂无文字摘录'}</blockquote>
              <p className="text-meta text-muted-foreground">{row.kind === 'group' ? '群' : '私聊'} {row.target} · {formatDateTime(row.at)}</p>
              <div className="flex flex-wrap items-center gap-1">
                {row.dimension !== '阶段状态' && <Select aria-label="纠正观察" containerClassName="w-36" value="" onChange={e => setPending({ row, action: 'correct', trait: e.target.value })}>
                  <option value="" disabled>纠正为…</option>
                  {choices.filter(t => t !== row.trait).map(t => <option key={t}>{t}</option>)}
                </Select>}
                <Button size="sm" variant="ghost" onClick={() => setPending({ row, action: 'ignore' })}>忽略</Button>
                <Button size="sm" variant="ghost" onClick={() => setPending({ row, action: 'delete' })}>删除</Button>
              </div>
            </li>
          ))}
        </ul>
        {data.observations.length > limit && <Button variant="ghost" size="sm" onClick={() => setLimit(limit + 20)}>显示更多</Button>}
      <ConfirmDialog open={!!pending} onOpenChange={open => { if (!open) setPending(undefined) }}
        title={pending ? actions[pending.action] + '这条观察？' : ''}
        description={pending?.trait ? `将「${pending.row.trait}」改为「${pending.trait}」。` : '这条观察将不再用于画像和回复，原始对话会保留。'}
        destructive={pending?.action === 'delete'} pending={change.isPending}
        onConfirm={() => { if (pending) change.mutate(pending) }} />
    </section>
  )
}

export function EpisodeTimeline({ data, onLocate }: {
  data: SocialView
  onLocate?: (conversation: string, message: string) => void
}) {
  const threads = new Map<string, Observation[]>()
  for (const row of data.observations) {
    if (row.dimension !== '情景记忆') continue
    const root = row.trait.split('：')[3] || row.id
    const steps = threads.get(root) ?? []
    steps.push(row)
    threads.set(root, steps)
  }
  if (!threads.size) return null
  return <section aria-label="共同经历" className="space-y-3">
    <h3 className="font-medium">共同经历</h3>
    {[...threads].map(([id, rows]) => (
      <article key={id} className="rounded-2xl border bg-muted/15 p-5 text-sm">
        <h4 className="font-medium">{rows[0].trait.split('：').slice(0, 2).join(' · ')} · {rows[0].kind === 'group' ? '群' : '私聊'} {rows[0].target}</h4>
        <ol className="ml-1 mt-4 border-l border-primary/30">
          {[...rows].reverse().map(step => (
            <li key={step.id} className="relative flex flex-wrap items-center gap-3 py-3 pl-5">
              <span className="absolute -left-1 size-2 rounded-full bg-primary ring-4 ring-primary/10" />
              <span className="rounded bg-muted px-2 py-1 text-meta">{step.trait.split('：')[2]}</span>
              <div className="min-w-0 flex-1 break-words">
                <p>{step.detail}</p>
                <p className="text-meta text-muted-foreground">{step.user} · {formatDateTime(step.at)}</p>
              </div>
              {onLocate && step.message && <Button variant="ghost" size="sm" onClick={() => onLocate(step.conversation, step.message)}>定位对话</Button>}
            </li>
          ))}
        </ol>
      </article>
    ))}
  </section>
}
