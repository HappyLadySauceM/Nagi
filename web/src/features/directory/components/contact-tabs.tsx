import { ContactHistory, type EvidenceLocation } from './contact-history'
import { useState, type ReactNode } from 'react'
import { Button } from '../../../components/ui/button'
import { ProfileDetails } from '../../knowledge/components/memory-profiles'

interface ContactTabsProps {
  botId?: number
  kind: 'personal' | 'group'
  id: number
  groupId?: number
  chat?: boolean
  children?: ReactNode
}

export function ContactTabs({ botId, kind, id, groupId, chat, children }: ContactTabsProps) {
  const [tab, setTab] = useState(chat ? 'history' : children ? 'info' : 'portrait')
  const [evidence, locate] = useState<EvidenceLocation>()
  if (!botId) return children
  const tabs = [
    ...(children ? [['info', '资料与策略']] : []),
    ['portrait', kind === 'group' ? '群聊画像' : '用户画像'],
    ['memory', '记忆条目'],
    ...(kind === 'group' ? [['topics', '话题时间线']] : []),
    ['history', '对话记录'],
  ] as const

  return (
    <>
      <div role="group" aria-label="联系人详情" className="my-4 flex shrink-0 flex-wrap gap-1">
        {tabs.map(([value, label]) => (
          <Button key={value} size="sm" variant={tab === value ? 'secondary' : 'ghost'}
            aria-pressed={tab === value} onClick={() => { locate(undefined); setTab(value) }}>
            {label}
          </Button>
        ))}
      </div>
      <div key={tab} className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        {tab === 'info' ? children : tab === 'history' ? (
          <ContactHistory key={evidence?.message ?? 'latest'} botId={botId} kind={kind} id={id} groupId={groupId} evidence={evidence} />
        ) : (
          <ProfileDetails key={`${botId}-${kind}-${id}-${tab}`} botId={botId} kind={kind} id={String(id)} timeline={tab === 'topics'} portrait={tab === 'portrait'}
            onLocate={(conversation, message) => { locate({ conversation, message }); setTab('history') }} />
        )}
      </div>
    </>
  )
}
