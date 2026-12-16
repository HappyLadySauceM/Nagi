import { useContext } from 'react'
import { LiveContext } from '../../intent/use-live-decisions'
import { activityTitle, conversationName } from '../../intent/activity'
import { formatDateTime } from '../../../lib/format'
import { motion } from 'motion/react'
import { Radio } from 'lucide-react'

export function LearningActivity() {
  const live = useContext(LiveContext)
  const items =
    live?.view?.activity.filter((row) => row.Event === 'memory.changed' || row.Event === 'learning.updated') ?? []
  return (
    <section aria-label="学习动态" className="rounded-2xl border bg-card p-5">
      <h2 className="mb-3 flex items-center gap-2 font-medium">
        <Radio className="size-4 text-primary" />
        学习动态
      </h2>
      {!items.length && (
        <p className="py-4 text-meta text-muted-foreground">
          {live?.view ? '最近活动中还没有记忆或学习任务变更' : '等待实时连接'}
        </p>
      )}
      <ol className="divide-y">
        {items.slice(0, 10).map((row) => (
          <motion.li
            key={row.Position}
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            className="flex flex-wrap items-center gap-x-4 gap-y-1 py-3 text-meta"
          >
            <span className={row.State === 'failed' ? 'text-destructive' : 'text-primary'}>
              {row.Event === 'learning.updated' && row.State === 'done' ? '学习完成' : activityTitle(row)}
            </span>
            <span className="min-w-0 flex-1 truncate">{conversationName(row)}</span>
            <time className="text-caption text-muted-foreground">{formatDateTime(row.At)}</time>
          </motion.li>
        ))}
      </ol>
    </section>
  )
}
