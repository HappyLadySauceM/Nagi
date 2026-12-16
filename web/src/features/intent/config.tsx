import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { History, Workflow } from 'lucide-react'
import { toast } from 'sonner'
import { useModels } from '../settings/models'
import { useSystemSettings } from '../settings/queries'
import { SettingsCard } from '../settings/components/settings-card'
import { NumberField, SwitchField } from '../settings/components/fields'
import { Button } from '../../components/ui/button'
import { FeedbackState } from '../../components/feedback-state'
import { apiRequest } from '../../lib/api/client'
import { contextErrors } from '../settings/schema'
import { contextPayload, toSettingsView } from '../../lib/api/adapters/settings'
import { queryKeys } from '../../lib/query-keys'
import type {
  SettingsContext,
  SettingsIntent,
  SystemSettings,
} from '../../lib/api/contracts'
import { useEditGuard } from './edit-guard'

interface ConfigDraft {
  context: SettingsContext
  intent: SettingsIntent
}

function pickConfig(settings: SystemSettings): ConfigDraft {
  return {
    context: { ...settings.context },
    intent: { ...settings.intent },
  }
}

function serialize(draft: ConfigDraft | null): string {
  return draft ? JSON.stringify(draft) : ''
}

function IntentConfigForm() {
  const catalog = useModels().data?.Catalog
  const query = useSystemSettings()
  const client = useQueryClient()
  const [draft, setDraft] = useState<ConfigDraft | null>(null)
  const [version, setVersion] = useState(0)
  const baseline = useRef<ConfigDraft | null>(null)

  useEffect(() => {
    if (!query.data) return
    const next = pickConfig(query.data.settings)
    if (!draft || serialize(draft) === serialize(baseline.current)) {
      baseline.current = next
      setDraft(next)
      setVersion(query.data.version)
    }
    // Keep an edited draft on its original revision so concurrent changes produce a conflict.
    // 编辑中的草稿保留原版本，使并发修改产生明确冲突。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query.data])

  const change = useMutation({
    mutationFn: () => {
      if (!draft) throw new Error('配置尚未加载')
      return apiRequest('/api/v1/settings', {
        method: 'PATCH',
        body: {
          Version: version,
          Sections: {
            Context: contextPayload(draft.context),
            Intent: {
              Enabled: draft.intent.enabled,
            },
          },
        },
      }).then(toSettingsView)
    },
    onSuccess: (view) => {
      const next = pickConfig(view.settings)
      baseline.current = next
      setDraft(next)
      setVersion(view.version)
      client.setQueryData(queryKeys.settings, view)
      toast.success('意图配置已保存')
    },
  })

  const configErrors = useMemo(() => {
    return draft ? contextErrors(draft.context) : {}
  }, [draft])
  const dirty = !!draft && serialize(draft) !== serialize(baseline.current)
  const hasConfigErrors = Object.keys(configErrors).length > 0
  useEditGuard(dirty, change.isPending)

  if (query.isError) {
    return (
      <FeedbackState
        variant="error"
        error={query.error}
        onRetry={() => void query.refetch()}
      />
    )
  }
  if (!draft) return <p role="status">正在加载意图配置…</p>

  const updateIntent = (patch: Partial<SettingsIntent>) =>
    setDraft({ ...draft, intent: { ...draft.intent, ...patch } })

  return (
    <form
      className="space-y-4"
      onSubmit={(event) => {
        event.preventDefault()
        if (!dirty || change.isPending || hasConfigErrors) return
        change.mutate()
      }}
    >
      <p className="rounded-lg border border-primary/30 bg-primary/10 px-3 py-2 text-sm leading-relaxed">
        群聊和私聊根据当前消息决定是否回复。群内公开求助只有在开启主动模式且仍有发言额度时才会回复。
      </p>
      <div className="space-y-4">
      <SettingsCard
        id="intent-pipeline"
        title="回复决策流水线"
        description="关闭后只记录消息，不进行意图判断，也不会自动回复。"
        icon={Workflow}
        tag="全局"
      >
        <SwitchField
          id="intent-pipeline-enabled"
          label="回复决策流水线"
          description="控制消息是否进入回复判断。关闭后不会自动回复，也不会触发模型生成；消息仍按会话策略入库。"
          checked={draft.intent.enabled}
          onChange={(enabled) => updateIntent({ enabled })}
        />
      </SettingsCard>

      <SettingsCard
        id="intent-context"
        title="会话上下文"
        description="按模型容量限制实际预算，未填写模型窗口时上限为 32K。仅使用获授权的历史。"
        icon={History}
        tag="Token"
      >
        <div className="grid gap-3 lg:grid-cols-2">
        {(['generation','intent'] as const).map(usage => {
          const profile = catalog?.Profiles.find(p => p.ID === catalog.Defaults[usage])
          const requested = usage === 'generation' ? draft.context.agentTokens : draft.context.intentTokens
          const window = Math.min(requested, profile?.ContextWindow || 32768)
          const available = Math.max(0, window - (profile?.MaxOutputTokens || Math.min(4096, Math.floor(window / 8))) - Math.floor(window / 20))
          const shares = usage === 'generation'
            ? { 原文: draft.context.recentPercent, 摘要: draft.context.summaryPercent, 事实: draft.context.factPercent, 阶段: draft.context.stagePercent, 情景: draft.context.episodePercent, 画像: draft.context.portraitPercent, 关系: draft.context.relationPercent }
            : { 对话: draft.context.intentHistoryPercent, 事实: draft.context.intentFactPercent, 偏好: draft.context.intentStylePercent }
          return <div key={usage} className="rounded-2xl border p-4 space-y-3 text-sm">
            <p className="font-medium">默认{usage === 'generation' ? '回复' : '意图'}模型 · {profile?.Model} · 有效窗口 {window.toLocaleString()} Tokens</p>
            {!profile?.ContextWindow && <p className="text-amber-600">容量未知，按 32K 限制。保存模型时自动检测，也可手动填写。</p>}
            <p className="text-meta text-muted-foreground">输入上限 {available.toLocaleString()} · 分配预估（未扣除提示词、工具和当前消息）</p>
            <div className="grid grid-cols-10 gap-1 sm:grid-cols-[repeat(20,1fr)]" aria-hidden>
              {Array.from({length:100},(_,i)=>{
                let end=0
                const segment=Object.values(shares).findIndex(pct=>i<(end+=Math.max(0,pct??0)))
                return <span key={i} className="h-2 rounded-sm bg-muted transition-colors" style={segment<0?undefined:{background:budgetColor(segment)}}/>
              })}
            </div>
            <ul className="grid gap-2 sm:grid-cols-2">{Object.entries(shares).map(([label,pct],index)=>
              <li key={label} className="flex items-center gap-2 text-meta">
                <i className="size-2 rounded-sm" style={{background:budgetColor(index)}}/>
                {label} {pct}% <span className="ml-auto font-mono text-caption text-muted-foreground">{Math.floor(available*(pct??0)/100).toLocaleString()}</span>
              </li>)}</ul>
          </div>
        })}
        </div>
        <div className="grid gap-x-7 gap-y-4 lg:grid-cols-2">
        {([['intentTokens','意图上下文'],['agentTokens','回复上下文'],
          ['recentPercent','近期原文'],
          ['summaryPercent','压缩摘要'],
          ['factPercent','事实记忆'],
          ['stagePercent','阶段记忆'],
          ['episodePercent','情景记忆'],
          ['portraitPercent','人物画像'],
          ['relationPercent','社交关系'],
          ['intentHistoryPercent','意图·对话'],
          ['intentFactPercent','意图·事实与阶段'],
          ['intentStylePercent','意图·交流偏好'],
          ['learningPercent','学习·新消息'],
          ['compressionThresholdPercent','压缩触发比例'],['compressionTargetPercent','压缩目标比例']] as const).map(([key,label]) => (
          <div key={key}>
            <NumberField id={'context-'+key} label={label} value={draft.context[key]}
              onChange={value => setDraft({...draft,context:{...draft.context,[key]:value}})}
              unit={key.endsWith('Percent') ? '%' : 'Tokens'} error={configErrors[key]} />
            {(key==='agentTokens'||key==='intentTokens') && <div className="flex flex-wrap gap-1">
              {[16,32,64,128,256,500,1024].map(k => (
                <Button key={k} type="button" size="sm" variant={draft.context[key]===k*1024?'secondary':'ghost'}
                  aria-pressed={draft.context[key]===k*1024}
                  onClick={()=>setDraft({...draft,context:{...draft.context,[key]:k*1024}})}>
                  {k===1024?'1M':k+'K'}
                </Button>
              ))}
            </div>}
          </div>
        ))}
        </div>
        <SwitchField id="context-compress" label="自动压缩" description="达到阈值后使用会话生成模型整理早期对话，会额外消耗模型额度。"
          checked={draft.context.compressionEnabled}
          onChange={compressionEnabled=>setDraft({...draft,context:{...draft.context,compressionEnabled}})} />
      </SettingsCard>
      </div>

      {change.isError ? (
        <p role="alert" className="text-sm text-destructive">
          {change.error.message}
        </p>
      ) : null}

      <div className="sticky bottom-3 z-20 rounded-xl border border-border/80 bg-card/92 p-3 shadow-lg shadow-black/5 backdrop-blur">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="min-w-0 text-meta text-muted-foreground" aria-live="polite">
            {hasConfigErrors ? '有配置项需要修正' : dirty ? '有未保存的修改' : '配置已保存'}
          </div>
          <Button type="submit" disabled={!dirty || change.isPending || hasConfigErrors}>
            {change.isPending ? '保存中…' : '保存配置'}
          </Button>
        </div>
      </div>
    </form>
  )
}

export function IntentConfig() {
  return <IntentConfigForm />
}

function budgetColor(index:number) {
  return ['#669af9','#a08bfa','#3ac4b0','#eca969','#ed82aa','#90bb6c','#51b3d7'][index]
}
