import { useQuery } from '@tanstack/react-query'
import { ExternalLink, RefreshCw } from 'lucide-react'
import { Button } from '../../../components/ui/button'
import { apiRequest } from '../../../lib/api/client'
import type { SettingsLangfuse } from '../../../lib/api/contracts'
import { formatDateTime } from '../../../lib/format'

interface Delivery {
  Sent: number
  Failed: number
  Spans: number
  LastSuccess: string | null
  LastFailure: string | null
}

export function ExportStatus({ saved }: { saved?: SettingsLangfuse }) {
  const query = useQuery({
    queryKey: ['langfuse', 'exports'],
    queryFn: ({ signal }) => apiRequest<Delivery>('/api/v1/settings/langfuse/exports', { signal }),
    refetchInterval: 30000,
    retry: false,
  })
  const stats = query.data
  const site = saved?.baseURL
  const failed = stats?.LastFailure && (!stats.LastSuccess || Date.parse(stats.LastFailure) > Date.parse(stats.LastSuccess))
  return (
    <section className="space-y-4 rounded-xl border bg-card p-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-sm font-semibold">导出概览</h2>
        <div className="flex gap-2">
          {site && /^https?:\/\//i.test(site) && <Button asChild variant="outline" size="sm">
            <a href={site} target="_blank" rel="noreferrer">打开已保存站点 <ExternalLink /></a>
          </Button>}
          <Button variant="outline" size="sm" disabled={query.isFetching} onClick={() => void query.refetch()}><RefreshCw />刷新统计</Button>
        </div>
      </div>
      <dl className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {[
          ['控制台配置', !saved ? '沿用服务端' : !saved.enabled ? '已关闭' : saved.exportRawContent ? '包含正文' : '仅元数据'],
          ['成功批次', stats?.Sent ?? '—'], ['失败批次', stats?.Failed ?? '—'], ['已发送 Span', stats?.Spans ?? '—'],
        ].map(([key, value]) => <div key={key} className="rounded-lg bg-muted/50 p-4">
          <dt className="text-meta text-muted-foreground">{key}</dt><dd className="mt-2 text-lg font-semibold tabular-nums">{value}</dd>
        </div>)}
      </dl>
      <div className="space-y-1 text-meta text-muted-foreground">
        {query.isError ? <p role="alert">统计刷新失败，请重试。</p> : stats && <>
          {failed && <p className="text-destructive">最近一批导出失败，请检查站点地址、网络和密钥是否属于同一项目。</p>}
          <p>最近成功 {stats.LastSuccess ? formatDateTime(stats.LastSuccess) : '暂无'} · 最近失败 {stats.LastFailure ? formatDateTime(stats.LastFailure) : '暂无'}</p>
        </>}
        <p>统计本进程启动以来的所有站点，每 30 秒刷新。可在运行记录中复制 Trace ID 到对应站点检索。</p>
      </div>
    </section>
  )
}
