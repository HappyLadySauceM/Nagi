import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'
import { z } from 'zod'
import { ConfirmDialog } from '../../../components/confirm-dialog'
import { FeedbackState } from '../../../components/feedback-state'
import { Pagination } from '../../../components/pagination'
import { Badge } from '../../../components/ui/badge'
import { Button } from '../../../components/ui/button'
import { Card } from '../../../components/ui/card'
import { Select } from '../../../components/ui/select'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '../../../components/ui/table'
import { contractError } from '../../../lib/api/adapters/guard'
import { apiRequest } from '../../../lib/api/client'
import { toQueryString } from '../../../lib/api/query-string'
import { describeError } from '../../../lib/errors'
import { formatDateTime } from '../../../lib/format'
import { DEFAULT_PAGE_LIMIT } from '../../../lib/search-params'

const endpoint = '/api/v1/memory-maintenance/jobs'
const states = {
  running: { label: '处理中', tone: 'warning' },
  succeeded: { label: '已完成', tone: 'success' },
  failed: { label: '失败', tone: 'destructive' },
} as const
const actions: Record<string, string> = {
  KEEP: '保留', UPDATE: '更新', MERGE: '整合', COMPRESS: '压缩', ARCHIVE: '归档', FORGET: '遗忘',
}
const jobSchema = z.object({
  id: z.string(),
  status: z.enum(['running', 'succeeded', 'failed']),
  scope_kind: z.string(),
  scope_id: z.union([z.string(), z.number()]),
  created_at: z.string(),
  finished_at: z.string().nullish(),
  items_examined: z.number(),
  items_changed: z.number(),
  retried_at: z.string().nullish(),
  action_counts: z.record(z.string(), z.number()).nullish(),
  error_code: z.string().nullish(),
})
const jobsSchema = z.object({ items: z.array(jobSchema), total: z.number() })

export function MaintenanceJobs({ botId }: { botId: number }) {
  const [status, setStatus] = useState('')
  const [page, setPage] = useState(1)
  const [limit, setLimit] = useState(DEFAULT_PAGE_LIMIT)
  const [pending, setPending] = useState<z.infer<typeof jobSchema>>()
  const client = useQueryClient()
  const jobs = useQuery({
    queryKey: ['memory-maintenance', botId, status, page, limit],
    queryFn: async ({ signal }) => {
      const raw = await apiRequest(endpoint + toQueryString({ bot_id: botId, status, page, limit }), { signal })
      const parsed = jobsSchema.safeParse(raw)
      if (!parsed.success) throw contractError(endpoint, '记忆维护任务响应格式异常')
      return parsed.data
    },
  })
  const retry = useMutation({
    mutationFn: (job: z.infer<typeof jobSchema>) => apiRequest(
      `${endpoint}/${job.id}/retry?bot_id=${botId}`, { method: 'POST' },
    ),
    onSuccess: async () => {
      setPending(undefined)
      await client.invalidateQueries({ queryKey: ['memory-maintenance', botId] })
      toast.success('维护任务已重新排队')
    },
    onError: (error) => toast.error('重试失败', { description: describeError(error).description }),
  })

  return (
    <Card className="overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/60 p-4">
        <h2 className="text-sm font-semibold">整理与遗忘任务</h2>
        <div className="flex gap-2">
          <Select
            aria-label="按维护状态筛选"
            value={status}
            onChange={(event) => { setStatus(event.target.value); setPage(1) }}
          >
            <option value="">全部状态</option>
            {Object.entries(states).map(([key, state]) => <option key={key} value={key}>{state.label}</option>)}
          </Select>
          <Button variant="outline" size="sm" disabled={jobs.isFetching} onClick={() => void jobs.refetch()}>刷新维护任务</Button>
        </div>
      </div>
      {jobs.isLoading && <FeedbackState variant="loading" />}
      {jobs.isError && <FeedbackState variant="error" error={jobs.error} onRetry={() => void jobs.refetch()} />}
      {jobs.isSuccess && (
        <>
          {jobs.data.items.length === 0 ? <FeedbackState variant="empty" title="暂无匹配的维护任务" /> : (
            <Table label="记忆维护任务列表">
              <TableHeader>
                <TableRow>
                  <TableHead>状态</TableHead>
                  <TableHead>来源会话</TableHead>
                  <TableHead>结果</TableHead>
                  <TableHead>时间</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {jobs.data.items.map((job) => (
                  <TableRow key={job.id}>
                    <TableCell><Badge variant={states[job.status].tone}>{states[job.status].label}</Badge></TableCell>
                    <TableCell>{job.scope_kind === 'group' ? '群聊' : '私聊'} {job.scope_id}</TableCell>
                    <TableCell>
                      <p>评估 {job.items_examined} 条 · 变更 {job.items_changed} 条</p>
                      {Object.entries(job.action_counts ?? {}).filter(([, count]) => count > 0).map(([action, count]) => (
                        <Badge key={action} variant="outline" className="mr-1">{actions[action] ?? action} {count}</Badge>
                      ))}
                      {job.error_code && <p className="font-mono text-warning">{job.error_code}</p>}
                    </TableCell>
                    <TableCell className="text-meta">{formatDateTime(job.finished_at || job.created_at)}</TableCell>
                    <TableCell className="text-right">
                      {job.status === 'failed' && (
                        <Button variant="outline" size="sm" disabled={retry.isPending || Boolean(job.retried_at)} onClick={() => setPending(job)}>
                          {job.retried_at ? '已重试' : '重试维护'}
                        </Button>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {(jobs.data.total > 0 || page > 1) && (
            <Pagination className="mx-4" total={jobs.data.total} page={page} limit={limit} itemLabel="个任务"
              onPageChange={setPage} onLimitChange={(size) => { setLimit(size); setPage(1) }} />
          )}
        </>
      )}
      <ConfirmDialog
        open={Boolean(pending)}
        onOpenChange={(open) => { if (!open) setPending(undefined) }}
        title="重试这次记忆维护？"
        description="将同一档案重新加入维护队列，保留本次失败记录。"
        confirmLabel="确认重试"
        pending={retry.isPending}
        onConfirm={() => { if (pending) retry.mutate(pending) }}
      />
    </Card>
  )
}
