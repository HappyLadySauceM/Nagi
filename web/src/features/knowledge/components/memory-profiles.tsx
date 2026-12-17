import { TopicTimeline } from './topic-timeline'
import { ObservationManager, SocialPortrait, EpisodeTimeline } from './social-portrait'
import { socialView } from './social-view'
import { useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { z } from 'zod'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FeedbackState } from '../../../components/feedback-state'
import { PageHeader } from '../../../components/page-header'
import { Pagination } from '../../../components/pagination'
import { SearchField } from '../../../components/search-field'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Sheet, SheetContent, SheetDescription, SheetTitle, SheetTrigger } from '../../../components/ui/sheet'
import { Card } from '../../../components/ui/card'
import { Select } from '../../../components/ui/select'
import { Input } from '../../../components/ui/input'
import { Textarea } from '../../../components/ui/textarea'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '../../../components/ui/dialog'
import { ApiError, apiRequest } from '../../../lib/api/client'
import { contractError } from '../../../lib/api/adapters/guard'
import { toQueryString } from '../../../lib/api/query-string'
import { describeError } from '../../../lib/errors'
import { formatDateTime } from '../../../lib/format'
import { DEFAULT_PAGE_LIMIT } from '../../../lib/search-params'
import { useAccountContext } from '../../accounts/account-context'

const endpoint = '/api/v1/memory-profiles'
const profileKind = z.enum(['personal', 'group'])
type ProfileKind = z.infer<typeof profileKind>

const profilePage = z.object({
  items: z.array(z.object({ id: z.string(), active: z.number(), archived: z.number(), candidate: z.number().default(0) })),
  total: z.number(),
})
const entry = z.object({
  id: z.string(),
  content: z.string(),
  category: z.string(),
  source_kind: z.enum(['group', 'private']),
  source_id: z.string(),
  source_conversation_id: z.string(),
  evidence_kind: z.string(),
  evidence: z.array(z.object({ message_id: z.string(), snippet: z.string().nullish(), explicit_request: z.boolean().optional() })),
  editable: z.boolean(),
  state: z.enum(['active', 'archived', 'candidate', 'disputed']).optional(),
  corrected: z.boolean().optional(),
  sharing_state: z.enum(['', 'shared', 'eligible', 'disabled', 'unavailable']).optional(),
  pinned: z.boolean(),
  protected: z.boolean(),
  archived: z.boolean(),
  archive_reason: z.string(),
  archive_previous_status: z.string(),
  restorable: z.boolean(),
  purge_after: z.string().nullable(),
  updated_at: z.string(),
})
type ProfileEntry = z.infer<typeof entry>
const detailPage = z.object({
  social: socialView.optional(),
  portrait: z.object({ summary: z.string(), count: z.number() }).optional(),
  active: z.number(),
  archived: z.number(),
  candidate: z.number().default(0),
  capacity: z.number(),
  items: z.array(entry),
  total: z.number(),
})
const profileLabels = { personal: '个人档案', group: '群档案' }
const categoryLabels: Record<string, string> = {
  address: '称呼', interest: '兴趣', reply_style: '回复偏好',
}
const evidenceKinds: Record<string, string> = {
  fact: '明确事实', self_report: '用户自述', observation: '观察', inference: '推断',
}
const archiveReasons: Record<string, string> = {
  v5_review: '旧版记录，已移出召回并重新学习来源',
  scene_retracted: '场景已澄清，原判断撤销',
  scene_disputed: '场景有争议，暂停采用',
  low_value: '价值较低', duplicate: '内容重复', expired: '已过期', low_use: '近期使用较少', manual: '手动归档',
  source_unavailable: '来源不可用', superseded: '已被替代',
}
const actionLabels = { archive: '归档', restore: '恢复', pin: '固定', unpin: '取消固定', delete: '永久删除', disable_sharing: '关闭跨会话分享' }
type Action = keyof typeof actionLabels
const actionDescriptions: Record<Action, string> = {
  archive: '归档后将停止使用该来源的这条记忆，可在清理前恢复。',
  restore: '这条记忆将恢复到归档前的状态。',
  pin: '固定后，自动维护将保留这条记忆。',
  unpin: '取消固定后，自动维护可按当前规则评估这条记忆。',
  delete: '永久删除该来源里的这条记忆后将无法恢复。',
  disable_sharing: '关闭后，机器人不会在其他私聊或群聊中分享这条记忆。重新核验也不会开启分享。',
}

