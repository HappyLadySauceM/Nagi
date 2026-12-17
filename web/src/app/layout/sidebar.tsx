import { AnimatedNavIcon } from '../../components/animated-nav-icon'
import { Link, useMatchRoute } from '@tanstack/react-router'
import { PanelLeftClose, PanelLeftOpen } from 'lucide-react'
import { motion, useReducedMotion } from 'motion/react'
import { Button } from '../../components/ui/button'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '../../components/ui/tooltip'
import { cn } from '../../lib/utils'
import { NAV_GROUPS, type NavItem } from './nav-items'

export function Brand({ compact = false }: { compact?: boolean }) {
  return (
    <div className="flex items-center gap-2.5">
      <span
        className="flex size-8 shrink-0 items-center justify-center nagi-mark rounded-xl text-title font-bold"
        aria-hidden
      >
        N
      </span>
      {compact ? null : (
        <span className="min-w-0">
          <span className="block truncate text-body font-semibold leading-tight text-sidebar-foreground">
            Nagi
          </span>
          <span className="block truncate text-caption leading-tight text-muted-foreground">
            Agent Studio
          </span>
        </span>
      )}
    </div>
  )
}

function SidebarLink({
  item,
  collapsed,
}: {
  item: NavItem
  collapsed: boolean
}) {
  const matchRoute = useMatchRoute()
  const reduceMotion = useReducedMotion()
  const isActive = (item.to === '/settings' && Boolean(matchRoute({to:'/accounts'}))) || Boolean(matchRoute({ to: item.to, fuzzy: ['/decisions', '/directory'].includes(item.to) }))
  const Icon = item.icon

  const link = (
    <Link
      to={item.to}
      aria-current={isActive ? 'page' : undefined}
      className={cn(
        'rail-link group relative flex items-center gap-2.5 rounded-lg px-3 py-2.5 text-meta transition-colors duration-150',
        isActive
          ? 'bg-sidebar-accent text-sidebar-foreground'
          : 'text-muted-foreground hover:bg-sidebar-accent/60 hover:text-sidebar-foreground',
        collapsed && 'justify-center px-0',
      )}
    >
      {isActive ? (
        <motion.span
          layoutId={reduceMotion ? undefined : 'sidebar-active-indicator'}
          className="absolute left-0 top-[calc(50%-8px)] h-4 w-[2px] rounded-full bg-primary"
          aria-hidden
        />
      ) : null}
      <AnimatedNavIcon icon={Icon} active={isActive}
        className={cn('size-5 shrink-0', isActive ? 'text-primary' : 'text-muted-foreground')}
      />
      {collapsed ? null : <span className="truncate">{item.label}</span>}
    </Link>
  )

  if (!collapsed) {
    return link
  }

  return (
    <Tooltip>
      <TooltipTrigger asChild>{link}</TooltipTrigger>
      <TooltipContent side="right">
        {item.label} · {item.hint}
      </TooltipContent>
    </Tooltip>
  )
}

interface SidebarProps {
  collapsed: boolean
  onToggle: () => void
}

export function Sidebar({ collapsed, onToggle }: SidebarProps) {
  return (
    <aside
      className={cn(
        'fixed inset-y-0 left-0 z-40 hidden flex-col border-r border-sidebar-border bg-sidebar transition-[width] duration-200 ease-quiet lg:flex',
        collapsed ? 'w-[72px]' : 'w-[232px]',
      )}
      aria-label="主导航"
    >
      <div
        className={cn(
          'flex h-14 items-center border-b border-sidebar-border',
          collapsed ? 'justify-center px-2' : 'px-4',
        )}
      >
        <Brand compact={collapsed} />
      </div>

      <nav className="flex-1 space-y-8 overflow-y-auto px-3 py-6">
        {NAV_GROUPS.map((group) => (
          <div key={group.label}>
            {collapsed ? (
              <div className="mx-auto mb-2 h-px w-6 bg-sidebar-border" />
            ) : (
              <p className="px-2.5 pb-1.5 text-caption font-medium tracking-wide text-muted-foreground/70">
                {group.label}
              </p>
            )}
            <div className="space-y-1">
              {group.items.map((item) => (
                <SidebarLink key={item.to} item={item} collapsed={collapsed} />
              ))}
            </div>
          </div>
        ))}
      </nav>

      <div
        className={cn(
          'flex items-center gap-2 border-t border-sidebar-border p-3',
          collapsed ? 'flex-col' : 'justify-between',
        )}
      >
        {collapsed ? null : (
          <span className="font-mono text-caption text-muted-foreground">v{__APP_VERSION__}</span>
        )}
        <Tooltip>
          <TooltipTrigger asChild>
            <Button
              variant="ghost"
              size="icon-sm"
              onClick={onToggle}
              aria-label={collapsed ? '展开侧边栏' : '折叠侧边栏'}
              className="text-muted-foreground hover:text-sidebar-foreground"
            >
              {collapsed ? (
                <PanelLeftOpen className="size-5" />
              ) : (
                <PanelLeftClose className="size-5" />
              )}
            </Button>
          </TooltipTrigger>
          <TooltipContent side="right">{collapsed ? '展开侧边栏' : '折叠侧边栏'}</TooltipContent>
        </Tooltip>
      </div>
    </aside>
  )
}
