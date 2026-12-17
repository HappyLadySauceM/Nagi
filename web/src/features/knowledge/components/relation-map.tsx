import { useState } from 'react'
import { Button } from '../../../components/ui/button'
import { formatDateTime } from '../../../lib/format'
import type { SocialView } from './social-view'

type Relations = SocialView['relationships']
function layout(rows: Relations) {
  const volume = new Map<string, number>()
  for (const row of rows) {
    for (const id of [row.user, row.peer]) volume.set(id, (volume.get(id) ?? 0) + row.sent + row.received)
  }
  const ids = [...volume.keys()].sort((a, b) => volume.get(b)! - volume.get(a)! || a.localeCompare(b)).slice(0, 11)
  const points = new Map<string, { x: number; y: number }>()
  ids.forEach((id, i) => {
    const angle = ((i - 1) * 2 * Math.PI) / (ids.length - 1)
    points.set(
      id,
      i === 0 && ids.length > 2
        ? { x: 240, y: 142 }
        : ids.length === 2
          ? { x: 135 + i * 210, y: 134 }
          : { x: 240 + 175 * Math.cos(angle), y: 142 + 104 * Math.sin(angle) },
    )
  })
  return { points, total: volume.size }
}

export function RelationMap({
  rows,
  group,
  botId,
  onLocate,
}: {
  rows: Relations
  group: boolean
  botId: number
  onLocate?: (conversation: string, message: string) => void
}) {
  const [selected, pick] = useState('')
  const { points, total } = layout(rows)
  const current = points.has(selected) ? selected : ''
  const name = (id: string) => (id === String(botId) ? '助手' : id)
  const shown = rows.filter((r) => !current || r.user === current || r.peer === current)
  return (
    <section className="space-y-3 border-t pt-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="font-medium">互动关系 · 近 90 天（{rows.length}）</h3>
        {current && (
          <Button size="sm" variant="outline" onClick={() => pick('')}>
            全部关系
          </Button>
        )}
      </div>
      <p className="text-meta text-muted-foreground">
        {group && '仅列本群有互动的双方。'}互动次数按授权群聊中的提及、引用和助手回复合并统计，活跃天数按日期去重。
      </p>
      {!rows.length ? (
        <p className="text-muted-foreground">暂无互动记录</p>
      ) : (
        <>
          <div className="studio-stage relative isolate rounded-2xl border bg-background/60">
            <svg
              viewBox="0 0 480 292"
              className="mx-auto block w-full max-w-lg"
              role="group"
              aria-label="互动关系图"
            >
              {rows.map((r) => {
                const a = points.get(r.user),
                  b = points.get(r.peer)
                if (!a || !b) return null
                return (
                  <line
                    key={r.user + '-' + r.peer}
                    x1={a.x}
                    y1={a.y}
                    x2={b.x}
                    y2={b.y}
                    className="stroke-primary transition-opacity"
                    strokeWidth={Math.min(6, 1 + Math.log2(1 + r.sent + r.received))}
                    opacity={!current ? 0.35 : r.user === current || r.peer === current ? 0.85 : 0.07}
                  />
                )
              })}
              {[...points].map(([id, p]) => {
                const toggle = () => pick(id === current ? '' : id)
                return (
                  <g
                    key={id}
                    transform={'translate(' + p.x + ' ' + p.y + ')'}
                    tabIndex={0}
                    role="button"
                    aria-label={'筛选 ' + name(id) + ' 的互动'}
                    aria-pressed={current === id}
                    onClick={toggle}
                    onKeyDown={(e) => {
                      if (e.key === ' ' || e.key === 'Enter') {
                        e.preventDefault()
                        toggle()
                      }
                    }}
                    className="group cursor-pointer"
                  >
                    <circle r="19" className="fill-primary/15 group-hover:fill-primary/30" />
                    <circle
                      r="10"
                      className={current === id ? 'fill-primary stroke-primary' : 'fill-card stroke-primary'}
                      strokeWidth="2"
                    />
                    <text y="35" fontSize="12" textAnchor="middle" className="fill-foreground">
                      {name(id)}
                    </text>
                  </g>
                )
              })}
            </svg>
            <p className="px-4 pb-3 text-center text-caption text-muted-foreground">
              {total > points.size ? '图中展示互动最多的 ' + points.size + ' 人。' : ''}
              线越粗，互动越多。选择节点查看相关记录。
            </p>
          </div>
          <ul className="grid gap-3 lg:grid-cols-2">
            {shown.map((r) => (
              <li key={[r.user, r.peer].join('-')} className="space-y-2 rounded-2xl border bg-muted/20 p-4">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-medium">
                    {name(r.user)} ↔ {name(r.peer)}
                  </span>
                  <span className="rounded-lg bg-primary/10 px-2 py-1 text-meta text-primary">{r.level}</span>
                </div>
                <p>
                  {r.sent + r.received} 次互动 · {r.days} 天 · {r.groups} 个群
                </p>
                <p className="text-meta text-muted-foreground">
                  {name(r.user)} 发起 {r.sent} 次 · {name(r.peer)} 发起 {r.received} 次
                </p>
                {(r.help > 0 || r.humor > 0) && (
                  <p className="text-meta">
                    主动帮忙 {r.help} 次 · 玩笑互动 {r.humor} 次
                  </p>
                )}
                <div className="flex flex-wrap items-center justify-between gap-2 text-meta text-muted-foreground">
                  <span>最近互动 {formatDateTime(r.last)}</span>
                  {onLocate && r.message && (
                    <Button size="sm" variant="outline" onClick={() => onLocate(r.conversation, r.message)}>
                      {group ? '查看本群互动' : '查看互动 · 群 ' + r.group}
                    </Button>
                  )}
                </div>
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  )
}
