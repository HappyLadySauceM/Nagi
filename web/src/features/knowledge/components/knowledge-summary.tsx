import { RefreshCw } from 'lucide-react'
import { FeedbackState } from '../../../components/feedback-state'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Card } from '../../../components/ui/card'
import { Skeleton } from '../../../components/ui/skeleton'
import { formatCount } from '../../../lib/format'
import { useKnowledgeSummary } from '../queries'

export function KnowledgeSummaryCards({ botId }: { botId?: number }) {
  const summary = useKnowledgeSummary(botId)

  if (botId === undefined) {
    return <Card><FeedbackState variant="empty" title="先选择机器人账号" /></Card>
  }

  if (summary.isLoading) {
    return (
      <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-5">
        {Array.from({ length: 5 }).map((_, index) => (
          <Skeleton key={index} className="h-20 w-full" />
        ))}
      </div>
    )
  }
  if (summary.isError) {
    return (
      <Card className="p-3">
        <FeedbackState
          compact
          variant="error"
          error={summary.error}
          onRetry={() => void summary.refetch()}
        />
      </Card>
    )
  }
  if (!summary.data) {
    return null
  }

  const data = summary.data
  const cards = [
    {
      label: '记忆总数',
      value: formatCount(data.memories.total),
    },
    { label: '生效', value: formatCount(data.memories.active) },
    { label: '待核实', value: formatCount(data.memories.candidate) },
    { label: '已替代', value: formatCount(data.memories.superseded) },
    { label: '已归档', value: formatCount(data.memories.archived) },
  ]

  return (
    <div className="space-y-2">
      <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-5">
        {cards.map((card) => (
          <Card key={card.label} className="p-3">
            <div className="text-xs text-muted-foreground">{card.label}</div>
            <div className="mt-1 text-xl font-semibold tabular-nums text-foreground">{card.value}</div>
          </Card>
        ))}
      </div>
      <Card className="flex flex-col gap-2 px-3 py-2 text-meta text-muted-foreground sm:flex-row sm:flex-wrap sm:items-center sm:gap-x-4">
        <span className="flex flex-wrap items-center gap-1.5">
          学习任务
          <Badge variant={data.extraction.enabled ? 'success' : 'warning'}>
            {data.extraction.enabled ? '已开启' : '未开启'}
          </Badge>
          <span className="tabular-nums">
            待处理 {formatCount(data.extraction.pendingJobs)} · 处理中 {formatCount(data.extraction.processingJobs)} · 失败 {formatCount(data.extraction.failedJobs)}
          </span>
          <span className="tabular-nums text-muted-foreground">
            · 已索引 {formatCount(data.extraction.indexTotal ?? 0)} 条消息 · 待扩展 {formatCount(data.extraction.indexPending ?? 0)} 条
          </span>
          {data.extraction.lastErrorCode ? (
            <span className="font-mono text-warning">{data.extraction.lastErrorCode}</span>
          ) : null}
        </span>
        <Button
          variant="ghost"
          size="sm"
          className="h-7 px-2 text-meta sm:ml-auto"
          onClick={() => void summary.refetch()}
        >
          <RefreshCw className="size-3" aria-hidden />
          刷新摘要
        </Button>
      </Card>
    </div>
  )
}
