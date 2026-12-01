import { IdCard } from 'lucide-react'
import { Label } from '../../../components/ui/label'
import { TextField } from './fields'
import { SettingsCard } from './settings-card'
import type { SettingsRole, SystemSettings } from '../../../lib/api/contracts'
import type { SettingsErrors } from '../schema'

/**
 * Call identity: the bot name plus per-account summon aliases (group card
 * nicknames). A message opening with any of them triggers the deterministic
 * direct name-call reply, and the classifier sees them as bot identity.
 * 呼叫身份：机器人名称与按账号配置的召唤别名（群名片昵称）。
 * 以任一称呼开头的消息会触发确定性 direct_name_call 回复，
 * 分类器也会把它们作为 bot_identity 证据。
 */
export function IdentitySection({ draft, errors, updateRole, accounts }: {
  draft: SystemSettings
  errors: SettingsErrors
  updateRole: (patch: Partial<SettingsRole>) => void
  accounts?: { botId?: number; nickname: string }[]
}) {
  const bindings: { key: string; label: string }[] = []
  for (const account of accounts ?? []) {
    if (account.botId !== undefined) {
      bindings.push({ key: String(account.botId), label: `${account.nickname}（${account.botId}）` })
    }
  }
  for (const key of Object.keys(draft.role.callNames)) {
    if (!bindings.some((binding) => binding.key === key)) {
      bindings.push({ key, label: `账号 ${key}` })
    }
  }
  return (
    <SettingsCard
      id="identity"
      title="呼叫身份"
      description="机器人在群聊里的称呼。以这些名字开头的消息按默认规则直接回复（direct_name_call），分类器同时把它们作为身份证据。"
      icon={IdCard}
    >
      <TextField
        id="role-bot-name"
        label="机器人名称（BotName）"
        value={draft.role.botName}
        onChange={(botName) => updateRole({ botName })}
        placeholder="例如 Nagi"
        hint="主称呼，写入提示词变量与身份证据。"
        error={errors['Role.BotName']}
      />
      <div className="space-y-1 pt-2">
        <Label className="text-sm">群昵称 / 呼叫名（按账号）</Label>
        {bindings.length === 0 ? (
          <p className="text-meta text-muted-foreground">
            暂无已知账号；账号上线后会出现在这里。
          </p>
        ) : (
          bindings.map((binding) => (
            <TextField
              key={binding.key}
              id={`role-call-name-${binding.key}`}
              label={binding.label}
              value={draft.role.callNames[binding.key] ?? ''}
              onChange={(value) => updateRole({
                callNames: value.trim() === ''
                  ? Object.fromEntries(Object.entries(draft.role.callNames).filter(([key]) => key !== binding.key))
                  : { ...draft.role.callNames, [binding.key]: value },
              })}
              placeholder="例如 群名片昵称, 备用称呼"
              hint="多个名字用逗号分隔；留空则回退到机器人名称。"
              error={errors[`Role.CallNames.${binding.key}`]}
            />
          ))
        )}
      </div>
    </SettingsCard>
  )
}
