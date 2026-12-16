import { useAccountContext } from '../../features/accounts/account-context'
import { LiveContext, useAccountStream } from '../../features/intent/use-live-decisions'
import { useEffect, useState } from 'react'
import { Link, Outlet, useRouterState } from '@tanstack/react-router'
import { motion, useReducedMotion } from 'motion/react'
import { cn } from '../../lib/utils'
import { Sidebar } from './sidebar'
import { Topbar } from './topbar'

const SIDEBAR_STORAGE_KEY = 'nagi-sidebar-collapsed'

export function AppShell() {
  const { selectedBotId } = useAccountContext()
  const live = useAccountStream(selectedBotId ?? 0)
  const [collapsed, setCollapsed] = useState(() => window.localStorage.getItem(SIDEBAR_STORAGE_KEY) === 'true')
  const pathname = useRouterState({ select: (state) => state.location.pathname })
  const reduceMotion = useReducedMotion()

  useEffect(() => {
    window.localStorage.setItem(SIDEBAR_STORAGE_KEY, String(collapsed))
  }, [collapsed])

  return (
    <LiveContext.Provider value={live}>
      <div className="console-canvas min-h-screen">
        <Sidebar collapsed={collapsed} onToggle={() => setCollapsed((value) => !value)} />

        <div
          className={cn(
            'flex min-h-screen flex-col transition-[padding-left] duration-200 ease-quiet',
            collapsed ? 'lg:pl-[72px]' : 'lg:pl-[232px]',
          )}
        >
          <Topbar />

          <main className="flex-1 px-4 pb-10 pt-7 sm:px-6 lg:px-8">
            <div className="mx-auto w-full max-w-[1680px]">
              {(pathname === '/accounts' || pathname === '/settings') && (
                <nav aria-label="系统配置分区" className="mb-5 inline-flex rounded-xl border bg-card p-1 text-meta">
                  {([['/settings','系统设置'],['/accounts','账号连接']] as const).map(([to,label])=>
                    <Link key={to} to={to} className="relative isolate rounded-lg px-4 py-2 text-muted-foreground aria-[current=page]:text-foreground">
                      {pathname===to && <motion.span className="tab-surface absolute inset-0 -z-10 rounded-lg" layoutId={reduceMotion ? undefined : 'system-section'} transition={{type:'spring',stiffness:425,damping:30}}/>}
                      {label}
                    </Link>)}
                </nav>
              )}
              {reduceMotion ? (
                <Outlet />
              ) : (
                <motion.div
                  key={pathname}
                  initial={{ opacity: 0, y: 5 }}
                  animate={{ opacity: 1, y: 0 }}
                  transition={{ duration: 0.23, ease: 'easeOut' }}
                >
                  <Outlet />
                </motion.div>
              )}
            </div>
          </main>
        </div>
      </div>
    </LiveContext.Provider>
  )
}
