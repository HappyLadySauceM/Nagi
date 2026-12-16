import { LearningActivity } from '../knowledge/components/learning-activity'
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { Button } from '../../components/ui/button'
import { apiRequest } from '../../lib/api/client'
import { formatDateTime } from '../../lib/format'
import { MemoryArchive, ProfileDetails } from '../knowledge/components/memory-profiles'
import { useNavigate, useSearch } from '@tanstack/react-router'
import { PageHeader } from '../../components/page-header'
import type { MemorySearch } from '../../lib/search-params'
import { useAccountContext } from '../accounts/account-context'
import { ExtractionPanel } from '../knowledge/components/extraction-panel'
import { ExtractionSettingsPanel } from '../knowledge/components/extraction-settings-panel'
import { KnowledgeSummaryCards } from '../knowledge/components/knowledge-summary'
import { MaintenanceJobs } from '../knowledge/components/maintenance-jobs'
import { MemoryProfiles } from '../knowledge/components/memory-profiles'
import { KnowledgeTransfer } from './knowledge-transfer'
import { MemoryTabs } from '../knowledge/components/memory-tabs'

export function MemoriesPage() {
  const { tab } = useSearch({ from: '/memories' })
  const navigate = useNavigate({ from: '/memories' })
  const { selectedBotId, accounts } = useAccountContext()
  const transferBot = selectedBotId ?? (accounts?.length === 1 ? accounts[0].expectedQq : undefined)

  const changeTab = (next: MemorySearch['tab']) => {
    void navigate({ search: { tab: next }, replace: true })
  }

  return (
    <div className="space-y-4">
      <MemoryTabs tab={tab} onTabChange={changeTab} />
      <div id="memory-tab-panel" role="tabpanel" aria-labelledby={`memory-tab-${tab}`} tabIndex={0} className="space-y-4">
        {tab === 'overview' && (
          <section className="space-y-4">
            <PageHeader title="总览" actions={<KnowledgeTransfer key={transferBot} bot={transferBot} />} />
            <KnowledgeSummaryCards botId={selectedBotId} />
            <LearningActivity />
          </section>
        )}
        {tab === 'profiles' && <MemoryProfiles />}
        {tab === 'maintenance' && (
          <LearningPanel key={selectedBotId} bot={selectedBotId} />
        )}
        {tab === 'settings' && <ExtractionSettingsPanel />}
      </div>
    </div>
  )
}

function LearningPanel({ bot }: { bot: number | undefined }) {
  const [view, select] = useState(0)
  return (
    <>
      <div className="flex flex-wrap gap-1">
        {['话题学习', '行为观察', '生命周期维护', '认知修正'].map((label, index) => (
          <Button key={label} size="sm" variant={view === index ? 'secondary' : 'ghost'}
            aria-pressed={view === index} onClick={() => select(index)}>{label}</Button>
        ))}
      </div>
      {view === 0 || !bot ? <ExtractionPanel /> : view === 2 ? <MaintenanceJobs botId={bot} />
        : <Changes key={view} bot={bot} corrections={view === 3} />}
    </>
  )
}

const changes = z.array(z.object({
  user: z.string(), source: z.string(), conversation: z.string(),
  at: z.string(), action: z.string(), content: z.string(),
}))

const reasons: Record<string, string> = {
  v5_review: '旧版自动记忆已归档 · 来源重新学习',
  scene_disputed: '场景有争议 · 暂停采用',
  scene_retracted: '后续澄清 · 已撤销',
}

function Changes({ bot, corrections }: { bot: number, corrections: boolean }) {
  const [id, setId] = useState('')
  const result = useQuery({
    queryKey: ['memory-profiles', bot, 'changes', corrections],
    gcTime: 0,
    queryFn: async ({ signal }) => changes.parse(await apiRequest(
      `/api/v1/memory-maintenance/changes?kind=personal&bot_id=${bot}&view=${corrections ? 'corrections' : 'observations'}`, { signal })),
  })
  if (id) return <ProfileDetails botId={bot} kind="personal" id={id} manageObservations onBack={() => setId('')} />
  return (
    <section className="rounded-lg border bg-card px-5">
      <div className="flex items-center justify-between py-3">
        <h2 className="font-semibold">{corrections ? '认知修正' : '行为观察'} · 最近 100 条</h2>
        <Button variant="outline" size="sm" onClick={() => void result.refetch()}>刷新</Button>
      </div>
      {result.isPending ? <p>正在加载…</p> : result.isError ? <p role="alert">读取失败，请刷新。</p> :
        !result.data.length ? <p className="pb-4 text-muted-foreground">暂无记录</p> :
          <ul className="divide-y">{result.data.map((row, i) => (
            <li className="flex flex-wrap items-center justify-between gap-3 py-4" key={i}>
              <div className="min-w-0 space-y-1 break-words">
                <div className="text-meta text-muted-foreground">{reasons[row.action] ?? row.action} · {formatDateTime(row.at)}</div>
                {!corrections && <p>{row.content}</p>}
                <p className="break-all text-meta text-muted-foreground">{row.user} · 来源消息 {row.source} · 会话 {row.conversation}</p>
              </div>
              {corrections ? <MemoryArchive botId={bot} kind="personal" id={row.user} /> : (
                <Button variant="outline" size="sm" onClick={() => setId(row.user)}>查看与管理</Button>
              )}
            </li>
          ))}</ul>}
    </section>
  )
}
