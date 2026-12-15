import { useState, type ReactNode } from 'react'
import { Button } from '../../../components/ui/button'
import { ProfileDetails } from '../../knowledge/components/memory-profiles'

interface ContactTabsProps {
  botId?: number
  kind: 'personal' | 'group'
  id: number
  groupId?: number
  children?: ReactNode
}

export function ContactTabs({ botId, kind, id, children }: ContactTabsProps) {
  const [tab, setTab] = useState(children ? 'info' : 'portrait')
  if (!botId) return children
  const tabs = [
    ...(children ? [['info', '资料与策略']] : []),
    ['portrait', kind === 'group' ? '群聊画像' : '用户画像'],
    ['memory', '记忆条目'],
  ] as const

  return (
    <>
      <div role="group" aria-label="联系人详情" className="my-4 flex flex-wrap gap-1">
        {tabs.map(([value, label]) => (
          <Button key={value} size="sm" variant={tab === value ? 'secondary' : 'ghost'}
            aria-pressed={tab === value} onClick={() => setTab(value)}>
            {label}
          </Button>
        ))}
      </div>
      {tab === 'info' ? children : (
        <ProfileDetails key={`${botId}-${kind}-${id}`} botId={botId} kind={kind} id={String(id)} portrait={tab === 'portrait'} />
      )}
    </>
  )
}
