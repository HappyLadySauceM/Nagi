import { useNavigate, useSearch } from '@tanstack/react-router'
import { PageHeader } from '../../components/page-header'
import type { MemorySearch } from '../../lib/search-params'
import { useAccountContext } from '../accounts/account-context'
import { ExtractionPanel } from '../knowledge/components/extraction-panel'
import { ExtractionSettingsPanel } from '../knowledge/components/extraction-settings-panel'
import { KnowledgeSummaryCards } from '../knowledge/components/knowledge-summary'
import { MaintenanceJobs } from '../knowledge/components/maintenance-jobs'
import { MemoryProfiles } from '../knowledge/components/memory-profiles'
import { MemoryTabs } from '../knowledge/components/memory-tabs'

export function MemoriesPage() {
  const { tab } = useSearch({ from: '/memories' })
  const navigate = useNavigate({ from: '/memories' })
  const { selectedBotId } = useAccountContext()

  const changeTab = (next: MemorySearch['tab']) => {
    void navigate({ search: { tab: next }, replace: true })
  }

  return (
    <div className="space-y-4">
      <MemoryTabs tab={tab} onTabChange={changeTab} />
      <div id="memory-tab-panel" role="tabpanel" aria-labelledby={`memory-tab-${tab}`} tabIndex={0} className="space-y-4">
        {tab === 'overview' && (
          <section className="space-y-4">
            <PageHeader title="总览" />
            <KnowledgeSummaryCards botId={selectedBotId} />
          </section>
        )}
        {tab === 'profiles' && <MemoryProfiles />}
        {tab === 'maintenance' && (
          <>
            <ExtractionPanel key={selectedBotId} />
            {selectedBotId !== undefined && <MaintenanceJobs key={selectedBotId} botId={selectedBotId} />}
          </>
        )}
        {tab === 'settings' && <ExtractionSettingsPanel />}
      </div>
    </div>
  )
}