const sharingLabels = {
  eligible: '按内容判断是否分享', shared: '可跨会话分享', disabled: '跨会话分享已关闭', unavailable: '暂不可跨会话分享',
}

function decode<T>(schema: z.ZodType<T>, raw: unknown): T {
  const parsed = schema.safeParse(raw)
  if (!parsed.success) throw contractError(endpoint, '档案响应格式异常')
  return parsed.data
}

export function MemoryProfiles() {
  const { selectedBotId: botId } = useAccountContext()

  if (botId === undefined) {
    return <Card><FeedbackState variant="empty" title="先选择机器人账号" /></Card>
  }

  return <ProfileBrowser key={botId} botId={botId} />
}

function ProfileBrowser({ botId }: { botId: number }) {
  const [kind, setKind] = useState<ProfileKind>('personal')
  const [id, setId] = useState('')
  const [query, setQuery] = useState('')
  const [showTopics, setShowTopics] = useState(false)
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(DEFAULT_PAGE_LIMIT)
  const [adding, setAdding] = useState(false)
  const profiles = useQuery({
    queryKey: ['memory-profiles', botId, kind, query, page, limit],
    enabled: !id,
    staleTime: 0,
    gcTime: 0,
    queryFn: ({ signal }) => apiRequest(endpoint + toQueryString({
      bot_id: botId, kind, q: query, page, limit,
    }), { signal }).then((raw) => decode(profilePage, raw)),
  })

  return (
    <div className="space-y-4">
      <PageHeader
        title="记忆档案"
        actions={!id ? <Button size="sm" onClick={() => setAdding(true)}>新增记忆</Button> : kind === 'group' ?
          <Button variant="outline" onClick={() => setShowTopics(!showTopics)}>{showTopics ? '返回记忆条目' : '话题时间线'}</Button> : null}
      />
      {id ? (
        <ProfileDetails key={id} botId={botId} kind={kind} id={id} timeline={showTopics} onBack={() => setId('')} />
      ) : (
        <Card className="pb-4">
          <div className="flex flex-col gap-2 border-b border-border/60 p-4 sm:flex-row">
            <Select aria-label="档案类型" value={kind} onChange={(event) => {
              setKind(profileKind.parse(event.target.value))
              setQuery('')
              setPage(1)
            }}>
              <option value="personal">个人档案</option>
              <option value="group">群档案</option>
            </Select>
            <SearchField
              label="搜索档案"
              placeholder={kind === 'personal' ? '搜索 QQ 号或记忆内容' : '搜索群号或记忆内容'}
              value={query}
              onChange={(value) => { setQuery(Array.from(value.trim()).slice(0, 100).join('')); setPage(1) }}
            />
            <Button variant="outline" disabled={profiles.isFetching} onClick={() => void profiles.refetch()}>刷新</Button>
          </div>
          {profiles.isLoading ? <FeedbackState variant="loading" className="px-4" /> : null}
          {profiles.isError ? (
            <FeedbackState variant="error" error={profiles.error} onRetry={() => void profiles.refetch()} />
          ) : null}
          {profiles.isSuccess && (
            <>
              {profiles.data.items.length === 0 ? (
                <FeedbackState variant="empty" title={query ? '没有匹配的档案' : '还没有可见档案'} />
              ) : (
                <ul className="divide-y divide-border/60">
                  {profiles.data.items.map((profile) => (
                    <li key={profile.id} className="px-4 py-2">
                      <Button variant="ghost" className="h-auto w-full justify-between gap-2 py-2" onClick={() => setId(profile.id)}>
                        <span>{kind === 'personal' ? 'QQ' : '群'} {profile.id}</span>
                        <span className="text-meta text-muted-foreground">{profile.active} 条生效 · {profile.candidate} 条候选 · {profile.archived} 条归档</span>
                      </Button>
                    </li>
                  ))}
                </ul>
              )}
              {profiles.data.total > 0 || page > 1 ? (
                <Pagination className="mx-4" itemLabel="份档案" total={profiles.data.total}
                  page={page} limit={limit} onPageChange={setPage}
                  onLimitChange={(size) => { setLimit(size); setPage(1) }} />
              ) : null}
            </>
          )}
        </Card>
      )}
      {adding && (
        <ProfileWriteDialog botId={botId} kind={kind} onClose={() => setAdding(false)}
          onSaved={(profileId) => { setAdding(false); setId(profileId) }} />
      )}
    </div>
  )
}

