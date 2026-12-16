import { useContext, useState, useEffect } from 'react'
import { Link } from '@tanstack/react-router'
import { ArrowUpRight, Activity as Pulse, MessagesSquare, Layers3 } from 'lucide-react'
import { motion } from 'motion/react'
import { LiveContext } from '../../intent/use-live-decisions'
import { type Activity, conversationName, activityTitle } from '../../intent/activity'
import { DEFAULT_DIRECTORY_SEARCH } from '../../../lib/search-params'
import { Orb } from './orb'
import { useAccountContext } from '../../accounts/account-context'

function destination(row: Activity) {
  return {
    ...DEFAULT_DIRECTORY_SEARCH,
    tab: row.Kind === 'group' ? ('groups' as const) : ('friends' as const),
    search: row.Target,
    chat: row.Target,
  }
}
function clock(at: string) {
  return new Date(at).toLocaleTimeString('zh-CN', { hour12: false })
}

export function LivePanel() {
  const live = useContext(LiveContext)
  const { selectedAccount } = useAccountContext()
  const [pinned, select] = useState('')
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1500)
    return () => clearInterval(timer)
  }, [])
  const events = live?.view?.activity ?? []
  const items = events.filter(
    (e) => !e.Event.startsWith('worker.') && !(e.Event === 'decision.started' && e.State !== 'running'),
  )
  const conversations = items.filter((a, i) => items.findIndex((b) => b.Conversation === a.Conversation) === i)
  const active = events.filter(
    (e, i) =>
      (e.Job || e.Event === 'learning.updated') &&
      events.findIndex((b) => (e.Job ? e.Job === b.Job : e.Event === b.Event && e.Resource === b.Resource)) ===
        i &&
      (e.Event.endsWith('.started') || e.State === 'processing' || e.State === 'sending') &&
      now - Date.parse(e.At) < 300000,
  )
  const current = active.find((a) => a.Conversation === pinned) ?? active.find((a) => a.Job) ?? active[0]
  const latest = items.find((a) => !pinned || a.Conversation === pinned)
  const online = live?.view?.connected ?? selectedAccount?.connected
  const phase = !online
    ? 'offline'
    : !live?.view
      ? 'idle'
      : (current?.Event ??
        (latest && now - Date.parse(latest.At) < 2500
          ? latest.State === 'failed'
            ? 'error'
            : latest.Event
          : 'idle'))
  const title = !online
    ? '账号未连接'
    : !live?.view
      ? live?.error
        ? '实时记录不可用'
        : '正在同步'
      : current
        ? activityTitle(current)
        : '等待消息'
  const meter = events.find((e) => e.Budget?.input_budget && (!pinned || e.Conversation === pinned))?.Budget
  const percent = meter ? Math.min(100, Math.ceil((100 * (meter.peak_input ?? 0)) / meter.input_budget)) : 0
  return (
    <section
      aria-label="实时总览"
      className="studio-stage relative isolate grid overflow-hidden rounded-[26px] border bg-card xl:grid-cols-[1fr_1.18fr_1fr]"
    >
      <div className="relative flex flex-col items-center justify-center py-5 xl:col-start-2 xl:row-start-1">
        <motion.div
          layout
          transition={{ type: 'spring', stiffness: 310, damping: 26 }}
          role="status"
          className="z-10 inline-flex items-center gap-2 rounded-full border border-primary/20 bg-background/70 px-4 py-2 text-caption shadow-lg backdrop-blur"
        >
          <span
            className={
              'size-2 rounded-full ' +
              (online && live?.view ? 'bg-success shadow-[0_0_12px_#46edbb]' : 'bg-warning')
            }
          />
          {title}
          {active.length > 1 && <span className="text-primary">{active.length} 项</span>}
        </motion.div>
        <Orb phase={phase} />
        <h2 className="text-center text-2xl font-semibold tracking-tight">
          {selectedAccount?.nickname || 'Nagi'}
        </h2>
        <p className="mt-1 text-meta text-muted-foreground">
          {current
            ? conversationName(current)
            : live?.view
              ? '实时连接 · ' + (selectedAccount?.botId ?? '')
              : '等待实时快照'}
        </p>
      </div>
      <section className="min-w-0 p-5 sm:p-7 xl:row-start-1">
        <div className="mb-6 flex items-center gap-2">
          <MessagesSquare className="size-4 text-primary" />
          <h2 className="font-medium">活跃会话</h2>
          <span className="ml-auto text-caption text-muted-foreground">近 24 小时</span>
        </div>
        <div className="space-y-2">
          {conversations.slice(0, 5).map((row) => (
            <motion.div
              layout="position"
              key={row.Conversation}
              className={
                'flex items-center gap-3 rounded-2xl border p-3 transition-colors hover:bg-primary/5 ' +
                (pinned === row.Conversation
                  ? 'border-primary/40 bg-primary/10'
                  : 'border-transparent bg-background/40')
              }
            >
              <button
                type="button"
                aria-pressed={pinned === row.Conversation}
                aria-label={'关注' + conversationName(row)}
                className="grid size-10 shrink-0 place-items-center rounded-xl bg-primary/10 text-primary"
                onClick={() => select(row.Conversation === pinned ? '' : row.Conversation)}
              >
                {conversationName(row).slice(0, 1)}
              </button>
              <Link to="/directory" search={destination(row)} className="flex min-w-0 flex-1 items-center gap-1">
                <div className="min-w-0 flex-1">
                  <p className="truncate font-medium">{conversationName(row)}</p>
                  <p className="truncate text-caption text-muted-foreground">
                    {activityTitle(row)} · {clock(row.At)}
                  </p>
                </div>
                <ArrowUpRight className="size-4 text-muted-foreground" />
              </Link>
            </motion.div>
          ))}
        </div>
        {!items.length && (
          <p className="py-6 text-meta text-muted-foreground">
            {live?.view ? '暂无授权会话活动' : '等待会话同步'}
          </p>
        )}
        <div className="mt-7 border-t pt-5">
          <h3 className="flex items-center gap-2 text-meta">
            <Layers3 className="size-4 text-primary" />
            最近一次输入预算
          </h3>
          {meter ? (
            <>
              <div className="my-3 flex flex-wrap gap-0.5" title="峰值估算 / 可用输入">
                {Array.from({ length: 100 }, (_, i) => (
                  <i
                    key={i}
                    className={'size-1.5 rounded-full ' + (i < percent ? 'bg-primary' : 'bg-muted-foreground/25')}
                  />
                ))}
              </div>
              <span className="font-mono text-caption">
                {(meter.peak_input ?? 0).toLocaleString()} / {meter.input_budget.toLocaleString()} tokens
              </span>
            </>
          ) : (
            <p className="mt-2 text-caption text-muted-foreground">暂无生成用量记录</p>
          )}
        </div>
      </section>
      <section className="min-w-0 p-5 sm:p-7">
        <div className="mb-5 flex items-center gap-2">
          <Pulse className="size-4 text-primary" />
          <h2 className="font-medium">实时事件</h2>
          <Link to="/decisions" className="ml-auto text-caption text-muted-foreground hover:text-primary">
            运行记录 ↗
          </Link>
        </div>
        <div className="max-h-[385px] overflow-y-auto">
          {items
            .filter((row) => !pinned || row.Conversation === pinned)
            .slice(0, 24)
            .map((row) => (
              <motion.div key={row.Position} initial={{ opacity: 0, y: -5 }} animate={{ opacity: 1, y: 0 }}>
                <Link
                  to="/directory"
                  search={destination(row)}
                  className="group flex items-baseline gap-3 rounded-lg px-1 py-2 hover:bg-primary/5"
                >
                  <i
                    className={
                      'size-1.5 shrink-0 rounded-full ' +
                      (row.State === 'failed'
                        ? 'bg-destructive'
                        : row.State === 'sent'
                          ? 'bg-success'
                          : 'bg-primary/70')
                    }
                  />
                  <div className="min-w-0 flex-1">
                    <p className="text-meta group-hover:text-primary">{activityTitle(row)}</p>
                    <p className="truncate text-caption text-muted-foreground">{conversationName(row)}</p>
                  </div>
                  <time className="font-mono text-caption text-muted-foreground">{clock(row.At)}</time>
                </Link>
              </motion.div>
            ))}
        </div>
        {!items.length && <p className="py-6 text-meta text-muted-foreground">收到新事件后会在这里显示</p>}
      </section>
    </section>
  )
}
