import { useState } from 'react'
import { Avatar } from '../../../components/avatar'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '../../../components/ui/sheet'
import { ContactTabs } from './contact-tabs'
import { Badge } from '../../../components/ui/badge'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '../../../components/ui/table'
import type { GroupMember } from '../../../lib/api/contracts'
import { formatDateTime, formatRelativeTime } from '../../../lib/format'

const ROLE_LABELS: Record<string, string> = {
  owner: '群主',
  admin: '管理员',
  member: '成员',
}

const ROLE_VARIANTS: Record<string, 'default' | 'secondary' | 'outline'> = {
  owner: 'default',
  admin: 'secondary',
  member: 'outline',
}

function roleLabel(role: string): string {
  return ROLE_LABELS[role] ?? role ?? '未知'
}

interface MembersTableProps {
  botId?: number
  members: GroupMember[]
}

export function MembersTable({ members, botId }: MembersTableProps) {
  const [selected, select] = useState<GroupMember>()
  return (
    <Sheet open={Boolean(selected)} onOpenChange={(open) => { if (!open) select(undefined) }}>
      <Table label="群成员列表">
        <TableHeader>
          <TableRow className="hover:bg-transparent">
            <TableHead>成员</TableHead>
            <TableHead>角色</TableHead>
            <TableHead className="text-right">QQ 号</TableHead>
            <TableHead className="text-right">最近同步</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {members.map((member) => (
            <TableRow key={member.userId}>
              <TableCell>
                <button type="button" onClick={() => select(member)} disabled={!botId}
                  className="flex max-w-full cursor-pointer items-center gap-2 rounded-md text-left hover:underline">
                  <Avatar id={member.userId} name={member.card || member.nickname} size="sm" />
                  <span className="min-w-0">
                    <span className="block truncate text-xs font-medium text-foreground">
                      {member.card || member.nickname || '未命名成员'}
                    </span>
                    {member.card && member.nickname ? (
                      <span className="block truncate text-meta text-muted-foreground">
                        昵称 {member.nickname}
                      </span>
                    ) : null}
                  </span>
                </button>
              </TableCell>
              <TableCell>
                <Badge variant={ROLE_VARIANTS[member.role] ?? 'outline'}>
                  {roleLabel(member.role)}
                </Badge>
              </TableCell>
              <TableCell className="text-right font-mono text-muted-foreground tabular-nums">
                {member.userId}
              </TableCell>
              <TableCell
                className="whitespace-nowrap text-right text-muted-foreground tabular-nums"
                title={member.lastSeenAt ? formatDateTime(member.lastSeenAt) : undefined}
              >
                {member.lastSeenAt ? formatRelativeTime(member.lastSeenAt) : '未记录'}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {selected && (
        <SheetContent side="right" className="w-full overflow-hidden bg-background p-5 sm:max-w-3xl">
          <SheetTitle className="pr-8">{selected.card || selected.nickname || '未命名成员'}</SheetTitle>
          <SheetDescription>QQ {selected.userId} · 群 {selected.groupId} · {roleLabel(selected.role)}</SheetDescription>
          <ContactTabs botId={botId} kind="personal" id={selected.userId} groupId={selected.groupId} />
        </SheetContent>
      )}
    </Sheet>
  )
}
