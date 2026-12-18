import { CursorButtons, ReadError } from './mcp-list-controls'
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { ArrowLeft, RefreshCw } from 'lucide-react'
import { Button } from '../../../components/ui/button'
import { Badge } from '../../../components/ui/badge'
import { FeedbackState } from '../../../components/feedback-state'
import { formatDateTime } from '../../../lib/format'
import { MCP_PAGE_LIMIT, listConversations, listTurns, scopeLabel, type McpClient, type McpConversation } from '../mcp-access'

const outcomes: Record<string, string> = {
  started: '处理中', succeeded: '成功', denied: '拒绝', failed: '失败',
  canceled: '已取消', timed_out: '超时', invalid: '参数无效',
}

const actions: Record<string, string> = {
  nagi_message_search: '查找聊天消息',
  nagi_capabilities: '查看可用能力', nagi_inbound_list: '列出入站消息', nagi_inbound_evaluate: '评估入站消息',
  nagi_reply_preview: '预览回复', nagi_intent_evaluate: '判断发言意图', nagi_intent_regression: '批量检查对话',
}

function Timeline({ thread }: { thread: McpConversation }) {
  const [before, setBefore] = useState<string[]>([])
  const cursor = before.at(-1)
  const query = useQuery({
    queryKey: ['mcp-access', 'turns', thread.id, cursor],
    queryFn: ({ signal }) => listTurns(thread.id, cursor, signal),
    gcTime: 0, retry: false,
  })
  const turns = query.data ?? []
  return <div className="min-w-0 flex-1 space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-4">
      <div className="min-w-0 space-y-1">
        <h3 className="break-all text-sm font-semibold">{thread.name} · 对话 #{thread.id}</h3>
        <p className="text-meta text-muted-foreground">{thread.scope ? scopeLabel(thread.scope) : '未指定真实会话'} · 授权 v{thread.client_version}</p>
      </div>
      <Badge variant="outline">{thread.turns} 轮 · 模型调用 {thread.requests} 次</Badge>
    </div>
    {query.isPending && <FeedbackState compact variant="loading" />}
    {query.error && <ReadError error={query.error} retry={() => void query.refetch()} />}
    {before.length > 0 && <Button variant="ghost" size="sm" onClick={() => setBefore(before.slice(0, -1))}>查看较新轮次</Button>}
    {turns.length === MCP_PAGE_LIMIT && <Button size="sm" variant="outline" onClick={() => setBefore([...before, turns[turns.length - 1].id])}>查看更早轮次</Button>}
    {!query.isPending && !query.error && !turns.length && <p className="text-muted-foreground">已到对话开头</p>}
    <ol className="space-y-6">
      {[...turns].reverse().map((turn) => {
        const data = turn.dialogue
        return <li key={turn.id} className="space-y-2 text-sm">
          <p className="text-center text-meta text-muted-foreground">{formatDateTime(turn.started_at)} · {data?.input || data?.output ? '含正文' : data ? '问答摘要' : '操作摘要'}</p>
          <div className="ml-auto w-fit max-w-[88%] whitespace-pre-wrap break-words rounded-xl rounded-tr-sm bg-primary/10 px-4 py-3">
            <p className="mb-1 text-meta text-muted-foreground">客户端 · {data?.question || actions[turn.tool] || '工具调用'}</p>
            {data?.input}
          </div>
          <div className="w-fit max-w-[88%] whitespace-pre-wrap break-words rounded-xl rounded-tl-sm bg-muted/60 px-4 py-3">
            <p className="mb-1 text-meta font-medium">Nagi · {outcomes[turn.outcome] ?? turn.outcome}</p>
            {data?.output || data?.answer || (turn.outcome === 'succeeded' ? '本轮未记录返回内容' : '本轮没有可展示的回复')}
          </div>
          <details className="text-meta text-muted-foreground">
            <summary className="cursor-pointer">调用详情 · {turn.duration_ms} ms</summary>
            <p className="break-all py-1">{turn.tool} · 模型调用 {turn.usage.requests} 次 · 输入 {turn.usage.input_tokens ?? '—'} / 输出 {turn.usage.output_tokens ?? '—'} Token</p>
          </details>
        </li>
      })}
    </ol>
  </div>
}

export function McpConversations({ client, onClose }: { client?: McpClient; onClose: () => void }) {
  const [cursors, setCursors] = useState<string[]>([])
  const [active, setActive] = useState<string>()
  const cursor = cursors.at(-1)
  const query = useQuery({
    queryKey: ['mcp-access', 'conversations', client?.id, cursor],
    queryFn: ({ signal }) => listConversations(client?.id, cursor, signal),
    retry: false,
  })
  const threads = query.data ?? []
  const selected = threads.find((item) => item.id === active) ?? threads[0]
  const [revision, setRevision] = useState(0)
  return <section className="space-y-4">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <Button variant="outline" size="sm" onClick={onClose}><ArrowLeft />返回客户端</Button>
      <h2 className="text-sm font-medium">{client?.name} 对话记录</h2>
      <Button variant="outline" size="sm" disabled={query.isFetching} onClick={() => { void query.refetch(); setRevision(revision + 1) }}><RefreshCw />刷新对话</Button>
    </div>
    <p className="text-meta text-muted-foreground">按客户端、授权版本与会话范围归组。超过 30 分钟无调用会另开对话。仅显示 MCP 工具交互，外部助手的其他聊天不可见。</p>
    {query.isPending && <FeedbackState compact variant="loading" />}
    {query.error && <ReadError error={query.error} retry={() => void query.refetch()} />}
    {!query.isPending && !query.error && !threads.length && <FeedbackState compact variant="empty" title="暂无对话" />}
    <div className="flex flex-col gap-5 lg:flex-row">
      <div className="min-w-0 space-y-2 lg:w-80">
        <div className="max-h-64 space-y-2 overflow-auto lg:max-h-[64vh]">
          {threads.map((item) => <button key={item.id} type="button" onClick={() => setActive(item.id)}
            aria-pressed={item.id === selected?.id}
            className="block w-full rounded-lg border p-3 text-left text-sm hover:bg-muted aria-pressed:border-primary/50 aria-pressed:bg-primary/10">
            <span className="block truncate font-medium">{item.name}</span>
            <span className="block truncate text-meta text-muted-foreground">{item.scope ? scopeLabel(item.scope) : '未指定真实会话'}</span>
            <span className="text-meta text-muted-foreground">{formatDateTime(item.last_at)} · {item.turns} 轮 {item.issues > 0 && <span className="text-destructive"> · {item.issues} 异常</span>}</span>
          </button>)}
        </div>
        <CursorButtons cursors={cursors} update={setCursors} next={threads.length === MCP_PAGE_LIMIT ? threads.at(-1)?.id : undefined} busy={query.isFetching} />
      </div>
      {selected && <Timeline key={selected.id + '-' + revision} thread={selected} />}
    </div>
  </section>
}
