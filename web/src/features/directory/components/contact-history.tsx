import { DraftPanel } from './draft-panel'
import { LiveContext } from '../../intent/use-live-decisions'
import { activityTitle } from '../../intent/activity'
import { DecisionDetailSheet } from '../../intent/flow/decision-detail-sheet'
import { Avatar } from '../../../components/avatar'
import { useContext, useLayoutEffect, useRef, useState } from 'react'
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
const sources = z.array(
  z.object({
    id: z.string(),
    kind: z.enum(['group', 'private']),
    target_id: z.string(),
    name: z.string(),
  }),
)
const messages = z.object({
  items: z.array(
    z.object({
      id: z.string(),
      source_id: z.string().optional(),
      sender_id: z.string(),
      name: z.string(),
      text: z.string(),
      outgoing: z.boolean(),
      created_at: z.string(),
    }),
  ),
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
  const current = list.data.find(
    (s) => s.kind === (groupId || kind === 'group' ? 'group' : 'private') && s.target_id === String(groupId || id),
  )
  const selected = choice ?? current?.id
  const source = list.data.find((s) => s.id === selected)

  return (
    <div className="space-y-4">
      {kind === 'personal' && list.data.length > 0 && (
        <Select aria-label="对话来源" value={source?.id ?? ''} onChange={(e) => choose(e.target.value)}>
          {!source && (
            <option disabled value="">
              选择其他授权会话
            </option>
          )}
          {list.data.map((s) => (
            <option key={s.id} value={s.id}>
              {s.kind === 'private' ? '私聊' : s.name || '群聊'} · {s.target_id}
              {s.id === current?.id ? '（当前会话）' : ''}
            </option>
          ))}
        </Select>
      )}
      {source ? (
        <MessagePage
          key={source.id}
          target={target}
          conversation={source.id}
          anchor={source.id === evidence?.conversation ? evidence.message : undefined}
        />
      ) : (
        <FeedbackState
          variant="empty"
          title="该会话暂无可见对话"
          description="仅显示已启用、保存消息且允许读取历史的会话。"
        />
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
    queryFn: async ({ signal }) =>
      messages.parse(
        await apiRequest(path + '/' + encodeURIComponent(conversation) + '/messages' + toQueryString(params), {
          signal,
        }),
      ),
  })
  const rows = page.data?.items ?? []
  const timeline = useRef<HTMLOListElement>(null)
  const live = useContext(LiveContext)
  const [trace, inspect] = useState<number>()
  const lastSeen = useRef('')
  const follow = useRef(true)
  const [unread, mark] = useState(false)
  const latest = !before && !params.anchor && !params.from && !params.until && !params.q
  const update = live?.view?.activity.find(
    (item) => item.Conversation === conversation && !item.Event.startsWith('worker.'),
  )
  function scrollEnd() {
    const el = timeline.current
    if (el) el.scrollTop = el.scrollHeight
    follow.current = true
    mark(false)
  }
  useLayoutEffect(() => {
    const el = timeline.current
    if (!el) {
      lastSeen.current = ''
      return
    }
    const id = page.data?.items[0]?.id ?? ''
    if (!lastSeen.current || follow.current) scrollEnd()
    else if (id !== lastSeen.current && latest) mark(true)
    lastSeen.current = id
  }, [page.data, latest])
  const missing = params.anchor && rows[0]?.id !== params.anchor
  return (
    <section className="space-y-4" aria-label="聊天消息">
      <div className="flex items-center justify-between gap-2 text-caption text-muted-foreground">
        <span>{latest ? (live?.view ? '实时对话' : '历史记录 · 实时同步未连接') : '历史记录'}</span>
        {latest && update && <span className="text-primary">{activityTitle(update)}</span>}
      </div>
      {latest && live?.view && (
        <DraftPanel
          key={conversation}
          bot={target.bot_id}
          conversation={conversation}
          generating={update?.Event === 'generation.started'}
        />
      )}
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          const form = new FormData(e.currentTarget)
          filter({
            q: String(form.get('q')).trim(),
            from: dateBoundary(String(form.get('from')), false),
            until: dateBoundary(String(form.get('to')), true),
          })
          paginate([])
        }}
        onReset={() => {
          filter({})
          paginate([])
        }}
      >
        <Input
          name="q"
          aria-label="搜索聊天内容"
          className="min-w-36 flex-1"
          placeholder="搜索聊天内容"
          maxLength={100}
        />
        <Input type="date" name="from" aria-label="开始日期" className="w-auto" />
        <span className="text-meta text-muted-foreground">至</span>
        <Input type="date" name="to" aria-label="结束日期" className="w-auto" />
        <Button type="submit" size="sm">
          查询
        </Button>
        <Button type="reset" size="sm" variant="outline">
          回到最新
        </Button>
      </form>
      {page.isError ? (
        <FeedbackState variant="error" error={page.error} onRetry={() => void page.refetch()} />
      ) : page.isLoading ? (
        <FeedbackState variant="loading" />
      ) : missing || !rows.length ? (
        <FeedbackState variant="empty" title={missing ? '来源消息已不可见' : '暂无可见消息'} />
      ) : (
        <>
          <ol
            ref={timeline}
            className="flex max-h-[max(240px,calc(100dvh-560px))] flex-col gap-5 overflow-y-auto overscroll-contain rounded-2xl bg-background/60 p-3 sm:p-5"
            onScroll={(e) => {
              const el = e.currentTarget
              follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 42
              if (follow.current) mark(false)
            }}
          >
            {rows
              .slice()
              .reverse()
              .map((m) => (
                <li
                  key={m.id}
                  className={m.outgoing ? 'max-w-[90%] self-end text-right' : 'max-w-[90%] self-start'}
                >
                  <div className={'flex gap-3 ' + (m.outgoing ? 'flex-row-reverse' : '')}>
                    <div className="group relative self-start">
                      <button
                        type="button"
                        aria-label={'查看发言人 ' + m.sender_id}
                        className="rounded-xl"
                        onClick={(e) => e.currentTarget.focus()}
                      >
                        <Avatar
                          size="sm"
                          id={Number(m.sender_id) || undefined}
                          name={m.outgoing ? 'Nagi' : m.name}
                        />
                      </button>
                      <div
                        role="tooltip"
                        className={
                          'pointer-events-none absolute z-10 hidden w-max max-w-44 break-all rounded-xl border bg-popover p-3 text-meta shadow-xl group-hover:block group-focus-within:block ' +
                          (m.outgoing ? 'right-0' : 'left-0')
                        }
                      >
                        <strong>{m.outgoing ? 'Nagi' : m.name || '群成员'}</strong>
                        <p className="font-mono text-caption">QQ {m.sender_id}</p>
                      </div>
                    </div>
                    <div className="min-w-0">
                      <div className="mb-1 text-caption text-muted-foreground">
                        {m.id === params.anchor && <strong className="mr-2 text-primary">来源消息</strong>}
                        {m.outgoing ? 'Nagi · 已送达' : [m.name, m.sender_id].filter(Boolean).join(' · ')} ·{' '}
                        {formatDateTime(m.created_at)}
                      </div>
                      <p
                        className={`inline-block max-w-full whitespace-pre-wrap break-words rounded-2xl px-4 py-3 text-left text-sm leading-relaxed ${m.outgoing ? 'rounded-tr-sm bg-primary/15' : 'rounded-tl-sm border bg-card'}`}
                      >
                        {m.text}
                      </p>
                      {live?.view && Number.isSafeInteger(Number(m.source_id)) && Number(m.source_id) > 0 && (
                        <button
                          type="button"
                          className="mt-1 block text-caption text-muted-foreground hover:text-primary"
                          onClick={() => inspect(Number(m.source_id))}
                        >
                          查看决策 ↗
                        </button>
                      )}
                    </div>
                  </div>
                </li>
              ))}
          </ol>
          {unread && latest && (
            <Button size="sm" onClick={scrollEnd}>
              查看新消息 ↓
            </Button>
          )}
          {trace && live?.view && (
            <DecisionDetailSheet
              inbound={{ botId: target.bot_id, messageId: trace }}
              onClose={() => inspect(undefined)}
            />
          )}
          <div className="flex justify-between gap-2">
            <Button
              variant="outline"
              size="sm"
              disabled={!page.data?.more}
              onClick={() => paginate([...cursors, rows[rows.length - 1].id])}
            >
              更早消息
            </Button>
            <Button variant="outline" size="sm" disabled={!before} onClick={() => paginate(cursors.slice(0, -1))}>
              较新消息
            </Button>
          </div>
        </>
      )}
    </section>
  )
}
