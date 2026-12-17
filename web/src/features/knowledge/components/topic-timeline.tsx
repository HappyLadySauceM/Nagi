import { Button } from '../../../components/ui/button'
import { formatDateTime } from '../../../lib/format'
import type { SocialView } from './social-view'

type Steps = NonNullable<SocialView['topics']>

export function TopicTimeline({ steps, groupId, onLocate }: {
  steps: Steps
  groupId: string
  onLocate?: (conversation: string, message: string) => void
}) {
  const threads = new Map<string, Steps>()
  for (const step of steps) {
    const group = threads.get(step.root) ?? []
    group.push(step)
    threads.set(step.root, group)
  }

  return (
    <section className="space-y-3" aria-label="话题时间线">
      <p className="text-sm text-muted-foreground">
        {threads.size ? `共 ${threads.size} 个话题，按最近更新排序。展开后从最早的消息开始阅读。` : '这个群还没有可查看的话题。'}
      </p>
      {[...threads].map(([root, rows]) => (
        <details key={root} className="rounded-xl border bg-card px-4">
          <summary className="cursor-pointer py-4 text-sm font-medium">
            {rows[0].title}
            <span className="ml-3 text-meta font-normal text-muted-foreground">
              {rows.length} 条消息 · {formatDateTime(rows[0].at)}
            </span>
          </summary>
          <ol className="ml-1 border-l border-primary/30">
            {[...rows].reverse().map(step => (
              <li key={step.message} className="relative flex items-start gap-2 pb-5 pl-5 text-sm">
                <span className="absolute -left-1 top-1.5 size-2 rounded-full bg-primary ring-4 ring-primary/10" />
                <div className="min-w-0 flex-1">
                  <p className="mb-1 text-meta text-muted-foreground">
                    {step.sender} · {step.kind === 'group' ? '群' : '私聊'} {step.target} · {formatDateTime(step.at)}
                  </p>
                  <p className="whitespace-pre-wrap break-words">{step.text || '非文字消息'}</p>
                </div>
                {onLocate && step.kind === 'group' && step.target === groupId && (
                  <Button variant="ghost" size="sm" onClick={() => onLocate(step.conversation, step.message)}>定位对话</Button>
                )}
              </li>
            ))}
          </ol>
        </details>
      ))}
    </section>
  )
}
