import { useState, type FormEvent } from 'react'
import { toast } from 'sonner'
import { FeedbackState } from '../../../components/feedback-state'
import { PageHeader } from '../../../components/page-header'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Card } from '../../../components/ui/card'
import { Input } from '../../../components/ui/input'
import { Skeleton } from '../../../components/ui/skeleton'
import { ApiError } from '../../../lib/api/client'
import type { ExtractionSettings } from '../../../lib/api/contracts'
import { describeError } from '../../../lib/errors'
import { useExtractionSettings, useSaveExtractionSettings } from '../queries'

const EXTRACTION_FIELDS = [
  ['concurrency', '并发数', 1, 16],
  ['tokenBudget', '新增内容阈值（tokens）', 1024, 8192],
  ['idleMinutes', '空闲触发（分钟）', 1, 120],
  ['waitMinutes', '最长等待（分钟）', 1, 120],
  ['pollIntervalMs', '轮询间隔（毫秒）', 1, 60000],
  ['leaseDurationMs', '租约时长（毫秒）', 1, 1800000],
  ['maxAttempts', '最大尝试次数', 1, 10],
] as const

function ExtractionSettingsForm({ settings }: { settings: ExtractionSettings }) {
  const save = useSaveExtractionSettings()
  const [error, setError] = useState('')
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    setError('')
    const fields = new FormData(event.currentTarget)
    const delays = String(fields.get('retryDelaysMs')).split(/[,，]/).map((value) => value.trim())
    const retryDelaysMs = delays.map(Number)
    if (delays.some((value) => !/^[0-9]+$/.test(value)) ||
        retryDelaysMs.some((value) => !Number.isSafeInteger(value) || value < 1)) {
      setError('请输入逗号分隔的正整数重试延迟。')
      return
    }
    const next = { ...settings, enabled: fields.has('enabled'), retryDelaysMs }
    for (const [field] of EXTRACTION_FIELDS) {
      next[field] = Number(fields.get(field))
    }
    save.mutate(next, {
      onSuccess: () => toast.success('抽取设置已保存'),
      onError: (cause) => {
        if (cause instanceof ApiError && cause.status === 409) {
          setError('抽取设置已被其他页面修改，请刷新后重新编辑。')
          return
        }
        setError(describeError(cause).description)
      },
    })
  }

  return (
    <form onSubmit={submit} className="space-y-3">
      <fieldset disabled={!settings.editable || save.isPending} className="space-y-3">
        <label className="inline-flex items-center gap-2 text-sm">
          <input type="checkbox" role="switch" name="enabled" defaultChecked={settings.enabled} />
          自动抽取
        </label>
        <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-4">
          {EXTRACTION_FIELDS.map(([field, label, min, max]) => (
            <label key={field} className="space-y-1 text-xs text-muted-foreground">
              <span>{label}</span>
              <Input type="number" name={field} min={min} max={max} step={1} defaultValue={settings[field]} required />
            </label>
          ))}
          <label className="space-y-1 text-xs text-muted-foreground">
            <span>重试延迟（毫秒，逗号分隔）</span>
            <Input name="retryDelaysMs" defaultValue={settings.retryDelaysMs.join(', ')} required />
          </label>
        </div>
        {settings.editable ? <Button type="submit" size="sm">{save.isPending ? '保存中…' : '保存抽取设置'}</Button> : null}
      </fieldset>
      {error ? <p role="alert" className="text-xs text-destructive">{error}</p> : null}
    </form>
  )
}

export function ExtractionSettingsPanel() {
  const settings = useExtractionSettings()
  const data = settings.data

  return (
    <section className="space-y-4">
      <PageHeader title="设置" description="自动学习参数可在此修改。后台整理与遗忘的模型、并发和预算由部署配置管理。" />
      <Card className="space-y-4 p-4">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="text-sm font-semibold">抽取设置</h2>
          <Badge variant="outline">{data?.editable ? "全局配置" : "全局只读"}</Badge>
          <Badge variant={data?.enabled ? 'success' : 'warning'}>
            {settings.isLoading ? '读取中' : data?.enabled ? '已开启' : data?.source === 'database' ? '已暂停' : '未开启（默认关闭）'}
          </Badge>
        </div>
        {settings.isLoading ? <Skeleton className="h-24 w-full" /> : null}
        {settings.isError ? (
          <FeedbackState
            compact
            variant="error"
            error={settings.error}
            onRetry={() => void settings.refetch()}
          />
        ) : null}
        {data ? (
          <>
            <p className="text-xs text-muted-foreground">
              全局配置。关闭后暂停新任务，重新开启后继续处理积压。来源 {data.source === 'database' ? '控制台配置' : '部署配置'} · 版本 {data.version}
            </p>
            <ExtractionSettingsForm key={data.version} settings={data} />
            <p className="text-xs text-muted-foreground">
              仅学习具有有效记忆写入授权的消息。
            </p>
          </>
        ) : null}
      </Card>
    </section>
  )
}