export function MemoryArchive({ botId, kind, id, count }: {
  botId: number
  kind: ProfileKind
  id: string
  count?: number
}) {
  return (
    <Sheet>
      <SheetTrigger asChild>
        <Button variant="outline" size="sm">历史归档记忆{count !== undefined && `（${count}）`}</Button>
      </SheetTrigger>
      <SheetContent side="right" className="w-full bg-background sm:max-w-3xl">
        <header className="border-b py-5 pl-5 pr-14">
          <SheetTitle className="text-base">历史归档记忆</SheetTitle>
          <SheetDescription className="mt-1">已归档条目不参与日常回复。</SheetDescription>
        </header>
        <div className="min-h-0 overflow-y-auto overscroll-contain p-4">
          <ProfileDetails botId={botId} kind={kind} id={id} archived />
        </div>
      </SheetContent>
    </Sheet>
  )
}

export function ProfileDetails({ botId, kind, id, onBack, portrait, timeline, manageObservations, archived, onLocate }: {
  botId: number
  kind: ProfileKind
  id: string
  onBack?: () => void
  portrait?: boolean
  timeline?: boolean
  manageObservations?: boolean
  archived?: boolean
  onLocate?: (conversation: string, message: string) => void
}) {
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(DEFAULT_PAGE_LIMIT)
  const [pending, setPending] = useState<{ action: Action; entry: ProfileEntry }>()
  const [editor, setEditor] = useState<ProfileEntry | 'new'>()
  const [history, setHistory] = useState<ProfileEntry>()
  const client = useQueryClient()
  const view = timeline ? 'topics' : portrait ? 'portrait' : manageObservations ? 'observations' : archived ? 'archived' : 'current'
  const entries = !timeline && !portrait && !manageObservations
  const path = `${endpoint}/${kind}/${id}`
  const profile = useQuery({
    queryKey: ['memory-profiles', botId, kind, id, 'detail', view, page, limit],
    staleTime: 0,
    gcTime: 0,
    queryFn: ({ signal }) => apiRequest(path + toQueryString({ bot_id: botId, page, limit, view }), { signal })
      .then((raw) => decode(detailPage, raw)),
  })
  const profileMissing = profile.error instanceof ApiError && profile.error.kind === 'not-found' && profile.error.detail === 'missing'
  const change = useMutation({
    mutationFn: (input: NonNullable<typeof pending>) => apiRequest(
      `${path}/entries/${input.entry.id}` + toQueryString({ bot_id: botId }),
      {
        method: 'PATCH',
        body: {
          action: input.action,
          source_kind: input.entry.source_kind,
          source_id: input.entry.source_id,
          expected_updated_at: input.entry.updated_at,
        },
      },
    ),
    onSuccess: async (_, { action }) => {
      setPending(undefined)
      const leavesView = action === 'archive' || action === 'restore' || action === 'delete'
      if (leavesView && profile.data?.items.length === 1 && page > 1) setPage(page - 1)
      await client.invalidateQueries({ queryKey: ['memory-profiles', botId] })
      await client.invalidateQueries({ queryKey: ['knowledge', 'summary', botId] })
      toast.success('记忆状态已更新')
    },
    onError: (error) => {
      setPending(undefined)
      void profile.refetch()
      toast.error('记忆状态更新失败', { description: describeError(error).description })
    },
  })

  if (timeline) {
    if (profile.isLoading) return <FeedbackState variant="loading" />
    if (profile.isError && !profileMissing) return <FeedbackState variant="error" error={profile.error} onRetry={() => void profile.refetch()} />
    return <TopicTimeline steps={profile.data?.social?.topics ?? []} groupId={id} onLocate={onLocate} />
  }

  return (
    <Card className="gap-4 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-base font-medium">{profileLabels[kind]} · {id}</h2>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" size="sm" disabled={profile.isFetching} onClick={() => void profile.refetch()}>刷新</Button>
          {onBack && <Button variant="outline" size="sm" onClick={onBack}>{manageObservations ? '返回维护列表' : '返回档案列表'}</Button>}
          {entries && !archived && <MemoryArchive botId={botId} kind={kind} id={id} count={profile.data?.archived} />}
          {entries && !archived && <Button size="sm" onClick={() => setEditor('new')}>新增记忆</Button>}
        </div>
      </div>
      {profile.isLoading ? <FeedbackState variant="loading" /> : null}
      {profileMissing ? (
        <FeedbackState variant="empty" title={portrait ? (kind === 'group' ? '暂无群聊画像' : '暂无用户画像') : '该档案暂无可见条目'} />
      ) : profile.isError ? (
        <FeedbackState variant="error" error={profile.error} onRetry={() => void profile.refetch()} />
      ) : null}
      {profile.isSuccess && (
        <>
          {portrait && (!profile.data.social || profile.data.portrait?.summary) && (
            <section className="space-y-2 rounded-lg bg-muted/50 p-4" aria-label="画像摘要">
              {profile.data.portrait?.summary ? (
                <>
                  <h3 className="text-sm font-medium">画像摘要</h3>
                  <p className="whitespace-pre-wrap break-words text-sm leading-relaxed">{profile.data.portrait.summary}</p>
                  <p className="text-meta text-muted-foreground">Agent 根据 {profile.data.portrait.count} 条生效记忆自动整理</p>
                </>
              ) : <p className="text-sm text-muted-foreground">{kind === 'group' ? '暂无群聊画像' : '暂无用户画像'}</p>}
            </section>
          )}
          {manageObservations && (profile.data.social
            ? <ObservationManager data={profile.data.social} botId={botId} path={path} />
            : <FeedbackState variant="empty" title="暂无行为观察" />)}
          {portrait && profile.data.social && <SocialPortrait data={profile.data.social} group={kind === 'group'} botId={botId} onLocate={onLocate} />}
          {entries && <section className="space-y-3">
            {!archived && (
              <p className="text-meta text-muted-foreground">
                已生效 {profile.data.active} 条 · 候选 {profile.data.candidate} 条 · 容量 {profile.data.capacity} 条
              </p>
            )}
            {!archived && profile.data.social && <EpisodeTimeline data={profile.data.social} onLocate={onLocate} />}
            {profile.data.items.length === 0 ? (
              profile.data.social?.observations.some(row => row.dimension === '情景记忆') ? null :
              <FeedbackState variant="empty" title={archived ? '暂无历史归档记忆' : '暂无当前记忆'} />
            ) : (
              <ul className="divide-y divide-border/60">
                {profile.data.items.map((item) => {
                  const candidate = item.state === 'candidate' || item.state === 'disputed'
                  return <li key={item.id} className="space-y-2 py-3">
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge variant={candidate ? 'warning' : item.archived ? 'secondary' : 'success'}>
                        {item.state === 'disputed' ? '冲突待核实' : candidate ? '候选' : item.archived ? '已归档' : '已生效'}
                      </Badge>
                      {item.sharing_state && <Badge variant="secondary">{sharingLabels[item.sharing_state]}</Badge>}
                      {item.corrected && <Badge variant="secondary">已纠正</Badge>}
                      {item.pinned ? <Badge variant="accent">已固定</Badge> : null}
                      {item.protected ? <Badge variant="secondary">受保护</Badge> : null}
                      {item.archive_previous_status === 'candidate' ? <Badge variant="warning">归档前待核实</Badge> : null}
                      {item.archive_previous_status === 'superseded' ? <Badge variant="secondary">归档前已取代</Badge> : null}
                      {item.category && <Badge variant="secondary">{categoryLabels[item.category] ?? item.category}</Badge>}
                    </div>
                    {candidate ? <p className="text-meta text-muted-foreground">候选暂不参与召回。</p>
                      : <p className="break-words text-body">{item.content}</p>}
                    <p className="text-meta text-muted-foreground">
                      {kind === 'group' ? '来源群' : item.source_kind === 'group' ? '发言人 · 来源群' : '来源私聊'} {item.source_id}
                      {item.archived && archiveReasons[item.archive_reason] ? ` · ${archiveReasons[item.archive_reason]}` : ''}
                      {item.purge_after ? ` · 清理时间 ${formatDateTime(item.purge_after)}` : ''}
                    </p>
                    <div className="flex flex-wrap gap-2">
                      {item.evidence_kind && <span className="text-meta">证据类型：{evidenceKinds[item.evidence_kind] ?? item.evidence_kind}</span>}
                      {item.source_conversation_id && <span className="break-all text-meta">来源会话：{item.source_conversation_id}</span>}
                    </div>
                    {item.evidence.length > 0 && (
                      <details className="rounded-md border border-border/60 px-3 py-2 text-meta">
                        <summary className="cursor-pointer">证据消息（{item.evidence.length}）</summary>
                        <ul className="mt-2 space-y-2">
                          {item.evidence.map((source) => (
                            <li key={source.message_id}>
                              <span>消息 {source.message_id}</span>
                              {onLocate && item.source_conversation_id && source.snippet && (
                                <Button size="sm" variant="ghost" onClick={() => onLocate(item.source_conversation_id, source.message_id)}>定位对话</Button>
                              )}
                              {source.explicit_request && <span className="ml-2 text-muted-foreground">明确记忆请求</span>}
                              {source.snippet && <p className="break-words text-body">{source.snippet}</p>}
                            </li>
                          ))}
                        </ul>
                      </details>
                    )}
                    <div className="flex flex-wrap gap-2">
                      {!candidate && <Button size="sm" variant="outline" onClick={() => setHistory(item)}>演进历史</Button>}
                      {item.editable && (
                        <Button size="sm" variant="outline" onClick={() => setEditor(item)}>纠正</Button>
                      )}
                      {!candidate && <Button
                        size="sm"
                        variant="outline"
                        disabled={change.isPending || (item.archived ? !item.restorable : item.pinned || item.protected)}
                        title={item.archived && !item.restorable ? '当前条目无法恢复' : undefined}
                        onClick={() => setPending({ action: item.archived ? 'restore' : 'archive', entry: item })}
                      >
                        {item.archived ? '恢复' : '归档'}
                      </Button>}
                      {!candidate && !item.archived && (
                        <Button size="sm" variant="outline" disabled={change.isPending}
                          onClick={() => setPending({ action: item.pinned ? 'unpin' : 'pin', entry: item })}>
                          {item.pinned ? '取消固定' : '固定'}
                        </Button>
                      )}
                      {!!item.sharing_state && item.sharing_state !== 'disabled' && !candidate && (
                        <Button size="sm" variant="outline" disabled={change.isPending}
                          onClick={() => setPending({ action: 'disable_sharing', entry: item })}>
                          关闭跨会话分享
                        </Button>
                      )}
                      <Button size="sm" variant="ghost" disabled={change.isPending}
                        onClick={() => setPending({ action: 'delete', entry: item })}>
                        永久删除
                      </Button>
                    </div>
                  </li>
                })}
              </ul>
            )}
            {profile.data.total > 0 || page > 1 ? (
              <Pagination total={profile.data.total} page={page} limit={limit} itemLabel="条可见记忆"
                onPageChange={setPage} onLimitChange={(size) => { setLimit(size); setPage(1) }} />
            ) : null}
          </section>}
        </>
      )}
      {editor && (
        <ProfileWriteDialog botId={botId} kind={kind} profileId={id}
          item={editor === 'new' ? undefined : editor}
          onClose={() => setEditor(undefined)} onSaved={() => setEditor(undefined)} />
      )}
      {history && <ProfileHistory botId={botId} item={history} onClose={() => setHistory(undefined)} />}
      <ConfirmDialog
        open={!!pending}
        onOpenChange={(open) => { if (!open) setPending(undefined) }}
        title={pending?.action === 'disable_sharing' ? '关闭这条记忆的跨会话分享？' : pending ? `确定${actionLabels[pending.action]}这条记忆？` : ''}
        description={pending ? actionDescriptions[pending.action] : undefined}
        destructive={pending?.action === 'delete'}
        confirmLabel={pending ? actionLabels[pending.action] : undefined}
        pending={change.isPending}
        onConfirm={() => { if (pending) change.mutate(pending) }}
      />
    </Card>
  )
}


