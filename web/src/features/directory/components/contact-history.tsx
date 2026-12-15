import { useLayoutEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { FeedbackState } from '../../../components/feedback-state'
import { Button } from '../../../components/ui/button'
import { Input } from '../../../components/ui/input'
import { Select } from '../../../components/ui/select'
import { apiRequest } from '../../../lib/api/client'
import { toQueryString } from '../../../lib/api/query-string'
import { formatDateTime } from '../../../lib/format'

const path = '/api/v1/conversations'
const sources = z.array(z.object({
  id: z.string(), kind: z.enum(['group', 'private']), target_id: z.string(), name: z.string(),
}))
const messages = z.object({
  items: z.array(z.object({
    id: z.string(), sender_id: z.string(), name: z.string(), text: z.string(),
    outgoing: z.boolean(), created_at: z.string(),
  })),
  more: z.boolean(),
})

export type EvidenceLocation = { conversation: string; message: string }
type Target = { bot_id: number; user_id?: number; group_id?: number }
interface HistoryProps {
  botId: number
  kind: 'personal' | 'group'
  id: number
  groupId?: number
  evidence?: EvidenceLocation
}

export function ContactHistory({ botId, kind, id, groupId, evidence }: HistoryProps) {
  const target: Target = kind === 'group' ? { bot_id: botId, group_id: id } : { bot_id: botId, user_id: id }
  const [choice, choose] = useState(evidence?.conversation)
  const list = useQuery({
    queryKey: ['contact-sources', target],
    gcTime: 0,
    queryFn: async ({ signal }) => sources.parse(await apiRequest(path + toQueryString(target), { signal })),
  })
  if (list.isError) return <FeedbackState variant="error" error={list.error} onRetry={() => void list.refetch()} />
  if (!list.data) return <FeedbackState variant="loading" />
  const current = list.data.find((s) => s.kind === (groupId || kind === 'group' ? 'group' : 'private') &&
    s.target_id === String(groupId || id))
  const selected = choice ?? current?.id
  const source = list.data.find((s) => s.id === selected)

  return (
    <div className="space-y-4">
      {kind === 'personal' && list.data.length > 0 && (
        <Select aria-label="对话来源" value={source?.id ?? ''} onChange={(e) => choose(e.target.value)}>
          {!source && <option disabled value="">选择其他授权会话</option>}
          {list.data.map((s) => (
            <option key={s.id} value={s.id}>
              {s.kind === 'private' ? '私聊' : s.name || '群聊'} · {s.target_id}{s.id === current?.id ? '（当前会话）' : ''}
            </option>
          ))}
        </Select>
      )}
      {source ? (
        <MessagePage key={source.id} target={target} conversation={source.id}
          anchor={source.id === evidence?.conversation ? evidence.message : undefined} />
      ) : (
        <FeedbackState variant="empty" title="该会话暂无可见对话" description="仅显示已启用、保存消息且允许读取历史的会话。" />
      )}
    </div>
  )
}

function dateBoundary(value: string, nextDay: boolean) {
  if (!value) return undefined
  const date = new Date(value + 'T00:00:00')
  if (nextDay) date.setDate(date.getDate() + 1)
  return date.toISOString()
}

function MessagePage({ target, conversation, anchor }: { target: Target; conversation: string; anchor?: string }) {
  const [filters, filter] = useState<{ q?: string; from?: string; until?: string; anchor?: string }>({ anchor })
  const [cursors, paginate] = useState<string[]>([])
  const before = cursors.at(-1)
  const params = { ...target, ...filters, anchor: before ? undefined : filters.anchor, before }
  const page = useQuery({
    queryKey: ['contact-messages', conversation, params],
    gcTime: 0,
    queryFn: async ({ signal }) => messages.parse(await apiRequest(
      path + '/' + encodeURIComponent(conversation) + '/messages' + toQueryString(params), { signal },
    )),
  })
  const rows = page.data?.items ?? []
  const timeline = useRef<HTMLOListElement>(null)
  useLayoutEffect(() => {
    if (timeline.current) timeline.current.scrollTop = timeline.current.scrollHeight
  }, [page.data])
  const missing = params.anchor && rows[0]?.id !== params.anchor
  return (
    <section className="space-y-4" aria-label="聊天消息">
      <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => {
        e.preventDefault()
        const form = new FormData(e.currentTarget)
        filter({ q: String(form.get('q')).trim(), from: dateBoundary(String(form.get('from')), false),
          until: dateBoundary(String(form.get('to')), true) })
        paginate([])
      }} onReset={() => { filter({}); paginate([]) }}>
        <Input name="q" aria-label="搜索聊天内容" className="min-w-36 flex-1" placeholder="搜索聊天内容" maxLength={100} />
        <Input type="date" name="from" aria-label="开始日期" className="w-auto" />
        <span className="text-meta text-muted-foreground">至</span>
        <Input type="date" name="to" aria-label="结束日期" className="w-auto" />
        <Button type="submit" size="sm">查询</Button>
        <Button type="reset" size="sm" variant="outline">回到最新</Button>
      </form>
      {page.isError ? <FeedbackState variant="error" error={page.error} onRetry={() => void page.refetch()} /> :
        page.isLoading ? <FeedbackState variant="loading" /> :
        missing || !rows.length ? <FeedbackState variant="empty" title={missing ? '来源消息已不可见' : '暂无可见消息'} /> : (
          <>
            <ol ref={timeline} className="flex max-h-[52dvh] flex-col gap-4 overflow-y-auto pr-2">
              {rows.slice().reverse().map((m) => (
                <li key={m.id} className={m.outgoing ? 'max-w-[90%] self-end text-right' : 'max-w-[90%] self-start'}>
                  <div className="mb-1 text-meta text-muted-foreground">
                    {m.id === params.anchor && <strong className="mr-2 text-primary">来源消息</strong>}
                    {m.outgoing ? 'Agent' : [m.name, m.sender_id].filter(Boolean).join(' · ')} · {formatDateTime(m.created_at)}
                  </div>
                  <p className={`inline-block max-w-full whitespace-pre-wrap break-words rounded-lg px-3 py-2 text-left text-sm ${m.outgoing ? 'bg-primary/10' : 'bg-muted'}`}>
                    {m.text}
                  </p>
                </li>
              ))}
            </ol>
            <div className="flex justify-between gap-2">
              <Button variant="outline" size="sm" disabled={!page.data?.more}
                onClick={() => paginate([...cursors, rows[rows.length - 1].id])}>更早消息</Button>
              <Button variant="outline" size="sm" disabled={!before}
                onClick={() => paginate(cursors.slice(0, -1))}>较新消息</Button>
            </div>
          </>
        )}
    </section>
  )
}
