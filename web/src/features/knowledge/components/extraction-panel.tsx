import { useState } from 'react'
import { RefreshCw, RotateCcw } from 'lucide-react'
import { toast } from 'sonner'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FeedbackState } from '../../../components/feedback-state'
import { PageHeader } from '../../../components/page-header'
import { Pagination } from '../../../components/pagination'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Card } from '../../../components/ui/card'
import { Input } from '../../../components/ui/input'
import { Select } from '../../../components/ui/select'
import { Skeleton } from '../../../components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '../../../components/ui/table'
import {
  EXTRACTION_JOB_STATUS_LABELS,
  type ExtractionJob,
  type ExtractionJobStatus,
} from '../../../lib/api/contracts'
import { describeError } from '../../../lib/errors'
import { formatDateTime, formatRelativeTime } from '../../../lib/format'
import { useAccountContext } from '../../accounts/account-context'
import { useExtractionJobs, useRetryExtractionJob } from '../queries'

const JOB_STATUS_VARIANTS: Record<
  ExtractionJobStatus,
  'secondary' | 'warning' | 'success' | 'destructive' | 'outline'
> = {
  pending: 'secondary',
  processing: 'warning',
  done: 'success',
  failed: 'destructive',
  cancelled: 'outline',
}

const STATUS_OPTIONS: ExtractionJobStatus[] = [
  'pending',
  'processing',
  'done',
  'failed',
  'cancelled',
]

function retryBlockedReason(job: ExtractionJob): string {
  if (job.status !== 'failed') {
    return '仅失败任务可以重试'
  }
  if (!job.sourceAvailable) {
    return '来源消息已不可用，不能重试'
  }
  if (job.manualRetries >= 1) {
    return '已达到最多 1 次手动重试'
  }
  return ''
}

function scopeLabel(job: ExtractionJob): string {
  const kind = job.scopeType === 'group' ? '群聊' : job.scopeType === 'private' ? '私聊' : job.scopeType
  return kind ? `${kind} ${job.scopeId}` : '—'
}

