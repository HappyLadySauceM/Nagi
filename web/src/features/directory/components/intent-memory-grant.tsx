import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FeedbackState } from '../../../components/feedback-state'
import { InfoRow } from '../../../components/info-row'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Switch } from '../../../components/ui/switch'
import { contractError } from '../../../lib/api/adapters/guard'
import { ApiError, apiRequest } from '../../../lib/api/client'
import { queryKeys } from '../../../lib/query-keys'
import { useScope } from '../../scopes/queries'

const grantKey = ['settings', 'intent-memory'] as const
const grantSchema = z.object({
  Allow: z.boolean(),
  HasGrant: z.boolean(),
  IntentEnabled: z.boolean(),
  Destination: z.string(),
  DestinationName: z.string(),
  Version: z.int().positive(),
})

interface GrantChange {
  Allow: boolean
  Destination: string
  Version: number
}

interface GrantConfirmation {
  change: GrantChange
  destinationName: string
}

const refreshMessage = '授权状态或模型配置已变化。请核对刷新后的状态，再确认操作。'

export function IntentMemoryGrant({ botId, groupId, groupName }: {
  botId: number
  groupId: number
  groupName: string
}) {
  const client = useQueryClient()
  const endpoint = `/api/v1/settings/intent-memory/${botId}/${groupId}`
  const grant = useQuery({
    queryKey: [...grantKey, botId, groupId],
    queryFn: async ({ signal }) => {
      const result = grantSchema.safeParse(await apiRequest(endpoint, { signal }))
      if (!result.success) throw contractError(endpoint, '意图记忆授权格式不正确')
      return result.data
    },
    staleTime: 0,
    refetchOnWindowFocus: true,
  })
  const scope = useScope(botId, 'group', groupId)
  const [confirmation, setConfirmation] = useState<GrantConfirmation | null>(null)
  const [notice, setNotice] = useState('')
  const update = useMutation({
    mutationFn: (body: GrantChange) => apiRequest(endpoint, { method: 'PUT', body }),
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: queryKeys.settings })
      void client.invalidateQueries({ queryKey: ['models'] })
    },
    onSettled: () => client.invalidateQueries({ queryKey: grantKey }),
  })

  const current = grant.data
  const destination = current?.DestinationName || '当前默认意图模型'
  const stale = Boolean(current?.HasGrant && !current.Allow)
  const blocked = !scope.isSuccess ? '需要先读取本群的参与策略。'
    : !scope.data.enabled ? '请先在本群的参与策略中启用该会话。'
      : !scope.data.allowMemoryRead ? '请先在本群的数据权限中允许读取长期记忆。'
        : !current?.IntentEnabled ? '意图识别已关闭。'
          : !current.Destination ? '请先在系统配置中选择并验证默认意图模型。'
            : ''
  const busy = grant.isFetching || update.isPending
  const canGrant = !blocked && !scope.isFetching
  const status = current?.Allow ? (blocked ? '已授权 · 暂停使用' : '已授权')
    : stale ? '旧授权待处理' : '未授权'

  const refresh = () => {
    void grant.refetch()
    void scope.refetch()
  }

  const ask = (allow: boolean) => {
    if (!current || busy || (allow ? !canGrant : !current.HasGrant)) return
    setNotice('')
    setConfirmation({
      change: {
        Allow: allow,
        Destination: allow ? current.Destination : '',
        Version: current.Version,
      },
      destinationName: destination,
    })
  }

  const confirm = async () => {
    if (!current || !confirmation || update.isPending) return
    const { change } = confirmation
    if (!grant.isSuccess || change.Version !== current.Version ||
      (change.Allow && (!canGrant || change.Destination !== current.Destination))) {
      setConfirmation(null)
      setNotice(refreshMessage)
      refresh()
      return
    }

    try {
      await update.mutateAsync(change)
      setNotice(change.Allow ? '本群已授权当前意图模型。' : '本群的意图记忆授权已撤销。')
    } catch (error) {
      setNotice(error instanceof ApiError && error.kind === 'conflict'
        ? refreshMessage
        : '未能确认授权变更。请刷新查看当前状态。')
    } finally {
      setConfirmation(null)
    }
  }

  return (
    <section className="border-t border-border py-6" aria-label="意图识别记忆授权">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-3">
        <h3 className="text-sm font-medium">意图识别记忆授权</h3>
        {grant.isSuccess ? <Badge variant={current?.Allow && !blocked ? 'success' : stale ? 'warning' : 'secondary'}>{status}</Badge> : null}
      </div>
      <p className="text-meta leading-relaxed text-muted-foreground">
        授权适用于当前机器人账号、此群和当前意图模型。首判和冲突复核可收到当前发言人以及本轮经 @、引用或续问证据核验的相关群友的 QQ 号和名称。名称优先显示群名片，QQ 昵称可同时提供，排除私人备注。回复模型按本群的回复配置和有效权限使用这些身份。模型请求会展开本轮的真实 @，群聊原文保持原样。
      </p>
      <p className="mt-2 text-meta leading-relaxed text-muted-foreground">
        历史中无关群友的身份继续使用别名。意图模型只能读取本群已获准使用的相关个人画像、关系和群记忆。聊天历史及长期记忆的读写权限由群策略控制。
      </p>
      {grant.isPending ? <FeedbackState variant="loading" compact /> : null}
      {grant.isError ? (
        <FeedbackState variant="error" compact title="无法读取意图记忆授权" description="请确认控制台有管理权限，且后端已启用此接口。" onRetry={refresh} />
      ) : null}
      {grant.isSuccess && current ? (
        <div className="mt-3 space-y-3">
          <InfoRow label="当前目的地" value={current.Destination ? destination : '没有可用的默认意图模型'} />
          <div className="flex flex-wrap items-center gap-3">
            <Switch aria-label="允许当前意图模型读取授权记忆" checked={current.Allow} disabled={busy || (!current.Allow && !canGrant)} onCheckedChange={ask} />
            <span className="text-meta">{stale ? '向当前模型重新授权' : '授权当前模型'}</span>
            {stale ? <Button variant="outline" size="sm" disabled={busy} onClick={() => ask(false)}>撤销旧授权</Button> : null}
            <Button variant="ghost" size="sm" disabled={busy} onClick={refresh}>刷新授权</Button>
          </div>
          {stale ? <p className="text-meta leading-relaxed text-warning">旧授权对当前模型不生效。请核对当前目的地后重新授权，或撤销旧授权。</p> : null}
          {blocked ? <p className="text-meta leading-relaxed text-muted-foreground">{blocked}</p> : null}
        </div>
      ) : null}
      {notice ? <p className="mt-3 text-meta leading-relaxed" role="status">{notice}</p> : null}
      <ConfirmDialog
        open={confirmation !== null}
        onOpenChange={(open) => { if (!open && !update.isPending) setConfirmation(null) }}
        title={confirmation?.change.Allow ? '授权当前意图模型？' : '撤销本群的意图记忆授权？'}
        description={confirmation?.change.Allow
          ? `允许「${confirmation.destinationName}」在「${groupName}」的首判和冲突复核中接收当前发言人以及本轮经 @、引用或续问证据核验的相关群友的 QQ 号、群名片和 QQ 昵称，以及已经获准读取的相关长期记忆。`
          : `撤销「${groupName}」的意图记忆授权后，意图模型将失去这项许可。群策略中的聊天历史和长期记忆读写权限仍各自生效。`}
        confirmLabel={confirmation?.change.Allow ? '确认授权' : '确认撤销'}
        destructive={confirmation?.change.Allow === false}
        pending={update.isPending}
        onConfirm={() => void confirm()}
      />
    </section>
  )
}