function ProfileWriteDialog({ botId, kind, profileId, item, onClose, onSaved }: {
  botId: number
  kind: ProfileKind
  profileId?: string
  item?: ProfileEntry
  onClose: () => void
  onSaved: (id: string) => void
}) {
  const client = useQueryClient()
  const write = useMutation({
    mutationFn: ({ id, body }: { id: string; body: Record<string, string> }) => apiRequest(
      `${endpoint}/${kind}/${id}/entries${item ? `/${item.id}` : ''}` + toQueryString({ bot_id: botId }),
      { method: item ? 'PUT' : 'POST', body },
    ),
    onSuccess: async (_, { id }) => {
      await client.invalidateQueries({ queryKey: ['memory-profiles', botId] })
      await client.invalidateQueries({ queryKey: ['knowledge', 'summary', botId] })
      toast.success(item ? '记忆已纠正' : '记忆已新增')
      onSaved(id)
    },
  })
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const response = {
      category: String(form.get('category')).trim(),
      content: String(form.get('content')).trim(),
      source_conversation_id: String(form.get('conversation')).trim(),
      source_message_id: String(form.get('message')).trim(),
      ...(item ? { expected_updated_at: item.updated_at } : {}),
    }
    write.mutate({ id: profileId ?? String(form.get('profile')), body: response })
  }
  return (
    <Dialog open onOpenChange={(open) => { if (!open && !write.isPending) onClose() }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{item ? '纠正记忆' : '新增记忆'}</DialogTitle>
          <DialogDescription>使用同一会话中仍获准用于记忆的原话作为证据。</DialogDescription>
        </DialogHeader>
        <form className="mt-4 space-y-3" onSubmit={submit}>
          {!profileId && (
            <label className="block space-y-1 text-body">
              {kind === 'personal' ? 'QQ 号' : '群号'}
              <Input name="profile" inputMode="numeric" pattern="[1-9][0-9]*" required />
            </label>
          )}
          <label className="block space-y-1 text-body">
            分类
            <Input name="category" defaultValue={item?.category} maxLength={80} required />
          </label>
          <label className="block space-y-1 text-body">
            记忆内容
            <Textarea name="content" defaultValue={item?.content} maxLength={500} required />
          </label>
          <label className="block space-y-1 text-body">
            来源会话 ID
            <Input name="conversation" defaultValue={item?.source_conversation_id}
              readOnly={Boolean(item)} maxLength={36} required />
          </label>
          <label className="block space-y-1 text-body">
            来源消息 ID
            <Input name="message" defaultValue={item?.evidence[0]?.message_id}
              inputMode="numeric" pattern="[1-9][0-9]*" required />
          </label>
          {write.error && <p role="alert" className="text-sm text-destructive">{describeError(write.error).description}</p>}
          <DialogFooter>
            <Button type="button" variant="outline" disabled={write.isPending} onClick={onClose}>取消</Button>
            <Button type="submit" disabled={write.isPending}>{write.isPending ? '保存中…' : '保存'}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

const profileEventPage = z.object({
  items: z.array(z.object({
    id: z.string(),
    operation: z.string(),
    created_at: z.string(),
    related_memory_id: z.string().nullish(),
  })),
  total: z.number(),
})
const profileEvents: Record<string, string> = {
  KEEP: '保留', UPDATE: '更新', MERGE: '整合', COMPRESS: '压缩', ARCHIVE: '归档',
  FORGET: '遗忘', CORRECT: '纠正', RESTORE: '恢复', CREATE: '新增', PIN: '固定', UNPIN: '取消固定', DELETE: '永久删除',
}

function ProfileHistory({ botId, item, onClose }: {
  botId: number
  item: ProfileEntry
  onClose: () => void
}) {
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(DEFAULT_PAGE_LIMIT)
  const events = useQuery({
    queryKey: ['memory-profile-events', botId, item.id, page, limit],
    gcTime: 0,
    queryFn: ({ signal }) => apiRequest(`/api/v1/memories/${item.id}/events` +
      toQueryString({ bot_id: botId, page, limit }), { signal }).then((raw) => decode(profileEventPage, raw)),
  })
  return (
    <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>演进历史</DialogTitle>
          <DialogDescription>查看此条记忆的维护与纠正记录。</DialogDescription>
        </DialogHeader>
        {events.isLoading && <FeedbackState variant="loading" />}
        {events.isError && <FeedbackState variant="error" error={events.error} onRetry={() => void events.refetch()} />}
        {events.isSuccess && (
          events.data.items.length === 0 ? <FeedbackState variant="empty" title="暂无演进记录" /> : (
            <>
              <ul className="divide-y divide-border/60">
                {events.data.items.map((event) => (
                  <li key={event.id} className="space-y-1 py-2">
                    <p className="text-body">{profileEvents[event.operation] ?? event.operation} · {formatDateTime(event.created_at)}</p>
                    {event.related_memory_id && <p className="break-all text-meta">关联条目：{event.related_memory_id}</p>}
                  </li>
                ))}
              </ul>
              <Pagination total={events.data.total} page={page} limit={limit} itemLabel="条记录"
                onPageChange={setPage} onLimitChange={(next) => { setLimit(next); setPage(1) }} />
            </>
          )
        )}
      </DialogContent>
    </Dialog>
  )
}
