import { FeedbackState } from '../../../components/feedback-state'
import { Button } from '../../../components/ui/button'
import { ApiError } from '../../../lib/api/client'
import { describeError } from '../../../lib/errors'

export function ReadError({ error, retry }: { error: unknown; retry: () => void }) {
  if (error instanceof ApiError && error.status === 403) {
    return <FeedbackState compact variant="unauthorized" title="MCP 管理需要管理员令牌" description="请在服务端配置管理端鉴权后重试。" onRetry={retry} />
  }
  const presentation = describeError(error)
  return <FeedbackState compact variant={presentation.variant} error={error} onRetry={retry} />
}

export function CursorButtons({
  cursors, update, next, busy,
}: {
  cursors: string[]
  update: (cursors: string[]) => void
  next?: string
  busy: boolean
}) {
  if (!cursors.length && !next) return null
  return (
    <div className="flex items-center justify-end gap-2 py-2">
      <Button variant="outline" size="sm" disabled={busy || !cursors.length} onClick={() => update(cursors.slice(0, -1))}>上一页</Button>
      <span className="text-meta text-muted-foreground">第 {cursors.length + 1} 页</span>
      <Button variant="outline" size="sm" disabled={busy || !next} onClick={() => { if (next) update([...cursors, next]) }}>下一页</Button>
    </div>
  )
}
