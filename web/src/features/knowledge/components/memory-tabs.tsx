import { useId } from "react"
import { motion } from "motion/react"
import type { KeyboardEvent } from 'react'
import { LayoutDashboard, ScrollText, Settings2, UsersRound } from 'lucide-react'
import type { MemorySearch } from '../../../lib/search-params'
import { cn } from '../../../lib/utils'

type MemoryTab = MemorySearch['tab']

const TABS: { value: MemoryTab; label: string; icon: typeof LayoutDashboard }[] = [
  { value: 'overview', label: '总览', icon: LayoutDashboard },
  { value: 'profiles', label: '记忆档案', icon: UsersRound },
  { value: 'maintenance', label: '记忆维护', icon: ScrollText },
  { value: 'settings', label: '设置', icon: Settings2 },
]

interface MemoryTabsProps {
  tab: MemoryTab
  onTabChange: (tab: MemoryTab) => void
}

/**
 * The views of the knowledge-and-memory page share one URL parameter so a
 * reload or a shared link restores the exact entry.
 * 知识与记忆的视图共用一个 URL 参数，刷新或分享后可恢复同一入口。
 */
export function MemoryTabs({ tab, onTabChange }: MemoryTabsProps) {
  const group = useId()
  const keyNavigate = (event: KeyboardEvent<HTMLDivElement>) => {
    const current = TABS.findIndex(({ value }) => value === tab)
    const destination = {
      ArrowLeft: (current + TABS.length - 1) % TABS.length,
      ArrowRight: (current + 1) % TABS.length,
      Home: 0,
      End: TABS.length - 1,
    }[event.key]
    if (destination === undefined) return
    event.preventDefault()
    const target = TABS[destination].value
    onTabChange(target)
    event.currentTarget.querySelector<HTMLButtonElement>(`#memory-tab-${target}`)?.focus()
  }

  return (
    <div
      role="tablist"
      aria-label="知识与记忆入口"
      onKeyDown={keyNavigate}
      className="flex gap-1 overflow-x-auto rounded-xl border border-border/70 bg-secondary/40 p-1"
    >
      {TABS.map(({ value, label, icon: Icon }) => {
        const active = value === tab
        return (
          <button
            key={value}
            type="button"
            role="tab"
            id={`memory-tab-${value}`}
            aria-selected={active}
            aria-controls="memory-tab-panel"
            tabIndex={active ? 0 : -1}
            onClick={() => onTabChange(value)}
            className={cn(
              'relative isolate flex flex-1 cursor-pointer items-center justify-center gap-2 whitespace-nowrap rounded-lg px-3 py-2 text-body transition-colors duration-150',
              active
                ? 'text-primary'
                : 'text-muted-foreground hover:text-foreground',
            )}
          >
            {active && <motion.span aria-hidden layoutId={group} className="tab-surface absolute inset-0 -z-10 rounded-lg" transition={{ type: "spring", stiffness: 425, damping: 28 }} />}
            <Icon className="size-4" aria-hidden />
            {label}
          </button>
        )
      })}
    </div>
  )
}
