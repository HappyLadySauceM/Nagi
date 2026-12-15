import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { History, Workflow } from 'lucide-react'
import { toast } from 'sonner'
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
      <div className="grid gap-4 lg:grid-cols-2">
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
        {([['intentTokens','意图上下文'],['agentTokens','回复上下文'],
          ['recentTokens','近期原文保护'],['summaryTokens','摘要上限'],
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