export function ExtractionPanel() {
  const { selectedBotId, selectedAccount } = useAccountContext()
  const [status, setStatus] = useState<ExtractionJobStatus | ''>('')
  const [conversationId, setConversationId] = useState('')
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(20)
  const [pendingRetry, setPendingRetry] = useState<ExtractionJob | null>(null)

  const jobs = useExtractionJobs(selectedBotId, { status, conversationId, page, limit })
  const retry = useRetryExtractionJob()

  const changeStatus = (next: ExtractionJobStatus | '') => {
    setStatus(next)
    setPage(1)
  }
  const changeConversation = (next: string) => {
    setConversationId(next)
    setPage(1)
  }

  const runRetry = () => {
    if (!pendingRetry) {
      return
    }
    retry.mutate(pendingRetry.id, {
      onSuccess: () => {
        toast.success('学习任务已重新排队', {
          description: '本次操作计入 1 次手动重试；失败的来源消息仍需保持可用。',
        })
        setPendingRetry(null)
      },
      onError: (error) => {
        toast.error('重试失败', { description: describeError(error).description })
      },
    })
  }

  const rows = jobs.data?.items ?? []

  return (
    <div className="space-y-4">
      <PageHeader
        title="记忆维护"
        description={`学习任务按当前会话授权处理。当前账号：${selectedAccount?.nickname || selectedBotId || '未识别'}。`}
        actions={
          <Button
            variant="outline"
            size="sm"
            disabled={!selectedBotId || jobs.isFetching}
            onClick={() => void jobs.refetch()}
          >
            <RefreshCw
              className={jobs.isFetching ? 'size-3.5 animate-spin' : 'size-3.5'}
              aria-hidden
            />
            刷新
          </Button>
        }
      />

      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center gap-2 border-b border-border/60 px-5 py-3">
          <h2 className="text-sm font-semibold">学习任务</h2>
          <Badge variant="outline">最多手动重试 1 次</Badge>
          <div className="ml-auto flex flex-wrap items-center gap-2">
            <Select
              aria-label="按任务状态筛选"
              containerClassName="w-[132px]"
              className="h-8 text-xs"
              value={status}
              onChange={(event) => changeStatus(event.target.value as ExtractionJobStatus | '')}
            >
              <option value="">全部状态</option>
              {STATUS_OPTIONS.map((value) => (
                <option key={value} value={value}>
                  {EXTRACTION_JOB_STATUS_LABELS[value]}
                </option>
              ))}
            </Select>
            <Input
              aria-label="按会话 ID 筛选"
              className="h-8 w-[190px] text-xs"
              placeholder="会话 ID"
              value={conversationId}
              onChange={(event) => changeConversation(event.target.value)}
            />
          </div>
        </div>

        {!selectedBotId ? (
          <FeedbackState variant="empty" title="先选择机器人账号" />
        ) : jobs.isLoading ? (
          <div className="space-y-2 p-5">
            {Array.from({ length: 5 }).map((_, index) => (
              <Skeleton key={index} className="h-12 w-full" />
            ))}
          </div>
        ) : jobs.isError ? (
          <FeedbackState
            variant="error"
            error={jobs.error}
            onRetry={() => void jobs.refetch()}
          />
        ) : rows.length === 0 ? (
          <FeedbackState
            variant="empty"
            title={status || conversationId ? '没有匹配的学习任务' : '还没有学习任务'}
            description={
              status || conversationId
                ? '当前筛选条件下没有任务，可调整状态或清空会话 ID。'
                : '抽取开启后，新增消息会按授权代际进入任务队列。'
            }
          />
        ) : (
          <Table label="记忆学习任务列表">
            <TableHeader>
              <TableRow>
                <TableHead>任务</TableHead>
                <TableHead>状态</TableHead>
                <TableHead>作用域</TableHead>
                <TableHead>会话</TableHead>
                <TableHead>消息</TableHead>
                <TableHead className="text-right">尝试</TableHead>
                <TableHead>失败码</TableHead>
                <TableHead>来源</TableHead>
                <TableHead>下次运行</TableHead>
                <TableHead className="text-right">操作</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((job) => {
                const blocked = retryBlockedReason(job)
                return (
                  <TableRow key={job.id}>
                    <TableCell className="font-mono text-meta">
                      <span title={job.batchId || job.id}>{(job.batchId || job.id).slice(0, 8)}</span>
                      {job.batchId && job.status === 'done' && <details className="mt-1 text-muted-foreground">
                        <summary className="cursor-pointer">{job.batchSize} 条 · {job.inputTokens} tokens</summary>
                        {job.threadCount > 0 && <p>话题 {job.threadCount} 个 · 续接 {job.continued} 个</p>}
                        {job.imageCount > 0 && <p>图片描述 {job.imagesRead} / {job.imageCount} 张</p>}
                        <p>模型信号 {job.signals} 项{job.rejected > 0 && ` · 另有 ${job.rejected} 项缺少对应证据，已跳过`}</p>
                        <p className="max-w-60 whitespace-normal">来源 {job.batchSources}</p>
                      </details>}
                      <div className="mt-0.5 text-muted-foreground">
                        {job.createdAt ? formatRelativeTime(job.createdAt) : '—'}
                      </div>
                    </TableCell>
                    <TableCell>
                      <Badge variant={JOB_STATUS_VARIANTS[job.status]}>
                        {EXTRACTION_JOB_STATUS_LABELS[job.status]}
                      </Badge>
                    </TableCell>
                    <TableCell className="text-meta text-muted-foreground">{scopeLabel(job)}</TableCell>
                    <TableCell className="max-w-[160px] truncate font-mono text-meta" title={job.conversationId}>
                      {job.conversationId || '—'}
                    </TableCell>
                    <TableCell className="font-mono text-meta tabular-nums">{job.messageId || '已清理'}</TableCell>
                    <TableCell className="text-right font-mono text-meta tabular-nums">
                      {job.attempts}
                      {job.roundAttempts > 0 ? <span className="text-muted-foreground"> / {job.roundAttempts}</span> : null}
                    </TableCell>
                    <TableCell className="font-mono text-meta">
                      {job.lastErrorCode ? <span className="text-warning">{failureLabel(job.lastErrorCode)}</span> : '—'}
                    </TableCell>
                    <TableCell>
                      <Badge variant={job.sourceAvailable ? 'success' : 'warning'}>
                        {job.sourceAvailable ? '可用' : '已失效'}
                      </Badge>
                      {job.manualRetries > 0 ? (
                        <div className="mt-1 text-meta text-muted-foreground">手动 {job.manualRetries} 次</div>
                      ) : null}
                    </TableCell>
                    <TableCell className="text-meta text-muted-foreground" title={job.nextRunAt ? formatDateTime(job.nextRunAt) : undefined}>
                      {job.nextRunAt ? formatRelativeTime(job.nextRunAt) : '—'}
                    </TableCell>
                    <TableCell>
                      <div className="flex justify-end">
                        <Button
                          variant="outline"
                          size="sm"
                          className="h-8 px-2 text-meta"
                          disabled={blocked !== '' || retry.isPending}
                          title={blocked || '重新排队该失败任务'}
                          onClick={() => setPendingRetry(job)}
                        >
                          <RotateCcw className="size-3" aria-hidden />
                          重试
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        )}

        {rows.length > 0 ? (
          <div className="px-5 pb-4">
            <Pagination
              total={jobs.data?.total ?? 0}
              page={page}
              limit={limit}
              pending={jobs.isFetching}
              itemLabel="条来源"
              onPageChange={setPage}
              onLimitChange={(next) => {
                setLimit(next)
                setPage(1)
              }}
            />
          </div>
        ) : null}
      </Card>

      <ConfirmDialog
        open={pendingRetry !== null}
        onOpenChange={(open) => !open && setPendingRetry(null)}
        title="重新排队该学习任务？"
        description="仅失败且来源消息仍可用的任务可重试；每个任务最多手动重试 1 次，重复失败不会自动恢复。"
        details={
          pendingRetry
            ? [
                `任务：${pendingRetry.id}`,
                `失败码：${pendingRetry.lastErrorCode || '—'}`,
                `来源：${pendingRetry.sourceAvailable ? '可用' : '已失效'}`,
              ]
            : undefined
        }
        confirmLabel="确认重试"
        pending={retry.isPending}
        onConfirm={runRetry}
      />
    </div>
  )
}

function failureLabel(code: string) {
  const match = /^(extract|attribution)_(.+)$/.exec(code)
  if (!match) return code
  const labels: Record<string,string> = {timeout:'请求超时',rate_limited:'请求限流',unavailable:'服务不可用',context_limit:'输入过大',transport:'连接失败',cancelled:'请求取消'}
  return (match[1]==='extract'?'事实提取':'归属复核')+' · '+(labels[match[2]] ?? match[2])
}
