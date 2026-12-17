import { useContext, useState } from 'react'
import { motion } from 'motion/react'
import { Link } from '@tanstack/react-router'
import { PageHeader } from '../../components/page-header'
import { Button } from '../../components/ui/button'
import { PromptManagementPage } from '../prompts/prompt-management-page'
import { LiveContext } from './use-live-decisions'
import { IntentConfig } from './config'
import { allowWorkspaceChange } from './edit-guard'
import { conversationName } from './activity'
import { formatDateTime } from '../../lib/format'

function LatestBudget() {
  const live = useContext(LiveContext)
  const row = live?.view?.activity.find(
    (row) => row.Budget?.input_budget && typeof row.Budget.peak_input === 'number',
  )
  const budget = row?.Budget
  if (!row || !budget)
    return (
      <p className="rounded-2xl border bg-card p-4 text-meta text-muted-foreground">
        {live?.view ? '暂无可用的生成用量记录' : '等待同步生成用量'}
      </p>
    )
  const count = Math.ceil((100 * budget.peak_input) / budget.input_budget)
  return (
    <section className="space-y-3 rounded-2xl border bg-card p-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="font-medium">最近一次生成</h2>
        <p className="text-caption text-muted-foreground">
          {conversationName(row)} · {formatDateTime(row.At)}
        </p>
      </div>
      <div
        role="meter"
        aria-label="输入峰值估算占比"
        aria-valuenow={Math.min(100, count)}
        aria-valuemin={0}
        aria-valuemax={100}
        className="grid grid-cols-[repeat(25,1fr)] gap-1.5 md:grid-cols-[repeat(50,1fr)]"
      >
        {Array.from({ length: 100 }, (_, i) => (
          <span
            key={i}
            className={
              'h-2 rounded-sm transition-colors ' +
              (i < count ? (count > 90 ? 'bg-warning' : 'bg-primary') : 'bg-muted-foreground/20')
            }
          />
        ))}
      </div>
      <p className="text-meta">
        峰值估算 {budget.peak_input.toLocaleString()} / {budget.input_budget.toLocaleString()} tokens · {count}%
      </p>
      <p className="text-caption text-muted-foreground">
        有效窗口 {budget.context_window?.toLocaleString() ?? '未知'} · 模型累计输入{' '}
        {budget.input_usage?.toLocaleString() ?? '未知'} · 输出 {budget.output_usage?.toLocaleString() ?? '未知'}
      </p>
    </section>
  )
}

const sections = ['角色与提示词', '意图与上下文']
export function AgentWorkspace() {
  const [section, select] = useState(0)

  return (
    <div className="space-y-5">
      <PageHeader
        title="Agent 配置"
        description="管理回复风格、参与判断与上下文预算。"
        actions={
          <Button variant="outline" asChild>
            <Link to="/settings">模型与工具 ↗</Link>
          </Button>
        }
      />
      <div
        role="group"
        aria-label="Agent 配置分区"
        className="inline-flex flex-wrap gap-1 rounded-xl border bg-card p-1"
      >
        {sections.map((label, i) => (
          <button
            key={label}
            aria-pressed={i === section}
            className="relative isolate rounded-lg px-4 py-2 text-sm text-muted-foreground aria-pressed:text-foreground"
            onClick={async () => {
              if (i === section || !(await allowWorkspaceChange())) return

              select(i)
            }}
          >
            {i === section && (
              <motion.span
                layoutId="agent-section"
                className="tab-surface absolute inset-0 -z-10 rounded-lg"
                transition={{ type: 'spring', stiffness: 425, damping: 30 }}
              />
            )}
            {label}
          </button>
        ))}
      </div>
      <div hidden={section !== 0}>
        <PromptManagementPage />
      </div>
      {section === 1 && (
        <div className="space-y-4">
          <LatestBudget />
          <IntentConfig />
        </div>
      )}
    </div>
  )
}
