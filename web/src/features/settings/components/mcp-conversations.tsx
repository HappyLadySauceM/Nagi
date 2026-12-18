import { CursorButtons, ReadError } from './mcp-list-controls'
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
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
    gcTime: 0, refetchInterval: cursor ? false : 10000, retry: false,
  })
  const turns = query.data ?? []
  return <div className="flex min-w-0 flex-1 flex-col gap-2 lg:min-h-40">
    <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2">
      <h3 className="text-sm font-semibold">对话 #{thread.id} · 授权 v{thread.client_version}</h3>
      <Badge variant="outline">{thread.turns} 轮 · 模型调用 {thread.requests} 次</Badge>
    </div>
    <div key={cursor ?? 'latest'} className="space-y-2 overflow-y-auto lg:min-h-0 lg:flex-1">
      {query.isPending && <FeedbackState compact variant="loading" />}
      {query.error && <ReadError error={query.error} retry={() => void query.refetch()} />}
      {before.length > 0 && <Button variant="ghost" size="sm" onClick={() => setBefore(before.slice(0, -1))}>查看较新轮次</Button>}
      {turns.length === MCP_PAGE_LIMIT && <Button size="sm" variant="outline" onClick={() => setBefore([...before, turns[turns.length - 1].id])}>查看更早轮次</Button>}
      {!query.isPending && !query.error && !turns.length && <p className="text-muted-foreground">已到对话开头</p>}
      <ol aria-label="对话轮次" className="space-y-3">
        {[...turns].reverse().map((turn) => {
          const data = turn.dialogue
          const usage = <p className="break-all py-1 text-meta text-muted-foreground">
            {turn.tool} · 模型调用 {turn.usage.requests} 次 · 输入 {turn.usage.input_tokens ?? '—'} / 输出 {turn.usage.output_tokens ?? '—'} Token
          </p>
          if (!data) {
            return <li key={turn.id} className="rounded-lg border bg-muted/20 px-3 py-2 text-sm">
              <details>
                <summary className="cursor-pointer">
                  <span className="inline-flex w-[calc(100%-1.5rem)] flex-wrap items-center gap-x-3 gap-y-1 align-middle">
                    <span className="font-medium">{actions[turn.tool] || '工具调用'}</span>
                    <Badge variant={turn.outcome === 'succeeded' ? 'secondary' : 'outline'}>{outcomes[turn.outcome] ?? turn.outcome}</Badge>
                    <span className="text-meta text-muted-foreground">{turn.duration_ms} ms</span>
                    <span className="ml-auto text-meta text-muted-foreground">{formatDateTime(turn.started_at)}</span>
                  </span>
                </summary>
                <p className="mt-2 text-meta text-muted-foreground">仅保存操作摘要，未记录问答内容。</p>
                {usage}
              </details>
            </li>
          }
          return <li key={turn.id} className="space-y-2 text-sm">
            <p className="text-center text-meta text-muted-foreground">{formatDateTime(turn.started_at)} · {data.input || data.output ? '含正文' : '问答摘要'}</p>
            <div className="ml-auto w-fit max-w-[88%] whitespace-pre-wrap break-words rounded-xl rounded-tr-sm bg-primary/10 px-4 py-3">
              <p className="mb-1 text-meta text-muted-foreground">客户端 · {data.question || actions[turn.tool] || '工具调用'}</p>
              {data.input}
            </div>
            <div className="w-fit max-w-[88%] whitespace-pre-wrap break-words rounded-xl rounded-tl-sm bg-muted/60 px-4 py-3">
              <p className="mb-1 text-meta font-medium">Nagi · {outcomes[turn.outcome] ?? turn.outcome}</p>
              {data.output || data.answer || (turn.outcome === 'succeeded' ? '本轮未记录返回内容' : '本轮没有可展示的回复')}
            </div>
            <details className="text-meta text-muted-foreground">
              <summary className="cursor-pointer">调用详情 · {turn.duration_ms} ms</summary>
              {usage}
            </details>
          </li>
        })}
      </ol>
    </div>
  </div>
}

export function McpConversations({ client }: { client: McpClient }) {
  const [cursors, setCursors] = useState<string[]>([])
  const [active, setActive] = useState<string>()
  const cursor = cursors.at(-1)
  const query = useQuery({
    queryKey: ['mcp-access', 'conversations', client.id, cursor],
    queryFn: ({ signal }) => listConversations(client.id, cursor, signal),
    refetchInterval: 10000, retry: false,
  })
  const threads = query.data ?? []
  const selected = threads.find((item) => item.id === active) ?? threads[0]
  return <section className="flex flex-1 flex-col gap-2 border-t pt-3 lg:min-h-64">
    <h2 className="text-sm font-medium">对话记录</h2>
    <p className="text-meta text-muted-foreground">仅展示 MCP 工具交互。授权版本或会话范围变化、间隔超过 30 分钟时另开对话。</p>
    {query.isPending && <FeedbackState compact variant="loading" />}
    {query.error && <ReadError error={query.error} retry={() => void query.refetch()} />}
    {!query.isPending && !query.error && !threads.length && <FeedbackState compact variant="empty" title="暂无对话" />}
    <div className="flex flex-1 flex-col gap-2 lg:min-h-0">
      <div>
        {selected && <select className="w-full min-w-0 truncate rounded-lg border bg-background p-2 text-sm" aria-label="选择对话" value={selected.id} onChange={(event) => setActive(event.target.value)}>
          {threads.map((item) => <option key={item.id} value={item.id}>
            #{item.id} · {formatDateTime(item.last_at)} · {item.turns} 轮 · {item.issues} 异常 · {item.scope ? scopeLabel(item.scope) : '未指定真实会话'}
          </option>)}
        </select>}
        <CursorButtons cursors={cursors} update={setCursors} next={threads.length === MCP_PAGE_LIMIT ? threads.at(-1)?.id : undefined} busy={query.isFetching} />
      </div>
      {selected && <Timeline key={selected.id} thread={selected} />}
    </div>
  </section>
}
