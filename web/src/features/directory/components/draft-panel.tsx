import { useEffect, useState } from 'react'
import { z } from 'zod'
import { PenLine } from 'lucide-react'

const draft = z.object({ id: z.string(), source: z.string(), job: z.string(), text: z.string().max(32768) })
type Frame = z.infer<typeof draft>
export function DraftPanel({
  bot,
  conversation,
  generating,
}: {
  bot: number
  conversation: string
  generating: boolean
}) {
  const [items, setItems] = useState<Frame[]>([])
  const [online, connect] = useState(false)
  useEffect(() => {
    const source = new EventSource(
      '/api/v1/conversations/' + encodeURIComponent(conversation) + '/drafts/stream?bot_id=' + bot,
    )
    let lease: number
    function clear() {
      window.clearTimeout(lease)
      setItems([])
      connect(false)
    }
    function renew() {
      connect(true)
      window.clearTimeout(lease)
      lease = window.setTimeout(() => {
        source.close()
        clear()
      }, 10000)
    }
    source.addEventListener('heartbeat', renew)
    source.addEventListener('reset', () => {
      source.close()
      clear()
    })
    source.onerror = clear
    for (const type of ['delta', 'snapshot', 'clear']) {
      source.addEventListener(type, (event) => {
        try {
          const data: unknown = JSON.parse((event as MessageEvent).data)
          if (type === 'clear') {
            const id = z.string().parse(data)
            setItems((prev) => prev.filter((row) => row.id !== id))
          } else {
            const incoming = draft.parse(data)
            setItems((prev) => {
              const old = prev.find((row) => row.id === incoming.id)
              if (type === 'delta' && !old) return prev
              const text = type === 'delta' ? (old?.text ?? '') + incoming.text : incoming.text
              const rest = prev.filter((row) => row.id !== incoming.id)
              return text.length > 32768 ? rest : [...rest, { ...incoming, text }]
            })
          }
          renew()
        } catch {
          source.close()
          clear()
        }
      })
    }
    return () => {
      window.clearTimeout(lease)
      source.close()
    }
  }, [bot, conversation])
  if (!items.length)
    return generating ? (
      <p className="text-meta text-muted-foreground" role="status">
        {online ? '正在生成，当前暂无可预览正文' : '正在生成，草稿流未连接'}
      </p>
    ) : null
  return (
    <aside aria-label="回复草稿" className="space-y-3">
      {items.map((item) => (
        <article
          key={item.id}
          className="rounded-2xl border border-dashed border-primary/40 bg-primary/5 px-4 py-3"
        >
          <p className="mb-1 flex items-center gap-2 text-caption text-primary">
            <PenLine className="size-3.5" />
            生成中 · 尚未发送至 QQ · 来源 #{item.source}
          </p>
          <p className="max-h-40 overflow-y-auto whitespace-pre-wrap break-words text-sm leading-relaxed">
            {item.text}
            <span
              aria-hidden
              className="ml-1 inline-block h-4 w-1 translate-y-0.5 bg-primary motion-safe:animate-pulse"
            />
          </p>
        </article>
      ))}
    </aside>
  )
}
