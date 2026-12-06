import type { MemoryStatus, MemoryVisibility } from '../contracts'

const VISIBILITIES: readonly MemoryVisibility[] = [
  'bot_shared',
  'group',
  'private_user',
  'conversation',
]

const STATUSES: readonly MemoryStatus[] = ['candidate', 'active', 'superseded', 'deleted']

export function isMemoryVisibility(value: unknown): value is MemoryVisibility {
  return typeof value === 'string' && VISIBILITIES.includes(value as MemoryVisibility)
}

export function isMemoryStatus(value: unknown): value is MemoryStatus {
  return typeof value === 'string' && STATUSES.includes(value as MemoryStatus)
}
