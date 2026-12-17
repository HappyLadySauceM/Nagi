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
        description="系统自动分配各类内容的占比并压缩历史。实际预算还受会话所选模型限制，以下按默认模型预估。"
        icon={History}
        tag="Token"
      >
        <div className="grid gap-3 xl:grid-cols-3">
          {([
            ['意图判断', 'intent', 'intentTokens', 'intentOutputTokens'],
            ['日常回复', 'generation', 'agentTokens', 'agentOutputTokens'],
            ['后台学习', 'generation', 'learningTokens', 'learningOutputTokens'],
          ] as const).map(([title, usage, inputKey, outputKey]) => {
            const profile = catalog?.Profiles.find(p => p.ID === catalog.Defaults[usage])
            const capacity = profile?.ContextWindow || 32768
            const output = Math.min(draft.context[outputKey], profile?.MaxOutputTokens || capacity, Math.floor(capacity / 2))
            const input = Math.min(draft.context[inputKey], capacity - output - Math.floor(capacity / 20))
            return (
              <section key={inputKey} className="space-y-4 rounded-xl border p-4">
                <h3 className="font-medium">{title}</h3>
                <p className="break-all text-xs text-muted-foreground">{profile?.Model || '未选择模型'} · {profile?.ContextWindow ? capacity.toLocaleString() + ' Tokens' : '容量未知，按 32K 预估'}</p>
                {([inputKey, outputKey] as const).map(key => (
                  <NumberField key={key} id={'context-' + key} label={title + (key === inputKey ? "最大输入" : "最大输出")}
                    value={draft.context[key]} unit="Tokens" error={configErrors[key]}
                    onChange={value => setDraft({ ...draft, context: { ...draft.context, [key]: value } })} />
                ))}
                <div className="flex h-1.5 overflow-hidden rounded bg-muted" aria-hidden>
                  <span className="bg-blue-400" style={{ width: input / capacity * 100 + '%' }} />
                  <span className="bg-violet-400" style={{ width: output / capacity * 100 + '%' }} />
                </div>
                <p className="text-xs text-muted-foreground">有效输入 {input.toLocaleString()} · 输出 {output.toLocaleString()}</p>
              </section>
            )
          })}
        </div>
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
