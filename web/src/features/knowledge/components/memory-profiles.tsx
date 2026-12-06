import { useState } from 'react'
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
import { Card } from '../../../components/ui/card'
import { Select } from '../../../components/ui/select'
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
  items: z.array(z.object({ id: z.string(), active: z.number(), archived: z.number() })),
  total: z.number(),
})
const entry = z.object({
  id: z.string(),
  content: z.string(),
  category: z.string(),
  source_kind: z.enum(['group', 'private']),
  source_id: z.string(),
  portable: z.boolean(),
  pinned: z.boolean(),
  protected: z.boolean(),
  archived: z.boolean(),
  archive_reason: z.string(),
  archive_previous_status: z.string(),
  restorable: z.boolean(),
  purge_after: z.string().nullable(),
  updated_at: z.string(),
})
const detailPage = z.object({
  active: z.number(),
  archived: z.number(),
  capacity: z.number(),
  items: z.array(entry),
  total: z.number(),
})
const profileLabels = { personal: '个人档案', group: '群档案' }
const categoryLabels: Record<string, string> = {
  address: '称呼', interest: '兴趣', reply_style: '回复偏好',
}
const archiveReasons: Record<string, string> = {
  low_value: '价值较低', duplicate: '内容重复', expired: '已过期', low_use: '近期使用较少', manual: '手动归档',
  source_unavailable: '来源不可用', superseded: '已被替代',
}
const actionLabels = { archive: '归档', restore: '恢复', pin: '固定', unpin: '取消固定', delete: '永久删除' }
type Action = keyof typeof actionLabels
const actionDescriptions: Record<Action, string> = {
  archive: '归档后将停止使用该来源的这条记忆，可在清理前恢复。',
  restore: '这条记忆将恢复到归档前的状态。',
  pin: '固定后，自动维护将保留这条记忆。',
  unpin: '取消固定后，自动维护可按当前规则评估这条记忆。',
  delete: '永久删除该来源里的这条记忆后将无法恢复。',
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
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(DEFAULT_PAGE_LIMIT)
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
      <PageHeader title="个人与群档案" />
      {id ? (
        <ProfileDetails key={id} botId={botId} kind={kind} id={id} onBack={() => setId('')} />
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
                        <span className="text-meta text-muted-foreground">{profile.active} 条活跃 · {profile.archived} 条归档</span>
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
    </div>
  )
}

function ProfileDetails({ botId, kind, id, onBack }: {
  botId: number
  kind: ProfileKind
  id: string
  onBack: () => void
}) {
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(DEFAULT_PAGE_LIMIT)
  const [pending, setPending] = useState<{ action: Action; entry: z.infer<typeof entry> }>()
  const client = useQueryClient()
  const path = `${endpoint}/${kind}/${id}`
  const profile = useQuery({
    queryKey: ['memory-profiles', botId, kind, id, 'detail', page, limit],
    staleTime: 0,
    gcTime: 0,
    queryFn: ({ signal }) => apiRequest(path + toQueryString({ bot_id: botId, page, limit }), { signal })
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
    onSuccess: async () => {
      setPending(undefined)
      await client.invalidateQueries({ queryKey: ['memory-profiles', botId] })
      await client.invalidateQueries({ queryKey: ['memories'] })
      toast.success('记忆状态已更新')
    },
    onError: (error) => {
      setPending(undefined)
      void profile.refetch()
      toast.error('记忆状态更新失败', { description: describeError(error).description })
    },
  })

  return (
    <Card className="gap-4 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-base font-medium">{profileLabels[kind]} · {id}</h2>
        <div className="flex gap-2">
          <Button variant="outline" size="sm" disabled={profile.isFetching} onClick={() => void profile.refetch()}>刷新</Button>
          <Button variant="outline" size="sm" onClick={onBack}>返回档案列表</Button>
        </div>
      </div>
      {profile.isLoading ? <FeedbackState variant="loading" /> : null}
      {profileMissing ? (
        <FeedbackState variant="empty" title="该档案暂无可见条目" />
      ) : profile.isError ? (
        <FeedbackState variant="error" error={profile.error} onRetry={() => void profile.refetch()} />
      ) : null}
      {profile.isSuccess && (
        <>
          {profile.data.total > 0 ? (
            <p className="text-meta text-muted-foreground">
              可见活跃条目 {profile.data.active} · 容量阈值 {profile.data.capacity} 条 · 已归档 {profile.data.archived} 条
            </p>
          ) : null}
          {profile.data.items.length === 0 ? (
            <FeedbackState variant="empty" title="此页没有可见条目" />
          ) : (
            <ul className="divide-y divide-border/60">
              {profile.data.items.map((item) => (
                <li key={item.id} className="space-y-2 py-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge variant={item.archived ? 'secondary' : 'success'}>{item.archived ? '已归档' : '活跃'}</Badge>
                    {item.pinned ? <Badge variant="accent">已固定</Badge> : null}
                    {item.protected ? <Badge variant="secondary">受保护</Badge> : null}
                    {item.archive_previous_status === 'candidate' ? <Badge variant="warning">归档前待审批</Badge> : null}
                    {item.archive_previous_status === 'superseded' ? <Badge variant="secondary">归档前已取代</Badge> : null}
                    {categoryLabels[item.category] ? <Badge variant="secondary">{categoryLabels[item.category]}</Badge> : null}
                  </div>
                  <p className="break-words text-body">{item.content}</p>
                  <p className="text-meta text-muted-foreground">
                    {kind === 'group' ? '适用群' : item.source_kind === 'group' ? '来源群' : '来源私聊'} {item.source_id}
                    {' · '}{item.portable ? '合规群聊可用于对本人回复' : '仅来源范围可用'}
                    {item.archived && archiveReasons[item.archive_reason] ? ` · ${archiveReasons[item.archive_reason]}` : ''}
                    {item.purge_after ? ` · 清理时间 ${formatDateTime(item.purge_after)}` : ''}
                  </p>
                  <div className="flex flex-wrap gap-2">
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={change.isPending || (item.archived ? !item.restorable : item.pinned || item.protected)}
                      title={item.archived && !item.restorable ? '当前条目无法恢复' : undefined}
                      onClick={() => setPending({ action: item.archived ? 'restore' : 'archive', entry: item })}
                    >
                      {item.archived ? '恢复' : '归档'}
                    </Button>
                    {!item.archived && (
                      <Button size="sm" variant="outline" disabled={change.isPending}
                        onClick={() => setPending({ action: item.pinned ? 'unpin' : 'pin', entry: item })}>
                        {item.pinned ? '取消固定' : '固定'}
                      </Button>
                    )}
                    <Button size="sm" variant="ghost" disabled={change.isPending}
                      onClick={() => setPending({ action: 'delete', entry: item })}>
                      永久删除
                    </Button>
                  </div>
                </li>
              ))}
            </ul>
          )}
          {profile.data.total > 0 || page > 1 ? (
            <Pagination total={profile.data.total} page={page} limit={limit} itemLabel="条可见记忆"
              onPageChange={setPage} onLimitChange={(size) => { setLimit(size); setPage(1) }} />
          ) : null}
        </>
      )}
      <ConfirmDialog
        open={!!pending}
        onOpenChange={(open) => { if (!open) setPending(undefined) }}
        title={pending ? `确定${actionLabels[pending.action]}这条记忆？` : ''}
        description={pending ? actionDescriptions[pending.action] : undefined}
        destructive={pending?.action === 'delete'}
        confirmLabel={pending ? actionLabels[pending.action] : undefined}
        pending={change.isPending}
        onConfirm={() => { if (pending) change.mutate(pending) }}
      />
    </Card>
  )
}
